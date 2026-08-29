package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"fly-auth/internal/auth"
	"fly-auth/internal/console"
	"fly-auth/internal/registry"
	"github.com/coder/websocket"
)

// fakeConsole is a console.Client that never opens a socket. It is enough for
// every route except the websocket bridge, which is exercised against a real
// client and a fake sprite below.
type fakeConsole struct {
	mu       sync.Mutex
	sessions []console.Session
	listErr  error
	killErr  error
	killed   []string
}

func (f *fakeConsole) ListSessions(context.Context, string) ([]console.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]console.Session(nil), f.sessions...), nil
}

func (f *fakeConsole) Dial(context.Context, string, console.DialOptions) (*console.Conn, error) {
	return nil, errors.New("dial is not supported by fakeConsole")
}

func (f *fakeConsole) Kill(_ context.Context, _, id, _ string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.killErr != nil {
		return f.killErr
	}
	f.killed = append(f.killed, id)
	kept := f.sessions[:0]
	for _, session := range f.sessions {
		if session.ID != id {
			kept = append(kept, session)
		}
	}
	f.sessions = kept
	return nil
}

func seededConsole() *fakeConsole {
	return &fakeConsole{sessions: []console.Session{
		{ID: "180", Command: "bash", TTY: true, Active: true, Created: time.Now()},
		{ID: "186", Command: "top", TTY: true, Created: time.Now()},
	}}
}

// registerConsoleApp registers an app whose console list is a subset of its
// allowlist, mirroring the registry's own rule.
func registerConsoleApp(t *testing.T, store *memStore, name string, allowed, consoleEmails []string) {
	t.Helper()
	if err := store.Upsert(context.Background(), &registry.App{
		Name:          name,
		UpstreamURL:   "https://" + name + "-blgdk.sprites.app",
		AllowedEmails: registry.NormalizeEmails(allowed),
		ConsoleEmails: registry.NormalizeEmails(consoleEmails),
	}); err != nil {
		t.Fatalf("register app: %v", err)
	}
}

func consoleStore(t *testing.T) *memStore {
	t.Helper()
	store := newMemStore()
	registerConsoleApp(t, store, "igor",
		[]string{"friend@example.com", "operator@example.com"},
		[]string{"operator@example.com"})
	return store
}

func TestConsolePageAllowsAdmin(t *testing.T) {
	cfg := baseConfig(t)
	cfg.SpriteOrgID = "blgdk"
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), seededConsole())

	req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for an admin, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, marker := range []string{`id="terminal"`, "igor", "180"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("console page missing %q", marker)
		}
	}
	// The sprite name is the upstream label with the org suffix stripped. It
	// lives in the breadcrumb's tooltip now that the page's chrome is one
	// breadcrumb line, so assert on the resolved name rather than its markup.
	if !strings.Contains(body, "sprite: igor ") {
		t.Fatalf("expected the resolved sprite name in the page: %s", body)
	}
}

// The console renders to a canvas precisely so that it needs no CSP
// concession: xterm's DOM renderer would want a stylesheet it generates at
// runtime, and buying that with 'unsafe-inline' would weaken every style on
// the page. This guards against the relaxation creeping back.
func TestConsolePageKeepsTheStrictCSP(t *testing.T) {
	cfg := baseConfig(t)
	cfg.SpriteOrgID = "blgdk"
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), seededConsole())
	cookie := sessionCookie(t, cfg, "allowed@example.com")

	req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "style-src 'self' https://fonts.googleapis.com;") {
		t.Fatalf("console CSP must keep the strict style-src: %q", csp)
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Fatalf("console CSP must not relax styles or scripts: %q", csp)
	}
}

func TestConsolePageAllowsConsoleUserAndRejectsPlainUser(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), seededConsole())

	for email, want := range map[string]int{
		"operator@example.com": http.StatusOK,
		"friend@example.com":   http.StatusForbidden,
	} {
		req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor", nil)
		req.AddCookie(sessionCookie(t, cfg, email))
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: got %d, want %d", email, rec.Code, want)
		}
		if want == http.StatusForbidden && !strings.Contains(rec.Body.String(), "Console access is required") {
			t.Errorf("%s: expected the console-access message, got %q", email, rec.Body.String())
		}
	}
}

