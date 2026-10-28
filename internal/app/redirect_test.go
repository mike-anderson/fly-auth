package app

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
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
	"github.com/golang-jwt/jwt/v5"
)

// --- A. the login redirect emitted for an unauthenticated sprite request ---

func TestLoginRedirectPreservesTheWholeRequestURL(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	cases := []struct {
		name       string
		method     string
		target     string
		wantReturn string
	}{
		{"root", "GET", "https://igor.sprites.example.com/", "https://igor.sprites.example.com/"},
		{"deep path", "GET", "https://igor.sprites.example.com/a/b/c", "https://igor.sprites.example.com/a/b/c"},
		{"query preserved", "GET", "https://igor.sprites.example.com/s?q=1&r=2", "https://igor.sprites.example.com/s?q=1&r=2"},
		{"encoded query", "GET", "https://igor.sprites.example.com/s?q=a%20b%26c", "https://igor.sprites.example.com/s?q=a%20b%26c"},
		{"encoded path", "GET", "https://igor.sprites.example.com/a%20b", "https://igor.sprites.example.com/a%20b"},
		{"empty query marker", "GET", "https://igor.sprites.example.com/s?", "https://igor.sprites.example.com/s"},
		{"head", "HEAD", "https://igor.sprites.example.com/x", "https://igor.sprites.example.com/x"},
		{"post", "POST", "https://igor.sprites.example.com/x", "https://igor.sprites.example.com/x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, nil)
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			if rec.Code != http.StatusFound {
				t.Fatalf("got %d, want 302", rec.Code)
			}
			loc, err := url.Parse(rec.Header().Get("Location"))
			if err != nil {
				t.Fatalf("unparsable Location %q: %v", rec.Header().Get("Location"), err)
			}
			if got := loc.Query().Get("return_to"); got != tc.wantReturn {
				t.Fatalf("return_to = %q, want %q", got, tc.wantReturn)
			}
		})
	}
}

// A 302 answer to a GET is heuristically cacheable, so a login bounce recorded
// while signed out can be replayed after sign-in.
func TestLoginRedirectIsNotCacheable(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	for _, target := range []string{
		"https://igor.sprites.example.com/private",
		"https://sprites.example.com/dashboard",
		"https://sprites.example.com/console/igor",
	} {
		req := httptest.NewRequest("GET", target, nil)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("%s: got %d, want 302", target, rec.Code)
		}
		cc := rec.Header().Get("Cache-Control")
		if !strings.Contains(cc, "no-store") {
			t.Errorf("%s: login redirect Cache-Control = %q, want no-store", target, cc)
		}
	}
}

// A stale or forged cookie must not leave the browser bouncing: the redirect
// has to clear it, or the next request presents it again.
func TestExpiredSessionRedirectClearsTheCookie(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	expired, err := auth.EncodeSession(auth.Session{
		AccessToken: "token", Email: "allowed@example.com", UserID: "user-123",
		ExpiresAt: time.Now().Add(-time.Minute),
	}, cfg.SessionSecret)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{expired, "garbage", "a.b"} {
		req := httptest.NewRequest("GET", "https://igor.sprites.example.com/private", nil)
		req.AddCookie(&http.Cookie{Name: cfg.SessionCookieName, Value: value})
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("cookie %q: got %d, want 302", value, rec.Code)
		}
		cleared := false
		for _, c := range rec.Result().Cookies() {
			if c.Name == cfg.SessionCookieName && c.MaxAge < 0 {
				cleared = true
			}
		}
		if !cleared {
			t.Errorf("cookie %q: redirect did not clear the session cookie", value)
		}
	}
}

// --- B. safeRedirectTarget, exhaustively ---

