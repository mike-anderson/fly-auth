package app

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"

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

// spriteName resolves the API name of the sprite from its upstream URL,
// falling back to the sprite's own name.
func (a *App) spriteName(entry *registry.Sprite) string {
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
		Sprite:       entry,
		SessionsJSON: "[]",
	}
	// A cold sprite can fail this call and be reachable a moment later, so the
	// page renders with the error rather than becoming one.
	sessions, err := a.console.ListSessions(r.Context(), a.spriteName(entry))
	switch {
	case err != nil:
		a.logger.Warn("console session list failed", "sprite", entry.Name, "err", err)
		view.Flash = &web.Flash{Kind: "warning", Text: "Unable to list sessions on this sprite. It may be waking up — reload to try again."}
	case len(sessions) > 0:
		if encoded, err := json.Marshal(sessions); err == nil {
			view.SessionsJSON = string(encoded)
		}
	}
	a.render(w, r, "console", http.StatusOK, view)
}

func (a *App) consolePage(r *http.Request, session *auth.Session, entry *registry.Sprite) web.Page {
	page := a.page(r, session, "Console — "+entry.Name)
	page.Crumbs = []web.Crumb{
		{Label: "Sprites", Href: "/dashboard", Icon: "sprites"},
		a.spriteCrumb(session, entry),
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
		a.logger.Warn("console session list failed", "sprite", entry.Name, "err", err)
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
	sessionID := r.URL.Query().Get("session")
	if sessionID != "" && !sessionIDPattern.MatchString(sessionID) {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	sprite := a.spriteName(entry)

	browser, ok := a.acceptWS(w, r, "console")
	if !ok {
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
		a.logger.Warn("console dial failed", "sprite", entry.Name, "sprite", sprite, "user", session.Email, "session", sessionID, "err", err)
		_ = browser.Write(r.Context(), websocket.MessageText, []byte(`{"type":"error","error":"unable to open a session on this sprite"}`))
		_ = browser.Close(websocket.StatusInternalError, "dial failed")
		return
	}

	a.logger.Info("console session started",
		"sprite", entry.Name, "sprite", sprite, "user", session.Email,
		"session", upstream.SessionID, "attached", sessionID != "")

	result := console.Bridge(r.Context(), browser, upstream, console.BridgeOptions{
		IdleTimeout: a.cfg.ConsoleIdleTimeout,
		Logger:      a.logger,
	})

	// Terminal contents are never logged: only counters and the reason.
	a.logger.Info("console session ended",
		"sprite", entry.Name, "sprite", sprite, "user", session.Email,
		"session", upstream.SessionID, "reason", result.Reason,
		"exit_code", result.ExitCode, "bytes_in", result.BytesToUpstream,
		"bytes_out", result.BytesToBrowser)
}

// acceptWS upgrades a browser connection to a websocket. Such a request
// carries no CSRF token and is exempt from the same-origin policy, so Origin
// is the only control keeping another site from opening one with the caller's
// cookie — and having checked it here is what makes skipping the library's own
// check safe.
func (a *App) acceptWS(w http.ResponseWriter, r *http.Request, feature string) (*websocket.Conn, bool) {
	if !a.sameOriginWS(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return nil, false
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		a.logger.Warn(feature+" websocket accept failed", "sprite", r.PathValue("sprite"), "err", err)
		return nil, false
	}
	return conn, true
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
		a.logger.Error("console kill failed", "sprite", entry.Name, "sprite", sprite, "session", id, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "unable to kill that session"})
		return
	}
	a.logger.Info("console session killed", "sprite", entry.Name, "sprite", sprite, "user", session.Email, "session", id)
	writeJSON(w, http.StatusOK, map[string]bool{"killed": true})
}