func TestConsolePageUnknownApp(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), seededConsole())

	req := httptest.NewRequest("GET", "https://sprites.example.com/console/nope", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestConsolePageRedirectsAnonymousUser(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), seededConsole())

	req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected a redirect to login, got %d", rec.Code)
	}
}

// A gateway built without a console client answers every console route.
func TestConsoleDisabledWithoutAnAPIToken(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "not configured") {
		t.Fatalf("expected an explanation, got %q", rec.Body.String())
	}

	ws := httptest.NewRequest("GET", "https://sprites.example.com/console/igor/ws", nil)
	ws.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	ws.Header.Set("Origin", "https://sprites.example.com")
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, ws)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ws: expected 503, got %d", rec.Code)
	}
}

// A cold sprite can fail the list call; the page must still render.
func TestConsolePageSurvivesAListFailure(t *testing.T) {
	cfg := baseConfig(t)
	client := seededConsole()
	client.listErr = errors.New("sprite is cold")
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), client)

	req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with an inline error, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Unable to list sessions") {
		t.Fatalf("expected the list error on the page, got %q", rec.Body.String())
	}
}

func TestConsoleWebsocketRejectionsHappenBeforeTheUpgrade(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), seededConsole())

	cases := []struct {
		name   string
		email  string
		origin string
		path   string
		want   int
	}{
		// A websocket request is opened by JavaScript: unauthenticated must
		// be a status, never a redirect to a login page.
		{"no session", "", "https://sprites.example.com", "/console/igor/ws", http.StatusUnauthorized},
		{"missing origin", "allowed@example.com", "", "/console/igor/ws", http.StatusForbidden},
		{"foreign origin", "allowed@example.com", "https://evil.example.com", "/console/igor/ws", http.StatusForbidden},
		{"not permitted", "friend@example.com", "https://sprites.example.com", "/console/igor/ws", http.StatusForbidden},
		{"unknown app", "allowed@example.com", "https://sprites.example.com", "/console/nope/ws", http.StatusNotFound},
		{"bad session id", "allowed@example.com", "https://sprites.example.com", "/console/igor/ws?session=../../etc", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "https://sprites.example.com"+tc.path, nil)
			if tc.email != "" {
				req.AddCookie(sessionCookie(t, cfg, tc.email))
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d (body %q)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

// The base host never reads X-API-Key, so a machine credential buys nothing
// on a console route.
func TestConsoleIgnoresAPIKeyAuthentication(t *testing.T) {
	cfg := baseConfig(t)
	store := consoleStore(t)
	keys := newMemKeyStore()
	plaintext := issueKey(t, keys, "igor", "operator@example.com")
	server := New(cfg, stubVerifier{}, store, keys, seededConsole())

	req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor", nil)
	req.Header.Set(headerAPIKey, plaintext)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("expected a login redirect for an API key, got %d", rec.Code)
	}

	ws := httptest.NewRequest("GET", "https://sprites.example.com/console/igor/ws", nil)
	ws.Header.Set(headerAPIKey, plaintext)
	ws.Header.Set("Origin", "https://sprites.example.com")
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, ws)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for an API key on the websocket route, got %d", rec.Code)
	}
}

