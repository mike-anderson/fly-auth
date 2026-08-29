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

// requireAdminPost authenticates a form submission that changes the registry:
// an admin session plus a valid CSRF token.
func (a *App) requireAdminPost(w http.ResponseWriter, r *http.Request) (*auth.Session, bool) {
	session, ok := a.requireAdmin(w, r)
	return session, ok && a.checkCSRF(w, r)
}

func (a *App) checkCSRF(w http.ResponseWriter, r *http.Request) bool {
	if a.csrfValid(r) {
		return true
	}
	a.writeHTMLError(w, r, http.StatusForbidden, "Form token is invalid. Reload the page and try again.")
	return false
}

func (a *App) handleDashboard(w http.ResponseWriter, r *http.Request) {
	session, err := a.requireSession(r)
	if err != nil {
		a.redirectToLogin(w, r)
		return
	}
	apps, err := a.permittedApps(r, session.Email)
	if err != nil {
		a.logger.Error("registry list failed", "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load apps.")
		return
	}
	a.render(w, r, "dashboard", http.StatusOK, a.dashboard(r, session, apps))
}

func (a *App) dashboard(r *http.Request, session *auth.Session, apps []registry.App) *dashboardView {
	rows := make([]appRow, 0, len(apps))
	for _, entry := range apps {
		rows = append(rows, appRow{App: entry, CanConsole: a.canConsole(&entry, session.Email)})
	}
	return &dashboardView{
		Page:   a.page(r, session, "Sprite apps"),
		Apps:   rows,
		Domain: a.cfg.SpriteDomain,
	}
}

func (a *App) handleAccount(w http.ResponseWriter, r *http.Request) {
	session, err := a.requireSession(r)
	if err != nil {
		a.redirectToLogin(w, r)
		return
	}
	page := a.page(r, session, "Account")
	// The Neon auth SDK is fetched from esm.sh and talks to the auth service.
	page.ScriptSrc = []string{"https://esm.sh"}
	page.ConnectSrc = []string{a.cfg.AuthBaseURL.Scheme + "://" + a.cfg.AuthBaseURL.Host}
	a.render(w, r, "account", http.StatusOK, &accountView{Page: page, Name: session.UserName})
}

func (a *App) handleAppNew(w http.ResponseWriter, r *http.Request) {
	session, ok := a.requireAdmin(w, r)
	if !ok {
		return
	}
	a.renderAppForm(w, r, session, &registry.App{}, false, "")
}

func (a *App) handleAppEdit(w http.ResponseWriter, r *http.Request) {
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
	a.renderAppForm(w, r, session, entry, true, "")
}

func (a *App) handleAppCreate(w http.ResponseWriter, r *http.Request) { a.handleAppSave(w, r, false) }
func (a *App) handleAppUpdate(w http.ResponseWriter, r *http.Request) { a.handleAppSave(w, r, true) }

