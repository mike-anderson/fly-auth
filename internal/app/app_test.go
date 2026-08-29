package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/console"
	"fly-auth/internal/registry"
	"github.com/golang-jwt/jwt/v5"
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
	return New(cfg, approveAll, store, keys, console.NewFakeClient())
}

func issueKey(t *testing.T, store apikey.Store, appName, email string) (string, string) {
	t.Helper()
	key, plaintext, err := apikey.Generate(appName, email, "user-123", "Test User", "test", nil)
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

func registerApp(t *testing.T, store registry.Store, name, upstream string, emails ...string) {
	t.Helper()
	if err := store.Upsert(context.Background(), &registry.App{
		Name:          name,
		UpstreamURL:   upstream,
		AllowedEmails: registry.NormalizeEmails(emails),
	}); err != nil {
		t.Fatalf("register app: %v", err)
	}
}

func TestLoginPageIsServedWithItsOwnStrictCSP(t *testing.T) {
	cfg := baseConfig(t)
	server := newServer(cfg, registry.NewMemStore(), apikey.NewMemStore())

	req := httptest.NewRequest("GET", "https://sprites.example.com/auth/login", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self' https://cdn.jsdelivr.net https://esm.sh 'nonce-") {
		t.Fatalf("login CSP must allow Alpine, the auth SDK and the page nonce only: %q", csp)
	}
	if !strings.Contains(csp, "connect-src 'self' https://auth.example.com") {
		t.Fatalf("login CSP must allow the auth service: %q", csp)
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Fatalf("login CSP must not relax script execution: %q", csp)
	}
}

func TestBaseHostRoutesByRole(t *testing.T) {
	cfg := baseConfig(t)
	server := newServer(cfg, registry.NewMemStore(), apikey.NewMemStore())

	cases := []struct {
		name     string
		path     string
		email    string
		wantCode int
		// wantApps is whether the apps list rendered rather than another page.
		wantApps bool
	}{
		{"admin root", "/", "allowed@example.com", http.StatusOK, true},
		{"member root", "/", "member@example.com", http.StatusOK, true},
		{"admin account", "/account", "allowed@example.com", http.StatusOK, false},
		{"anonymous root", "/", "", http.StatusFound, false},
		{"unknown path", "/nope", "allowed@example.com", http.StatusNotFound, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "https://sprites.example.com"+tc.path, nil)
			if tc.email != "" {
				req.AddCookie(sessionCookie(t, cfg, tc.email))
			}
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("got %d, want %d", rec.Code, tc.wantCode)
			}
			if got := strings.Contains(rec.Body.String(), `id="apps"`); got != tc.wantApps {
				t.Fatalf("apps list rendered = %v, want %v", got, tc.wantApps)
			}
		})
	}
}

func TestUnauthenticatedRequestsRedirectToLogin(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/private", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected redirect, got %d", rec.Code)
	}
	location := rec.Header().Get("Location")
	if !strings.HasPrefix(location, "https://sprites.example.com/auth/login") {
		t.Fatalf("expected base-domain login redirect, got %q", location)
	}
	if !strings.Contains(location, "return_to=https%3A%2F%2Figor.sprites.example.com%2Fprivate") {
		t.Fatalf("expected return_to preserving app subdomain, got %q", location)
	}
}

func TestUnroutableHostsReturn404(t *testing.T) {
	cfg := baseConfig(t)
	server := newServer(cfg, registry.NewMemStore(), apikey.NewMemStore())

	for _, host := range []string{"https://ghost.sprites.example.com/", "https://evil.example.net/"} {
		req := httptest.NewRequest("GET", host, nil)
		req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: expected 404, got %d", host, rec.Code)
		}
	}
}

