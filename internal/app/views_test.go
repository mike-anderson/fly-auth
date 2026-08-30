package app

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
)

// pageViews builds an empty view per page; a page missing an entry here fails
// the test below.
var pageViews = map[string]func() web.View{
	"dashboard":   func() web.View { return &dashboardView{} },
	"sprite_form": func() web.View { return &spriteFormView{Sprite: &registry.Sprite{}} },
	"account":     func() web.View { return &accountView{} },
	"api_keys":    func() web.View { return &apiKeysView{Sprite: &registry.Sprite{}} },
	"console":     func() web.View { return &consoleView{Sprite: &registry.Sprite{}, SessionsJSON: "[]"} },
	"files":       func() web.View { return &filesView{Sprite: &registry.Sprite{}, ListingJSON: "[]"} },
	"error":       func() web.View { return &errorView{} },
}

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

func TestRenderSetsSecurityHeadersOnAReRenderedForm(t *testing.T) {
	cfg := baseConfig(t)
	server := newServer(cfg, registry.NewMemStore(), apikey.NewMemStore())
	cookie := sessionCookie(t, cfg, "allowed@example.com")

	rec := postForm(t, server, cfg, cookie, "/dashboard/sprites/new", url.Values{
		"name":           {"bad"},
		"upstream_url":   {"https://evil.example.com"},
		"allowed_emails": {"friend@example.com"},
	})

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
	if strings.Contains(csp, "unsafe-eval") || strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("CSP must not relax script execution: %q", csp)
	}
}

func TestDashboardErrorsAreHTML(t *testing.T) {
	cfg := baseConfig(t)
	server := newServer(cfg, registry.NewMemStore(), apikey.NewMemStore())

	req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard/sprites/new", nil)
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

// Page modules are served from the template tree, and only .js: a page
// folder's templates must never reach a browser.
func TestPageModulesServedFromTemplateTree(t *testing.T) {
	cfg := baseConfig(t)
	server := newServer(cfg, registry.NewMemStore(), apikey.NewMemStore())
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, httptest.NewRequest("GET", "https://sprites.example.com"+path, nil))
		return rec
	}
	modules, err := fs.Glob(web.PageModules, "*/*.js")
	if err != nil || len(modules) == 0 {
		t.Fatalf("expected at least one page module, got %v (%v)", modules, err)
	}
	rec := get("/static/pages/" + modules[0])
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("%s: got %d %q", modules[0], rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=300" {
		t.Fatalf("unexpected cache-control %q", got)
	}
	templates, _ := fs.Glob(web.PageModules, "*/*.html")
	for _, path := range append(templates, "nope/nope.js") {
		if rec := get("/static/pages/" + path); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: expected 404, got %d", path, rec.Code)
		}
	}
}

func TestStaticAssetsServed(t *testing.T) {
	cfg := baseConfig(t)
	server := newServer(cfg, registry.NewMemStore(), apikey.NewMemStore())

	for path, wantType := range map[string]string{
		"/static/app.css": "text/css",
		"/static/app.js":  "javascript",
	} {
		req := httptest.NewRequest("GET", "https://sprites.example.com"+path, nil)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", path, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); !strings.Contains(got, wantType) {
			t.Fatalf("%s: expected %s, got %q", path, wantType, got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "public, max-age=300" {
			t.Fatalf("%s: unexpected cache-control %q", path, got)
		}
	}
}

func TestDeleteAndRevokeRedirectWithAFlash(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "owner@example.com")
	keys := apikey.NewMemStore()
	id, _ := issueKey(t, keys, "igor", "owner@example.com")
	server := newServer(cfg, store, keys)

	// Revoke first: the key routes resolve the app, which the delete removes.
	cases := []struct{ name, email, path, location string }{
		{"key revoke", "owner@example.com", "/keys/igor/" + id + "/revoke", "/keys/igor?ok=revoked"},
		{"app delete", "allowed@example.com", "/dashboard/sprites/igor/delete", "/dashboard?ok=deleted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cookie := sessionCookie(t, cfg, tc.email)
			form := url.Values{"csrf": {csrfToken(cfg, cookie)}}
			req := httptest.NewRequest("POST", "https://sprites.example.com"+tc.path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != tc.location {
				t.Fatalf("got %d %q, want 303 %q", rec.Code, rec.Header().Get("Location"), tc.location)
			}
		})
	}
	if _, err := store.Get(context.Background(), "igor"); err == nil {
		t.Fatal("app was not deleted")
	}
	if _, err := keys.Get(context.Background(), id); err == nil {
		t.Fatal("key was not revoked")
	}
}

