package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/registry"
	"github.com/golang-jwt/jwt/v5"
)

type stubVerifier struct {
	claims *auth.Claims
	err    error
}

func (s stubVerifier) VerifyAccessToken(context.Context, string) (*auth.Claims, error) {
	return s.claims, s.err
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

type memStore struct {
	apps map[string]*registry.App
}

func newMemStore() *memStore { return &memStore{apps: map[string]*registry.App{}} }

func (m *memStore) Get(_ context.Context, name string) (*registry.App, error) {
	entry, ok := m.apps[name]
	if !ok {
		return nil, registry.ErrNotFound
	}
	return entry, nil
}

func (m *memStore) List(context.Context) ([]registry.App, error) {
	out := make([]registry.App, 0, len(m.apps))
	for _, entry := range m.apps {
		out = append(out, *entry)
	}
	return out, nil
}

func (m *memStore) Upsert(_ context.Context, entry *registry.App) error {
	m.apps[entry.Name] = entry
	return nil
}

func (m *memStore) Delete(_ context.Context, name string) error {
	if _, ok := m.apps[name]; !ok {
		return registry.ErrNotFound
	}
	delete(m.apps, name)
	return nil
}

type memKeyStore struct {
	keys map[string]*apikey.Key
}

func newMemKeyStore() *memKeyStore { return &memKeyStore{keys: map[string]*apikey.Key{}} }

func (m *memKeyStore) Get(_ context.Context, id string) (*apikey.Key, error) {
	key, ok := m.keys[id]
	if !ok {
		return nil, apikey.ErrNotFound
	}
	return key, nil
}

func (m *memKeyStore) ListForUser(_ context.Context, email string) ([]apikey.Key, error) {
	out := []apikey.Key{}
	for _, key := range m.keys {
		if strings.EqualFold(key.UserEmail, email) {
			out = append(out, *key)
		}
	}
	return out, nil
}

func (m *memKeyStore) Create(_ context.Context, key *apikey.Key) error {
	m.keys[key.ID] = key
	return nil
}

func (m *memKeyStore) Delete(_ context.Context, id string) error {
	if _, ok := m.keys[id]; !ok {
		return apikey.ErrNotFound
	}
	delete(m.keys, id)
	return nil
}

// issueKey mints a key straight into the store and returns its plaintext.
func issueKey(t *testing.T, store *memKeyStore, appName, email string) string {
	t.Helper()
	key, plaintext, err := apikey.Generate(appName, email, "user-123", "Test User", "test", nil)
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	if err := store.Create(context.Background(), key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	return plaintext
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

func registerApp(t *testing.T, store *memStore, name, upstream string, emails ...string) {
	t.Helper()
	if err := store.Upsert(context.Background(), &registry.App{
		Name:          name,
		UpstreamURL:   upstream,
		AllowedEmails: registry.NormalizeEmails(emails),
	}); err != nil {
		t.Fatalf("register app: %v", err)
	}
}

func TestLoginPageExposesEnabledAuthMethods(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/auth/login", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, marker := range []string{
		`id="google"`,
		`id="github"`,
		`id="signin-form"`,
		`id="signup-form"`,
		`id="signup-phone"`,
		`id="signup-password"`,
		`id="phone-mode"`,
		`id="otp-form"`,
		`id="reset-form"`,
		`id="magic"`,
		`id="forgot"`,
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("login page missing %s", marker)
		}
	}
}

func TestRootPageServesAccountPageForSignedInUser(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/", nil)
	req.AddCookie(sessionCookie(t, cfg, "member@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, marker := range []string{
		"Update password",
		"Update phone number",
		"Log out",
		"id=\"password-form\"",
		"id=\"phone-form\"",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("root page missing %s", marker)
		}
	}
	if strings.Contains(body, "Sprite apps") {
		t.Fatalf("non-admin root page unexpectedly rendered the admin dashboard")
	}
}

func TestRootPageServesAdminDashboardForAdmin(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Sprite apps") {
		t.Fatalf("admin root page missing dashboard")
	}
	if strings.Contains(body, "Update password") {
		t.Fatalf("admin root page unexpectedly rendered the account settings page")
	}
}

