package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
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
	"fly-auth/internal/files"
	"fly-auth/internal/registry"
	"fly-auth/internal/wakes"
	"fly-auth/internal/web"
)

type App struct {
	cfg      *config.Config
	verifier auth.Verifier
	registry registry.Store
	keys     apikey.Store
	console  console.Client
	files    files.Client
	wakes    wakes.Store
	// nudge tells the scheduler the wakes table changed.
	nudge func()
	// activity outlives the Sprites API's memory of when a sprite last ran.
	activity *activity
	views    *web.Views
	logger   *slog.Logger
	// protectedHeaders are stripped from every inbound request before it is
	// proxied, so a client cannot present itself upstream as somebody else.
	protectedHeaders []string
}

// headerAPIKey carries a gateway API key from a machine client. It is consumed
// at the gateway and never forwarded upstream.
const headerAPIKey = "X-API-Key"

// headerCSRFToken carries the CSRF token on requests whose body is not a form.
const headerCSRFToken = "X-CSRF-Token"

// New returns the gateway handler. It splits on host once: the health check
// answers everywhere, a sprite subdomain proxies, and the base host gets the
// admin mux.
func New(cfg *config.Config, verifier auth.Verifier, store registry.Store, keys apikey.Store, consoleClient console.Client, filesClient files.Client, wakeStore wakes.Store, nudge func()) http.Handler {
	if nudge == nil {
		nudge = func() {}
	}
	app := &App{
		cfg:      cfg,
		verifier: verifier,
		registry: store,
		keys:     keys,
		console:  consoleClient,
		files:    filesClient,
		wakes:    wakeStore,
		nudge:    nudge,
		activity: &activity{seen: map[string]time.Time{}},
		views:    views,
		logger:   slog.Default(),
		protectedHeaders: []string{
			headerAPIKey,
			http.CanonicalHeaderKey(cfg.HeaderUserEmail),
			http.CanonicalHeaderKey(cfg.HeaderUserID),
			http.CanonicalHeaderKey(cfg.HeaderUserName),
			"X-Forwarded-User",
			"X-Auth-Request-User",
			"X-Auth-Request-Email",
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth/", app.handleAuthProxy)
	mux.HandleFunc("GET /auth/login", app.handleLogin)
	mux.HandleFunc("GET /auth/complete", app.handleComplete)
	mux.HandleFunc("POST /auth/callback", app.handleCallback)
	mux.HandleFunc("GET /auth/logout", app.handleLogout)
	mux.HandleFunc("GET /dashboard", app.handleDashboard)
	mux.HandleFunc("GET /dashboard/statuses", app.handleStatuses)
	mux.HandleFunc("GET /dashboard/sprites/new", app.handleSpriteNew)
	mux.HandleFunc("POST /dashboard/sprites/new", app.handleSpriteCreate)
	mux.HandleFunc("GET /dashboard/sprites/{name}/edit", app.handleSpriteEdit)
	mux.HandleFunc("POST /dashboard/sprites/{name}/edit", app.handleSpriteUpdate)
	mux.HandleFunc("POST /dashboard/sprites/{name}/delete", app.handleSpriteDelete)
	mux.HandleFunc("GET /account", app.handleAccount)
	mux.HandleFunc("GET /keys/{sprite}", app.handleAPIKeys)
	mux.HandleFunc("POST /keys/{sprite}", app.handleAPIKeyCreate)
	mux.HandleFunc("POST /keys/{sprite}/{id}/revoke", app.handleAPIKeyRevoke)
	mux.HandleFunc("GET /console/{sprite}", app.handleConsole)
	mux.HandleFunc("GET /console/{sprite}/ws", app.handleConsoleWS)
	mux.HandleFunc("GET /console/{sprite}/sessions", app.handleConsoleSessions)
	mux.HandleFunc("POST /console/{sprite}/sessions/{id}/kill", app.handleConsoleKill)
	mux.HandleFunc("GET /files/{sprite}", app.handleFiles)
	mux.HandleFunc("GET /files/{sprite}/list", app.handleFilesList)
	mux.HandleFunc("GET /files/{sprite}/read", app.handleFilesRead)
	mux.HandleFunc("GET /files/{sprite}/editor", app.handleFilesEditor)
	mux.HandleFunc("GET /files/{sprite}/preview", app.handleFilesPreview)
	mux.HandleFunc("PUT /files/{sprite}/write", app.handleFilesWrite)
	mux.HandleFunc("POST /files/{sprite}/mkdir", app.handleFilesMkdir)
	mux.HandleFunc("POST /files/{sprite}/delete", app.handleFilesDelete)
	mux.HandleFunc("POST /files/{sprite}/rename", func(w http.ResponseWriter, r *http.Request) {
		app.handleFilesMove(w, r, "rename", app.files.Rename)
	})
	mux.HandleFunc("POST /files/{sprite}/copy", func(w http.ResponseWriter, r *http.Request) {
		app.handleFilesMove(w, r, "copy", app.files.Copy)
	})
	mux.HandleFunc("POST /files/{sprite}/chmod", app.handleFilesChmod)
	mux.HandleFunc("GET /files/{sprite}/watch", app.handleFilesWatch)
	mux.HandleFunc("GET /wakes/{sprite}", app.handleWakes)
	mux.HandleFunc("POST /wakes/{sprite}", app.handleWakeCreate)
	mux.HandleFunc("POST /wakes/{sprite}/{id}/delete", app.handleWakeDelete)
	mux.HandleFunc("POST /dashboard/sprites/{sprite}/skill", app.handleSkillInstall)
	mux.HandleFunc("GET /static/pages/{page}/{file}", app.handlePageModule)
	mux.HandleFunc("GET /static/", app.handleStatic)
	mux.HandleFunc("/", app.handleRoot)

	// gateway serves the reserved /.gateway/ prefix of every sprite host,
	// which is never proxied.
	gateway := http.NewServeMux()
	gateway.HandleFunc("GET /.gateway/wakes", app.apiWakesList)
	gateway.HandleFunc("POST /.gateway/wakes", app.apiWakeCreate)
	gateway.HandleFunc("DELETE /.gateway/wakes/{id}", app.apiWakeDelete)
	gateway.HandleFunc("POST /.gateway/keys", app.apiKeyMint)
	gateway.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such gateway route")
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == cfg.HealthPath:
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		case !cfg.IsBaseHost(r.Host) && (r.URL.Path == "/.gateway" || strings.HasPrefix(r.URL.Path, "/.gateway/")):
			gateway.ServeHTTP(w, r)
		case !cfg.IsBaseHost(r.Host):
			app.handleProxy(w, r)
		default:
			mux.ServeHTTP(w, r)
		}
	})
}

