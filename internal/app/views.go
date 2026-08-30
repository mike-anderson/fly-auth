package app

import (
	"net/http"
	"strings"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
)

// views is parsed once at process start, so a broken template is a startup
// panic rather than a request-time surprise.
var views = must(web.Load(web.Assets))

// spriteRow is one dashboard row: the sprite plus what this viewer may do with it.
type spriteRow struct {
	registry.Sprite
	CanConsole bool
	CanFiles   bool
}

type dashboardView struct {
	web.Page
	Sprites []spriteRow
	Domain  string
}

type spriteFormView struct {
	web.Page
	Sprite  *registry.Sprite
	Editing bool
	OrgID   string
	// Suggestions feeds the form's <datalist> with every email already allowed
	// on some sprite.
	Suggestions []string
}

type accountView struct {
	web.Page
	Name string
}

type apiKeysView struct {
	web.Page
	Sprite *registry.Sprite
	Keys   []apikey.Key
	NewKey string
}

// consoleView drives the terminal page.
type consoleView struct {
	web.Page
	Sprite *registry.Sprite
	// SessionsJSON is the session list as a JSON array, embedded so the tab
	// strip renders without a first round trip. It lands in an HTML attribute,
	// where html/template escapes a plain string correctly.
	SessionsJSON string
}

// filesView drives the file explorer page.
type filesView struct {
	web.Page
	Sprite *registry.Sprite
	// Path is the directory shown first.
	Path string
	// ListingJSON is the first directory listing as JSON, embedded so the
	// table renders without a round trip.
	ListingJSON string
}

type errorView struct {
	web.Page
	Status  int
	Message string
}

// flashCodes maps the only query-parameter codes a redirect may carry, so
// nothing user-controlled is ever reflected.
var flashCodes = map[string]web.Flash{
	"saved":   {Kind: "success", Text: "Sprite saved."},
	"deleted": {Kind: "success", Text: "Sprite deleted."},
	"revoked": {Kind: "success", Text: "API key revoked."},
}

// spriteCrumb is the lettered tile step in a sprite-scoped trail. Only an admin
// can act on a sprite, so only an admin gets it as a link to the edit form; for
// everyone else it is plain text.
func (a *App) spriteCrumb(session *auth.Session, entry *registry.Sprite) web.Crumb {
	crumb := web.Crumb{Label: entry.Name, Tile: initial(entry.Name)}
	if session != nil && a.isAdmin(session.Email) {
		crumb.Href = "/dashboard/sprites/" + entry.Name + "/edit"
	}
	return crumb
}

// initial is the single character a sprite tile shows.
func initial(name string) string {
	for _, r := range name {
		return strings.ToUpper(string(r))
	}
	return ""
}

func flashFrom(r *http.Request) *web.Flash {
	flash, ok := flashCodes[r.URL.Query().Get("ok")]
	if !ok {
		return nil
	}
	return &flash
}

// page fills in everything the layout needs: identity, CSRF token, and any
// flash carried by the redirect that landed here.
func (a *App) page(r *http.Request, session *auth.Session, title string) web.Page {
	p := web.Page{Title: title, Flash: flashFrom(r)}
	if session != nil {
		p.Email = session.Email
		p.IsAdmin = a.isAdmin(session.Email)
	}
	if cookie, err := r.Cookie(a.cfg.SessionCookieName); err == nil {
		p.CSRF = a.csrfToken(cookie.Value)
	}
	return p
}

func (a *App) render(w http.ResponseWriter, r *http.Request, page string, status int, view web.View) {
	if err := a.views.Render(w, r, page, status, view); err != nil {
		a.logger.Error("render page", "page", page, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// writeHTMLError is the browser-facing counterpart of writeError: dashboard
// and account routes are reached by people, so their failures are pages.
func (a *App) writeHTMLError(w http.ResponseWriter, r *http.Request, status int, message string) {
	// Best effort: an error page still shows the signed-in header when there
	// is a session, and a bare page when there is not.
	session, _ := a.requireSession(r)
	view := &errorView{
		Page:    a.page(r, session, http.StatusText(status)),
		Status:  status,
		Message: message,
	}
	if err := a.views.Render(w, r, "error", status, view); err != nil {
		a.logger.Error("render error page", "err", err)
		http.Error(w, message, status)
	}
}

// redirectToLogin bounces an unauthenticated browser to the login page,
// carrying the URL it was trying to reach. Everything that turns "no session"
// into a response for a person goes through here.
func (a *App) redirectToLogin(w http.ResponseWriter, r *http.Request) {
	// A fetch, XHR, image or script follows the 302 itself and reads the login
	// page as its own answer, so a subresource gets a status it can act on.
	if !isNavigation(r) {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to continue")
		return
	}
	// The bounce depends on the cookie, and a cached one would send a
	// signed-in person back to the login page.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Cookie")
	// The request reached here holding a cookie the gateway would not accept:
	// leaving it in place makes the browser present it, and take this bounce,
	// on every request that follows.
	if _, err := r.Cookie(a.cfg.SessionCookieName); err == nil {
		a.clearSessionCookie(w)
	}
	http.Redirect(w, r, auth.BuildLoginURL(a.cfg.BaseURL, absoluteRequestURL(a.cfg, r)), http.StatusFound)
}

// isNavigation reports whether the client is a browser moving between pages,
// and so can act on a redirect. Clients that send no fetch metadata (curl, old
// browsers) are treated as navigations, which keeps a bare request to a sprite
// answering with the login bounce.
func isNavigation(r *http.Request) bool {
	mode := r.Header.Get("Sec-Fetch-Mode")
	return mode == "" || mode == "navigate"
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}