func TestAccountRouteServesAccountPageForAdmin(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/account", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Update password") {
		t.Fatalf("admin /account did not render the account settings page")
	}
	if strings.Contains(body, "Sprite apps") {
		t.Fatalf("admin /account unexpectedly rendered the dashboard")
	}
}

func TestAuthClientScriptUsesEnabledMethods(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/auth/client.js", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, marker := range []string{
		"signIn.social",
		"signIn.email",
		"signUp.email",
		"emailOtp.verifyEmail",
		"emailOtp.sendVerificationOtp",
		"signIn.magicLink",
		"phoneNumber.sendOtp",
		"phoneNumber.verify",
		"requestPasswordReset",
		"resetPassword",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("client script missing %s", marker)
		}
	}
}

func TestUnauthenticatedRequestsRedirectToLogin(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	server := New(cfg, stubVerifier{}, store, newMemKeyStore(), nil)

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

func TestUnregisteredSubdomainReturns404(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://ghost.sprites.example.com/", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestForeignHostReturns404(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://evil.example.net/", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestAuthenticatedProxyAddsTrustedIdentityHeaders(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload := map[string]string{
			"email":  r.Header.Get("X-Auth-User-Email"),
			"id":     r.Header.Get("X-Auth-User-Id"),
			"name":   r.Header.Get("X-Auth-User-Name"),
			"spoof":  r.Header.Get("X-Forwarded-User"),
			"target": r.URL.String(),
			"cookie": r.Header.Get("Cookie"),
		}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer upstream.Close()

	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", upstream.URL, "allowed@example.com")
	server := New(cfg, stubVerifier{}, store, newMemKeyStore(), nil)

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
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(body), `"email":"allowed@example.com"`) {
		t.Fatalf("expected trusted identity header in body, got %s", body)
	}
	if !strings.Contains(string(body), `"target":"/some/path?x=1"`) {
		t.Fatalf("expected full path passed through, got %s", body)
	}
	if strings.Contains(string(body), "spoof@example.com") {
		t.Fatalf("expected spoofed identity removed, got %s", body)
	}
	if strings.Contains(string(body), "upstream-secret") {
		t.Fatalf("expected cookies removed, got %s", body)
	}
}

func TestPerAppAllowlistDeniedUserGetsForbidden(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "someoneelse@example.com")
	server := New(cfg, stubVerifier{}, store, newMemKeyStore(), nil)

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
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotCookie = r.Header.Get("Cookie")
		http.SetCookie(w, &http.Cookie{Name: "__Secure-neon-auth.test", Value: "value", Path: "/", Secure: true})
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	cfg := baseConfig(t)
	cfg.AuthBaseURL, _ = url.Parse(upstream.URL + "/neondb/auth")
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)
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
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotOrigin = r.Header.Get("Origin")
		gotCookie = r.Header.Get("Cookie")
		http.SetCookie(w, &http.Cookie{Name: "__Secure-neon-auth.session_token", Value: "", Path: "/", MaxAge: -1})
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	cfg := baseConfig(t)
	cfg.AuthBaseURL, _ = url.Parse(upstream.URL + "/neondb/auth")
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)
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
	cookies := rec.Result().Cookies()
	if len(cookies) != 2 {
		t.Fatalf("expected gateway and Neon cookies cleared, got %d", len(cookies))
	}
}

func TestAuthenticatedProxyReplacesAuthorizationForSprite(t *testing.T) {
	var gotAuthorization string
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		gotAuthorization = req.Header.Get("Authorization")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("ok")),
		}, nil
	})
	original := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original })

	cfg := baseConfig(t)
	cfg.SpriteToken = "scoped-token"
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	server := New(cfg, stubVerifier{}, store, newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	req.Header.Set("Authorization", "Bearer attacker-token")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if gotAuthorization != "Bearer scoped-token" {
		t.Fatalf("unexpected upstream authorization %q", gotAuthorization)
	}
}

