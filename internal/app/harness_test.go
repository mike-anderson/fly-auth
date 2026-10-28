package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/console"
	"fly-auth/internal/files"
	"fly-auth/internal/registry"
	"fly-auth/internal/wakes"
)

// approveAll accepts any access token and returns no claims, which leaves the
// session cookie's own identity in place (see requireSession).

var approveAll = auth.VerifierFunc(func(context.Context, string) (*auth.Claims, error) {
	return nil, nil
})

func claimsVerifier(claims *auth.Claims) auth.Verifier {
	return auth.VerifierFunc(func(context.Context, string) (*auth.Claims, error) {
		return claims, nil
	})
}

func baseConfig(t *testing.T) *config.Config {
	t.Helper()
	base, _ := url.Parse("https://sprites.example.com")
	authBase, _ := url.Parse("https://auth.example.com/neondb/auth")
	jwks, _ := url.Parse("https://auth.example.com/neondb/auth/.well-known/jwks.json")
	return &config.Config{
		BaseURL:           base,
		AuthBaseURL:       authBase,
		AuthJWKSURL:       jwks,
		HealthPath:        "/healthz",
		SessionCookieName: "proxy_session",
		SessionSecret:     "secret",
		SessionTTL:        8 * time.Hour,
		SpriteDomain:      "sprites.example.com",
		HeaderUserEmail:   "x-auth-user-email",
		HeaderUserID:      "x-auth-user-id",
		HeaderUserName:    "x-auth-user-name",
		AdminEmails:       map[string]struct{}{"allowed@example.com": {}},
	}
}

// newServer is the gateway as the tests use it: any token verifies.
func newServer(cfg *config.Config, store registry.Store, keys apikey.Store) http.Handler {
	return New(cfg, approveAll, store, keys, console.NewFakeClient(), files.NewFakeClient(), wakes.NewMemStore(), nil)
}

func issueKey(t *testing.T, store apikey.Store, spriteName, email string) (string, string) {
	t.Helper()
	key, plaintext, err := apikey.Generate(spriteName, email, "user-123", "Test User", "test", nil)
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	if err := store.Create(context.Background(), key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	return key.ID, plaintext
}

func countKeys(t *testing.T, store apikey.Store, email string) int {
	t.Helper()
	keys, err := store.ListForUser(context.Background(), email)
	if err != nil {
		t.Fatalf("ListForUser() error = %v", err)
	}
	return len(keys)
}

func sessionCookie(t *testing.T, cfg *config.Config, email string) *http.Cookie {
	t.Helper()
	value, err := auth.EncodeSession(auth.Session{
		AccessToken: "token",
		Email:       email,
		UserID:      "user-123",
		UserName:    "Test User",
		ExpiresAt:   time.Now().Add(time.Hour),
	}, cfg.SessionSecret)
	if err != nil {
		t.Fatalf("EncodeSession() error = %v", err)
	}
	return &http.Cookie{Name: cfg.SessionCookieName, Value: value}
}

func csrfToken(cfg *config.Config, cookie *http.Cookie) string {
	return (&App{cfg: cfg}).csrfToken(cookie.Value)
}

// postForm posts an urlencoded body as the given user, with a valid CSRF token
// unless the form already carries one.
func postForm(t *testing.T, server http.Handler, cfg *config.Config, cookie *http.Cookie, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	if _, ok := form["csrf"]; !ok {
		form.Set("csrf", csrfToken(cfg, cookie))
	}
	req := httptest.NewRequest("POST", "https://sprites.example.com"+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	return rec
}

func registerSprite(t *testing.T, store registry.Store, name, upstream string, emails ...string) {
	t.Helper()
	if err := store.Upsert(context.Background(), &registry.Sprite{
		Name:          name,
		UpstreamURL:   upstream,
		AllowedEmails: registry.NormalizeEmails(emails),
	}); err != nil {
		t.Fatalf("register app: %v", err)
	}
}
