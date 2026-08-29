package app

import (
	"errors"
	"net/http"
	"strings"

	"fly-auth/internal/auth"
	"fly-auth/internal/registry"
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

// appAccess runs the checks every app-scoped route shares: a session, the
// {app} path value, and one permission predicate. On failure it has written
// the response and returns ok=false: an HTML page or login redirect when page
// is true, a bare status otherwise, since the JSON and websocket routes are
// opened by JavaScript that cannot follow a redirect to a login page.
func (a *App) appAccess(w http.ResponseWriter, r *http.Request, page bool, allow func(*registry.App, string) bool, denial string) (*auth.Session, *registry.App, bool) {
	reject := func(status int, message string) {
		switch {
		case !page:
			http.Error(w, strings.ToLower(message), status)
		case status == http.StatusUnauthorized:
			a.redirectToLogin(w, r)
		default:
			a.writeHTMLError(w, r, status, message)
		}
	}
	session, err := a.requireSession(r)
	if err != nil {
		reject(http.StatusUnauthorized, "Unauthorized.")
		return nil, nil, false
	}
	name := r.PathValue("app")
	entry, err := a.registry.Get(r.Context(), name)
	if err != nil {
		if errors.Is(err, registry.ErrNotFound) {
			reject(http.StatusNotFound, "App not found.")
		} else {
			a.logger.Error("registry get failed", "app", name, "err", err)
			reject(http.StatusBadGateway, "Unable to load app.")
		}
		return nil, nil, false
	}
	if !allow(entry, session.Email) {
		reject(http.StatusForbidden, denial)
		return nil, nil, false
	}
	return session, entry, true
}

// consoleAccess gates the console routes: the caller must hold TTY access on
// the app.
func (a *App) consoleAccess(w http.ResponseWriter, r *http.Request, page bool) (*auth.Session, *registry.App, bool) {
	return a.appAccess(w, r, page, a.canConsole, "Console access is required for this app.")
}

// keysAccess gates the per-app API key routes: a signed-in caller who may
// reach the app may manage their own keys for it.
func (a *App) keysAccess(w http.ResponseWriter, r *http.Request) (*auth.Session, *registry.App, bool) {
	return a.appAccess(w, r, true, a.canAccessApp, "You do not have access to this app.")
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
