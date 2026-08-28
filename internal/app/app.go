package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/console"
	"fly-auth/internal/proxy"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
	"github.com/golang-jwt/jwt/v5"
)

type App struct {
	cfg      *config.Config
	verifier auth.Verifier
	registry registry.Store
	keys     apikey.Store
	// console is the Sprites API client backing the browser terminal. It is
	// nil when no API token is configured, which disables the feature.
	console console.Client
	views   *web.Views
	logger  *slog.Logger
}

// headerAPIKey carries a gateway API key on requests from machine clients. It
// is consumed at the gateway and never forwarded upstream.
const headerAPIKey = "X-API-Key"

// authClientJS is the login page's module, served from the embedded tree.
var authClientJS = must(fs.ReadFile(web.Static, "auth/client.js"))

func New(cfg *config.Config, verifier auth.Verifier, store registry.Store, keys apikey.Store, consoleClient console.Client) http.Handler {
	app := &App{
		cfg:      cfg,
		verifier: verifier,
		registry: store,
		keys:     keys,
		console:  consoleClient,
		views:    views,
		logger:   slog.Default(),
	}
	mux := http.NewServeMux()
	mux.HandleFunc(cfg.HealthPath, app.handleHealth)
	mux.HandleFunc("/api/auth/", app.handleAuthProxy)
	mux.HandleFunc("/auth/login", app.handleLogin)
	mux.HandleFunc("/auth/complete", app.handleComplete)
	mux.HandleFunc("/auth/client.js", app.handleAuthClient)
	mux.HandleFunc("/auth/callback", app.handleCallback)
	mux.HandleFunc("/auth/logout", app.handleLogout)
	mux.HandleFunc("/dashboard", app.handleDashboard)
	mux.HandleFunc("/dashboard/new", app.handleAppNew)
	mux.HandleFunc("/dashboard/apps/{name}/edit", app.handleAppEdit)
	mux.HandleFunc("POST /dashboard/apps/{name}/delete", app.handleAppDelete)
	mux.HandleFunc("/account", app.handleAccount)
	mux.HandleFunc("/account/keys", app.handleAPIKeys)
	mux.HandleFunc("POST /account/keys/{id}/revoke", app.handleAPIKeyRevoke)
	mux.HandleFunc("GET /console/{app}", app.handleConsole)
	mux.HandleFunc("GET /console/{app}/ws", app.handleConsoleWS)
	mux.HandleFunc("GET /console/{app}/sessions", app.handleConsoleSessions)
	mux.HandleFunc("POST /console/{app}/sessions/{id}/kill", app.handleConsoleKill)
	mux.HandleFunc("GET /static/", app.handleStatic)
	mux.HandleFunc("/", app.handleRoot)
	return mux
}

func (a *App) handleLogin(w http.ResponseWriter, _ *http.Request) {
	a.writeAuthPage(w, "Sign in", true)
}

func (a *App) handleComplete(w http.ResponseWriter, _ *http.Request) {
	a.writeAuthPage(w, "Completing sign-in", false)
}

func (a *App) writeAuthPage(w http.ResponseWriter, title string, login bool) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' https://esm.sh; connect-src 'self' "+a.cfg.AuthBaseURL.Scheme+"://"+a.cfg.AuthBaseURL.Host+"; style-src 'self' https://fonts.googleapis.com; font-src 'self' https://fonts.gstatic.com; img-src 'self' data:")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := a.views.Auth().Execute(w, struct {
		Title string
		Login bool
	}{Title: title, Login: login}); err != nil {
		a.logger.Error("render auth page", "err", err)
	}
}

