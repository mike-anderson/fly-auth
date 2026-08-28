package app

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Every template must render from an empty view, so a page cannot ship with a
// nil-dereferencing field or a typo in a name the handler never exercises.
func TestEveryPageRendersWithZeroValueView(t *testing.T) {
	a := &App{cfg: baseConfig(t), views: views, logger: slog.Default()}
	for _, name := range views.Names() {
		factory, ok := pageViews[name]
		if !ok {
			t.Fatalf("page %q has no pageViews factory", name)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "https://sprites.example.com/", nil)
		a.render(rec, req, name, http.StatusOK, factory())

		if rec.Code != http.StatusOK {
			t.Fatalf("page %q: expected 200, got %d", name, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "<!doctype html>") {
			t.Fatalf("page %q did not render the layout: %q", name, body)
		}
		if !strings.Contains(body, `id="content"`) {
			t.Fatalf("page %q missing the content landmark", name)
		}
	}
}

func TestRenderSetsHeadersBeforeStatus(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)
	cookie := sessionCookie(t, cfg, "allowed@example.com")
	a := &App{cfg: cfg}

	// A non-sprites upstream re-renders the form with a 400.
	form := url.Values{
		"name":           {"bad"},
		"upstream_url":   {"https://evil.example.com"},
		"allowed_emails": {"friend@example.com"},
		"csrf":           {a.csrfToken(cookie.Value)},
	}
	req := httptest.NewRequest("POST", "https://sprites.example.com/dashboard/new", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("expected HTML content type on the re-rendered form, got %q", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("expected nosniff, got %q", got)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if csp == "" {
		t.Fatal("expected a CSP on an admin page")
	}
	if strings.Contains(csp, "unsafe-eval") {
		t.Fatalf("CSP must not allow unsafe-eval: %q", csp)
	}
}

func TestDashboardErrorsAreHTML(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard", nil)
	req.AddCookie(sessionCookie(t, cfg, "blocked@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("expected an HTML error page, got content-type %q", got)
	}
	if !strings.Contains(rec.Body.String(), "Admin access is required") {
		t.Fatalf("expected the error message in the page, got %q", rec.Body.String())
	}
}

func TestStaticAssetsServed(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/static/app.css", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/css") {
		t.Fatalf("expected CSS content type, got %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("unexpected cache-control %q", got)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected an ETag on a static asset")
	}

	// A conditional request with the same ETag must revalidate to 304, so a
	// rebuilt asset is picked up at once while an unchanged one costs nothing.
	cond := httptest.NewRequest("GET", "https://sprites.example.com/static/app.css", nil)
	cond.Header.Set("If-None-Match", etag)
	condRec := httptest.NewRecorder()
	server.ServeHTTP(condRec, cond)
	if condRec.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for a matching ETag, got %d", condRec.Code)
	}
}

func TestAppDeleteViaHTMXReturnsFragment(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "friend@example.com")
	registerApp(t, store, "keeper", "https://keeper-org.sprites.app", "friend@example.com")
	server := New(cfg, stubVerifier{}, store, newMemKeyStore(), nil)

	cookie := sessionCookie(t, cfg, "allowed@example.com")
	a := &App{cfg: cfg}
	form := url.Values{"csrf": {a.csrfToken(cookie.Value)}}
	req := httptest.NewRequest("POST", "https://sprites.example.com/dashboard/apps/igor/delete", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 fragment, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="apps"`) {
		t.Fatalf("expected the apps fragment, got %q", body)
	}
	if strings.Contains(body, "<html") {
		t.Fatalf("expected a fragment, not a document: %q", body)
	}
	if strings.Contains(body, "igor") {
		t.Fatalf("deleted app still listed: %q", body)
	}
	if !strings.Contains(body, "keeper") {
		t.Fatalf("remaining app missing from the fragment: %q", body)
	}
	if _, ok := store.apps["igor"]; ok {
		t.Fatal("app was not deleted")
	}
}

func TestAPIKeyRevokeViaHTMXReturnsFragment(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "owner@example.com")
	keys := newMemKeyStore()
	issueKey(t, keys, "igor", "owner@example.com")
	var id string
	for keyID := range keys.keys {
		id = keyID
	}
	server := New(cfg, stubVerifier{}, store, keys, nil)

	cookie := sessionCookie(t, cfg, "owner@example.com")
	a := &App{cfg: cfg}
	form := url.Values{"csrf": {a.csrfToken(cookie.Value)}}
	req := httptest.NewRequest("POST", "https://sprites.example.com/account/keys/"+id+"/revoke", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 fragment, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="keys"`) {
		t.Fatalf("expected the keys fragment, got %q", body)
	}
	if strings.Contains(body, "<html") {
		t.Fatalf("expected a fragment, not a document: %q", body)
	}
	if strings.Contains(body, id) {
		t.Fatalf("revoked key still listed: %q", body)
	}
	if len(keys.keys) != 0 {
		t.Fatal("key was not revoked")
	}
}