func TestSpriteCrumbLinksToEditForAdminsOnly(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "member@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	const editLink = `href="/dashboard/sprites/igor/edit"`
	cases := []struct {
		name, email string
		wantLink    bool
	}{
		{"admin", "allowed@example.com", true},
		{"member", "member@example.com", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "https://sprites.example.com/keys/igor", nil)
			req.AddCookie(sessionCookie(t, cfg, tc.email))
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("got %d, want 200", rec.Code)
			}
			body := rec.Body.String()
			if got := strings.Contains(body, editLink); got != tc.wantLink {
				t.Fatalf("app crumb linked = %v, want %v", got, tc.wantLink)
			}
			// The page you are on is never a link.
			if strings.Contains(body, `href="/keys/igor"`) {
				t.Fatalf("the last crumb must not link to the current page: %q", body)
			}
		})
	}

	// The edit form is where that link goes, so it must not link to itself.
	req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard/sprites/igor/edit", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), editLink) {
		t.Fatal("the edit form must not link its own crumb back to itself")
	}
}

func TestSpriteFormSuggestsKnownEmails(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "zoe@example.com", "friend@example.com")
	registerSprite(t, store, "keeper", "https://keeper-org.sprites.app", "friend@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard/sprites/igor/edit", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	suggestions := body[strings.Index(body, `id="email-suggestions"`):]
	first := strings.Index(suggestions, `<option value="friend@example.com">`)
	second := strings.Index(suggestions, `<option value="zoe@example.com">`)
	if first < 0 || second < 0 || second < first {
		t.Fatalf("expected sorted, de-duplicated suggestions, got %q", body)
	}
	if strings.Count(body, `<option value="friend@example.com">`) != 1 {
		t.Fatalf("expected one option per address, got %q", body)
	}
	for _, field := range []string{`name="allowed_emails"`, `name="console_emails"`, `name="files_emails"`} {
		if !strings.Contains(body, field) {
			t.Fatalf("expected %s on the form, got %q", field, body)
		}
	}
}

func TestDashboardRowsCarryPerSpriteGrants(t *testing.T) {
	cfg := baseConfig(t)
	a := &App{cfg: cfg, views: views, logger: slog.Default()}
	sprites := []registry.Sprite{{
		Name:          "igor",
		AllowedEmails: []string{"member@example.com", "ops@example.com"},
		ConsoleEmails: []string{"ops@example.com"},
		FilesEmails:   []string{"member@example.com"},
	}}
	cases := []struct {
		email                string
		wantConsole, wantFil bool
	}{
		{"allowed@example.com", true, true},
		{"member@example.com", false, true},
		{"ops@example.com", true, false},
	}
	req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard", nil)
	for _, tc := range cases {
		t.Run(tc.email, func(t *testing.T) {
			view := a.dashboard(req, &auth.Session{Email: tc.email}, sprites)
			row := view.Sprites[0]
			if row.CanConsole != tc.wantConsole || row.CanFiles != tc.wantFil {
				t.Fatalf("CanConsole=%v CanFiles=%v, want %v/%v", row.CanConsole, row.CanFiles, tc.wantConsole, tc.wantFil)
			}
		})
	}
}