// handleStatic serves the embedded CSS/JS. App subdomains keep their own
// /static/ paths: only the gateway's base host answers from the binary.
//
// Assets are embedded, so their modtime is zero and an unconditional cache
// would serve a stale file for its whole lifetime after every rebuild/deploy.
// Instead each response carries a content-hash ETag and "no-cache", so the
// browser revalidates on every load and a changed file is picked up at once,
// while an unchanged one still costs only a tiny 304.
func (a *App) handleStatic(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.IsBaseHost(r.Host) {
		a.handleProxy(w, r)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/static/")
	if !fs.ValidPath(name) || strings.HasSuffix(name, "/") {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(web.Static, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sum := sha256.Sum256(data)
	w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:16])+`"`)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// ServeContent fills in Content-Type from the extension and answers a
	// matching If-None-Match with 304 using the ETag set above.
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

func (a *App) handleAuthClient(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(authClientJS)
}

func (a *App) handleAuthProxy(w http.ResponseWriter, r *http.Request) {
	target := a.cfg.AuthBaseURL
	reverse := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.URL.Path = strings.TrimRight(target.Path, "/") + strings.TrimPrefix(req.URL.Path, "/api/auth")
			req.Host = target.Host
			stripCookie(req, a.cfg.SessionCookieName)
			proxy.StripSpoofableIdentityHeaders(req.Header, []string{
				headerAPIKey,
				http.CanonicalHeaderKey(a.cfg.HeaderUserEmail),
				http.CanonicalHeaderKey(a.cfg.HeaderUserID),
				http.CanonicalHeaderKey(a.cfg.HeaderUserName),
				"X-Forwarded-User",
				"X-Auth-Request-User",
				"X-Auth-Request-Email",
			})
		},
		Transport: http.DefaultTransport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			a.logger.Error("auth proxy error", "err", err)
			writeError(w, http.StatusBadGateway, "auth_bad_gateway", "authentication service request failed")
		},
	}
	reverse.ServeHTTP(w, r)
}

func (a *App) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     a.cfg.SessionCookieName,
		Value:    "",
		Path:     "/",
		Domain:   a.cfg.SessionCookieDomain,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   a.cfg.SessionCookieSecure,
		SameSite: http.SameSiteLaxMode,
	})

	target := *a.cfg.AuthBaseURL
	target.Path = strings.TrimRight(target.Path, "/") + "/sign-out"
	request, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target.String(), strings.NewReader("{}"))
	if err != nil {
		a.logger.Error("create auth logout request", "err", err)
		writeError(w, http.StatusInternalServerError, "logout_failed", "unable to end authentication session")
		return
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", a.cfg.BaseURL.String())
	for _, cookie := range r.Cookies() {
		if cookie.Name != a.cfg.SessionCookieName {
			request.AddCookie(cookie)
		}
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		a.logger.Error("auth logout request failed", "err", err)
		writeError(w, http.StatusBadGateway, "logout_failed", "authentication service request failed")
		return
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		a.logger.Error("auth logout rejected", "status", response.StatusCode)
		writeError(w, http.StatusBadGateway, "logout_failed", "unable to end authentication session")
		return
	}
	for _, cookie := range response.Header.Values("Set-Cookie") {
		w.Header().Add("Set-Cookie", cookie)
	}
	w.Header().Set("Location", "/")
	w.WriteHeader(http.StatusFound)
}

func stripCookie(r *http.Request, name string) {
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	for _, cookie := range cookies {
		if cookie.Name != name {
			r.AddCookie(cookie)
		}
	}
}