// The form's datalist is the union of every app's allowlist, sorted and
// de-duplicated, so adding a teammate to a second sprite is a pick.
func TestAppFormSuggestsKnownEmails(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "zoe@example.com", "friend@example.com")
	registerApp(t, store, "keeper", "https://keeper-org.sprites.app", "friend@example.com")
	server := New(cfg, stubVerifier{}, store, newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard/apps/igor/edit", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	want := `<datalist id="email-suggestions"><option value="friend@example.com"></option><option value="zoe@example.com"></option></datalist>`
	if !strings.Contains(body, want) {
		t.Fatalf("expected sorted, de-duplicated suggestions %q in:\n%s", want, body)
	}
	// The comma-separated input is the field the form actually submits, with
	// or without JavaScript.
	if !strings.Contains(body, `name="allowed_emails" value="zoe@example.com, friend@example.com"`) {
		t.Fatalf("expected the plain allowed_emails input, got %q", body)
	}
}

// The dashboard's letter tiles cycle the five row hues, written out as whole
// class names so the tree-shaken CSS keeps them.
func TestDashboardRowsCycleTileHues(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	for _, name := range []string{"aa", "bb", "cc", "dd", "ee", "ff"} {
		registerApp(t, store, name, "https://"+name+"-org.sprites.app", "friend@example.com")
	}
	server := New(cfg, stubVerifier{}, store, newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, hue := range []string{"hue-1", "hue-2", "hue-3", "hue-4", "hue-5"} {
		if !strings.Contains(body, "tile tile-sm "+hue) {
			t.Fatalf("expected a %s row tile, got %q", hue, body)
		}
	}
	// Six rows over five hues: the sixth wraps back to the first.
	if got := strings.Count(body, "tile tile-sm hue-1"); got != 2 {
		t.Fatalf("expected hue-1 to repeat on the sixth row, saw it %d times", got)
	}
}

// The account page's profile card is wired to session.UserName and its script
// is the copy of account.js the static handler serves.
func TestAccountPageRendersProfileCard(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/account", nil)
	req.AddCookie(sessionCookie(t, cfg, "member@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	body := rec.Body.String()
	for _, marker := range []string{`id="profile-form"`, `id="name"`, "Contact an admin to change your email.", "member@example.com"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("account page missing %s", marker)
		}
	}
}

func TestAPIKeysPageScriptIsServed(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/static/api_keys.js", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for the copy-key script, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `Alpine.data("copyKey"`) {
		t.Fatal("api_keys.js does not register the copyKey component")
	}
}

// htmx must never be handed a login page to swap into a table.
func TestHTMXUnauthenticatedGetsHXRedirect(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard", nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	if got := rec.Header().Get("HX-Redirect"); !strings.Contains(got, "/auth/login") {
		t.Fatalf("expected an HX-Redirect to login, got %q", got)
	}
}
