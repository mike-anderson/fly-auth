package app

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
)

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