func (a *App) handleLogin(w http.ResponseWriter, _ *http.Request) {
	a.writeAuthPage(w, "login", "Sign in")
}

func (a *App) handleComplete(w http.ResponseWriter, _ *http.Request) {
	a.writeAuthPage(w, "complete", "Completing sign-in")
}

// writeAuthPage renders a standalone auth page, which loads the Neon auth SDK
// from esm.sh and talks to the auth service directly.
func (a *App) writeAuthPage(w http.ResponseWriter, page, title string) {
	set, err := a.views.Auth(page)
	if err != nil {
		a.logger.Error("render auth page", "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	nonce := web.Nonce()
	header := w.Header()
	header.Set("Content-Security-Policy", web.CSP(
		[]string{"'self'", "https://cdn.jsdelivr.net", "https://esm.sh", web.NonceSource(nonce)},
		[]string{"'self'", "https://fonts.googleapis.com"},
		[]string{"'self'", a.cfg.AuthBaseURL.Scheme + "://" + a.cfg.AuthBaseURL.Host},
	))
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Type", "text/html; charset=utf-8")
	if err := set.ExecuteTemplate(w, "auth", struct {
		Title string
		Nonce string
	}{Title: title, Nonce: nonce}); err != nil {
		a.logger.Error("render auth page", "err", err)
	}
}

func (a *App) handleStatic(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.StripPrefix("/static/", http.FileServerFS(web.Static)).ServeHTTP(w, r)
}

// handlePageModule serves a page folder's JS modules from the template tree,
// so a page's logic lives beside its markup. Only .js is ever served.
func (a *App) handlePageModule(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("page") + "/" + r.PathValue("file")
	if !web.IsPageModule(name) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFileFS(w, r, web.PageModules, name)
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
			a.stripProtectedHeaders(req.Header)
		},
		Transport: http.DefaultTransport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			a.logger.Error("auth proxy error", "err", err)
			writeError(w, http.StatusBadGateway, "auth_bad_gateway", "authentication service request failed")
		},
	}
	reverse.ServeHTTP(w, r)
}