// captureUpstream swaps in a transport that records the proxied request and
// returns 200, restoring the original when the test ends.
func captureUpstream(t *testing.T) *http.Request {
	t.Helper()
	captured := &http.Request{Header: make(http.Header)}
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		*captured = *req
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("ok")),
		}, nil
	})
	original := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original })
	return captured
}

func TestAPIKeyAuthenticatesProxyAndIsStrippedUpstream(t *testing.T) {
	upstream := captureUpstream(t)
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	keys := newMemKeyStore()
	plaintext := issueKey(t, keys, "igor", "allowed@example.com")
	server := New(cfg, stubVerifier{}, store, keys, nil)

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/", nil)
	req.Header.Set("X-API-Key", plaintext)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := upstream.Header.Get("X-API-Key"); got != "" {
		t.Fatalf("API key leaked upstream: %q", got)
	}
	if got := upstream.Header.Get(cfg.HeaderUserEmail); got != "allowed@example.com" {
		t.Fatalf("unexpected upstream email header %q", got)
	}
	if got := upstream.Header.Get(cfg.HeaderUserID); got != "user-123" {
		t.Fatalf("unexpected upstream id header %q", got)
	}
}

func TestAPIKeyIsScopedToOneApp(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	registerApp(t, store, "other", "https://other-org.sprites.app", "allowed@example.com")
	keys := newMemKeyStore()
	plaintext := issueKey(t, keys, "igor", "allowed@example.com")
	server := New(cfg, stubVerifier{}, store, keys, nil)

	req := httptest.NewRequest("GET", "https://other.sprites.example.com/", nil)
	req.Header.Set("X-API-Key", plaintext)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for key minted against another app, got %d", rec.Code)
	}
}

// A key must never outlive its owner's access to the app.
func TestAPIKeyRejectedWhenOwnerLosesAppAccess(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "someone-else@example.com")
	keys := newMemKeyStore()
	plaintext := issueKey(t, keys, "igor", "allowed@example.com")
	server := New(cfg, stubVerifier{}, store, keys, nil)

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/", nil)
	req.Header.Set("X-API-Key", plaintext)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 after allowlist removal, got %d", rec.Code)
	}
}

func TestAPIKeyExpiryIsEnforced(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	keys := newMemKeyStore()
	past := time.Now().Add(-time.Hour)
	key, plaintext, err := apikey.Generate("igor", "allowed@example.com", "user-123", "Test User", "old", &past)
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	if err := keys.Create(context.Background(), key); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	server := New(cfg, stubVerifier{}, store, keys, nil)

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/", nil)
	req.Header.Set("X-API-Key", plaintext)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired key, got %d", rec.Code)
	}
}

// Machine clients must get a JSON 401, never an HTML login redirect.
func TestInvalidAPIKeyReturns401NotRedirect(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	server := New(cfg, stubVerifier{}, store, newMemKeyStore(), nil)

	for _, presented := range []string{"garbage", "sk_deadbeef_wrongsecret", "sk__"} {
		req := httptest.NewRequest("GET", "https://igor.sprites.example.com/", nil)
		req.Header.Set("X-API-Key", presented)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("key %q: expected 401, got %d (location %q)", presented, rec.Code, rec.Header().Get("Location"))
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("key %q: expected JSON error, got content-type %q", presented, ct)
		}
	}
}

// A valid key must not authenticate the dashboard or account pages.
func TestAPIKeyDoesNotAuthenticateBaseHost(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	keys := newMemKeyStore()
	plaintext := issueKey(t, keys, "igor", "allowed@example.com")
	server := New(cfg, stubVerifier{}, store, keys, nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/", nil)
	req.Header.Set("X-API-Key", plaintext)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected redirect to login on base host, got %d", rec.Code)
	}
}

