package app

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/registry"
)

// requireAdmin authenticates the request and requires the admin allowlist.
// On failure it writes the redirect/error and returns ok=false.
func (a *App) requireAdmin(w http.ResponseWriter, r *http.Request) (string, bool) {
	session, err := a.requireSession(r)
	if err != nil {
		login := auth.BuildLoginURL(a.cfg.BaseURL, absoluteRequestURL(a.cfg, r))
		http.Redirect(w, r, login, http.StatusFound)
		return "", false
	}
	if !a.isAdmin(session.Email) {
		writeError(w, http.StatusForbidden, "forbidden", "admin access required")
		return "", false
	}
	return session.Email, true
}

func (a *App) handleDashboard(w http.ResponseWriter, r *http.Request) {
	email, ok := a.requireAdmin(w, r)
	if !ok {
		return
	}
	apps, err := a.registry.List(r.Context())
	if err != nil {
		a.logger.Error("registry list failed", "err", err)
		writeError(w, http.StatusBadGateway, "registry_error", "unable to load apps")
		return
	}
	cookie, err := r.Cookie(a.cfg.SessionCookieName)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "session cookie missing")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if err := pageTemplates.ExecuteTemplate(w, "dashboard", map[string]any{
		"Email":  email,
		"Apps":   apps,
		"Domain": a.cfg.SpriteDomain,
		"CSRF":   a.csrfToken(cookie.Value),
	}); err != nil {
		a.logger.Error("render dashboard", "err", err)
	}
}

func (a *App) handleAccount(w http.ResponseWriter, r *http.Request) {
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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if err := pageTemplates.ExecuteTemplate(w, "account", map[string]any{
		"Email": session.Email,
		"Phone": "",
	}); err != nil {
		a.logger.Error("render account page", "err", err)
	}
}

func (a *App) handleAppNew(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		a.handleAppSave(w, r, false)
		return
	}
	if _, ok := a.requireAdmin(w, r); !ok {
		return
	}
	a.renderAppForm(w, r, "Add app", &registry.App{}, false, "")
}

func (a *App) handleAppEdit(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		a.handleAppSave(w, r, true)
		return
	}
	if _, ok := a.requireAdmin(w, r); !ok {
		return
	}
	name := r.PathValue("name")
	entry, err := a.registry.Get(r.Context(), name)
	if err != nil {
		if errors.Is(err, registry.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "app not found")
			return
		}
		a.logger.Error("registry get failed", "app", name, "err", err)
		writeError(w, http.StatusBadGateway, "registry_error", "unable to load app")
		return
	}
	a.renderAppForm(w, r, "Edit app "+name, entry, true, "")
}

func (a *App) renderAppForm(w http.ResponseWriter, r *http.Request, title string, entry *registry.App, editing bool, errMsg string) {
	cookie, err := r.Cookie(a.cfg.SessionCookieName)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "session cookie missing")
		return
	}
	if errMsg != "" {
		w.WriteHeader(http.StatusBadRequest)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if err := pageTemplates.ExecuteTemplate(w, "appForm", map[string]any{
		"Title":   title,
		"App":     entry,
		"Editing": editing,
		"Error":   errMsg,
		"OrgID":   a.cfg.SpriteOrgID,
		"CSRF":    a.csrfToken(cookie.Value),
	}); err != nil {
		a.logger.Error("render app form", "err", err)
	}
}

