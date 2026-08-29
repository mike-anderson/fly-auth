package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"fly-auth/internal/auth"
	"fly-auth/internal/console"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
	"github.com/coder/websocket"
)

// sessionJSON is the wire shape of one exec session as the browser sees it.
// The tab strip is built from it, so it is defined once here and reused by
// the sessions endpoint, the kill endpoint, and the page's embedded JSON.
//
// Workdir is live (it tracks the session's own cd) while Command is static —
// always the launch command — which is why labels are built from Workdir.
type sessionJSON struct {
	ID           string `json:"id"`
	Command      string `json:"command"`
	Workdir      string `json:"workdir"`
	Active       bool   `json:"active"`
	Created      string `json:"created"`
	LastActivity string `json:"lastActivity"`
}

// sessionsJSON converts the API's sessions to the wire shape. It always
// returns a non-nil slice so the JSON is an array, never null.
func sessionsJSON(sessions []console.Session) []sessionJSON {
	out := make([]sessionJSON, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, sessionJSON{
			ID:           s.ID,
			Command:      s.Command,
			Workdir:      s.Workdir,
			Active:       s.Active,
			Created:      s.Created.UTC().Format(time.RFC3339),
			LastActivity: s.LastActivity.UTC().Format(time.RFC3339),
		})
	}
	return out
}

// encodeSessions marshals the array the page embeds in an attribute. A
// marshal failure or an empty list degrades to an empty array rather than an
// empty attribute, so the frontend never parses "".
func encodeSessions(sessions []console.Session) string {
	data, err := json.Marshal(sessionsJSON(sessions))
	if err != nil || len(data) == 0 {
		return "[]"
	}
	return string(data)
}

// wantsJSON reports whether the caller asked for the JSON session list rather
// than the plain-form redirect.
func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

// sessionIDPattern bounds the session id that reaches the Sprites API. Ids
// observed in practice are small integers; this is deliberately wider but
// still refuses anything that could alter the request path.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const (
	defaultRows = 24
	defaultCols = 80
	maxTTYDim   = 500
)

// consoleEnabled reports whether a Sprites API client was configured. It is
// nil only where one is deliberately absent (the preview server, tests), and
// every console route reports that rather than panicking.
func (a *App) consoleEnabled() bool { return a.console != nil }

// consoleAccess runs the checks every console route shares. On failure it has
// already written a response (an HTML page when page is true, a bare status
// otherwise) and returns ok=false.
func (a *App) consoleAccess(w http.ResponseWriter, r *http.Request, page bool) (*auth.Session, *registry.App, bool) {
	session, err := a.requireSession(r)
	if err != nil {
		if page {
			a.redirectToLogin(w, r)
		} else {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
		return nil, nil, false
	}
	name := r.PathValue("app")
	entry, err := a.registry.Get(r.Context(), name)
	if err != nil {
		status, message := http.StatusNotFound, "App not found."
		if !errors.Is(err, registry.ErrNotFound) {
			a.logger.Error("registry get failed", "app", name, "err", err)
			status, message = http.StatusBadGateway, "Unable to load app."
		}
		if page {
			a.writeHTMLError(w, r, status, message)
		} else {
			http.Error(w, strings.ToLower(message), status)
		}
		return nil, nil, false
	}
	if !a.canConsole(entry, session.Email) {
		if page {
			a.writeHTMLError(w, r, http.StatusForbidden, "Console access is required for this app.")
		} else {
			http.Error(w, "forbidden", http.StatusForbidden)
		}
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

// handleConsole renders the terminal page: the session list plus everything
// the browser needs to open its own websocket.
func (a *App) handleConsole(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.IsBaseHost(r.Host) {
		a.handleProxy(w, r)
		return
	}
	session, entry, ok := a.consoleAccess(w, r, true)
	if !ok {
		return
	}

	view := a.consoleViewFor(r, session, entry)
	if !a.consoleEnabled() {
		view.Disabled = true
		view.Error = "The console is not configured on this gateway."
		a.render(w, r, "console", http.StatusServiceUnavailable, view)
		return
	}
	// A cold sprite can fail this call while still being perfectly reachable
	// a moment later, so the page renders with the error rather than becoming
	// one.
	sessions, err := a.console.ListSessions(r.Context(), view.Sprite)
	if err != nil {
		a.logger.Warn("console session list failed", "app", entry.Name, "sprite", view.Sprite, "err", err)
		view.Error = "Unable to list sessions on this sprite. It may be waking up — reload to try again."
	}
	view.SessionsJSON = encodeSessions(sessions)
	a.render(w, r, "console", http.StatusOK, view)
}

// handleConsoleSessions is the JSON session list behind the tab strip. It is
// opened by JavaScript, so every rejection is a status code rather than a
// page or a redirect.
func (a *App) handleConsoleSessions(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.IsBaseHost(r.Host) {
		a.handleProxy(w, r)
		return
	}
	_, entry, ok := a.consoleAccess(w, r, false)
	if !ok {
		return
	}
	if !a.consoleEnabled() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "console is not configured"})
		return
	}
	sprite := a.spriteName(entry)
	sessions, err := a.console.ListSessions(r.Context(), sprite)
	if err != nil {
		// A cold sprite can fail this; the browser retries rather than the
		// page becoming an error.
		a.logger.Warn("console session list failed", "app", entry.Name, "sprite", sprite, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "unable to list sessions"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessionsJSON(sessions)})
}

