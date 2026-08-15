package app

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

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
