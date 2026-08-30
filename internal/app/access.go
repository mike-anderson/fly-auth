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

// spriteAccess runs the checks every sprite-scoped route shares: a session, the
// {sprite} path value, and the named function's permission predicate. On failure
// it has written the response and returns ok=false: an HTML page or login
// redirect when page is true, a bare status otherwise, since the JSON and
// websocket routes are opened by JavaScript that cannot follow a redirect to a
// login page.
func (a *App) spriteAccess(w http.ResponseWriter, r *http.Request, page bool, key string) (*auth.Session, *registry.Sprite, bool) {
	fn := lookupFunc(key)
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
	name := r.PathValue("sprite")
	entry, err := a.registry.Get(r.Context(), name)
	if err != nil {
		if errors.Is(err, registry.ErrNotFound) {
			reject(http.StatusNotFound, "Sprite not found.")
		} else {
			a.logger.Error("registry get failed", "sprite", name, "err", err)
			reject(http.StatusBadGateway, "Unable to load sprite.")
		}
		return nil, nil, false
	}
	if !fn.Allow(a, entry, session.Email) {
		// The switcher offers combinations the caller does not hold, so a
		// denial here is an ordinary destination rather than an accident: give
		// it a page that still carries the switchers. Only for a caller who may
		// see the sprite, though — naming it to anyone else would confirm it
		// exists.
		if page && a.canAccessSprite(entry, session.Email) {
			a.writeDenied(w, r, session, entry, key)
		} else {
			reject(http.StatusForbidden, fn.Denial)
		}
		return nil, nil, false
	}
	return session, entry, true
}

// consoleAccess gates the console routes: the caller must hold TTY access on
// the sprite.
func (a *App) consoleAccess(w http.ResponseWriter, r *http.Request, page bool) (*auth.Session, *registry.Sprite, bool) {
	return a.spriteAccess(w, r, page, "console")
}

// filesAccess gates the file explorer routes: the caller must hold file
// access on the sprite.
func (a *App) filesAccess(w http.ResponseWriter, r *http.Request, page bool) (*auth.Session, *registry.Sprite, bool) {
	return a.spriteAccess(w, r, page, "files")
}

// keysAccess gates the per-sprite API key routes: a signed-in caller who may
// reach the sprite may manage their own keys for it.
func (a *App) keysAccess(w http.ResponseWriter, r *http.Request) (*auth.Session, *registry.Sprite, bool) {
	return a.spriteAccess(w, r, true, "keys")
}

// permittedSprites returns the sprites the caller may see: everything for an
// admin, otherwise the sprites whose allowlist contains their email.
func (a *App) permittedSprites(r *http.Request, email string) ([]registry.Sprite, error) {
	sprites, err := a.registry.List(r.Context())
	if err != nil {
		return nil, err
	}
	if a.isAdmin(email) {
		return sprites, nil
	}
	permitted := []registry.Sprite{}
	for _, entry := range sprites {
		if a.canAccessSprite(&entry, email) {
			permitted = append(permitted, entry)
		}
	}
	return permitted, nil
}

// canAccessSprite reports whether the email may reach one sprite over HTTP, and so
// may see it listed and mint keys for it.
func (a *App) canAccessSprite(entry *registry.Sprite, email string) bool {
	if a.isAdmin(email) {
		return true
	}
	return entry != nil && entry.Allows(email)
}

// canConsole reports whether the email may open a terminal on one sprite. It is
// separate from HTTP access: proxying never consults it.
func (a *App) canConsole(entry *registry.Sprite, email string) bool {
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

// canFiles reports whether the email may browse one sprite's files. It is
// separate from HTTP access: proxying never consults it.
func (a *App) canFiles(entry *registry.Sprite, email string) bool {
	if a.isAdmin(email) {
		return true
	}
	if entry == nil {
		return false
	}
	return entry.Allows(email) && entry.AllowsFiles(email)
}
