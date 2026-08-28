package app

import (
	"net/http"
	"strings"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/console"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
)

// views is parsed once at process start, so a broken template is a startup
// panic rather than a request-time surprise. The render-every-page test keeps
// that honest.
var views = must(web.Load(web.Assets))

func init() { views.Nav = navItems }

// navItems is the sidebar registry. Adding a page means adding a template, a
// view + handler, a mux line, and (optionally) an entry here.
var navItems = []web.NavItem{
	{Label: "Apps", Path: "/dashboard", Icon: "apps", AdminOnly: true},
	{Label: "API keys", Path: "/account/keys", Icon: "key"},
	{Label: "Account", Path: "/account", Icon: "user"},
}

type dashboardView struct {
	web.Page
	Apps   []registry.App
	Domain string
}

type appFormView struct {
	web.Page
	App     *registry.App
	Editing bool
	OrgID   string
	Error   string
	// Suggestions feeds the form's <datalist>: every email already allowed on
	// some app, so adding a teammate to a second sprite is a pick, not a
	// retype.
	Suggestions []string
}

type accountView struct {
	web.Page
	Name  string
	Phone string
}

type apiKeysView struct {
	web.Page
	Apps   []registry.App
	Keys   []apikey.Key
	NewKey string
	Error  string
}

// consoleView drives the terminal page. Disabled marks a gateway with no
// Sprites API token: the page renders an explanation instead of a terminal.
type consoleView struct {
	web.Page
	App      *registry.App
	Sprite   string
	Sessions []console.Session
	// SessionsJSON is the same list as a JSON array, embedded in the page so
	// the tab strip renders without a first round trip. It lands in an HTML
	// attribute, so html/template escapes it: a plain string is correct here.
	SessionsJSON string
	// SessionsPath is the endpoint the strip refreshes itself from.
	SessionsPath string
	WSPath       string
	Shell        string
	IdleMinutes  int
	Disabled     bool
	Error        string
}

type errorView struct {
	web.Page
	Status  int
	Message string
}

// pageViews builds an empty view per page so tests can render every template
// without a handler. A new page without an entry here fails that test.
var pageViews = map[string]func() web.View{
	"dashboard": func() web.View { return &dashboardView{} },
	"app_form":  func() web.View { return &appFormView{App: &registry.App{}} },
	"account":   func() web.View { return &accountView{} },
	"api_keys":  func() web.View { return &apiKeysView{} },
	"console":   func() web.View { return &consoleView{App: &registry.App{}, SessionsJSON: "[]"} },
	"error":     func() web.View { return &errorView{} },
}

// flashCodes maps the only query-parameter codes a redirect may carry.
// Anything else is ignored, so nothing user-controlled is ever reflected.
var flashCodes = map[string]web.Flash{
	"saved":   {Kind: "success", Text: "App saved."},
	"deleted": {Kind: "success", Text: "App deleted."},
	"revoked": {Kind: "success", Text: "API key revoked."},
	"killed":  {Kind: "success", Text: "Session killed."},
}

// initial is the single character a breadcrumb's app tile shows, matching the
// lettered tiles the dashboard draws for each app.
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

// page fills in everything the layout needs: identity, CSRF token, nav key,
// and any flash carried by the redirect that landed here.
func (a *App) page(r *http.Request, session *auth.Session, title, current string) web.Page {
	p := web.Page{Title: title, Current: current, Flash: flashFrom(r)}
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

func (a *App) fragment(w http.ResponseWriter, r *http.Request, page, name string, status int, view web.View) {
	if err := a.views.Fragment(w, r, page, name, status, view); err != nil {
		a.logger.Error("render fragment", "page", page, "fragment", name, "err", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// writeHTMLError is the browser-facing counterpart of writeError: dashboard
// and account routes are reached by people, so their failures are pages.
func (a *App) writeHTMLError(w http.ResponseWriter, r *http.Request, status int, message string) {
	// Best effort: an error page still shows the right nav when the caller is
	// signed in, and degrades to a bare page when they are not.
	session, _ := a.requireSession(r)
	view := &errorView{
		Page:    a.page(r, session, http.StatusText(status), ""),
		Status:  status,
		Message: message,
	}
	if err := a.views.Render(w, r, "error", status, view); err != nil {
		a.logger.Error("render error page", "err", err)
		http.Error(w, message, status)
	}
}

// redirectToLogin sends the browser to the login page. htmx gets a 401 with
// HX-Redirect instead, so it never swaps a login page into a table.
func (a *App) redirectToLogin(w http.ResponseWriter, r *http.Request) {
	login := auth.BuildLoginURL(a.cfg.BaseURL, absoluteRequestURL(a.cfg, r))
	if web.IsHTMX(r) {
		w.Header().Set("HX-Redirect", login)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	http.Redirect(w, r, login, http.StatusFound)
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}
