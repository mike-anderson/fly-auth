package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"fly-auth/internal/auth"
	"fly-auth/internal/console"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
	"github.com/coder/websocket"
)

// sessionIDPattern keeps a caller-supplied session id from altering the
// Sprites API request path.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const (
	defaultRows = 24
	defaultCols = 80
	maxTTYDim   = 500
)

// consoleAccess gates the console routes: the caller must hold TTY access on
// the app.
func (a *App) consoleAccess(w http.ResponseWriter, r *http.Request, page bool) (*auth.Session, *registry.App, bool) {
	return a.appAccess(w, r, page, a.canConsole, "Console access is required for this app.")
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

// spriteName resolves the API name of the app's sprite from its upstream URL,
// falling back to the app's own name.
func (a *App) spriteName(entry *registry.App) string {
	if name, ok := console.SpriteName(entry.UpstreamURL, a.cfg.SpriteOrgID); ok {
		return name
	}
	return entry.Name
}

// handleConsole renders the terminal page with the session list embedded, so
// the tab strip paints before its first fetch.
func (a *App) handleConsole(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.consoleAccess(w, r, true)
	if !ok {
		return
	}
	view := &consoleView{
		Page:         a.consolePage(r, session, entry),
		App:          entry,
		SessionsJSON: "[]",
	}
	// A cold sprite can fail this call and be reachable a moment later, so the
	// page renders with the error rather than becoming one.
	sessions, err := a.console.ListSessions(r.Context(), a.spriteName(entry))
	switch {
	case err != nil:
		a.logger.Warn("console session list failed", "app", entry.Name, "err", err)
		view.Error = "Unable to list sessions on this sprite. It may be waking up — reload to try again."
	case len(sessions) > 0:
		if encoded, err := json.Marshal(sessions); err == nil {
			view.SessionsJSON = string(encoded)
		}
	}
	a.render(w, r, "console", http.StatusOK, view)
}

func (a *App) consolePage(r *http.Request, session *auth.Session, entry *registry.App) web.Page {
	page := a.page(r, session, "Console — "+entry.Name)
	page.Crumbs = []web.Crumb{
		{Label: "Apps", Href: "/dashboard", Icon: "apps"},
		{Label: entry.Name, Tile: initial(entry.Name)},
		{Label: "Console", Icon: "console"},
	}
	return page
}

func (a *App) handleConsoleSessions(w http.ResponseWriter, r *http.Request) {
	_, entry, ok := a.consoleAccess(w, r, false)
	if !ok {
		return
	}
	sessions, err := a.console.ListSessions(r.Context(), a.spriteName(entry))
	if err != nil {
		a.logger.Warn("console session list failed", "app", entry.Name, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "unable to list sessions"})
		return
	}
	if sessions == nil {
		sessions = []console.Session{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

// handleConsoleWS upgrades the browser connection and bridges it to an exec
// session on the sprite. Every rejection happens before the upgrade.
func (a *App) handleConsoleWS(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.consoleAccess(w, r, false)
	if !ok {
		return
	}
	// A websocket request carries no CSRF token and is exempt from the
	// same-origin policy, so Origin is the only control keeping another site
	// from opening a terminal with the caller's cookie.
	if !a.sameOriginWS(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	sessionID := r.URL.Query().Get("session")
	if sessionID != "" && !sessionIDPattern.MatchString(sessionID) {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	sprite := a.spriteName(entry)

	// Origin is already checked above against the gateway's base URL.
	browser, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		a.logger.Warn("console websocket accept failed", "app", entry.Name, "err", err)
		return
	}
	defer browser.CloseNow()

	opts := console.DialOptions{
		SessionID: sessionID,
		Rows:      clampDim(r.URL.Query().Get("rows"), defaultRows),
		Cols:      clampDim(r.URL.Query().Get("cols"), defaultCols),
	}
	if sessionID == "" {
		opts.Cmd = []string{a.cfg.ConsoleShell}
		// Without TERM the remote shell assumes a dumb terminal; a browser has
		// no environment to inherit it from.
		opts.Env = []string{"TERM=xterm-256color"}
	}
	upstream, err := a.console.Dial(r.Context(), sprite, opts)
	if err != nil {
		a.logger.Warn("console dial failed", "app", entry.Name, "sprite", sprite, "user", session.Email, "session", sessionID, "err", err)
		_ = browser.Write(r.Context(), websocket.MessageText, []byte(`{"type":"error","error":"unable to open a session on this sprite"}`))
		_ = browser.Close(websocket.StatusInternalError, "dial failed")
		return
	}

	a.logger.Info("console session started",
		"app", entry.Name, "sprite", sprite, "user", session.Email,
		"session", upstream.SessionID, "attached", sessionID != "")

	result := console.Bridge(r.Context(), browser, upstream, console.BridgeOptions{
		IdleTimeout: a.cfg.ConsoleIdleTimeout,
		Logger:      a.logger,
	})

	// Terminal contents are never logged: only counters and the reason.
	a.logger.Info("console session ended",
		"app", entry.Name, "sprite", sprite, "user", session.Email,
		"session", upstream.SessionID, "reason", result.Reason,
		"exit_code", result.ExitCode, "bytes_in", result.BytesToUpstream,
		"bytes_out", result.BytesToBrowser)
}

func (a *App) sameOriginWS(r *http.Request) bool {
	raw := r.Header.Get("Origin")
	if raw == "" {
		return false
	}
	origin, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return sameOrigin(a.cfg.BaseURL, origin)
}

func clampDim(raw string, fallback int) int {
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > maxTTYDim {
		return fallback
	}
	return value
}

// handleConsoleKill terminates one session. It answers JSON even on failure:
// the tab strip calls it with fetch, which would follow a redirect and read
// the resulting page as a successful kill.
func (a *App) handleConsoleKill(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.consoleAccess(w, r, false)
	if !ok {
		return
	}
	if !a.csrfValid(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid form token"})
		return
	}
	id := r.PathValue("id")
	if !sessionIDPattern.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session id"})
		return
	}
	sprite := a.spriteName(entry)
	if err := a.console.Kill(r.Context(), sprite, id); err != nil {
		a.logger.Error("console kill failed", "app", entry.Name, "sprite", sprite, "session", id, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "unable to kill that session"})
		return
	}
	a.logger.Info("console session killed", "app", entry.Name, "sprite", sprite, "user", session.Email, "session", id)
	writeJSON(w, http.StatusOK, map[string]bool{"killed": true})
}
