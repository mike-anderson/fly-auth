package app

import (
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
	"github.com/golang-jwt/jwt/v5"
)

type App struct {
	cfg      *config.Config
	verifier auth.Verifier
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

func New(cfg *config.Config, verifier auth.Verifier) http.Handler {
	app := &App{
		cfg:      cfg,
		verifier: verifier,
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
	mux.HandleFunc("/", app.handleProxy)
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
	tmpl := template.Must(template.New("auth").Parse(authPage))
	if err := tmpl.Execute(w, struct {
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
		writeError(w, http.StatusBadGateway, "logout_failed", "unable to end authentication session")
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
	if !a.isAllowed(claims.Email) {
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
	writeJSON(w, http.StatusOK, map[string]string{"redirect_to": safeRedirectTarget(a.cfg, request.ReturnTo)})
}

func (a *App) handleProxy(w http.ResponseWriter, r *http.Request) {
	session, err := a.requireSession(r)
	if err != nil {
		login := auth.BuildLoginURL(a.cfg.BaseURL, safeReturnURL(a.cfg, r))
		http.Redirect(w, r, login, http.StatusFound)
		return
	}
	if !a.isAllowed(session.Email) {
		writeError(w, http.StatusForbidden, "forbidden", "user is not allowed")
		return
	}

	route := proxy.MatchRoute(a.cfg.Routes, r.URL.Path)
	if route == nil {
		writeError(w, http.StatusNotFound, "route_not_found", "no upstream route matched")
		return
	}

	target := route.Upstream
	director := func(req *http.Request) {
		req.URL.Scheme = target.Scheme
		req.URL.Host = target.Host
		req.Host = target.Host
		if route.PathPrefix != "/" && strings.HasPrefix(req.URL.Path, route.PathPrefix) {
			req.URL.Path = strings.TrimPrefix(req.URL.Path, route.PathPrefix)
			if req.URL.Path == "" {
				req.URL.Path = "/"
			}
		}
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
		if claims != nil && claims.Name != "" {
			session.UserName = claims.Name
		}
	}
	return &session, nil
}

func (a *App) isAllowed(email string) bool {
	_, ok := a.cfg.AllowedEmails[strings.ToLower(email)]
	return ok
}

func safeReturnURL(cfg *config.Config, r *http.Request) string {
	u := *cfg.BaseURL
	u.Path = r.URL.Path
	u.RawQuery = r.URL.RawQuery
	return u.String()
}

func safeRedirectTarget(cfg *config.Config, candidate string) string {
	if candidate == "" {
		return "/"
	}
	u, err := url.Parse(candidate)
	if err != nil {
		return "/"
	}
	if u.IsAbs() {
		if !sameOrigin(cfg.BaseURL, u) {
			return "/"
		}
		return u.RequestURI()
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
