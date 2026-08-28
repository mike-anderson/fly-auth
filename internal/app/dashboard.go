package app

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
)

// requireAdmin authenticates the request and requires the admin allowlist.
// On failure it writes the redirect/error page and returns ok=false.
func (a *App) requireAdmin(w http.ResponseWriter, r *http.Request) (*auth.Session, bool) {
	session, err := a.requireSession(r)
	if err != nil {
		a.redirectToLogin(w, r)
		return nil, false
	}
	if !a.isAdmin(session.Email) {
		a.writeHTMLError(w, r, http.StatusForbidden, "Admin access is required for this page.")
		return nil, false
	}
	return session, true
}

func (a *App) handleDashboard(w http.ResponseWriter, r *http.Request) {
	session, ok := a.requireAdmin(w, r)
	if !ok {
		return
	}
	apps, err := a.registry.List(r.Context())
	if err != nil {
		a.logger.Error("registry list failed", "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load apps.")
		return
	}
	a.render(w, r, "dashboard", http.StatusOK, a.dashboard(r, session, apps))
}

func (a *App) dashboard(r *http.Request, session *auth.Session, apps []registry.App) *dashboardView {
	return &dashboardView{
		Page:   a.page(r, session, "Sprite apps", "/dashboard"),
		Apps:   apps,
		Domain: a.cfg.SpriteDomain,
	}
}

func (a *App) handleAccount(w http.ResponseWriter, r *http.Request) {
	session, err := a.requireSession(r)
	if err != nil {
		a.redirectToLogin(w, r)
		return
	}
	view := &accountView{
		Page: a.page(r, session, "Account", "/account"),
		Name: session.UserName,
	}
	// The Neon auth SDK is fetched from esm.sh and talks to the auth service.
	view.ScriptSrc = []string{"https://esm.sh"}
	view.ConnectSrc = []string{a.cfg.AuthBaseURL.Scheme + "://" + a.cfg.AuthBaseURL.Host}
	a.render(w, r, "account", http.StatusOK, view)
}

func (a *App) handleAppNew(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		a.handleAppSave(w, r, false)
		return
	}
	session, ok := a.requireAdmin(w, r)
	if !ok {
		return
	}
	a.renderAppForm(w, r, session, "Add app", &registry.App{}, false, "")
}

