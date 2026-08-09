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

	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"github.com/golang-jwt/jwt/v5"
)

type stubVerifier struct {
	claims *auth.Claims
	err    error
}

func (s stubVerifier) VerifyAccessToken(context.Context, string) (*auth.Claims, error) {
	return s.claims, s.err
}

func baseConfig(t *testing.T, upstreamURL string) *config.Config {
	t.Helper()
	base, _ := url.Parse("https://proxy.example.com")
	authBase, _ := url.Parse("https://auth.example.com/neondb/auth")
	jwks, _ := url.Parse("https://auth.example.com/neondb/auth/.well-known/jwks.json")
	upstream, _ := url.Parse(upstreamURL)
	return &config.Config{
		BaseURL:           base,
		AuthBaseURL:       authBase,
		AuthJWKSURL:       jwks,
		HealthPath:        "/healthz",
		SessionCookieName: "proxy_session",
		SessionSecret:     "secret",
		SessionTTL:        8 * time.Hour,
		HeaderUserEmail:   "x-auth-user-email",
		HeaderUserID:      "x-auth-user-id",
		HeaderUserName:    "x-auth-user-name",
		AllowedEmails:     map[string]struct{}{"allowed@example.com": {}},
		Routes:            []config.Route{{PathPrefix: "/", Upstream: upstream}},
	}
}

func TestUnauthenticatedRequestsRedirectToLogin(t *testing.T) {
	cfg := baseConfig(t, "http://internal.internal:8080")
	server := New(cfg, stubVerifier{})

	req := httptest.NewRequest("GET", "https://proxy.example.com/private", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected redirect, got %d", rec.Code)
	}
	location := rec.Header().Get("Location")
	if !strings.Contains(location, "/auth/login") {
		t.Fatalf("expected auth sign-in redirect, got %q", location)
	}
	if !strings.Contains(location, "return_to=https%3A%2F%2Fproxy.example.com%2Fprivate") {
		t.Fatalf("expected safe callback URL, got %q", location)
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

	cfg := baseConfig(t, upstream.URL)
	server := New(cfg, stubVerifier{})

	sessionValue, err := auth.EncodeSession(auth.Session{
		AccessToken: "token",
		Email:       "allowed@example.com",
		UserID:      "user-123",
		UserName:    "Alice",
		ExpiresAt:   time.Now().Add(time.Hour),
	}, cfg.SessionSecret)
	if err != nil {
		t.Fatalf("EncodeSession() error = %v", err)
	}

	req := httptest.NewRequest("GET", "https://proxy.example.com/", nil)
	req.AddCookie(&http.Cookie{Name: cfg.SessionCookieName, Value: sessionValue})
	req.AddCookie(&http.Cookie{Name: "upstream-secret", Value: "must-not-leak"})
	req.Header.Set("X-Auth-User-Email", "spoof@example.com")
	req.Header.Set("X-Forwarded-User", "malicious")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(body), "\"email\":\"allowed@example.com\"") {
		t.Fatalf("expected trusted identity header in body, got %s", body)
	}
	if strings.Contains(string(body), "spoof@example.com") {
		t.Fatalf("expected spoofed identity removed, got %s", body)
	}
	if strings.Contains(string(body), "upstream-secret") {
		t.Fatalf("expected cookies removed, got %s", body)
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

	cfg := baseConfig(t, "http://internal.internal:8080")
	cfg.AuthBaseURL, _ = url.Parse(upstream.URL + "/neondb/auth")
	server := New(cfg, stubVerifier{})
	req := httptest.NewRequest("GET", "https://proxy.example.com/api/auth/get-session?check=1", nil)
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

	cfg := baseConfig(t, "http://internal.internal:8080")
	cfg.AuthBaseURL, _ = url.Parse(upstream.URL + "/neondb/auth")
	server := New(cfg, stubVerifier{})
	req := httptest.NewRequest("GET", "https://proxy.example.com/auth/logout", nil)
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
	if gotOrigin != "https://proxy.example.com" {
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

	cfg := baseConfig(t, "https://test-org.sprites.app")
	cfg.SpriteToken = "scoped-token"
	server := New(cfg, stubVerifier{})
	sessionValue, err := auth.EncodeSession(auth.Session{
		AccessToken: "token",
		Email:       "allowed@example.com",
		UserID:      "user-123",
		ExpiresAt:   time.Now().Add(time.Hour),
	}, cfg.SessionSecret)
	if err != nil {
		t.Fatalf("EncodeSession() error = %v", err)
	}
	req := httptest.NewRequest("GET", "https://proxy.example.com/", nil)
	req.AddCookie(&http.Cookie{Name: cfg.SessionCookieName, Value: sessionValue})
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

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestAllowlistDeniedUserGetsForbidden(t *testing.T) {
	cfg := baseConfig(t, "http://internal.internal:8080")
	server := New(cfg, stubVerifier{})

	sessionValue, err := auth.EncodeSession(auth.Session{
		AccessToken: "token",
		Email:       "blocked@example.com",
		UserID:      "user-123",
		UserName:    "Blocked",
		ExpiresAt:   time.Now().Add(time.Hour),
	}, cfg.SessionSecret)
	if err != nil {
		t.Fatalf("EncodeSession() error = %v", err)
	}

	req := httptest.NewRequest("GET", "https://proxy.example.com/", nil)
	req.AddCookie(&http.Cookie{Name: cfg.SessionCookieName, Value: sessionValue})
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

func TestCallbackSetsSessionAndValidatesRedirect(t *testing.T) {
	cfg := baseConfig(t, "http://internal.internal:8080")
	server := New(cfg, stubVerifier{claims: &auth.Claims{
		Email:         "allowed@example.com",
		EmailVerified: true,
		Name:          "Alice",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user-123",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}})

	req := httptest.NewRequest("POST", "https://proxy.example.com/auth/callback", strings.NewReader(`{"access_token":"test-token","return_to":"https://evil.example.com/pwn"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://proxy.example.com")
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

func TestCallbackRejectsDisallowedUser(t *testing.T) {
	cfg := baseConfig(t, "http://internal.internal:8080")
	server := New(cfg, stubVerifier{claims: &auth.Claims{
		Email:         "blocked@example.com",
		EmailVerified: true,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user-123",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}})
	req := httptest.NewRequest("POST", "https://proxy.example.com/auth/callback", strings.NewReader(`{"access_token":"test-token"}`))
	req.Header.Set("Origin", "https://proxy.example.com")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

func TestCallbackRejectsCrossOriginRequest(t *testing.T) {
	cfg := baseConfig(t, "http://internal.internal:8080")
	server := New(cfg, stubVerifier{})
	req := httptest.NewRequest("POST", "https://proxy.example.com/auth/callback", strings.NewReader(`{"access_token":"test-token"}`))
	req.Header.Set("Origin", "https://evil.example.com")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

func TestSafeRedirectTargetRejectsBackslashAuthorityBypass(t *testing.T) {
	cfg := baseConfig(t, "http://internal.internal:8080")
	if got := safeRedirectTarget(cfg, `/\evil.example`); got != "/" {
		t.Fatalf("expected safe fallback, got %q", got)
	}
}