func (a *App) stripProtectedHeaders(header http.Header) {
	for _, key := range a.protectedHeaders {
		header.Del(key)
	}
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	a.clearSessionCookie(w)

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

// sessionCookie carries every attribute of the gateway's session cookie. A
// browser only drops a cookie when the clearing Set-Cookie matches the setting
// one, so both sides must build theirs here.
func (a *App) sessionCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     a.cfg.SessionCookieName,
		Value:    value,
		Path:     "/",
		Domain:   a.cfg.SessionCookieDomain,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   a.cfg.SessionCookieSecure,
		SameSite: http.SameSiteLaxMode,
	}
}

// clearSessionCookie expires the session cookie, which is what makes a browser
// drop it.
func (a *App) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, a.sessionCookie("", -1))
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
	// The access token must be live to sign in, but it does not set the
	// session's length: Neon's tokens last about an hour and nothing here
	// refreshes them, so capping the cookie at the token's expiry would bounce
	// a signed-in person back to the login page mid-visit. Identity is
	// verified once, above, and then carried in this gateway's own signed
	// cookie for SESSION_TTL.
	if claims.ExpiresAt != nil && !claims.ExpiresAt.After(time.Now()) {
		writeError(w, http.StatusUnauthorized, "expired_token", "access token is expired")
		return
	}
	expiresAt := time.Now().Add(a.cfg.SessionTTL)
	encoded, err := auth.EncodeSession(auth.Session{
		AccessToken: request.AccessToken,
		Email:       claims.Email,
		UserID:      claims.Subject,
		UserName:    claims.Name,
		ExpiresAt:   expiresAt,
	}, a.cfg.SessionSecret)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "session_encoding_failed", "unable to persist session")
		return
	}
	http.SetCookie(w, a.sessionCookie(encoded, int(time.Until(expiresAt).Seconds())))
	writeJSON(w, http.StatusOK, map[string]string{"redirect_to": a.safeRedirectTarget(request.ReturnTo)})
}

// handleRoot serves the sprites list, which is the landing page for everyone
// signed in. It is also the mux's catch-all, so an unknown path must 404 here
// rather than quietly render the dashboard.
func (a *App) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		a.writeHTMLError(w, r, http.StatusNotFound, "Page not found.")
		return
	}
	a.handleDashboard(w, r)
}

func (a *App) handleProxy(w http.ResponseWriter, r *http.Request) {
	session, appEntry, ok := a.spriteHostCaller(w, r, true)
	if !ok {
		return
	}
	// Runs for keys too, so a key is never more powerful than its owner and
	// dropping an email from allowed_emails revokes their keys with it.
	if !appEntry.Allows(session.Email) {
		writeError(w, http.StatusForbidden, "forbidden", "user is not allowed to access this sprite")
		return
	}

	target, err := url.Parse(appEntry.UpstreamURL)
	if err != nil {
		a.logger.Error("invalid registered upstream", "sprite", appEntry.Name, "err", err)
		writeError(w, http.StatusBadGateway, "bad_upstream", "registered upstream is invalid")
		return
	}
	reverse := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.Host = target.Host
			req.URL.Path = strings.TrimRight(target.Path, "/") + req.URL.Path
			a.stripProtectedHeaders(req.Header)
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			req.Header.Set(a.cfg.HeaderUserEmail, session.Email)
			req.Header.Set(a.cfg.HeaderUserID, session.UserID)
			req.Header.Set(a.cfg.HeaderUserName, session.UserName)
			if config.IsSpriteUpstream(target) {
				req.Header.Set("Authorization", "Bearer "+a.cfg.SpriteToken)
			}
		},
		Transport: http.DefaultTransport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			a.logger.Error("proxy error", "err", err)
			writeError(w, http.StatusBadGateway, "bad_gateway", "upstream request failed")
		},
	}
	reverse.ServeHTTP(w, r)
}