func (a *App) consoleViewFor(r *http.Request, session *auth.Session, entry *registry.App) *consoleView {
	current := ""
	if a.isAdmin(session.Email) {
		current = "/dashboard"
	}
	page := a.page(r, session, "Console — "+entry.Name, current)
	// "Apps" only links for admins: the dashboard is admin-only, so a console
	// user following it would just get a 403. The detail that used to have its
	// own line on the page rides along as the last crumb's tooltip.
	page.Crumbs = []web.Crumb{
		{Label: "Apps", Href: current, Icon: "apps"},
		{Label: entry.Name, Tile: initial(entry.Name)},
		{
			Label: "Console",
			Icon:  "console",
			Title: fmt.Sprintf("sprite: %s · shell: %s · detaches after %d minutes idle",
				a.spriteName(entry), a.cfg.ConsoleShell, int(a.cfg.ConsoleIdleTimeout.Minutes())),
		},
	}
	view := &consoleView{
		Page:   page,
		App:    entry,
		Sprite: a.spriteName(entry),
		WSPath: "/console/" + entry.Name + "/ws",
		// Populated for every state, so the page always carries a parseable
		// array and the endpoint the strip refreshes from.
		SessionsJSON: "[]",
		SessionsPath: "/console/" + entry.Name + "/sessions",
		Shell:        a.cfg.ConsoleShell,
		IdleMinutes:  int(a.cfg.ConsoleIdleTimeout.Minutes()),
	}
	return view
}

// handleConsoleWS upgrades the browser connection and bridges it to an exec
// session on the sprite. Every rejection happens before the upgrade, as a
// plain status code: this endpoint is opened by JavaScript, so a redirect to
// a login page would be meaningless.
func (a *App) handleConsoleWS(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.IsBaseHost(r.Host) {
		a.handleProxy(w, r)
		return
	}
	session, entry, ok := a.consoleAccess(w, r, false)
	if !ok {
		return
	}
	if !a.consoleEnabled() {
		http.Error(w, "console is not configured", http.StatusServiceUnavailable)
		return
	}
	// A websocket request carries no CSRF token and is not subject to the
	// same-origin policy, so the Origin header is the control: only our own
	// pages may open a terminal with the caller's cookie.
	if !a.sameOriginWS(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}

	sessionID := r.URL.Query().Get("session")
	if sessionID != "" && !sessionIDPattern.MatchString(sessionID) {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	rows := clampDim(r.URL.Query().Get("rows"), defaultRows)
	cols := clampDim(r.URL.Query().Get("cols"), defaultCols)
	sprite := a.spriteName(entry)

	// Origin is verified above, by hand, against the gateway's own base URL.
	// The library's check is skipped rather than duplicated so there is one
	// place to reason about.
	browser, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		a.logger.Warn("console websocket accept failed", "app", entry.Name, "err", err)
		return
	}
	defer browser.CloseNow()

	opts := console.DialOptions{SessionID: sessionID, Rows: rows, Cols: cols}
	if sessionID == "" {
		opts.Cmd = []string{a.cfg.ConsoleShell}
		// A browser has no environment to inherit, so TERM is set explicitly;
		// without it the remote shell assumes a dumb terminal.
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
		"bytes_out", result.BytesToBrowser, "dropped", result.Dropped)
}

// sameOriginWS requires an Origin header equal to the gateway's base URL.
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

// handleConsoleKill terminates one session and re-renders the list.
func (a *App) handleConsoleKill(w http.ResponseWriter, r *http.Request) {
	if !a.cfg.IsBaseHost(r.Host) {
		a.handleProxy(w, r)
		return
	}
	// The tab strip calls this with fetch, which follows a redirect: sending
	// an expired session to the login page would answer 200 with HTML, and the
	// browser would read that as a successful kill. JSON callers get a status.
	page := !wantsJSON(r)
	session, entry, ok := a.consoleAccess(w, r, page)
	if !ok {
		return
	}
	if !a.csrfValid(r) {
		if page {
			a.writeHTMLError(w, r, http.StatusForbidden, "Form token is invalid. Reload the page and try again.")
		} else {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid form token"})
		}
		return
	}
	if !a.consoleEnabled() {
		if page {
			a.writeHTMLError(w, r, http.StatusServiceUnavailable, "The console is not configured on this gateway.")
		} else {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "console is not configured"})
		}
		return
	}
	id := r.PathValue("id")
	if !sessionIDPattern.MatchString(id) {
		if page {
			a.writeHTMLError(w, r, http.StatusBadRequest, "Invalid session id.")
		} else {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid session id"})
		}
		return
	}

	sprite := a.spriteName(entry)
	// Interactive bash ignores TERM, so the kill escalates quickly: a short
	// grace period keeps the UI responsive.
	if err := a.console.Kill(r.Context(), sprite, id, "TERM", 2*time.Second); err != nil {
		a.logger.Error("console kill failed", "app", entry.Name, "sprite", sprite, "session", id, "err", err)
		if page {
			a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to kill that session.")
		} else {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "unable to kill that session"})
		}
		return
	}
	a.logger.Info("console session killed", "app", entry.Name, "sprite", sprite, "user", session.Email, "session", id)

	// The tab strip asks for JSON and redraws itself from the refreshed list;
	// a plain form post falls back to a redirect.
	if wantsJSON(r) {
		sessions, err := a.console.ListSessions(r.Context(), sprite)
		if err != nil {
			// The kill succeeded, so this is not an error the caller should
			// retry. Report that without a "sessions" key: an empty array here
			// would claim the sprite has no sessions left and empty the tab
			// strip, which is exactly what a cold sprite would trigger.
			a.logger.Warn("console session list failed", "app", entry.Name, "err", err)
			writeJSON(w, http.StatusOK, map[string]any{
				"killed": true,
				"error":  "session killed, but the list could not be reloaded",
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"killed": true, "sessions": sessionsJSON(sessions)})
		return
	}
	http.Redirect(w, r, "/console/"+entry.Name+"?ok=killed", http.StatusFound)
}