func (a *App) handleAppSave(w http.ResponseWriter, r *http.Request, editing bool) {
	if _, ok := a.requireAdmin(w, r); !ok {
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST is required")
		return
	}
	if !a.csrfValid(r) {
		writeError(w, http.StatusForbidden, "invalid_csrf", "form token is invalid")
		return
	}
	if err := r.ParseForm(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_form", "unable to parse form")
		return
	}

	name := strings.ToLower(strings.TrimSpace(r.PostFormValue("name")))
	if editing {
		name = r.PathValue("name")
	}
	entry := &registry.App{
		Name:          name,
		UpstreamURL:   strings.TrimSpace(r.PostFormValue("upstream_url")),
		AllowedEmails: registry.NormalizeEmails(strings.Split(r.PostFormValue("allowed_emails"), ",")),
	}
	if (entry.UpstreamURL == "" || strings.Contains(entry.UpstreamURL, "<name>")) && a.cfg.SpriteOrgID != "" {
		entry.UpstreamURL = fmt.Sprintf("https://%s-%s.sprites.app", entry.Name, a.cfg.SpriteOrgID)
	}

	if err := registry.ValidateName(entry.Name); err != nil {
		a.renderAppForm(w, r, formTitle(editing, name), entry, editing, err.Error())
		return
	}
	if err := registry.ValidateUpstream(entry.UpstreamURL, config.IsSpriteUpstream); err != nil {
		a.renderAppForm(w, r, formTitle(editing, name), entry, editing, err.Error())
		return
	}
	if len(entry.AllowedEmails) == 0 {
		a.renderAppForm(w, r, formTitle(editing, name), entry, editing, "at least one allowed email is required")
		return
	}
	if err := a.registry.Upsert(r.Context(), entry); err != nil {
		a.logger.Error("registry upsert failed", "app", entry.Name, "err", err)
		a.renderAppForm(w, r, formTitle(editing, name), entry, editing, "unable to save app")
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func formTitle(editing bool, name string) string {
	if editing {
		return "Edit app " + name
	}
	return "Add app"
}

// permittedApps returns the apps the caller may mint keys for: everything for
// an admin, otherwise the apps whose allowlist contains their email.
func (a *App) permittedApps(r *http.Request, email string) ([]registry.App, error) {
	apps, err := a.registry.List(r.Context())
	if err != nil {
		return nil, err
	}
	if a.isAdmin(email) {
		return apps, nil
	}
	permitted := []registry.App{}
	for _, entry := range apps {
		if entry.Allows(email) {
			permitted = append(permitted, entry)
		}
	}
	return permitted, nil
}

func (a *App) handleAPIKeys(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		a.handleAPIKeyCreate(w, r)
		return
	}
	session, err := a.requireSession(r)
	if err != nil {
		login := auth.BuildLoginURL(a.cfg.BaseURL, absoluteRequestURL(a.cfg, r))
		http.Redirect(w, r, login, http.StatusFound)
		return
	}
	a.renderAPIKeys(w, r, session.Email, "", "")
}

// renderAPIKeys draws the page. newKey is the one-time plaintext shown right
// after creation; it is never persisted or re-derivable.
func (a *App) renderAPIKeys(w http.ResponseWriter, r *http.Request, email, newKey, errMsg string) {
	cookie, err := r.Cookie(a.cfg.SessionCookieName)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "session cookie missing")
		return
	}
	apps, err := a.permittedApps(r, email)
	if err != nil {
		a.logger.Error("registry list failed", "err", err)
		writeError(w, http.StatusBadGateway, "registry_error", "unable to load apps")
		return
	}
	keys, err := a.keys.ListForUser(r.Context(), strings.ToLower(email))
	if err != nil {
		a.logger.Error("api key list failed", "err", err)
		writeError(w, http.StatusBadGateway, "api_key_error", "unable to load API keys")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if errMsg != "" {
		w.WriteHeader(http.StatusBadRequest)
	}
	if err := pageTemplates.ExecuteTemplate(w, "apiKeys", map[string]any{
		"Email":  email,
		"Apps":   apps,
		"Keys":   keys,
		"NewKey": newKey,
		"Error":  errMsg,
		"CSRF":   a.csrfToken(cookie.Value),
	}); err != nil {
		a.logger.Error("render api keys page", "err", err)
	}
}