func (a *App) handleAppEdit(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		a.handleAppSave(w, r, true)
		return
	}
	session, ok := a.requireAdmin(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	entry, err := a.registry.Get(r.Context(), name)
	if err != nil {
		if errors.Is(err, registry.ErrNotFound) {
			a.writeHTMLError(w, r, http.StatusNotFound, "App not found.")
			return
		}
		a.logger.Error("registry get failed", "app", name, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load app.")
		return
	}
	a.renderAppForm(w, r, session, "Edit app "+name, entry, true, "")
}

// renderAppForm draws the add/edit form. A validation message re-renders the
// submitted values with a 400.
func (a *App) renderAppForm(w http.ResponseWriter, r *http.Request, session *auth.Session, title string, entry *registry.App, editing bool, errMsg string) {
	status := http.StatusOK
	if errMsg != "" {
		status = http.StatusBadRequest
	}
	page := a.page(r, session, title, "/dashboard")
	// Editing an existing app gets the app itself as a crumb; adding one has
	// nothing to point at yet, so the trail stops at the action.
	page.Crumbs = []web.Crumb{{Label: "Apps", Href: "/dashboard", Icon: "apps"}}
	if editing && entry != nil && entry.Name != "" {
		page.Crumbs = append(page.Crumbs,
			web.Crumb{Label: entry.Name, Tile: initial(entry.Name)},
			web.Crumb{Label: "Edit", Icon: "edit"},
		)
	} else {
		page.Crumbs = append(page.Crumbs, web.Crumb{Label: "Add app", Icon: "plus"})
	}
	a.render(w, r, "app_form", status, &appFormView{
		Page:        page,
		App:         entry,
		Editing:     editing,
		OrgID:       a.cfg.SpriteOrgID,
		Error:       errMsg,
		Suggestions: a.knownEmails(r),
	})
}

// knownEmails is the sorted union of every app's allowlist, used only as
// autocomplete suggestions on the form. It is best effort: a registry hiccup
// costs the datalist, never the page.
func (a *App) knownEmails(r *http.Request) []string {
	apps, err := a.registry.List(r.Context())
	if err != nil {
		a.logger.Error("registry list failed", "err", err)
		return nil
	}
	seen := map[string]struct{}{}
	emails := []string{}
	for _, entry := range apps {
		for _, email := range entry.AllowedEmails {
			if _, ok := seen[email]; ok {
				continue
			}
			seen[email] = struct{}{}
			emails = append(emails, email)
		}
	}
	sort.Strings(emails)
	return emails
}

func (a *App) handleAppSave(w http.ResponseWriter, r *http.Request, editing bool) {
	session, ok := a.requireAdmin(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		a.writeHTMLError(w, r, http.StatusMethodNotAllowed, "POST is required.")
		return
	}
	if !a.csrfValid(r) {
		a.writeHTMLError(w, r, http.StatusForbidden, "Form token is invalid. Reload the page and try again.")
		return
	}
	if err := r.ParseForm(); err != nil {
		a.writeHTMLError(w, r, http.StatusBadRequest, "Unable to parse form.")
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
		ConsoleEmails: registry.NormalizeEmails(strings.Split(r.PostFormValue("console_emails"), ",")),
	}
	if (entry.UpstreamURL == "" || strings.Contains(entry.UpstreamURL, "<name>")) && a.cfg.SpriteOrgID != "" {
		entry.UpstreamURL = fmt.Sprintf("https://%s-%s.sprites.app", entry.Name, a.cfg.SpriteOrgID)
	}

	if err := registry.ValidateName(entry.Name); err != nil {
		a.renderAppForm(w, r, session, formTitle(editing, name), entry, editing, err.Error())
		return
	}
	if err := registry.ValidateUpstream(entry.UpstreamURL, config.IsSpriteUpstream); err != nil {
		a.renderAppForm(w, r, session, formTitle(editing, name), entry, editing, err.Error())
		return
	}
	if len(entry.AllowedEmails) == 0 {
		a.renderAppForm(w, r, session, formTitle(editing, name), entry, editing, "at least one allowed email is required")
		return
	}
	// Console access is a superset of app access, so it is validated against
	// the allowlist that was just accepted. An empty console list is fine.
	if err := registry.ValidateConsoleEmails(entry.ConsoleEmails, entry.AllowedEmails); err != nil {
		a.renderAppForm(w, r, session, formTitle(editing, name), entry, editing, err.Error())
		return
	}
	if err := a.registry.Upsert(r.Context(), entry); err != nil {
		a.logger.Error("registry upsert failed", "app", entry.Name, "err", err)
		a.renderAppForm(w, r, session, formTitle(editing, name), entry, editing, "unable to save app")
		return
	}
	http.Redirect(w, r, "/dashboard?ok=saved", http.StatusSeeOther)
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

// consoleApps returns the apps on which the caller may open a terminal:
// everything for an admin, otherwise the apps whose console list names them.
func (a *App) consoleApps(r *http.Request, email string) ([]registry.App, error) {
	apps, err := a.registry.List(r.Context())
	if err != nil {
		return nil, err
	}
	if a.isAdmin(email) {
		return apps, nil
	}
	permitted := []registry.App{}
	for _, entry := range apps {
		if entry.AllowsConsole(email) {
			permitted = append(permitted, entry)
		}
	}
	return permitted, nil
}

// canConsole reports whether the email may open a terminal on one app. It is
// deliberately separate from HTTP access: proxying never consults it.
func (a *App) canConsole(entry *registry.App, email string) bool {
	if a.isAdmin(email) {
		return true
	}
	return entry != nil && entry.AllowsConsole(email)
}

func (a *App) handleAPIKeys(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		a.handleAPIKeyCreate(w, r)
		return
	}
	session, err := a.requireSession(r)
	if err != nil {
		a.redirectToLogin(w, r)
		return
	}
	a.renderAPIKeys(w, r, session, "", "")
}

// apiKeys assembles the page's view. newKey is the one-time plaintext shown
// right after creation; it is never persisted or re-derivable.
func (a *App) apiKeys(r *http.Request, session *auth.Session, newKey, errMsg string) (*apiKeysView, error) {
	apps, err := a.permittedApps(r, session.Email)
	if err != nil {
		return nil, fmt.Errorf("list apps: %w", err)
	}
	keys, err := a.keys.ListForUser(r.Context(), strings.ToLower(session.Email))
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	return &apiKeysView{
		Page:   a.page(r, session, "API keys", "/account/keys"),
		Apps:   apps,
		Keys:   keys,
		NewKey: newKey,
		Error:  errMsg,
	}, nil
}

func (a *App) renderAPIKeys(w http.ResponseWriter, r *http.Request, session *auth.Session, newKey, errMsg string) {
	view, err := a.apiKeys(r, session, newKey, errMsg)
	if err != nil {
		a.logger.Error("load api keys page", "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load API keys.")
		return
	}
	status := http.StatusOK
	if errMsg != "" {
		status = http.StatusBadRequest
	}
	a.render(w, r, "api_keys", status, view)
}

func (a *App) handleAPIKeyCreate(w http.ResponseWriter, r *http.Request) {
	session, err := a.requireSession(r)
	if err != nil {
		a.redirectToLogin(w, r)
		return
	}
	if !a.csrfValid(r) {
		a.writeHTMLError(w, r, http.StatusForbidden, "Form token is invalid. Reload the page and try again.")
		return
	}
	if err := r.ParseForm(); err != nil {
		a.writeHTMLError(w, r, http.StatusBadRequest, "Unable to parse form.")
		return
	}

	appName := strings.ToLower(strings.TrimSpace(r.PostFormValue("app")))
	// Never trust the submitted app name: re-check the grant server-side.
	permitted, err := a.permittedApps(r, session.Email)
	if err != nil {
		a.logger.Error("registry list failed", "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load apps.")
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
		a.renderAPIKeys(w, r, session, "", "you do not have access to that app")
		return
	}

	expiresAt, err := parseExpiry(r.PostFormValue("expires_in_days"))
	if err != nil {
		a.renderAPIKeys(w, r, session, "", err.Error())
		return
	}

	label := strings.TrimSpace(r.PostFormValue("label"))
	if len(label) > 100 {
		label = label[:100]
	}
	key, plaintext, err := apikey.Generate(appName, session.Email, session.UserID, session.UserName, label, expiresAt)
	if err != nil {
		a.logger.Error("api key generation failed", "err", err)
		a.renderAPIKeys(w, r, session, "", "unable to create key")
		return
	}
	if err := a.keys.Create(r.Context(), key); err != nil {
		a.logger.Error("api key create failed", "key_id", key.ID, "err", err)
		a.renderAPIKeys(w, r, session, "", "unable to create key")
		return
	}
	a.logger.Info("api key created", "key_id", key.ID, "app", appName, "user", session.Email)
	// Deliberately not a redirect: this render is the only moment the secret
	// exists, so it has to be shown now.
	a.renderAPIKeys(w, r, session, plaintext, "")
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
		a.redirectToLogin(w, r)
		return
	}
	if !a.csrfValid(r) {
		a.writeHTMLError(w, r, http.StatusForbidden, "Form token is invalid. Reload the page and try again.")
		return
	}
	id := r.PathValue("id")
	key, err := a.keys.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, apikey.ErrNotFound) {
			a.writeHTMLError(w, r, http.StatusNotFound, "API key not found.")
			return
		}
		a.logger.Error("api key lookup failed", "key_id", id, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load API key.")
		return
	}
	// Report someone else's key as missing so ids are not enumerable.
	if !strings.EqualFold(key.UserEmail, session.Email) && !a.isAdmin(session.Email) {
		a.writeHTMLError(w, r, http.StatusNotFound, "API key not found.")
		return
	}
	if err := a.keys.Delete(r.Context(), id); err != nil && !errors.Is(err, apikey.ErrNotFound) {
		a.logger.Error("api key delete failed", "key_id", id, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to revoke API key.")
		return
	}
	a.logger.Info("api key revoked", "key_id", id, "by", session.Email)
	if web.IsHTMX(r) {
		view, err := a.apiKeys(r, session, "", "")
		if err != nil {
			a.logger.Error("load api keys page", "err", err)
			a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load API keys.")
			return
		}
		a.fragment(w, r, "api_keys", "keys", http.StatusOK, view)
		return
	}
	http.Redirect(w, r, "/account/keys?ok=revoked", http.StatusSeeOther)
}

func (a *App) handleAppDelete(w http.ResponseWriter, r *http.Request) {
	session, ok := a.requireAdmin(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		a.writeHTMLError(w, r, http.StatusMethodNotAllowed, "POST is required.")
		return
	}
	if !a.csrfValid(r) {
		a.writeHTMLError(w, r, http.StatusForbidden, "Form token is invalid. Reload the page and try again.")
		return
	}
	name := r.PathValue("name")
	if err := a.registry.Delete(r.Context(), name); err != nil && !errors.Is(err, registry.ErrNotFound) {
		a.logger.Error("registry delete failed", "app", name, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to delete app.")
		return
	}
	if web.IsHTMX(r) {
		apps, err := a.registry.List(r.Context())
		if err != nil {
			a.logger.Error("registry list failed", "err", err)
			a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load apps.")
			return
		}
		a.fragment(w, r, "dashboard", "apps", http.StatusOK, a.dashboard(r, session, apps))
		return
	}
	http.Redirect(w, r, "/dashboard?ok=deleted", http.StatusSeeOther)
}