func (a *App) handleAppSave(w http.ResponseWriter, r *http.Request, editing bool) {
	session, ok := a.requireAdminPost(w, r)
	if !ok {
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
	if err := validateApp(entry); err != nil {
		a.renderAppForm(w, r, session, entry, editing, err.Error())
		return
	}
	if err := a.registry.Upsert(r.Context(), entry); err != nil {
		a.logger.Error("registry upsert failed", "app", entry.Name, "err", err)
		a.renderAppForm(w, r, session, entry, editing, "unable to save app")
		return
	}
	http.Redirect(w, r, "/dashboard?ok=saved", http.StatusSeeOther)
}

func validateApp(entry *registry.App) error {
	if err := registry.ValidateName(entry.Name); err != nil {
		return err
	}
	if err := registry.ValidateUpstream(entry.UpstreamURL, config.IsSpriteUpstream); err != nil {
		return err
	}
	if len(entry.AllowedEmails) == 0 {
		return errors.New("at least one allowed email is required")
	}
	return registry.ValidateConsoleEmails(entry.ConsoleEmails, entry.AllowedEmails)
}

// renderAppForm draws the add/edit form. A validation message re-renders the
// submitted values with a 400.
func (a *App) renderAppForm(w http.ResponseWriter, r *http.Request, session *auth.Session, entry *registry.App, editing bool, errMsg string) {
	status := http.StatusOK
	if errMsg != "" {
		status = http.StatusBadRequest
	}
	title := "Add app"
	last := web.Crumb{Label: "Add app", Icon: "plus"}
	crumbs := []web.Crumb{{Label: "Apps", Href: "/dashboard", Icon: "apps"}}
	if editing && entry.Name != "" {
		title = "Edit app " + entry.Name
		// Unlinked here: appCrumb points at this very page.
		crumbs = append(crumbs, web.Crumb{Label: entry.Name, Tile: initial(entry.Name)})
		last = web.Crumb{Label: "Edit", Icon: "edit"}
	}
	page := a.page(r, session, title)
	page.Crumbs = append(crumbs, last)
	a.render(w, r, "app_form", status, &appFormView{
		Page:        page,
		App:         entry,
		Editing:     editing,
		OrgID:       a.cfg.SpriteOrgID,
		Error:       errMsg,
		Suggestions: a.knownEmails(r),
	})
}

// knownEmails is the sorted union of every app's allowlist. It is best effort:
// a registry failure costs the form's suggestions, never the page.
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

func (a *App) handleAppDelete(w http.ResponseWriter, r *http.Request) {
	_, ok := a.requireAdminPost(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if err := a.registry.Delete(r.Context(), name); err != nil && !errors.Is(err, registry.ErrNotFound) {
		a.logger.Error("registry delete failed", "app", name, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to delete app.")
		return
	}
	http.Redirect(w, r, "/dashboard?ok=deleted", http.StatusSeeOther)
}

// permittedApps returns the apps the caller may see: everything for an admin,
// otherwise the apps whose allowlist contains their email.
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
		if a.canAccessApp(&entry, email) {
			permitted = append(permitted, entry)
		}
	}
	return permitted, nil
}

// canAccessApp reports whether the email may reach one app over HTTP, and so
// may see it listed and mint keys for it.
func (a *App) canAccessApp(entry *registry.App, email string) bool {
	if a.isAdmin(email) {
		return true
	}
	return entry != nil && entry.Allows(email)
}

// canConsole reports whether the email may open a terminal on one app. It is
// separate from HTTP access: proxying never consults it.
func (a *App) canConsole(entry *registry.App, email string) bool {
	if a.isAdmin(email) {
		return true
	}
	if entry == nil {
		return false
	}
	// Both lists are required: a terminal must never outrank the allowlist,
	// whatever a row written outside the form says.
	return entry.Allows(email) && entry.AllowsConsole(email)
}

func (a *App) handleAPIKeys(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.keysAccess(w, r)
	if !ok {
		return
	}
	a.renderAPIKeys(w, r, session, entry, "", "")
}

// keysAccess gates the per-app API key routes: a signed-in caller who may
// reach the app may manage their own keys for it.
func (a *App) keysAccess(w http.ResponseWriter, r *http.Request) (*auth.Session, *registry.App, bool) {
	return a.appAccess(w, r, true, a.canAccessApp, "You do not have access to this app.")
}

// apiKeys assembles the page's view: the caller's own keys for this one app.
// newKey is the one-time plaintext shown right after creation; it is never
// persisted or re-derivable.
func (a *App) apiKeys(r *http.Request, session *auth.Session, entry *registry.App, newKey, errMsg string) (*apiKeysView, error) {
	all, err := a.keys.ListForUser(r.Context(), strings.ToLower(session.Email))
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	keys := []apikey.Key{}
	for _, key := range all {
		if key.AppName == entry.Name {
			keys = append(keys, key)
		}
	}
	return &apiKeysView{
		Page:   a.keysPage(r, session, entry),
		App:    entry,
		Keys:   keys,
		NewKey: newKey,
		Error:  errMsg,
	}, nil
}

func (a *App) keysPage(r *http.Request, session *auth.Session, entry *registry.App) web.Page {
	page := a.page(r, session, "API keys — "+entry.Name)
	page.Crumbs = []web.Crumb{
		{Label: "Apps", Href: "/dashboard", Icon: "apps"},
		a.appCrumb(session, entry),
		{Label: "API keys", Icon: "key"},
	}
	return page
}

func (a *App) renderAPIKeys(w http.ResponseWriter, r *http.Request, session *auth.Session, entry *registry.App, newKey, errMsg string) {
	view, err := a.apiKeys(r, session, entry, newKey, errMsg)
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
	session, entry, ok := a.keysAccess(w, r)
	if !ok || !a.checkCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		a.writeHTMLError(w, r, http.StatusBadRequest, "Unable to parse form.")
		return
	}

	expiresAt, err := parseExpiry(r.PostFormValue("expires_in_days"))
	if err != nil {
		a.renderAPIKeys(w, r, session, entry, "", err.Error())
		return
	}
	label := strings.TrimSpace(r.PostFormValue("label"))
	if len(label) > 100 {
		label = label[:100]
	}
	key, plaintext, err := apikey.Generate(entry.Name, session.Email, session.UserID, session.UserName, label, expiresAt)
	if err != nil {
		a.logger.Error("api key generation failed", "err", err)
		a.renderAPIKeys(w, r, session, entry, "", "unable to create key")
		return
	}
	if err := a.keys.Create(r.Context(), key); err != nil {
		a.logger.Error("api key create failed", "key_id", key.ID, "err", err)
		a.renderAPIKeys(w, r, session, entry, "", "unable to create key")
		return
	}
	a.logger.Info("api key created", "key_id", key.ID, "app", entry.Name, "user", session.Email)
	// Not a redirect: this render is the only moment the secret exists.
	a.renderAPIKeys(w, r, session, entry, plaintext, "")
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
	session, entry, ok := a.keysAccess(w, r)
	if !ok || !a.checkCSRF(w, r) {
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
	http.Redirect(w, r, "/keys/"+entry.Name+"?ok=revoked", http.StatusSeeOther)
}