func (a *App) handleCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST is required")
		return
	}
	origin, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || !sameOrigin(a.cfg.BaseURL, origin) {
		writeError(w, http.StatusForbidden, "invalid_origin", "request origin is not allowed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var request struct {
		AccessToken string `json:"access_token"`
		ReturnTo    string `json:"return_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "valid JSON body is required")
		return
	}
	if request.AccessToken == "" {
		writeError(w, http.StatusBadRequest, "missing_access_token", "access_token is required")
		return
	}
	claims, err := a.verifier.VerifyAccessToken(r.Context(), request.AccessToken)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid_token", "unable to verify access token")
		return
	}
	if !a.isKnownUser(claims.Email) {
		writeError(w, http.StatusForbidden, "forbidden", "user is not allowed")
		return
	}
	expiresAt := expiresAtOrDefault(claims.ExpiresAt)
	sessionLimit := time.Now().Add(a.cfg.SessionTTL)
	if expiresAt.After(sessionLimit) {
		expiresAt = sessionLimit
	}
	if !expiresAt.After(time.Now()) {
		writeError(w, http.StatusUnauthorized, "expired_token", "access token is expired")
		return
	}
	session := auth.Session{
		AccessToken: request.AccessToken,
		Email:       claims.Email,
		UserID:      claims.Subject,
		UserName:    claims.Name,
		ExpiresAt:   expiresAt,
	}
	encoded, err := auth.EncodeSession(session, a.cfg.SessionSecret)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "session_encoding_failed", "unable to persist session")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     a.cfg.SessionCookieName,
		Value:    encoded,
		Path:     "/",
		Domain:   a.cfg.SessionCookieDomain,
		HttpOnly: true,
		Secure:   a.cfg.SessionCookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(time.Until(expiresAt).Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]string{"redirect_to": a.safeRedirectTarget(request.ReturnTo)})
}

// handleRoot serves the admin dashboard on the base domain and proxies
// app subdomains to their registered sprite upstreams.
func (a *App) handleRoot(w http.ResponseWriter, r *http.Request) {
	if a.cfg.IsBaseHost(r.Host) {
		session, err := a.requireSession(r)
		if err != nil {
			login := auth.BuildLoginURL(a.cfg.BaseURL, absoluteRequestURL(a.cfg, r))
			http.Redirect(w, r, login, http.StatusFound)
			return
		}
		if a.isAdmin(session.Email) {
			a.handleDashboard(w, r)
			return
		}
		a.handleAccount(w, r)
		return
	}
	a.handleProxy(w, r)
}

func (a *App) handleProxy(w http.ResponseWriter, r *http.Request) {
	label, ok := config.AppLabelFromHost(a.cfg.SpriteDomain, r.Host)
	if !ok || registry.IsReservedName(label) {
		writeError(w, http.StatusNotFound, "route_not_found", "no app registered for this host")
		return
	}
	appEntry, err := a.registry.Get(r.Context(), label)
	if err != nil {
		if !errors.Is(err, registry.ErrNotFound) {
			a.logger.Error("registry lookup failed", "app", label, "err", err)
			writeError(w, http.StatusBadGateway, "registry_error", "unable to resolve app")
			return
		}
		writeError(w, http.StatusNotFound, "route_not_found", "no app registered for this host")
		return
	}

	// An API key identifies a machine client, so a failure must be a JSON 401
	// rather than a redirect to an HTML login page. Never fall through to the
	// cookie path: a presented key is a deliberate authentication attempt.
	var session *auth.Session
	if presented := r.Header.Get(headerAPIKey); presented != "" {
		session, err = a.authenticateAPIKey(r.Context(), presented, label)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid_api_key", "API key is invalid, expired, or not valid for this app")
			return
		}
	} else {
		session, err = a.requireSession(r)
		if err != nil {
			login := auth.BuildLoginURL(a.cfg.BaseURL, absoluteRequestURL(a.cfg, r))
			http.Redirect(w, r, login, http.StatusFound)
			return
		}
	}
	// Runs for keys too: this is what keeps a key no more powerful than its
	// owner, so removing them from allowed_emails revokes their keys as well.
	if !appEntry.Allows(session.Email) {
		writeError(w, http.StatusForbidden, "forbidden", "user is not allowed to access this app")
		return
	}

	target, err := url.Parse(appEntry.UpstreamURL)
	if err != nil {
		a.logger.Error("invalid registered upstream", "app", label, "err", err)
		writeError(w, http.StatusBadGateway, "bad_upstream", "registered upstream is invalid")
		return
	}
	director := func(req *http.Request) {
		req.URL.Scheme = target.Scheme
		req.URL.Host = target.Host
		req.Host = target.Host
		req.URL.Path = strings.TrimRight(target.Path, "/") + req.URL.Path
		protected := []string{
			"Authorization",
			headerAPIKey,
			http.CanonicalHeaderKey(a.cfg.HeaderUserEmail),
			http.CanonicalHeaderKey(a.cfg.HeaderUserID),
			http.CanonicalHeaderKey(a.cfg.HeaderUserName),
			"X-Forwarded-User",
			"X-Auth-Request-User",
			"X-Auth-Request-Email",
		}
		proxy.StripSpoofableIdentityHeaders(req.Header, protected)
		req.Header.Del("Cookie")
		req.Header.Set(a.cfg.HeaderUserEmail, session.Email)
		req.Header.Set(a.cfg.HeaderUserID, session.UserID)
		req.Header.Set(a.cfg.HeaderUserName, session.UserName)
		if config.IsSpriteUpstream(target) {
			req.Header.Set("Authorization", "Bearer "+a.cfg.SpriteToken)
		}
	}

	reverse := &httputil.ReverseProxy{
		Director:  director,
		Transport: http.DefaultTransport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			a.logger.Error("proxy error", "err", err)
			writeError(w, http.StatusBadGateway, "bad_gateway", "upstream request failed")
		},
	}
	reverse.ServeHTTP(w, r)
}

func (a *App) requireSession(r *http.Request) (*auth.Session, error) {
	cookie, err := r.Cookie(a.cfg.SessionCookieName)
	if err != nil {
		return nil, err
	}
	session, err := auth.DecodeSession(cookie.Value, a.cfg.SessionSecret)
	if err != nil {
		return nil, err
	}
	if time.Now().After(session.ExpiresAt) {
		return nil, errors.New("session expired")
	}
	if a.verifier != nil {
		claims, err := a.verifier.VerifyAccessToken(r.Context(), session.AccessToken)
		if err != nil {
			return nil, err
		}
		if claims != nil {
			if claims.Email != "" {
				session.Email = claims.Email
			}
			if claims.Subject != "" {
				session.UserID = claims.Subject
			}
			if claims.Name != "" {
				session.UserName = claims.Name
			}
		}
		if session.Email == "" || session.UserID == "" {
			return nil, errors.New("verified session missing required identity claims")
		}
	}
	return &session, nil
}

// authenticateAPIKey verifies a presented key and returns the identity it was
// minted for, so the proxy path downstream is identical to a cookie session.
// Errors are deliberately undifferentiated: the caller reports a single
// generic 401 so key ids are not enumerable.
func (a *App) authenticateAPIKey(ctx context.Context, presented, appLabel string) (*auth.Session, error) {
	if a.keys == nil {
		return nil, errors.New("api keys are not configured")
	}
	id, secret, ok := apikey.Parse(presented)
	if !ok {
		return nil, errors.New("malformed api key")
	}
	key, err := a.keys.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !key.Matches(secret) {
		// Log the id, never the secret.
		a.logger.Warn("api key secret mismatch", "key_id", id)
		return nil, errors.New("api key secret mismatch")
	}
	if key.Expired(time.Now()) {
		return nil, errors.New("api key expired")
	}
	if key.AppName != appLabel {
		return nil, errors.New("api key is not valid for this app")
	}
	return &auth.Session{
		Email:    key.UserEmail,
		UserID:   key.UserID,
		UserName: key.UserName,
	}, nil
}

// isKnownUser gates sign-in: a user must be an admin or hold at least one
// app grant to establish a session at all.
func (a *App) isKnownUser(email string) bool {
	if a.isAdmin(email) {
		return true
	}
	apps, err := a.registry.List(context.Background())
	if err != nil {
		a.logger.Error("registry list failed during sign-in", "err", err)
		return false
	}
	for _, entry := range apps {
		if entry.Allows(email) {
			return true
		}
	}
	return false
}

func (a *App) isAdmin(email string) bool {
	_, ok := a.cfg.AdminEmails[strings.ToLower(email)]
	return ok
}

// absoluteRequestURL rebuilds the full URL of the inbound request, preserving
// the app subdomain so login can return the browser to it.
func absoluteRequestURL(cfg *config.Config, r *http.Request) string {
	u := *cfg.BaseURL
	u.Host = r.Host
	u.Path = r.URL.Path
	u.RawQuery = r.URL.RawQuery
	return u.String()
}

// safeRedirectTarget allows same-origin paths and absolute URLs within the
// sprite domain (so users land back on the app subdomain they came from).
func (a *App) safeRedirectTarget(candidate string) string {
	if candidate == "" {
		return "/"
	}
	u, err := url.Parse(candidate)
	if err != nil {
		return "/"
	}
	if u.IsAbs() {
		if strings.EqualFold(u.Scheme, a.cfg.BaseURL.Scheme) && a.cfg.HostWithinSpriteDomain(u.Host) {
			return u.String()
		}
		return "/"
	}
	if strings.HasPrefix(candidate, "//") || !strings.HasPrefix(candidate, "/") || strings.Contains(u.Path, "\\") {
		return "/"
	}
	return candidate
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func expiresAtOrDefault(exp *jwt.NumericDate) time.Time {
	if exp == nil {
		return time.Now().Add(8 * time.Hour)
	}
	return exp.Time
}

// csrfToken is a stateless CSRF token bound to the caller's session cookie.
func (a *App) csrfToken(sessionCookieValue string) string {
	mac := hmac.New(sha256.New, []byte(a.cfg.SessionSecret))
	mac.Write([]byte("csrf|" + sessionCookieValue))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *App) csrfValid(r *http.Request) bool {
	cookie, err := r.Cookie(a.cfg.SessionCookieName)
	if err != nil {
		return false
	}
	expected := a.csrfToken(cookie.Value)
	return hmac.Equal([]byte(expected), []byte(r.PostFormValue("csrf")))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{
		"error":   code,
		"message": message,
	})
}
