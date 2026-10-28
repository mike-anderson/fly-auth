package app

import (
	"net/http"
	"strings"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/registry"
	"fly-auth/internal/wakes"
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
	spriteStatus
}

// spriteStatus is what a dashboard status dot shows. Status is cold, warm or
// running, or empty when the Sprites API did not answer; Active is when the
// sprite was last seen running, if the gateway knows.
type spriteStatus struct {
	Status string     `json:"status"`
	Active *time.Time `json:"active,omitempty"`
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

type wakesView struct {
	web.Page
	Sprite *registry.Sprite
	Wakes  []wakes.Wake
	// APIURL is where the sprite itself books wakes.
	APIURL string
	// CanInstall is files access, which installing the skill needs because it
	// writes to the sprite's disk.
	CanInstall bool
	// CanCommand is console access, which a command wake needs.
	CanCommand bool
}

// consoleView drives the terminal page.
type consoleView struct {
	web.Page
	Sprite *registry.Sprite
	// SessionsJSON is the session list as a JSON array, embedded so the tab
	// strip renders without a first round trip. It lands in an HTML attribute,
	// where html/template escapes a plain string correctly.
	SessionsJSON string
	// ListFailed marks an empty SessionsJSON as "unknown" rather than "none",
	// so the page retries the list instead of starting a shell the sprite may
	// already have.
	ListFailed bool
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

// fileEditorView drives the text editor page for one file.
type fileEditorView struct {
	web.Page
	Sprite *registry.Sprite
	Path   string
}

// filePreviewView drives the file viewer page for one file.
type filePreviewView struct {
	web.Page
	Sprite *registry.Sprite
	Path   string
}

type errorView struct {
	web.Page
	Status  int
	Message string
}

// deniedView is the permission-denied page. It keeps the breadcrumb switchers,
// so the reader can pick a combination they do hold without going back to the
// dashboard.
type deniedView struct {
	web.Page
	Message string
}

// flashCodes maps the only query-parameter codes a redirect may carry, so
// nothing user-controlled is ever reflected.
var flashCodes = map[string]web.Flash{
	"saved":     {Kind: "success", Text: "Sprite saved."},
	"deleted":   {Kind: "success", Text: "Sprite deleted."},
	"revoked":   {Kind: "success", Text: "API key revoked."},
	"booked":    {Kind: "success", Text: "Wake booked."},
	"unbooked":  {Kind: "success", Text: "Wake deleted."},
	"installed": {Kind: "success", Text: "Wakes skill installed on the sprite."},
}

// spriteFunc is one sprite-scoped page: how it is labelled, where it lives for a
// given sprite, and who may open it. The table below is the single source of
// truth for the breadcrumb switcher, the access gates, and the denial copy.
type spriteFunc struct {
	Key   string
	Label string
	Icon  string
	Path  func(sprite string) string
	Allow func(*App, *registry.Sprite, string) bool
	// Denial is the message a caller who fails Allow is shown.
	Denial string
}

var spriteFuncs = []spriteFunc{{
	Key:    "console",
	Label:  "Console",
	Icon:   "console",
	Path:   func(sprite string) string { return "/console/" + sprite },
	Allow:  (*App).canConsole,
	Denial: "Console access is required for this sprite.",
}, {
	Key:    "files",
	Label:  "Files",
	Icon:   "files",
	Path:   func(sprite string) string { return "/files/" + sprite },
	Allow:  (*App).canFiles,
	Denial: "File access is required for this sprite.",
}, {
	Key:    "keys",
	Label:  "API keys",
	Icon:   "key",
	Path:   func(sprite string) string { return "/keys/" + sprite },
	Allow:  (*App).canAccessSprite,
	Denial: "You do not have access to this sprite.",
}, {
	Key:    "wakes",
	Label:  "Wakes",
	Icon:   "clock",
	Path:   func(sprite string) string { return "/wakes/" + sprite },
	Allow:  (*App).canAccessSprite,
	Denial: "You do not have access to this sprite.",
}, {
	Key:   "edit",
	Label: "Edit sprite",
	Icon:  "edit",
	Path:  func(sprite string) string { return "/dashboard/sprites/" + sprite + "/edit" },
	// Editing is a property of the viewer, not of one sprite: only an admin
	// may act on the registry, and an admin may act on all of it.
	Allow:  func(a *App, _ *registry.Sprite, email string) bool { return a.isAdmin(email) },
	Denial: "Admin access is required for this page.",
}}

// lookupFunc returns the sprite function with this key. A missing key is a
// programming error, so it panics at the call site rather than degrading.
func lookupFunc(key string) *spriteFunc {
	for i := range spriteFuncs {
		if spriteFuncs[i].Key == key {
			return &spriteFuncs[i]
		}
	}
	panic("unknown sprite function " + key)
}

// spriteTrail builds the two-step switcher for a sprite-scoped page: the sprite,
// over every sprite the viewer may see, then the function, over every function
// the viewer holds on some sprite. The two lists are independent, so a
// combination the viewer does not hold is offered as Locked rather than hidden;
// following it lands on the denial page, which draws this same trail.
func (a *App) spriteTrail(r *http.Request, session *auth.Session, entry *registry.Sprite, key string) []web.Crumb {
	current := lookupFunc(key)
	email := ""
	if session != nil {
		email = session.Email
	}

	// A breadcrumb must never fail the page it sits on: without the list the
	// switchers still work, they just offer nothing but where you already are.
	sprites, err := a.permittedSprites(r, email)
	if err != nil {
		a.logger.Error("breadcrumb sprite list failed", "err", err)
		sprites = []registry.Sprite{*entry}
	}

	spriteStep := web.Crumb{Label: entry.Name, Tile: initial(entry.Name)}
	for _, other := range sprites {
		spriteStep.Options = append(spriteStep.Options, web.Crumb{
			Label:   other.Name,
			Tile:    initial(other.Name),
			Href:    current.Path(other.Name),
			Current: other.Name == entry.Name,
			Locked:  !current.Allow(a, &other, email),
		})
	}

	funcStep := web.Crumb{Label: current.Label, Icon: current.Icon}
	for i := range spriteFuncs {
		fn := &spriteFuncs[i]
		if !a.heldSomewhere(fn, sprites, email) {
			continue
		}
		funcStep.Options = append(funcStep.Options, web.Crumb{
			Label:   fn.Label,
			Icon:    fn.Icon,
			Href:    fn.Path(entry.Name),
			Current: fn.Key == current.Key,
			Locked:  !fn.Allow(a, entry, email),
		})
	}

	return []web.Crumb{switcher(spriteStep), switcher(funcStep)}
}

// heldSomewhere reports whether the viewer holds fn on any sprite they can see.
// This is what makes the function switcher independent of the current sprite.
func (a *App) heldSomewhere(fn *spriteFunc, sprites []registry.Sprite, email string) bool {
	for _, entry := range sprites {
		if fn.Allow(a, &entry, email) {
			return true
		}
	}
	return false
}

// switcher drops the options from a step that can only lead back to itself, so
// it renders as plain text instead of a menu that goes nowhere.
func switcher(step web.Crumb) web.Crumb {
	if len(step.Options) < 2 {
		step.Options = nil
	}
	return step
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

// writeDenied draws the permission-denied page for a sprite-scoped function the
// caller may not open. It names the sprite, so it is only for a caller who may
// see that sprite; spriteAccess sends everyone else to writeHTMLError, which
// says nothing about whether the sprite exists.
func (a *App) writeDenied(w http.ResponseWriter, r *http.Request, session *auth.Session, entry *registry.Sprite, key string) {
	page := a.page(r, session, "Not permitted")
	page.Crumbs = a.spriteTrail(r, session, entry, key)
	view := &deniedView{Page: page, Message: lookupFunc(key).Denial}
	if err := a.views.Render(w, r, "denied", http.StatusForbidden, view); err != nil {
		a.logger.Error("render denied page", "err", err)
		http.Error(w, view.Message, http.StatusForbidden)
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