func (a *App) handleAPIKeyCreate(w http.ResponseWriter, r *http.Request) {
	session, err := a.requireSession(r)
	if err != nil {
		login := auth.BuildLoginURL(a.cfg.BaseURL, absoluteRequestURL(a.cfg, r))
		http.Redirect(w, r, login, http.StatusFound)
		return
	}
	if !a.csrfValid(r) {
		writeError(w, http.StatusForbidden, "invalid_csrf", "form token is invalid")
		return
	}
	if err := r.ParseForm(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_form", "unable to parse form")
		return
	}

	appName := strings.ToLower(strings.TrimSpace(r.PostFormValue("app")))
	// Never trust the submitted app name: re-check the grant server-side.
	permitted, err := a.permittedApps(r, session.Email)
	if err != nil {
		a.logger.Error("registry list failed", "err", err)
		writeError(w, http.StatusBadGateway, "registry_error", "unable to load apps")
		return
	}
	allowed := false
	for _, entry := range permitted {
		if entry.Name == appName {
			allowed = true
			break
		}
	}
	if !allowed {
		a.renderAPIKeys(w, r, session.Email, "", "you do not have access to that app")
		return
	}

	expiresAt, err := parseExpiry(r.PostFormValue("expires_in_days"))
	if err != nil {
		a.renderAPIKeys(w, r, session.Email, "", err.Error())
		return
	}

	label := strings.TrimSpace(r.PostFormValue("label"))
	if len(label) > 100 {
		label = label[:100]
	}
	key, plaintext, err := apikey.Generate(appName, session.Email, session.UserID, session.UserName, label, expiresAt)
	if err != nil {
		a.logger.Error("api key generation failed", "err", err)
		a.renderAPIKeys(w, r, session.Email, "", "unable to create key")
		return
	}
	if err := a.keys.Create(r.Context(), key); err != nil {
		a.logger.Error("api key create failed", "key_id", key.ID, "err", err)
		a.renderAPIKeys(w, r, session.Email, "", "unable to create key")
		return
	}
	a.logger.Info("api key created", "key_id", key.ID, "app", appName, "user", session.Email)
	// Deliberately not a redirect: this render is the only moment the secret
	// exists, so it has to be shown now.
	a.renderAPIKeys(w, r, session.Email, plaintext, "")
}

func parseExpiry(value string) (*time.Time, error) {
	days, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || days < 0 || days > 3650 {
		return nil, errors.New("invalid expiry")
	}
	if days == 0 {
		return nil, nil
	}
	expiry := time.Now().AddDate(0, 0, days)
	return &expiry, nil
}

func (a *App) handleAPIKeyRevoke(w http.ResponseWriter, r *http.Request) {
	session, err := a.requireSession(r)
	if err != nil {
		login := auth.BuildLoginURL(a.cfg.BaseURL, absoluteRequestURL(a.cfg, r))
		http.Redirect(w, r, login, http.StatusFound)
		return
	}
	if !a.csrfValid(r) {
		writeError(w, http.StatusForbidden, "invalid_csrf", "form token is invalid")
		return
	}
	id := r.PathValue("id")
	key, err := a.keys.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, apikey.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "API key not found")
			return
		}
		a.logger.Error("api key lookup failed", "key_id", id, "err", err)
		writeError(w, http.StatusBadGateway, "api_key_error", "unable to load API key")
		return
	}
	// Report someone else's key as missing so ids are not enumerable.
	if !strings.EqualFold(key.UserEmail, session.Email) && !a.isAdmin(session.Email) {
		writeError(w, http.StatusNotFound, "not_found", "API key not found")
		return
	}
	if err := a.keys.Delete(r.Context(), id); err != nil && !errors.Is(err, apikey.ErrNotFound) {
		a.logger.Error("api key delete failed", "key_id", id, "err", err)
		writeError(w, http.StatusBadGateway, "api_key_error", "unable to revoke API key")
		return
	}
	a.logger.Info("api key revoked", "key_id", id, "by", session.Email)
	http.Redirect(w, r, "/account/keys", http.StatusSeeOther)
}

func (a *App) handleAppDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.requireAdmin(w, r); !ok {
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST is required")
		return
	}
	if !a.csrfValid(r) {
		writeError(w, http.StatusForbidden, "invalid_csrf", "form token is invalid")
		return
	}
	name := r.PathValue("name")
	if err := a.registry.Delete(r.Context(), name); err != nil && !errors.Is(err, registry.ErrNotFound) {
		a.logger.Error("registry delete failed", "app", name, "err", err)
		writeError(w, http.StatusBadGateway, "registry_error", "unable to delete app")
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}