func TestAPIKeyCreateRejectsAppWithoutGrant(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "someone-else@example.com")
	keys := newMemKeyStore()
	server := New(cfg, stubVerifier{}, store, keys, nil)

	cookie := sessionCookie(t, cfg, "outsider@example.com")
	a := &App{cfg: cfg}
	form := url.Values{"app": {"igor"}, "expires_in_days": {"90"}, "csrf": {a.csrfToken(cookie.Value)}}
	req := httptest.NewRequest("POST", "https://sprites.example.com/account/keys", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	if len(keys.keys) != 0 {
		t.Fatalf("expected no key to be created, got %d", len(keys.keys))
	}
}

func TestAPIKeyRevokeRejectsAnotherUsersKey(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "owner@example.com", "other@example.com")
	keys := newMemKeyStore()
	issueKey(t, keys, "igor", "owner@example.com")
	var id string
	for keyID := range keys.keys {
		id = keyID
	}
	server := New(cfg, stubVerifier{}, store, keys, nil)

	cookie := sessionCookie(t, cfg, "other@example.com")
	a := &App{cfg: cfg}
	form := url.Values{"csrf": {a.csrfToken(cookie.Value)}}
	req := httptest.NewRequest("POST", "https://sprites.example.com/account/keys/"+id+"/revoke", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for another user's key, got %d", rec.Code)
	}
	if len(keys.keys) != 1 {
		t.Fatalf("key was revoked by a non-owner")
	}
}