// spriteHostCaller resolves a sprite subdomain request to its registered
// sprite and its caller, by API key or session cookie. It does not check the
// caller's access. Without a session it redirects to login when redirect is
// set, and answers a JSON 401 otherwise.
func (a *App) spriteHostCaller(w http.ResponseWriter, r *http.Request, redirect bool) (*auth.Session, *registry.Sprite, bool) {
	label, ok := config.SpriteLabelFromHost(a.cfg.SpriteDomain, r.Host)
	if !ok || registry.IsReservedName(label) {
		writeError(w, http.StatusNotFound, "route_not_found", "no sprite registered for this host")
		return nil, nil, false
	}
	appEntry, err := a.registry.Get(r.Context(), label)
	if err != nil {
		if !errors.Is(err, registry.ErrNotFound) {
			a.logger.Error("registry lookup failed", "sprite", label, "err", err)
			writeError(w, http.StatusBadGateway, "registry_error", "unable to resolve sprite")
			return nil, nil, false
		}
		writeError(w, http.StatusNotFound, "route_not_found", "no sprite registered for this host")
		return nil, nil, false
	}

	// A presented key is a deliberate authentication attempt by a machine
	// client: it never falls through to the cookie path, and it fails with a
	// JSON 401 rather than a redirect to an HTML login page.
	var session *auth.Session
	if presented := r.Header.Get(headerAPIKey); presented != "" {
		session, err = a.authenticateAPIKey(r.Context(), presented, label)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid_api_key", "API key is invalid, expired, or not valid for this sprite")
			return nil, nil, false
		}
	} else {
		session, err = a.requireSession(r)
		switch {
		// An MCP client can't follow a login redirect, so /mcp answers with a
		// 401 that tells whoever set up the connector which header to send.
		case err != nil && redirect && r.URL.Path != "/mcp":
			a.redirectToLogin(w, r)
			return nil, nil, false
		case err != nil:
			writeError(w, http.StatusUnauthorized, "unauthenticated",
				"send an "+headerAPIKey+" header; create a key at "+a.cfg.BaseURL.JoinPath("keys", label).String())
			return nil, nil, false
		}
	}
	return session, appEntry, true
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
	// The identity in this cookie was verified against Neon's JWKS when the
	// session was established, and the cookie is signed with SESSION_SECRET,
	// so it is re-checked here rather than the access token it was minted
	// from. Access is still authorized per request from the registry, so
	// removing a user's grants revokes immediately; IdP-side sign-out or a
	// password reset takes effect only when the cookie expires, which is why
	// config caps SESSION_TTL.
	if session.Email == "" || session.UserID == "" {
		return nil, errors.New("session is missing required identity claims")
	}
	return &session, nil
}

// authenticateAPIKey verifies a presented key and returns the identity it was
// minted for. Its errors are deliberately undifferentiated so the caller's
// single generic 401 leaves key ids unenumerable.
func (a *App) authenticateAPIKey(ctx context.Context, presented, spriteLabel string) (*auth.Session, error) {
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
	if key.SpriteName != spriteLabel {
		return nil, errors.New("api key is not valid for this sprite")
	}
	return &auth.Session{
		Email:    key.UserEmail,
		UserID:   key.UserID,
		UserName: key.UserName,
	}, nil
}

// isKnownUser gates sign-in: a user must be an admin or hold at least one
// sprite grant to establish a session at all.
func (a *App) isKnownUser(email string) bool {
	if a.isAdmin(email) {
		return true
	}
	sprites, err := a.registry.List(context.Background())
	if err != nil {
		a.logger.Error("registry list failed during sign-in", "err", err)
		return false
	}
	for _, entry := range sprites {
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
// the sprite subdomain so login can return the browser to it.
func absoluteRequestURL(cfg *config.Config, r *http.Request) string {
	u := *cfg.BaseURL
	u.Host = r.Host
	u.Path = r.URL.Path
	u.RawQuery = r.URL.RawQuery
	return u.String()
}

// safeRedirectTarget allows same-origin paths and absolute URLs within the
// sprite domain (so users land back on the sprite subdomain they came from).
func (a *App) safeRedirectTarget(candidate string) string {
	if candidate == "" {
		return "/"
	}
	u, err := url.Parse(candidate)
	if err != nil {
		return "/"
	}
	if u.IsAbs() {
		// Userinfo lets a target read as a trusted host while pointing
		// elsewhere in some clients, so an absolute target may carry none.
		if u.User != nil {
			return "/"
		}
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

// csrfToken is a stateless CSRF token bound to the caller's session cookie.
func (a *App) csrfToken(sessionCookieValue string) string {
	mac := hmac.New(sha256.New, []byte(a.cfg.SessionSecret))
	mac.Write([]byte("csrf|" + sessionCookieValue))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// csrfValid accepts the token from either the header or the form field. A file
// upload's body is the file itself and can carry no field, and trying the
// header first is what keeps such a body unparsed.
func (a *App) csrfValid(r *http.Request) bool {
	cookie, err := r.Cookie(a.cfg.SessionCookieName)
	if err != nil {
		return false
	}
	expected := []byte(a.csrfToken(cookie.Value))
	if hmac.Equal(expected, []byte(r.Header.Get(headerCSRFToken))) {
		return true
	}
	return hmac.Equal(expected, []byte(r.PostFormValue("csrf")))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": code, "message": message})
}