func TestSafeRedirectTargetTable(t *testing.T) {
	a := &App{cfg: baseConfig(t)}
	cases := []struct{ in, want string }{
		{"", "/"},
		{"/", "/"},
		{"/dashboard", "/dashboard"},
		{"/dashboard?ok=saved", "/dashboard?ok=saved"},
		{"/a#frag", "/a#frag"},
		{"//evil.example", "/"},
		{"///evil.example", "/"},
		{`/\evil.example`, "/"},
		{`\\evil.example`, "/"},
		{"https://evil.example/", "/"},
		{"http://igor.sprites.example.com/x", "/"},
		{"https://igor.sprites.example.com/x", "https://igor.sprites.example.com/x"},
		{"https://IGOR.SPRITES.EXAMPLE.COM/x", "https://IGOR.SPRITES.EXAMPLE.COM/x"},
		{"https://sprites.example.com/x", "https://sprites.example.com/x"},
		{"https://evil.com/?a=https://igor.sprites.example.com", "/"},
		{"https://igor.sprites.example.com.evil.com/x", "/"},
		{"https://igor.sprites.example.com:8443/x", "https://igor.sprites.example.com:8443/x"},
		{"https://user:pass@igor.sprites.example.com/x", "/"},
		{"javascript:alert(1)", "/"},
		{"data:text/html,x", "/"},
		{"HTTPS://igor.sprites.example.com/x", "https://igor.sprites.example.com/x"},
		{"relative/path", "/"},
		{"https://igor.sprites.example.com/x\n", "/"},
	}
	for _, tc := range cases {
		if got := a.safeRedirectTarget(tc.in); got != tc.want {
			t.Errorf("safeRedirectTarget(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// --- C. the whole browser round trip, over real HTTP with a cookie jar ---

// hostRouter dials one test server for every hostname, so a jar sees real
// cross-subdomain cookie rules.
func gatewayClient(t *testing.T, server *httptest.Server) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	addr := server.Listener.Addr().String()
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	return &http.Client{Jar: jar, Transport: transport}
}

func signInRoundTrip(t *testing.T, cfg *config.Config, store registry.Store, start string) (*http.Response, []string) {
	t.Helper()
	claims := &auth.Claims{
		Email: "allowed@example.com", EmailVerified: true, Name: "Alice",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject: "user-123", ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	handler := New(cfg, claimsVerifier(claims), store, apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient(), nil, nil)
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	client := gatewayClient(t, server)

	trail := []string{}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		trail = append(trail, req.URL.String())
		if len(via) > 8 {
			return http.ErrUseLastResponse
		}
		return nil
	}

	// 1. the browser asks for a protected page and follows the login bounce.
	response, err := client.Get(start)
	if err != nil {
		t.Fatalf("initial GET: %v", err)
	}
	defer response.Body.Close()
	landed := response.Request.URL
	returnTo := landed.Query().Get("return_to")

	// 2. the login page trades a verified Neon token for a gateway session.
	body := `{"access_token":"test-token","return_to":` + quote(returnTo) + `}`
	req, _ := http.NewRequest("POST", cfg.BaseURL.String()+"/auth/callback", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", cfg.BaseURL.Scheme+"://"+cfg.BaseURL.Host)
	callback, err := client.Do(req)
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	defer callback.Body.Close()
	if callback.StatusCode != http.StatusOK {
		t.Fatalf("callback status %d", callback.StatusCode)
	}
	var decoded struct {
		RedirectTo string `json:"redirect_to"`
	}
	if err := json.NewDecoder(callback.Body).Decode(&decoded); err != nil {
		t.Fatal(err)
	}

	// 3. the page replaces location with redirect_to, as complete.html does.
	final, err := client.Get(decoded.RedirectTo)
	if err != nil {
		t.Fatalf("follow redirect_to: %v", err)
	}
	trail = append(trail, decoded.RedirectTo)
	return final, trail
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestSignInReturnsToTheSpritePageItStartedFrom(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("upstream:" + r.URL.String()))
	}))
	defer upstream.Close()

	cfg := baseConfig(t)
	cfg.SessionCookieDomain = ".sprites.example.com"
	cfg.SessionCookieSecure = true
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", upstream.URL, "allowed@example.com")

	response, trail := signInRoundTrip(t, cfg, store, "https://igor.sprites.example.com/private?x=1")
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("final status %d (trail %v)", response.StatusCode, trail)
	}
	if got := response.Request.URL.String(); got != "https://igor.sprites.example.com/private?x=1" {
		t.Fatalf("landed on %q, want the original sprite URL (trail %v)", got, trail)
	}
}

// --- D. requests that cannot follow an HTML login page ---

