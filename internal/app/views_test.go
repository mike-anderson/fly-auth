package app

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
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
	"wakes":       func() web.View { return &wakesView{Sprite: &registry.Sprite{}} },
	"console":     func() web.View { return &consoleView{Sprite: &registry.Sprite{}, SessionsJSON: "[]"} },
	"files":       func() web.View { return &filesView{Sprite: &registry.Sprite{}, ListingJSON: "[]"} },
	"editor":      func() web.View { return &fileEditorView{Sprite: &registry.Sprite{}} },
	"preview":     func() web.View { return &filePreviewView{Sprite: &registry.Sprite{}} },
	"error":       func() web.View { return &errorView{} },
	"denied":      func() web.View { return &deniedView{} },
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

// trailStore is the fixture the switcher tests share: member@example.com may
// reach both sprites, holds the console on igor only and files on keeper only,
// and stranger@example.com holds nothing anywhere.
func trailStore(t *testing.T) registry.Store {
	t.Helper()
	store := registry.NewMemStore()
	for _, entry := range []*registry.Sprite{{
		Name:          "igor",
		UpstreamURL:   "https://igor-org.sprites.app",
		AllowedEmails: []string{"member@example.com"},
		ConsoleEmails: []string{"member@example.com"},
	}, {
		Name:          "keeper",
		UpstreamURL:   "https://keeper-org.sprites.app",
		AllowedEmails: []string{"member@example.com"},
		FilesEmails:   []string{"member@example.com"},
	}, {
		Name:          "unseen",
		UpstreamURL:   "https://unseen-org.sprites.app",
		AllowedEmails: []string{"someone@example.com"},
	}} {
		if err := store.Upsert(context.Background(), entry); err != nil {
			t.Fatalf("register sprite: %v", err)
		}
	}
	return store
}

// trailFor renders a page and returns the crumbs it carried, so the tests can
// assert on the trail rather than on markup.
func trailFor(t *testing.T, store registry.Store, email, key, sprite string) []web.Crumb {
	t.Helper()
	cfg := baseConfig(t)
	a := &App{cfg: cfg, registry: store, views: views, logger: slog.Default()}
	req := httptest.NewRequest("GET", "https://sprites.example.com/", nil)
	entry, err := store.Get(context.Background(), sprite)
	if err != nil {
		t.Fatalf("Get(%q) = %v", sprite, err)
	}
	return a.spriteTrail(req, &auth.Session{Email: email}, entry, key)
}

// labels flattens one step's options into "label" or "label!" when locked.
func labels(step web.Crumb) []string {
	out := []string{}
	for _, option := range step.Options {
		label := option.Label
		if option.Locked {
			label += "!"
		}
		out = append(out, label)
	}
	return out
}

func TestSpriteTrailOffersEverySpriteTheViewerCanSee(t *testing.T) {
	trail := trailFor(t, trailStore(t), "member@example.com", "console", "igor")

	// keeper is visible (member has access) but its console is not granted, so
	// it is offered locked rather than hidden. hidden is not theirs at all.
	if got, want := labels(trail[0]), []string{"igor", "keeper!"}; !slices.Equal(got, want) {
		t.Fatalf("sprite options = %v, want %v", got, want)
	}
	if !trail[0].Options[0].Current {
		t.Fatal("the sprite you are on must be marked current")
	}
	if got, want := trail[0].Options[1].Href, "/console/keeper"; got != want {
		t.Fatalf("switching sprite kept href %q, want %q", got, want)
	}
}

func TestSpriteTrailOffersEveryFunctionHeldOnAnySprite(t *testing.T) {
	trail := trailFor(t, trailStore(t), "member@example.com", "console", "igor")

	// Files is held on keeper, so it is listed even here, where it is locked.
	// Edit sprite is admin-only and must not appear at all.
	if got, want := labels(trail[1]), []string{"Console", "Files!", "API keys", "Wakes"}; !slices.Equal(got, want) {
		t.Fatalf("function options = %v, want %v", got, want)
	}
	if got, want := trail[1].Options[1].Href, "/files/igor"; got != want {
		t.Fatalf("switching function kept href %q, want %q", got, want)
	}
}

func TestSpriteTrailGivesAnAdminEverySpriteAndFunctionUnlocked(t *testing.T) {
	trail := trailFor(t, trailStore(t), "allowed@example.com", "console", "igor")

	if got, want := labels(trail[0]), []string{"igor", "keeper", "unseen"}; !slices.Equal(got, want) {
		t.Fatalf("sprite options = %v, want %v", got, want)
	}
	if got, want := labels(trail[1]), []string{"Console", "Files", "API keys", "Wakes", "Edit sprite"}; !slices.Equal(got, want) {
		t.Fatalf("function options = %v, want %v", got, want)
	}
}

func TestSpriteTrailDropsAMenuThatOnlyLeadsBackToItself(t *testing.T) {
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "solo@example.com")
	trail := trailFor(t, store, "solo@example.com", "keys", "igor")

	if trail[0].Options != nil {
		t.Fatalf("a lone sprite must render as plain text, got %v", labels(trail[0]))
	}
	// API keys and Wakes come with sprite access, so they are all that is held.
	if got, want := labels(trail[1]), []string{"API keys", "Wakes"}; !slices.Equal(got, want) {
		t.Fatalf("function options = %v, want %v", got, want)
	}
}

func TestSpriteTrailSurvivesAFailedRegistryList(t *testing.T) {
	store := trailStore(t)
	entry, err := store.Get(context.Background(), "igor")
	if err != nil {
		t.Fatalf("Get() = %v", err)
	}
	a := &App{cfg: baseConfig(t), registry: failingList{store}, views: views, logger: slog.Default()}
	req := httptest.NewRequest("GET", "https://sprites.example.com/", nil)

	trail := a.spriteTrail(req, &auth.Session{Email: "member@example.com"}, entry, "console")
	if got, want := trail[0].Label, "igor"; got != want {
		t.Fatalf("sprite step = %q, want %q", got, want)
	}
	if trail[0].Options != nil {
		t.Fatalf("without a list the sprite step has nowhere to go, got %v", labels(trail[0]))
	}
}

// failingList is a store whose List fails, standing in for a registry outage.
type failingList struct{ registry.Store }

func (failingList) List(context.Context) ([]registry.Sprite, error) {
	return nil, errors.New("registry down")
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
