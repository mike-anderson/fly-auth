package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/proxy"
	"fly-auth/internal/registry"
	"github.com/golang-jwt/jwt/v5"
)

type App struct {
	cfg      *config.Config
	verifier auth.Verifier
	registry registry.Store
	logger   *slog.Logger
}

const authPage = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>{{.Title}}</title>
  <style>
    body{font:16px system-ui,sans-serif;max-width:36rem;margin:12vh auto;padding:0 1rem;color:#18212f}
    button{font:inherit;padding:.75rem 1rem;cursor:pointer}
    #status{margin-top:1rem;color:#526174}
  </style>
</head>
<body>
  <h1>{{.Title}}</h1>
  {{if .Login}}<p>Sign in with the Google account allowed to use this gateway.</p><button id="google" type="button">Continue with Google</button><p id="status"></p>{{else}}<p id="status">Completing sign-in...</p>{{end}}
  <script type="module" src="/auth/client.js"></script>
</body>
</html>`

const dashboardPage = `{{define "dashboard"}}<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>Sprite apps</title>
  <style>
    body{font:16px system-ui,sans-serif;max-width:52rem;margin:6vh auto;padding:0 1rem;color:#18212f}
    table{border-collapse:collapse;width:100%;margin-top:1rem}
    th,td{border:1px solid #d5dde6;padding:.5rem .75rem;text-align:left;font-size:.95rem}
    a{color:#0b5bd3}
    form{display:inline}
    button{font:inherit;padding:.35rem .75rem;cursor:pointer}
    .muted{color:#526174}
    .top{display:flex;justify-content:space-between;align-items:baseline}
  </style>
</head>
<body>
  <div class="top">
    <h1>Sprite apps</h1>
    <div><span class="muted">{{.Email}}</span> · <a href="/dashboard/new">Add app</a> · <a href="/auth/logout">Sign out</a></div>
  </div>
  {{if .Apps}}
  <table>
    <tr><th>Name</th><th>Upstream</th><th>Allowed emails</th><th></th></tr>
    {{range .Apps}}
    <tr>
      <td><a href="https://{{.Name}}.{{$.Domain}}">{{.Name}}</a></td>
      <td>{{.UpstreamURL}}</td>
      <td>{{join .AllowedEmails ", "}}</td>
      <td>
        <a href="/dashboard/apps/{{.Name}}/edit">Edit</a>
        <form method="post" action="/dashboard/apps/{{.Name}}/delete" onsubmit="return confirm('Delete app {{.Name}}? The sprite itself is not destroyed.')">
          <input type="hidden" name="csrf" value="{{$.CSRF}}">
          <button type="submit">Delete</button>
        </form>
      </td>
    </tr>
    {{end}}
  </table>
  {{else}}<p class="muted">No apps registered yet.</p>{{end}}
</body>
</html>{{end}}`

const appFormPage = `{{define "appForm"}}<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>{{.Title}}</title>
  <style>
    body{font:16px system-ui,sans-serif;max-width:36rem;margin:8vh auto;padding:0 1rem;color:#18212f}
    label{display:block;margin-top:1rem;font-weight:600}
    input{width:100%;box-sizing:border-box;font:inherit;padding:.5rem;margin-top:.25rem}
    button{margin-top:1.25rem;font:inherit;padding:.6rem 1rem;cursor:pointer}
    .error{color:#b3261e;margin-top:1rem}
    .hint{font-weight:400;color:#526174;font-size:.9rem}
  </style>
</head>
<body>
  <h1>{{.Title}}</h1>
  {{if .Error}}<p class="error">{{.Error}}</p>{{end}}
  <form method="post">
    <input type="hidden" name="csrf" value="{{.CSRF}}">
    <label>Name <span class="hint">(subdomain label; lowercase letters, digits, hyphens)</span>
      <input name="name" value="{{.App.Name}}" {{if .Editing}}readonly{{end}} required pattern="[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?">
    </label>
    <label>Upstream URL <span class="hint">(leave blank to derive https://&lt;name&gt;-{{.OrgID}}.sprites.app)</span>
      <input name="upstream_url" value="{{.App.UpstreamURL}}" placeholder="https://name-{{.OrgID}}.sprites.app">
    </label>
    <label>Allowed emails <span class="hint">(comma-separated)</span>
      <input name="allowed_emails" value="{{join .App.AllowedEmails ", "}}">
    </label>
    <button type="submit">Save</button>
  </form>
</body>
</html>{{end}}`

var pageTemplates = template.Must(template.New("pages").Funcs(template.FuncMap{
	"join": strings.Join,
}).Parse(dashboardPage + "\n" + appFormPage))

var authTemplate = template.Must(template.New("auth").Parse(authPage))

func New(cfg *config.Config, verifier auth.Verifier, store registry.Store) http.Handler {
	app := &App{
		cfg:      cfg,
		verifier: verifier,
		registry: store,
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
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' https://esm.sh; connect-src 'self' "+a.cfg.AuthBaseURL.Scheme+"://"+a.cfg.AuthBaseURL.Host+"; style-src 'unsafe-inline'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := authTemplate.Execute(w, struct {
		Title string
		Login bool
	}{Title: title, Login: login}); err != nil {
		a.logger.Error("render auth page", "err", err)
	}
}

func (a *App) handleAuthClient(w http.ResponseWriter, _ *http.Request) {
	script := `import { createAuthClient } from "https://esm.sh/@neondatabase/neon-js@0.6.2-beta/auth";
const auth = createAuthClient(new URL("/api/auth", location.origin).href, { fetchOptions: { credentials: "include" } });
const params = new URLSearchParams(location.search);
const returnTo = params.get("return_to") || "/";
const status = document.getElementById("status");
const button = document.getElementById("google");
if (button) {
  button.addEventListener("click", async () => {
    button.disabled = true;
    status.textContent = "Redirecting to Google...";
    const callbackURL = new URL("/auth/complete", location.origin);
    callbackURL.searchParams.set("return_to", returnTo);
    const result = await auth.signIn.social({ provider: "google", callbackURL: callbackURL.href });
    if (result?.error) {
      status.textContent = result.error.message || "Unable to start sign-in.";
      button.disabled = false;
    }
  });
} else {
  try {
    const sessionResult = await auth.getSession();
    if (sessionResult.error) throw new Error(sessionResult.error.message || "Unable to establish Neon session");
    let token = sessionResult.data?.session?.access_token;
    if (!token) {
      const tokenResponse = await fetch("/api/auth/token", { credentials: "same-origin" });
      const tokenResult = await tokenResponse.json();
      if (!tokenResponse.ok) throw new Error(tokenResult.message || "Unable to retrieve access token");
      token = tokenResult.token;
    }
    if (!token) throw new Error("No access token returned");
    const response = await fetch("/auth/callback", {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ access_token: token, return_to: returnTo })
    });
    const body = await response.json();
    if (!response.ok) throw new Error(body.message || "Gateway sign-in failed");
    location.replace(body.redirect_to || "/");
  } catch (error) {
    status.textContent = error.message || "Unable to complete sign-in.";
  }
}
`
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(script))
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
		a.handleDashboard(w, r)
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

	session, err := a.requireSession(r)
	if err != nil {
		login := auth.BuildLoginURL(a.cfg.BaseURL, absoluteRequestURL(a.cfg, r))
		http.Redirect(w, r, login, http.StatusFound)
		return
	}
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