// A fetch/XHR from a signed-out sprite page follows the 302 and reads the login
// HTML as if it were the answer, instead of seeing a 401.
func TestSpriteSubresourceRequestsGetAStatusNotALoginPage(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "allowed@example.com")
	server := newServer(cfg, store, apikey.NewMemStore())

	cases := []struct{ name, mode, dest, accept string }{
		{"fetch", "cors", "empty", "application/json"},
		{"xhr json", "cors", "empty", "*/*"},
		{"image", "no-cors", "image", "image/*"},
		{"script", "no-cors", "script", "*/*"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "https://igor.sprites.example.com/api/data", nil)
			req.Header.Set("Sec-Fetch-Mode", tc.mode)
			req.Header.Set("Sec-Fetch-Dest", tc.dest)
			req.Header.Set("Accept", tc.accept)
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			if rec.Code == http.StatusFound {
				t.Errorf("%s request got a 302 to the login page it cannot render", tc.name)
			}
		})
	}
}

// --- E. config: the cookie domain that makes the round trip possible ---

func TestSessionCookieDomainCoversSpriteSubdomains(t *testing.T) {
	t.Setenv("APP_BASE_URL", "https://gateway.example.com")
	t.Setenv("NEON_AUTH_BASE_URL", "https://auth.example.com/neondb/auth")
	t.Setenv("NEON_AUTH_JWKS_URL", "https://auth.example.com/neondb/auth/.well-known/jwks.json")
	t.Setenv("SPRITE_DOMAIN", "sprites.example.com")
	t.Setenv("SESSION_SECRET", "secret")
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("SPRITE_TOKEN", "token")
	t.Setenv("ALLOWED_EMAILS", "allowed@example.com")

	// A cookie set by gateway.example.com can carry no Domain that covers
	// *.sprites.example.com, so this pairing can only ever loop: it has to fail
	// at startup rather than at sign-in.
	if _, err := config.LoadFromEnv(); err == nil {
		t.Fatal("LoadFromEnv() accepted a base host outside SPRITE_DOMAIN: the session cookie can never reach the sprite subdomains")
	}

	t.Setenv("APP_BASE_URL", "https://sprites.example.com")
	cfg, err := config.LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv() error = %v", err)
	}
	if cfg.SessionCookieDomain != ".sprites.example.com" {
		t.Fatalf("SessionCookieDomain = %q, want .sprites.example.com", cfg.SessionCookieDomain)
	}

	t.Setenv("APP_BASE_URL", "http://localhost:3000")
	if _, err := config.LoadFromEnv(); err != nil {
		t.Fatalf("loopback development must stay valid: %v", err)
	}

	t.Setenv("APP_BASE_URL", "http://[::1]:3000")
	if _, err := config.LoadFromEnv(); err != nil {
		t.Fatalf("IPv6 loopback development must stay valid: %v", err)
	}
}

// --- F. how long a session survives before the next login bounce ---

// The access token only has to be live at sign-in; SESSION_TTL alone sets the
// cookie's length, so a short-lived IdP token must not bounce a signed-in
// person back to the login page mid-visit.
func TestSessionOutlivesTheAccessTokenWithinSessionTTL(t *testing.T) {
	cfg := baseConfig(t)
	cfg.SessionTTL = 8 * time.Hour
	claims := &auth.Claims{
		Email: "allowed@example.com", EmailVerified: true, Name: "Alice",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user-123",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)), // a typical IdP access token
		},
	}
	server := New(cfg, claimsVerifier(claims), registry.NewMemStore(), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient(), nil, nil)

	req := httptest.NewRequest("POST", "https://sprites.example.com/auth/callback", strings.NewReader(`{"access_token":"t","return_to":"/"}`))
	req.Header.Set("Origin", "https://sprites.example.com")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback status %d", rec.Code)
	}
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name != cfg.SessionCookieName {
			continue
		}
		if life := time.Duration(cookie.MaxAge) * time.Second; life < 2*time.Hour {
			t.Errorf("session cookie lives %v, well under SESSION_TTL %v: the access token's expiry must not cap the session", life, cfg.SessionTTL)
		}
	}
}
