package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"fly-auth/internal/apikey"
	"fly-auth/internal/registry"
)

func TestPerSpriteAllowlistDeniedUserGetsForbidden(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "someoneelse@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/", nil)
	req.AddCookie(sessionCookie(t, cfg, "blocked@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

func TestPostRoutesRequireCSRF(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	keys := apikey.NewMemStore()
	id, _ := issueKey(t, keys, "igor", "allowed@example.com")
	server := newServer(cfg, store, keys)
	cookie := sessionCookie(t, cfg, "allowed@example.com")

	paths := []string{
		"/keys/igor",
		"/keys/igor/" + id + "/revoke",
		"/dashboard/sprites/new",
		"/dashboard/sprites/igor/edit",
		"/dashboard/sprites/igor/delete",
	}
	for _, path := range paths {
		form := url.Values{
			"csrf":            {"bogus"},
			"app":             {"igor"},
			"expires_in_days": {"90"},
			"name":            {"igor"},
			"upstream_url":    {"https://igor-org.sprites.app"},
			"allowed_emails":  {"friend@example.com"},
		}
		if rec := postForm(t, server, cfg, cookie, path, form); rec.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403 for bad CSRF, got %d", path, rec.Code)
		}
	}
	if countKeys(t, keys, "allowed@example.com") != 1 {
		t.Fatal("a CSRF-less request mutated the key store")
	}
	if _, err := store.Get(context.Background(), "igor"); err != nil {
		t.Fatal("a CSRF-less request mutated the registry")
	}
}

// The header is for bodies that cannot carry a form field; a form post must
// still be judged on its field, whatever header came with it.
func TestCSRFAcceptsEitherTheHeaderOrTheField(t *testing.T) {
	cfg := baseConfig(t)
	app := &App{cfg: cfg}
	cookie := sessionCookie(t, cfg, "allowed@example.com")
	token := csrfToken(cfg, cookie)

	form := url.Values{"csrf": {token}}
	request := func(header string) *http.Request {
		req := httptest.NewRequest("POST", "https://sprites.example.com/x", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		if header != "" {
			req.Header.Set(headerCSRFToken, header)
		}
		return req
	}
	for _, header := range []string{"", "stray"} {
		if !app.csrfValid(request(header)) {
			t.Fatalf("form field rejected with header %q", header)
		}
	}
	headerOnly := httptest.NewRequest("PUT", "https://sprites.example.com/x", strings.NewReader("raw body"))
	headerOnly.AddCookie(cookie)
	headerOnly.Header.Set(headerCSRFToken, token)
	if !app.csrfValid(headerOnly) {
		t.Fatal("header token rejected on a body that carries no field")
	}
}

func TestCanConsole(t *testing.T) {
	a := &App{cfg: baseConfig(t)}
	entry := &registry.Sprite{
		Name:          "igor",
		AllowedEmails: []string{"friend@example.com", "ops@example.com"},
		ConsoleEmails: []string{"ops@example.com"},
	}
	// A row written outside the form can hold a console grant the allowlist
	// does not: a terminal must never outrank plain HTTP access.
	stale := &registry.Sprite{
		Name:          "igor",
		AllowedEmails: []string{"friend@example.com"},
		ConsoleEmails: []string{"ghost@example.com"},
	}
	cases := []struct {
		name  string
		entry *registry.Sprite
		email string
		want  bool
	}{
		{"admin", entry, "allowed@example.com", true},
		{"listed for console", entry, "OPS@Example.com", true},
		{"sprite access only", entry, "friend@example.com", false},
		{"missing app", nil, "ops@example.com", false},
		{"console without app access", stale, "ghost@example.com", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := a.canConsole(tc.entry, tc.email); got != tc.want {
				t.Fatalf("canConsole(%q) = %v, want %v", tc.email, got, tc.want)
			}
		})
	}
}

func TestCanFiles(t *testing.T) {
	a := &App{cfg: baseConfig(t)}
	entry := &registry.Sprite{
		Name:          "igor",
		AllowedEmails: []string{"friend@example.com", "ops@example.com"},
		FilesEmails:   []string{"ops@example.com"},
	}
	// A row written outside the form can hold a files grant the allowlist does
	// not: file access must never outrank plain HTTP access.
	stale := &registry.Sprite{
		Name:          "igor",
		AllowedEmails: []string{"friend@example.com"},
		FilesEmails:   []string{"ghost@example.com"},
	}
	cases := []struct {
		name  string
		entry *registry.Sprite
		email string
		want  bool
	}{
		{"admin", entry, "allowed@example.com", true},
		{"listed for files", entry, "OPS@Example.com", true},
		{"sprite access only", entry, "friend@example.com", false},
		{"missing sprite", nil, "ops@example.com", false},
		{"files without sprite access", stale, "ghost@example.com", false},
		{"nobody", entry, "stranger@example.com", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := a.canFiles(tc.entry, tc.email); got != tc.want {
				t.Fatalf("canFiles(%q) = %v, want %v", tc.email, got, tc.want)
			}
		})
	}
}