func TestAuthenticatedProxyAddsTrustedIdentityHeaders(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"email":  r.Header.Get("X-Auth-User-Email"),
			"id":     r.Header.Get("X-Auth-User-Id"),
			"name":   r.Header.Get("X-Auth-User-Name"),
			"spoof":  r.Header.Get("X-Forwarded-User"),
			"target": r.URL.String(),
			"cookie": r.Header.Get("Cookie"),
		})
	}))
	defer upstream.Close()

	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerApp(t, store, "igor", upstream.URL, "allowed@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/some/path?x=1", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	req.AddCookie(&http.Cookie{Name: "upstream-secret", Value: "must-not-leak"})
	req.Header.Set("X-Auth-User-Email", "spoof@example.com")
	req.Header.Set("X-Forwarded-User", "malicious")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"email":"allowed@example.com"`) {
		t.Fatalf("expected trusted identity header in body, got %s", body)
	}
	if !strings.Contains(body, `"target":"/some/path?x=1"`) {
		t.Fatalf("expected full path passed through, got %s", body)
	}
	if strings.Contains(body, "spoof@example.com") {
		t.Fatalf("expected spoofed identity removed, got %s", body)
	}
	if strings.Contains(body, "upstream-secret") {
		t.Fatalf("expected cookies removed, got %s", body)
	}
}

func TestPerAppAllowlistDeniedUserGetsForbidden(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "someoneelse@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/", nil)
	req.AddCookie(sessionCookie(t, cfg, "blocked@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

func TestAuthProxyUsesSameOriginPathAndForwardsCookies(t *testing.T) {
	var gotPath, gotQuery, gotCookie string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotCookie = r.URL.Path, r.URL.RawQuery, r.Header.Get("Cookie")
		http.SetCookie(w, &http.Cookie{Name: "__Secure-neon-auth.test", Value: "value", Path: "/", Secure: true})
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	cfg := baseConfig(t)
	cfg.AuthBaseURL, _ = url.Parse(upstream.URL + "/neondb/auth")
	server := newServer(cfg, registry.NewMemStore(), apikey.NewMemStore())
	req := httptest.NewRequest("GET", "https://sprites.example.com/api/auth/get-session?check=1", nil)
	req.Header.Set("Cookie", "__Secure-neon-auth.challenge=value")
	req.AddCookie(&http.Cookie{Name: cfg.SessionCookieName, Value: "must-not-leak"})
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", rec.Code)
	}
	if gotPath != "/neondb/auth/get-session" || gotQuery != "check=1" {
		t.Fatalf("unexpected auth target %q?%s", gotPath, gotQuery)
	}
	if gotCookie != "__Secure-neon-auth.challenge=value" {
		t.Fatalf("expected auth cookie forwarded, got %q", gotCookie)
	}
	if len(rec.Result().Cookies()) != 1 {
		t.Fatal("expected auth response cookie")
	}
}

func TestLogoutEndsNeonSessionAndClearsGatewayCookie(t *testing.T) {
	var gotMethod, gotPath, gotOrigin, gotCookie string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotOrigin, gotCookie = r.Header.Get("Origin"), r.Header.Get("Cookie")
		http.SetCookie(w, &http.Cookie{Name: "__Secure-neon-auth.session_token", Value: "", Path: "/", MaxAge: -1})
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	cfg := baseConfig(t)
	cfg.AuthBaseURL, _ = url.Parse(upstream.URL + "/neondb/auth")
	server := newServer(cfg, registry.NewMemStore(), apikey.NewMemStore())
	req := httptest.NewRequest("GET", "https://sprites.example.com/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: cfg.SessionCookieName, Value: "gateway-session"})
	req.AddCookie(&http.Cookie{Name: "__Secure-neon-auth.session_token", Value: "neon-session"})
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Fatalf("expected redirect after logout, got %d with location %q", rec.Code, rec.Header().Get("Location"))
	}
	if gotMethod != http.MethodPost || gotPath != "/neondb/auth/sign-out" {
		t.Fatalf("unexpected logout target %s %s", gotMethod, gotPath)
	}
	if gotOrigin != "https://sprites.example.com" {
		t.Fatalf("expected gateway origin, got %q", gotOrigin)
	}
	if gotCookie != "__Secure-neon-auth.session_token=neon-session" {
		t.Fatalf("expected only Neon cookie forwarded, got %q", gotCookie)
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 2 {
		t.Fatalf("expected gateway and Neon cookies cleared, got %d", len(cookies))
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// captureUpstream swaps in a transport that records the proxied request and
// answers 200, restoring the original when the test ends.
func captureUpstream(t *testing.T) *http.Request {
	t.Helper()
	captured := &http.Request{Header: make(http.Header)}
	original := http.DefaultTransport
	http.DefaultTransport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		*captured = *req
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("ok")),
		}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = original })
	return captured
}

func TestAuthenticatedProxyReplacesAuthorizationForSprite(t *testing.T) {
	upstream := captureUpstream(t)
	cfg := baseConfig(t)
	cfg.SpriteToken = "scoped-token"
	store := registry.NewMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	req.Header.Set("Authorization", "Bearer attacker-token")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := upstream.Header.Get("Authorization"); got != "Bearer scoped-token" {
		t.Fatalf("unexpected upstream authorization %q", got)
	}
}

func TestAPIKeyAuthenticatesProxyAndIsStrippedUpstream(t *testing.T) {
	upstream := captureUpstream(t)
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	keys := apikey.NewMemStore()
	_, plaintext := issueKey(t, keys, "igor", "allowed@example.com")
	server := newServer(cfg, store, keys)

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/", nil)
	req.Header.Set(headerAPIKey, plaintext)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := upstream.Header.Get(headerAPIKey); got != "" {
		t.Fatalf("API key leaked upstream: %q", got)
	}
	if got := upstream.Header.Get(cfg.HeaderUserEmail); got != "allowed@example.com" {
		t.Fatalf("unexpected upstream email header %q", got)
	}
	if got := upstream.Header.Get(cfg.HeaderUserID); got != "user-123" {
		t.Fatalf("unexpected upstream id header %q", got)
	}
}

func TestAPIKeyAuthenticationBoundaries(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	registerApp(t, store, "other", "https://other-org.sprites.app", "allowed@example.com")
	registerApp(t, store, "revoked", "https://revoked-org.sprites.app", "someone-else@example.com")
	keys := apikey.NewMemStore()
	_, valid := issueKey(t, keys, "igor", "allowed@example.com")
	_, orphaned := issueKey(t, keys, "revoked", "allowed@example.com")

	past := time.Now().Add(-time.Hour)
	expiredKey, expired, err := apikey.Generate("igor", "allowed@example.com", "user-123", "Test User", "old", &past)
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	if err := keys.Create(context.Background(), expiredKey); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	server := newServer(cfg, store, keys)

	cases := []struct {
		name string
		host string
		key  string
		want int
	}{
		{"minted for another app", "other.sprites.example.com", valid, http.StatusUnauthorized},
		{"owner lost app access", "revoked.sprites.example.com", orphaned, http.StatusForbidden},
		{"expired", "igor.sprites.example.com", expired, http.StatusUnauthorized},
		{"garbage", "igor.sprites.example.com", "garbage", http.StatusUnauthorized},
		{"wrong secret", "igor.sprites.example.com", "sk_deadbeef_wrongsecret", http.StatusUnauthorized},
		{"empty parts", "igor.sprites.example.com", "sk__", http.StatusUnauthorized},
		// A valid key must not sign in to the dashboard or account pages.
		{"base host", "sprites.example.com", valid, http.StatusFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "https://"+tc.host+"/", nil)
			req.Header.Set(headerAPIKey, tc.key)
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d (location %q)", rec.Code, tc.want, rec.Header().Get("Location"))
			}
			// A machine client gets JSON, never an HTML login page.
			if tc.want == http.StatusUnauthorized {
				if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
					t.Fatalf("expected a JSON error, got content-type %q", ct)
				}
			}
		})
	}
}

func TestAPIKeyCreateRejectsAppWithoutGrant(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "someone-else@example.com")
	keys := apikey.NewMemStore()
	server := newServer(cfg, store, keys)

	cookie := sessionCookie(t, cfg, "outsider@example.com")
	rec := postForm(t, server, cfg, cookie, "/keys/igor", url.Values{"expires_in_days": {"90"}})

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
	if got := countKeys(t, keys, "outsider@example.com"); got != 0 {
		t.Fatalf("expected no key to be created, got %d", got)
	}
}

func TestAPIKeyRevokeRejectsAnotherUsersKey(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "owner@example.com", "other@example.com")
	keys := apikey.NewMemStore()
	id, _ := issueKey(t, keys, "igor", "owner@example.com")
	server := newServer(cfg, store, keys)

	rec := postForm(t, server, cfg, sessionCookie(t, cfg, "other@example.com"), "/keys/igor/"+id+"/revoke", url.Values{})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for another user's key, got %d", rec.Code)
	}
	if countKeys(t, keys, "owner@example.com") != 1 {
		t.Fatal("key was revoked by a non-owner")
	}
}

func TestPostRoutesRequireCSRF(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	keys := apikey.NewMemStore()
	id, _ := issueKey(t, keys, "igor", "allowed@example.com")
	server := newServer(cfg, store, keys)
	cookie := sessionCookie(t, cfg, "allowed@example.com")

	paths := []string{
		"/keys/igor",
		"/keys/igor/" + id + "/revoke",
		"/dashboard/new",
		"/dashboard/apps/igor/edit",
		"/dashboard/apps/igor/delete",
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

func TestCallbackEstablishesSessionAndBoundsRedirects(t *testing.T) {
	admin := &auth.Claims{
		Email:         "allowed@example.com",
		EmailVerified: true,
		Name:          "Alice",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user-123",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	cases := []struct {
		name         string
		returnTo     string
		wantRedirect string
	}{
		{"foreign origin is refused", "https://evil.example.com/pwn", "/"},
		{"app subdomain is preserved", "https://igor.sprites.example.com/deep/link", "https://igor.sprites.example.com/deep/link"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseConfig(t)
			server := New(cfg, claimsVerifier(admin), registry.NewMemStore(), apikey.NewMemStore(), console.NewFakeClient())
			body := `{"access_token":"test-token","return_to":"` + tc.returnTo + `"}`
			req := httptest.NewRequest("POST", "https://sprites.example.com/auth/callback", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "https://sprites.example.com")
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected success, got %d", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), `"redirect_to":"`+tc.wantRedirect+`"`) {
				t.Fatalf("expected redirect_to %q, got %q", tc.wantRedirect, rec.Body.String())
			}
			if len(rec.Result().Cookies()) == 0 {
				t.Fatal("expected session cookie to be set")
			}
		})
	}
}

// Sign-in requires an admin listing or at least one app grant, from a
// same-origin request.
func TestCallbackGatesWhoMaySignIn(t *testing.T) {
	granted := &auth.Claims{
		Email:         "friend@example.com",
		EmailVerified: true,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user-123",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	stranger := *granted
	stranger.Email = "stranger@example.com"

	cases := []struct {
		name   string
		claims *auth.Claims
		origin string
		want   int
	}{
		{"app grant", granted, "https://sprites.example.com", http.StatusOK},
		{"no grant", &stranger, "https://sprites.example.com", http.StatusForbidden},
		{"cross origin", granted, "https://evil.example.com", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseConfig(t)
			store := registry.NewMemStore()
			registerApp(t, store, "igor", "https://igor-org.sprites.app", "friend@example.com")
			server := New(cfg, claimsVerifier(tc.claims), store, apikey.NewMemStore(), console.NewFakeClient())

			req := httptest.NewRequest("POST", "https://sprites.example.com/auth/callback", strings.NewReader(`{"access_token":"test-token"}`))
			req.Header.Set("Origin", tc.origin)
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestSafeRedirectTargetRejectsBackslashAuthorityBypass(t *testing.T) {
	a := &App{cfg: baseConfig(t)}
	if got := a.safeRedirectTarget(`/\evil.example`); got != "/" {
		t.Fatalf("expected safe fallback, got %q", got)
	}
}

func TestDashboardScopesAppsAndAdminControls(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "member@example.com")
	registerApp(t, store, "keeper", "https://keeper-org.sprites.app", "someone-else@example.com")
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
			for _, marker := range []string{"/dashboard/new", "/dashboard/apps/igor/edit", "Allowed emails"} {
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

func TestAppSaveValidatesAndDerivesUpstream(t *testing.T) {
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
			name:     "console access without app access",
			form:     url.Values{"name": {"igor"}, "allowed_emails": {"friend@example.com"}, "console_emails": {"stranger@example.com"}},
			want:     http.StatusBadRequest,
			wantBody: "console access requires app access: stranger@example.com",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := postForm(t, server, cfg, cookie, "/dashboard/new", tc.form)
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

func TestAppSaveStoresConsoleGrants(t *testing.T) {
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
	if rec := postForm(t, server, cfg, cookie, "/dashboard/new", form); rec.Code != http.StatusSeeOther {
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
	if rec := postForm(t, server, cfg, cookie, "/dashboard/apps/igor/edit", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d (%s)", rec.Code, rec.Body.String())
	}
	entry, _ = store.Get(context.Background(), "igor")
	if len(entry.ConsoleEmails) != 0 {
		t.Fatalf("expected console list cleared, got %+v", entry.ConsoleEmails)
	}
}

func TestCanConsole(t *testing.T) {
	a := &App{cfg: baseConfig(t)}
	entry := &registry.App{
		Name:          "igor",
		AllowedEmails: []string{"friend@example.com", "ops@example.com"},
		ConsoleEmails: []string{"ops@example.com"},
	}
	// A row written outside the form can hold a console grant the allowlist
	// does not: a terminal must never outrank plain HTTP access.
	stale := &registry.App{
		Name:          "igor",
		AllowedEmails: []string{"friend@example.com"},
		ConsoleEmails: []string{"ghost@example.com"},
	}
	cases := []struct {
		name  string
		entry *registry.App
		email string
		want  bool
	}{
		{"admin", entry, "allowed@example.com", true},
		{"listed for console", entry, "OPS@Example.com", true},
		{"app access only", entry, "friend@example.com", false},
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
