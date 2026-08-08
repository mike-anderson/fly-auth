package app

import (
	"context"
	"encoding/json"
	"errors"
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

func New(cfg *config.Config, verifier auth.Verifier) http.Handler {
	app := &App{
		cfg:      cfg,
		verifier: verifier,
		logger:   slog.Default(),
	}
	mux := http.NewServeMux()
	mux.HandleFunc(cfg.HealthPath, app.handleHealth)
	mux.HandleFunc("/auth/callback", app.handleCallback)
	mux.HandleFunc("/auth/logout", app.handleLogout)
	mux.HandleFunc("/", app.handleProxy)
	return mux
}

func (a *App) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleLogout(w http.ResponseWriter, _ *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     a.cfg.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   a.cfg.SessionCookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
	w.WriteHeader(http.StatusFound)
	w.Header().Set("Location", "/")
}

func (a *App) handleCallback(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("access_token")
	if token == "" {
		writeError(w, http.StatusBadRequest, "missing_access_token", "access_token query parameter is required")
		return
	}
	claims, err := a.verifier.VerifyAccessToken(r.Context(), token)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid_token", "unable to verify access token")
		return
	}
	session := auth.Session{
		AccessToken: token,
		Email:       claims.Email,
		UserID:      claims.Subject,
		UserName:    claims.Name,
		ExpiresAt:   expiresAtOrDefault(claims.ExpiresAt),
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
		MaxAge:   int(a.cfg.SessionTTL.Seconds()),
	})
	http.Redirect(w, r, safeRedirectTarget(a.cfg, r.URL.Query().Get("return_to")), http.StatusFound)
}

func (a *App) handleProxy(w http.ResponseWriter, r *http.Request) {
	session, err := a.requireSession(r)
	if err != nil {
		login := auth.BuildLoginURL(a.cfg.AuthBaseURL, safeReturnURL(a.cfg, r))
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
			http.CanonicalHeaderKey(a.cfg.HeaderUserEmail),
			http.CanonicalHeaderKey(a.cfg.HeaderUserID),
			http.CanonicalHeaderKey(a.cfg.HeaderUserName),
			"X-Forwarded-User",
			"X-Auth-Request-User",
			"X-Auth-Request-Email",
		}
		proxy.StripSpoofableIdentityHeaders(req.Header, protected)
		req.Header.Set(a.cfg.HeaderUserEmail, session.Email)
		req.Header.Set(a.cfg.HeaderUserID, session.UserID)
		req.Header.Set(a.cfg.HeaderUserName, session.UserName)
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
		claims, err := a.verifier.VerifyAccessToken(context.Background(), session.AccessToken)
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
	if len(a.cfg.AllowedEmails) == 0 {
		return true
	}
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
	if strings.HasPrefix(candidate, "//") || !strings.HasPrefix(candidate, "/") {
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