func TestConsoleKillRequiresCSRFAndPermission(t *testing.T) {
	cfg := baseConfig(t)
	client := seededConsole()
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), client)
	a := &App{cfg: cfg}

	post := func(email string, withCSRF bool, asJSON bool) *httptest.ResponseRecorder {
		cookie := sessionCookie(t, cfg, email)
		form := url.Values{}
		if withCSRF {
			form.Set("csrf", a.csrfToken(cookie.Value))
		}
		req := httptest.NewRequest("POST", "https://sprites.example.com/console/igor/sessions/180/kill", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if asJSON {
			req.Header.Set("Accept", "application/json")
		}
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}

	if rec := post("allowed@example.com", false, false); rec.Code != http.StatusForbidden {
		t.Fatalf("without CSRF: got %d, want 403", rec.Code)
	}
	if rec := post("friend@example.com", true, false); rec.Code != http.StatusForbidden {
		t.Fatalf("without console access: got %d, want 403", rec.Code)
	}
	if len(client.killed) != 0 {
		t.Fatalf("a rejected request killed a session: %v", client.killed)
	}

	// The tab strip asks for JSON and redraws from the refreshed list.
	rec := post("operator@example.com", true, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("json kill: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	sessions := decodeSessionsEnvelope(t, rec)
	for _, s := range sessions {
		if s.ID == "180" {
			t.Fatalf("killed session still listed: %+v", sessions)
		}
	}
	if len(sessions) != 1 || sessions[0].ID != "186" {
		t.Fatalf("refreshed list = %+v", sessions)
	}
	if len(client.killed) != 1 || client.killed[0] != "180" {
		t.Fatalf("killed = %v", client.killed)
	}
}

// wireSession mirrors the JSON the console endpoints emit.
type wireSession struct {
	ID           string `json:"id"`
	Command      string `json:"command"`
	Workdir      string `json:"workdir"`
	Active       bool   `json:"active"`
	Created      string `json:"created"`
	LastActivity string `json:"lastActivity"`
}

func decodeSessionsEnvelope(t *testing.T, rec *httptest.ResponseRecorder) []wireSession {
	t.Helper()
	var payload struct {
		Sessions []wireSession `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	if payload.Sessions == nil {
		t.Fatalf("sessions must always be an array: %q", rec.Body.String())
	}
	return payload.Sessions
}

func TestConsoleSessionsEndpoint(t *testing.T) {
	cfg := baseConfig(t)
	cfg.SpriteOrgID = "blgdk"
	client := seededConsole()
	client.sessions[0].Workdir = "/etc/apt"
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), client)

	get := func(email, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "https://sprites.example.com"+path, nil)
		if email != "" {
			req.AddCookie(sessionCookie(t, cfg, email))
		}
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}

	rec := get("allowed@example.com", "/console/igor/sessions")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin: got %d, want 200", rec.Code)
	}
	sessions := decodeSessionsEnvelope(t, rec)
	if len(sessions) != 2 {
		t.Fatalf("sessions = %+v", sessions)
	}
	if sessions[0].ID != "180" || sessions[0].Workdir != "/etc/apt" || !sessions[0].Active {
		t.Fatalf("first session = %+v", sessions[0])
	}
	if _, err := time.Parse(time.RFC3339, sessions[0].Created); err != nil {
		t.Fatalf("created is not RFC3339 (%q): %v", sessions[0].Created, err)
	}

	// A permitted-but-not-console user, and an anonymous one, get statuses:
	// this endpoint is opened by JavaScript, so a login redirect is useless.
	if rec := get("friend@example.com", "/console/igor/sessions"); rec.Code != http.StatusForbidden {
		t.Fatalf("plain user: got %d, want 403", rec.Code)
	}
	if rec := get("", "/console/igor/sessions"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: got %d, want 401", rec.Code)
	}
	if rec := get("allowed@example.com", "/console/nope/sessions"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown app: got %d, want 404", rec.Code)
	}
}

func TestConsoleSessionsEndpointFailureStates(t *testing.T) {
	cfg := baseConfig(t)

	// No Sprites API token at all.
	disabled := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), nil)
	req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor/sessions", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	disabled.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled: got %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "console is not configured") {
		t.Fatalf("disabled body = %q", rec.Body.String())
	}

	// A cold sprite can fail the list call.
	client := seededConsole()
	client.listErr = errors.New("sprite is cold")
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), client)
	req = httptest.NewRequest("GET", "https://sprites.example.com/console/igor/sessions", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("list failure: got %d, want 502", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "unable to list sessions") {
		t.Fatalf("list failure body = %q", rec.Body.String())
	}
}

// The page embeds the same array so the tab strip paints before its first
// fetch. It must always be parseable JSON, and an empty list must be [].
func TestConsoleViewCarriesSessionsJSON(t *testing.T) {
	cfg := baseConfig(t)
	cfg.SpriteOrgID = "blgdk"
	a := &App{cfg: cfg}
	entry := &registry.App{Name: "igor", UpstreamURL: "https://igor-blgdk.sprites.app"}
	req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor", nil)

	view := a.consoleViewFor(req, &auth.Session{Email: "operator@example.com"}, entry)
	if view.SessionsPath != "/console/igor/sessions" {
		t.Fatalf("SessionsPath = %q", view.SessionsPath)
	}
	if view.SessionsJSON != "[]" {
		t.Fatalf("with no sessions SessionsJSON = %q, want []", view.SessionsJSON)
	}

	view.SessionsJSON = encodeSessions([]console.Session{
		{ID: "263", Command: "/usr/bin/bash", Workdir: "/etc/apt", Active: true, Created: time.Now(), LastActivity: time.Now()},
	})
	var decoded []wireSession
	if err := json.Unmarshal([]byte(view.SessionsJSON), &decoded); err != nil {
		t.Fatalf("SessionsJSON is not valid JSON (%q): %v", view.SessionsJSON, err)
	}
	if len(decoded) != 1 || decoded[0].ID != "263" || decoded[0].Workdir != "/etc/apt" || !decoded[0].Active {
		t.Fatalf("decoded = %+v", decoded)
	}
	if encodeSessions(nil) != "[]" {
		t.Fatalf("nil sessions = %q, want []", encodeSessions(nil))
	}
}

func TestConsoleKillRedirectsWithoutJSON(t *testing.T) {
	cfg := baseConfig(t)
	client := seededConsole()
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), client)

	cookie := sessionCookie(t, cfg, "allowed@example.com")
	a := &App{cfg: cfg}
	form := url.Values{"csrf": {a.csrfToken(cookie.Value)}}
	req := httptest.NewRequest("POST", "https://sprites.example.com/console/igor/sessions/186/kill", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("got %d, want 302", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/console/igor?ok=killed" {
		t.Fatalf("Location = %q", got)
	}
	if _, ok := flashCodes["killed"]; !ok {
		t.Fatal(`the "killed" flash code is not registered`)
	}
}

// fetch follows redirects, so answering an expired session with a 302 to the
// login page would hand the tab strip a 200 full of HTML — which it would read
// as a successful kill, dropping a tab whose session is still running.
func TestConsoleKillAnsweringJSONNeverRedirects(t *testing.T) {
	cfg := baseConfig(t)
	client := seededConsole()
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), client)

	req := httptest.NewRequest("POST", "https://sprites.example.com/console/igor/sessions/186/kill", strings.NewReader("csrf=whatever"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	// No session cookie: the caller is signed out.
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401 — a JSON caller must not be redirected", rec.Code)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.killed) != 0 {
		t.Fatalf("nothing should have been killed, got %v", client.killed)
	}
}

// A cold sprite can fail the list call that follows a successful kill. The
// response must not carry an empty "sessions" array: that would claim the
// sprite has no sessions left and empty the tab strip.
func TestConsoleKillReportsAnUnreloadableListWithoutClaimingZeroSessions(t *testing.T) {
	cfg := baseConfig(t)
	client := seededConsole()
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), client)

	cookie := sessionCookie(t, cfg, "allowed@example.com")
	a := &App{cfg: cfg}
	form := url.Values{"csrf": {a.csrfToken(cookie.Value)}}
	req := httptest.NewRequest("POST", "https://sprites.example.com/console/igor/sessions/186/kill", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.AddCookie(cookie)
	// The kill lands, then the sprite goes cold before the list.
	client.listErr = errors.New("sprite is cold")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200 — the kill itself succeeded", rec.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode kill response: %v", err)
	}
	if _, ok := payload["sessions"]; ok {
		t.Fatalf(`response must omit "sessions" when the list failed, got %s`, rec.Body.String())
	}
	if killed, _ := payload["killed"].(bool); !killed {
		t.Fatalf(`expected "killed":true, got %s`, rec.Body.String())
	}
	// The kill really happened even though the list could not be reloaded.
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.killed) != 1 || client.killed[0] != "186" {
		t.Fatalf("expected session 186 to be killed, got %v", client.killed)
	}
}

// The end-to-end path: a browser socket through the mux, bridged to a sprite
// that speaks the real exec protocol.
func TestConsoleWebsocketBridgesToTheSprite(t *testing.T) {
	sprite := newFakeSpriteServer(t)

	cfg := baseConfig(t)
	store := consoleStore(t)
	var handler http.Handler
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	defer gateway.Close()

	base, err := url.Parse(gateway.URL)
	if err != nil {
		t.Fatalf("parse gateway URL: %v", err)
	}
	cfg.BaseURL = base
	cfg.ConsoleIdleTimeout = 5 * time.Second
	cfg.ConsoleShell = "bash"
	spriteBase, err := url.Parse(sprite.URL)
	if err != nil {
		t.Fatalf("parse sprite URL: %v", err)
	}
	handler = New(cfg, stubVerifier{}, store, newMemKeyStore(),
		console.NewHTTPClient(spriteBase, "test-token", slog.New(slog.DiscardHandler)))

	cookie := sessionCookie(t, cfg, "operator@example.com")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(gateway.URL, "http")+"/console/igor/ws?rows=40&cols=120", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Origin": {gateway.URL},
			"Cookie": {cookie.Name + "=" + cookie.Value},
		},
	})
	if err != nil {
		t.Fatalf("browser dial: %v", err)
	}
	defer conn.CloseNow()

	typ, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read session_info: %v", err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("first frame type = %v, want text", typ)
	}
	var info struct {
		Type      string `json:"type"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(data, &info); err != nil {
		t.Fatalf("decode session_info %q: %v", data, err)
	}
	if info.Type != "session_info" || info.SessionID == "" {
		t.Fatalf("session_info = %q", data)
	}

	if err := conn.Write(ctx, websocket.MessageBinary, []byte("echo hi\r")); err != nil {
		t.Fatalf("write: %v", err)
	}
	typ, echoed, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if typ != websocket.MessageBinary || string(echoed) != "echo hi\r" {
		t.Fatalf("echo = (%v, %q)", typ, echoed)
	}

	// The new session asked for a TTY of the requested size and ran the
	// configured shell.
	query := sprite.lastQuery()
	if query.Get("tty") != "true" || query.Get("rows") != "40" || query.Get("cols") != "120" {
		t.Fatalf("exec query = %v", query)
	}
	if got := query["cmd"]; len(got) != 1 || got[0] != "bash" {
		t.Fatalf("cmd = %v, want [bash]", got)
	}
	conn.Close(websocket.StatusNormalClosure, "done")
}

// fakeSpriteServer is a minimal stand-in for the Sprites exec API: it accepts
// the websocket, announces the session, and echoes raw bytes back.
type fakeSpriteServer struct {
	*httptest.Server
	mu     sync.Mutex
	querie url.Values
}

func (f *fakeSpriteServer) lastQuery() url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.querie
}

func newFakeSpriteServer(t *testing.T) *fakeSpriteServer {
	t.Helper()
	f := &fakeSpriteServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sprites/{sprite}/exec", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.querie = r.URL.Query()
		f.mu.Unlock()
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"count":0,"sessions":[]}`))
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			t.Logf("fake sprite accept: %v", err)
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(-1)
		if err := conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"session_info","session_id":"42","tty":true}`)); err != nil {
			return
		}
		for {
			typ, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary {
				continue
			}
			if err := conn.Write(r.Context(), websocket.MessageBinary, data); err != nil {
				return
			}
		}
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Server.Close)
	return f
}

// A console route on an app subdomain must proxy, never serve the terminal.
func TestConsoleRoutesAreBaseHostOnly(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, stubVerifier{}, consoleStore(t), newMemKeyStore(), seededConsole())

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/console/igor", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	// It reaches the proxy path, which fails on the unreachable upstream
	// rather than rendering a console.
	if strings.Contains(rec.Body.String(), `id="terminal"`) {
		t.Fatalf("a subdomain served the console page: %q", rec.Body.String())
	}
}
