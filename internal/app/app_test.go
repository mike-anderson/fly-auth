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
	if !strings.Contains(location, "/sign-in") {
		t.Fatalf("expected auth sign-in redirect, got %q", location)
	}
	if !strings.Contains(location, "callbackURL=https%3A%2F%2Fproxy.example.com%2Fprivate") {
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
		Email: "allowed@example.com",
		Name:  "Alice",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user-123",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}})

	req := httptest.NewRequest("GET", "https://proxy.example.com/auth/callback?access_token=test-token&return_to=https://evil.example.com/pwn", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected redirect, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/" {
		t.Fatalf("expected unsafe redirect fallback, got %q", got)
	}
	if len(rec.Result().Cookies()) == 0 {
		t.Fatal("expected session cookie to be set")
	}
}
