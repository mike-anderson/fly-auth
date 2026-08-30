package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"fly-auth/internal/apikey"
	"fly-auth/internal/registry"
)

func TestDashboardScopesSpritesAndAdminControls(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "member@example.com")
	registerSprite(t, store, "keeper", "https://keeper-org.sprites.app", "someone-else@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	cases := []struct {
		name      string
		email     string
		want      int
		wantApps  []string
		wantAdmin bool
	}{
		{"anonymous", "", http.StatusFound, nil, false},
		{"member sees only their apps", "member@example.com", http.StatusOK, []string{"igor"}, false},
		{"stranger sees none", "blocked@example.com", http.StatusOK, nil, false},
		{"admin sees all", "allowed@example.com", http.StatusOK, []string{"igor", "keeper"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard", nil)
			if tc.email != "" {
				req.AddCookie(sessionCookie(t, cfg, tc.email))
			}
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d", rec.Code, tc.want)
			}
			if tc.want != http.StatusOK {
				return
			}
			body := rec.Body.String()
			for _, name := range []string{"igor", "keeper"} {
				want := slices.Contains(tc.wantApps, name)
				if got := strings.Contains(body, "/keys/"+name); got != want {
					t.Fatalf("app %q listed = %v, want %v", name, got, want)
				}
			}
			// Admin-only affordances: create, edit, delete, and the allowlist.
			for _, marker := range []string{"/dashboard/sprites/new", "/dashboard/sprites/igor/edit", "Allowed emails"} {
				if got := strings.Contains(body, marker); got != tc.wantAdmin {
					t.Fatalf("%q present = %v, want %v", marker, got, tc.wantAdmin)
				}
			}
			if strings.Contains(body, "sprites.app") {
				t.Fatalf("the upstream URL must not appear on the list: %q", body)
			}
		})
	}
}

func TestSpriteSaveValidatesAndDerivesUpstream(t *testing.T) {
	cfg := baseConfig(t)
	cfg.SpriteOrgID = "abc12"
	store := registry.NewMemStore()
	server := newServer(cfg, store, apikey.NewMemStore())
	cookie := sessionCookie(t, cfg, "allowed@example.com")

	cases := []struct {
		name     string
		form     url.Values
		want     int
		wantBody string
	}{
		{
			name: "blank upstream derives from name and org",
			form: url.Values{"name": {"newapp"}, "allowed_emails": {"friend@example.com"}},
			want: http.StatusSeeOther,
		},
		{
			name: "non-sprites upstream",
			form: url.Values{"name": {"bad"}, "upstream_url": {"https://evil.example.com"}, "allowed_emails": {"friend@example.com"}},
			want: http.StatusBadRequest,
		},
		{
			name: "reserved name",
			form: url.Values{"name": {"www"}, "allowed_emails": {"friend@example.com"}},
			want: http.StatusBadRequest,
		},
		{
			name: "no allowed emails",
			form: url.Values{"name": {"empty"}},
			want: http.StatusBadRequest,
		},
		{
			name:     "file access without app access",
			form:     url.Values{"name": {"igor"}, "allowed_emails": {"friend@example.com"}, "files_emails": {"stranger@example.com"}},
			want:     http.StatusBadRequest,
			wantBody: "file access requires sprite access: stranger@example.com",
		},
		{
			name:     "console access without app access",
			form:     url.Values{"name": {"igor"}, "allowed_emails": {"friend@example.com"}, "console_emails": {"stranger@example.com"}},
			want:     http.StatusBadRequest,
			wantBody: "console access requires sprite access: stranger@example.com",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := postForm(t, server, cfg, cookie, "/dashboard/sprites/new", tc.form)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.wantBody != "" && !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Fatalf("expected %q in the re-rendered form, got %q", tc.wantBody, rec.Body.String())
			}
			if tc.want != http.StatusSeeOther {
				if _, err := store.Get(context.Background(), tc.form.Get("name")); err == nil {
					t.Fatal("a rejected app must not be stored")
				}
			}
		})
	}

	entry, err := store.Get(context.Background(), "newapp")
	if err != nil {
		t.Fatalf("expected app created: %v", err)
	}
	if entry.UpstreamURL != "https://newapp-abc12.sprites.app" {
		t.Fatalf("unexpected derived upstream %q", entry.UpstreamURL)
	}
}

func TestSpriteSaveStoresConsoleGrants(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	server := newServer(cfg, store, apikey.NewMemStore())
	cookie := sessionCookie(t, cfg, "allowed@example.com")

	form := url.Values{
		"name":           {"igor"},
		"upstream_url":   {"https://igor-org.sprites.app"},
		"allowed_emails": {"friend@example.com, Ops@Example.com"},
		"console_emails": {"OPS@example.com"},
	}
	if rec := postForm(t, server, cfg, cookie, "/dashboard/sprites/new", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d (%s)", rec.Code, rec.Body.String())
	}
	entry, err := store.Get(context.Background(), "igor")
	if err != nil {
		t.Fatalf("expected app created: %v", err)
	}
	if !entry.AllowsConsole("ops@example.com") {
		t.Fatalf("expected console grant, got %+v", entry.ConsoleEmails)
	}
	if entry.AllowsConsole("friend@example.com") {
		t.Fatalf("app access must not imply console access: %+v", entry.ConsoleEmails)
	}

	form.Set("console_emails", "")
	if rec := postForm(t, server, cfg, cookie, "/dashboard/sprites/igor/edit", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d (%s)", rec.Code, rec.Body.String())
	}
	entry, _ = store.Get(context.Background(), "igor")
	if len(entry.ConsoleEmails) != 0 {
		t.Fatalf("expected console list cleared, got %+v", entry.ConsoleEmails)
	}
}

func TestSpriteSaveStoresFileGrants(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	server := newServer(cfg, store, apikey.NewMemStore())
	cookie := sessionCookie(t, cfg, "allowed@example.com")

	form := url.Values{
		"name":           {"igor"},
		"upstream_url":   {"https://igor-org.sprites.app"},
		"allowed_emails": {"friend@example.com, Ops@Example.com"},
		"files_emails":   {"OPS@example.com"},
	}
	if rec := postForm(t, server, cfg, cookie, "/dashboard/sprites/new", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d (%s)", rec.Code, rec.Body.String())
	}
	entry, err := store.Get(context.Background(), "igor")
	if err != nil {
		t.Fatalf("expected sprite created: %v", err)
	}
	if !entry.AllowsFiles("ops@example.com") {
		t.Fatalf("expected file grant, got %+v", entry.FilesEmails)
	}
	if entry.AllowsFiles("friend@example.com") {
		t.Fatalf("sprite access must not imply file access: %+v", entry.FilesEmails)
	}
	if entry.AllowsConsole("ops@example.com") {
		t.Fatalf("file access must not imply console access: %+v", entry.ConsoleEmails)
	}

	form.Set("files_emails", "")
	if rec := postForm(t, server, cfg, cookie, "/dashboard/sprites/igor/edit", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d (%s)", rec.Code, rec.Body.String())
	}
	entry, _ = store.Get(context.Background(), "igor")
	if len(entry.FilesEmails) != 0 {
		t.Fatalf("expected files list cleared, got %+v", entry.FilesEmails)
	}
}