func TestAPIKeyRoutesRequireCSRF(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	keys := newMemKeyStore()
	issueKey(t, keys, "igor", "allowed@example.com")
	var id string
	for keyID := range keys.keys {
		id = keyID
	}
	server := New(cfg, stubVerifier{}, store, keys, nil)

	paths := []string{"/account/keys", "/account/keys/" + id + "/revoke"}
	for _, path := range paths {
		form := url.Values{"app": {"igor"}, "expires_in_days": {"90"}, "csrf": {"bogus"}}
		req := httptest.NewRequest("POST", "https://sprites.example.com"+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403 for bad CSRF, got %d", path, rec.Code)
		}
	}
	if len(keys.keys) != 1 {
		t.Fatalf("CSRF-less request mutated key store")
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCallbackSetsSessionAndValidatesRedirect(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{claims: &auth.Claims{
		Email:         "allowed@example.com",
		EmailVerified: true,
		Name:          "Alice",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user-123",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("POST", "https://sprites.example.com/auth/callback", strings.NewReader(`{"access_token":"test-token","return_to":"https://evil.example.com/pwn"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://sprites.example.com")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected success, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"redirect_to":"/"`) {
		t.Fatalf("expected unsafe redirect fallback, got %q", rec.Body.String())
	}
	if len(rec.Result().Cookies()) == 0 {
		t.Fatal("expected session cookie to be set")
	}
}

func TestCallbackAllowsAppSubdomainRedirect(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{claims: &auth.Claims{
		Email:         "allowed@example.com",
		EmailVerified: true,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user-123",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}}, newMemStore(), newMemKeyStore(), nil)

	req := httptest.NewRequest("POST", "https://sprites.example.com/auth/callback", strings.NewReader(`{"access_token":"test-token","return_to":"https://igor.sprites.example.com/deep/link"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://sprites.example.com")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected success, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"redirect_to":"https://igor.sprites.example.com/deep/link"`) {
		t.Fatalf("expected app subdomain redirect preserved, got %q", rec.Body.String())
	}
}

func TestCallbackRejectsUnknownUser(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{claims: &auth.Claims{
		Email:         "stranger@example.com",
		EmailVerified: true,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user-123",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}}, newMemStore(), newMemKeyStore(), nil)
	req := httptest.NewRequest("POST", "https://sprites.example.com/auth/callback", strings.NewReader(`{"access_token":"test-token"}`))
	req.Header.Set("Origin", "https://sprites.example.com")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

func TestCallbackAllowsNonAdminWithAppGrant(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	registerApp(t, store, "igor", "https://igor-org.sprites.app", "friend@example.com")
	server := New(cfg, stubVerifier{claims: &auth.Claims{
		Email:         "friend@example.com",
		EmailVerified: true,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user-123",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}}, store, newMemKeyStore(), nil)

	req := httptest.NewRequest("POST", "https://sprites.example.com/auth/callback", strings.NewReader(`{"access_token":"test-token"}`))
	req.Header.Set("Origin", "https://sprites.example.com")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected success, got %d", rec.Code)
	}
}

func TestCallbackRejectsCrossOriginRequest(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)
	req := httptest.NewRequest("POST", "https://sprites.example.com/auth/callback", strings.NewReader(`{"access_token":"test-token"}`))
	req.Header.Set("Origin", "https://evil.example.com")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

func TestSafeRedirectTargetRejectsBackslashAuthorityBypass(t *testing.T) {
	a := &App{cfg: baseConfig(t)}
	if got := a.safeRedirectTarget(`/\evil.example`); got != "/" {
		t.Fatalf("expected safe fallback, got %q", got)
	}
}

func TestDashboardRequiresAdmin(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, newMemStore(), newMemKeyStore(), nil)

	// Unauthenticated → redirect to login
	req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("expected redirect, got %d", rec.Code)
	}

	// Authenticated non-admin → 403
	req = httptest.NewRequest("GET", "https://sprites.example.com/dashboard", nil)
	req.AddCookie(sessionCookie(t, cfg, "blocked@example.com"))
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}

	// Admin → 200
	req = httptest.NewRequest("GET", "https://sprites.example.com/dashboard", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Sprite apps") {
		t.Fatalf("expected dashboard page, got %q", rec.Body.String())
	}
}

func TestDashboardCreateAppRequiresCSRF(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	server := New(cfg, stubVerifier{}, store, newMemKeyStore(), nil)
	cookie := sessionCookie(t, cfg, "allowed@example.com")

	form := url.Values{
		"name":           {"igor"},
		"upstream_url":   {"https://igor-org.sprites.app"},
		"allowed_emails": {"friend@example.com"},
	}

	// Missing CSRF token → 403
	req := httptest.NewRequest("POST", "https://sprites.example.com/dashboard/new", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}

	// Valid CSRF token → created and redirected
	a := &App{cfg: cfg}
	form.Set("csrf", a.csrfToken(cookie.Value))
	req = httptest.NewRequest("POST", "https://sprites.example.com/dashboard/new", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d (%s)", rec.Code, rec.Body.String())
	}
	entry, err := store.Get(context.Background(), "igor")
	if err != nil {
		t.Fatalf("expected app created: %v", err)
	}
	if entry.UpstreamURL != "https://igor-org.sprites.app" || !entry.Allows("friend@example.com") {
		t.Fatalf("unexpected stored app: %+v", entry)
	}
}

func TestDashboardConsoleEmailsMustBeAllowedEmails(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	server := New(cfg, stubVerifier{}, store, newMemKeyStore(), nil)
	cookie := sessionCookie(t, cfg, "allowed@example.com")
	a := &App{cfg: cfg}

	// Console access for someone with no app access at all → rejected.
	form := url.Values{
		"name":           {"igor"},
		"upstream_url":   {"https://igor-org.sprites.app"},
		"allowed_emails": {"friend@example.com"},
		"console_emails": {"stranger@example.com"},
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
	if !strings.Contains(rec.Body.String(), "console access requires app access: stranger@example.com") {
		t.Fatalf("expected the validation message, got %q", rec.Body.String())
	}
	if _, err := store.Get(context.Background(), "igor"); err == nil {
		t.Fatal("rejected app must not be stored")
	}

	// A subset of the allowlist → stored.
	form.Set("allowed_emails", "friend@example.com, Ops@Example.com")
	form.Set("console_emails", "OPS@example.com")
	req = httptest.NewRequest("POST", "https://sprites.example.com/dashboard/new", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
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

	// Clearing the console list is a valid edit.
	form.Set("console_emails", "")
	req = httptest.NewRequest("POST", "https://sprites.example.com/dashboard/apps/igor/edit", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d (%s)", rec.Code, rec.Body.String())
	}
	entry, _ = store.Get(context.Background(), "igor")
	if len(entry.ConsoleEmails) != 0 {
		t.Fatalf("expected console list cleared, got %+v", entry.ConsoleEmails)
	}
}

func TestConsoleAppsAndCanConsole(t *testing.T) {
	cfg := baseConfig(t)
	store := newMemStore()
	store.apps["igor"] = &registry.App{
		Name:          "igor",
		UpstreamURL:   "https://igor-org.sprites.app",
		AllowedEmails: []string{"friend@example.com", "ops@example.com"},
		ConsoleEmails: []string{"ops@example.com"},
	}
	a := &App{cfg: cfg, registry: store}
	req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard", nil)
	entry := store.apps["igor"]

	// Admin: every app, always.
	apps, err := a.consoleApps(req, "allowed@example.com")
	if err != nil {
		t.Fatalf("consoleApps: %v", err)
	}
	if len(apps) != 1 {
		t.Fatalf("expected admin to see all apps, got %d", len(apps))
	}
	if !a.canConsole(entry, "allowed@example.com") {
		t.Fatal("expected admin console access")
	}

	// Allowed but not on the console list: app access without a terminal.
	apps, err = a.consoleApps(req, "friend@example.com")
	if err != nil {
		t.Fatalf("consoleApps: %v", err)
	}
	if len(apps) != 0 {
		t.Fatalf("expected no console apps for an allowed-only user, got %d", len(apps))
	}
	if a.canConsole(entry, "friend@example.com") {
		t.Fatal("app access must not grant console access")
	}

	// On the console list.
	apps, err = a.consoleApps(req, "OPS@Example.com")
	if err != nil {
		t.Fatalf("consoleApps: %v", err)
	}
	if len(apps) != 1 || apps[0].Name != "igor" {
		t.Fatalf("expected the console user to see igor, got %+v", apps)
	}
	if !a.canConsole(entry, "OPS@Example.com") {
		t.Fatal("expected console access for a listed user")
	}
}

func TestDashboardCreateAppDerivesUpstreamAndValidates(t *testing.T) {
	cfg := baseConfig(t)
	cfg.SpriteOrgID = "abc12"
	store := newMemStore()
	server := New(cfg, stubVerifier{}, store, newMemKeyStore(), nil)
	cookie := sessionCookie(t, cfg, "allowed@example.com")
	a := &App{cfg: cfg}

	// Blank upstream derives from name + org id
	form := url.Values{
		"name":           {"newapp"},
		"allowed_emails": {"friend@example.com"},
		"csrf":           {a.csrfToken(cookie.Value)},
	}
	req := httptest.NewRequest("POST", "https://sprites.example.com/dashboard/new", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d (%s)", rec.Code, rec.Body.String())
	}
	entry, err := store.Get(context.Background(), "newapp")
	if err != nil {
		t.Fatalf("expected app created: %v", err)
	}
	if entry.UpstreamURL != "https://newapp-abc12.sprites.app" {
		t.Fatalf("unexpected derived upstream %q", entry.UpstreamURL)
	}

	// Non-sprites upstream rejected
	form = url.Values{
		"name":           {"bad"},
		"upstream_url":   {"https://evil.example.com"},
		"allowed_emails": {"friend@example.com"},
		"csrf":           {a.csrfToken(cookie.Value)},
	}
	req = httptest.NewRequest("POST", "https://sprites.example.com/dashboard/new", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}

	// Reserved name rejected
	form.Set("name", "www")
	form.Set("upstream_url", "")
	req = httptest.NewRequest("POST", "https://sprites.example.com/dashboard/new", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}
