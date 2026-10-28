package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/console"
	"fly-auth/internal/files"
	"fly-auth/internal/registry"
	"github.com/coder/websocket"
)

// fakeConsole is a console.Client that never opens a socket; the websocket
// bridge is exercised against a fake sprite below instead.
type fakeConsole struct {
	mu       sync.Mutex
	sessions []console.Session
	listErr  error
	killed   []string
}

func seededConsole() *fakeConsole {
	return &fakeConsole{sessions: []console.Session{
		{ID: "180", Command: "bash", Workdir: "/etc/apt", Active: true, Created: time.Now()},
		{ID: "186", Command: "top", Created: time.Now()},
	}}
}

func (f *fakeConsole) ListSessions(context.Context, string) ([]console.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]console.Session(nil), f.sessions...), nil
}

func (f *fakeConsole) Statuses(context.Context) (map[string]console.SpriteStatus, error) {
	return map[string]console.SpriteStatus{"igor": {Status: "running"}}, nil
}

func (f *fakeConsole) Dial(context.Context, string, console.DialOptions) (*console.Conn, error) {
	return nil, errors.New("dial is not supported by fakeConsole")
}

func (f *fakeConsole) Kill(_ context.Context, _, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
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

func (f *fakeConsole) killedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.killed...)
}

// consoleStore holds one app whose console list is a subset of its allowlist.
func consoleStore(t *testing.T) *registry.MemStore {
	t.Helper()
	store := registry.NewMemStore()
	if err := store.Upsert(context.Background(), &registry.Sprite{
		Name:          "igor",
		UpstreamURL:   "https://igor-blgdk.sprites.app",
		AllowedEmails: []string{"friend@example.com", "operator@example.com"},
		ConsoleEmails: []string{"operator@example.com"},
	}); err != nil {
		t.Fatalf("register app: %v", err)
	}
	return store
}

func TestConsolePageEmbedsTheSessionList(t *testing.T) {
	cfg := baseConfig(t)
	cfg.SpriteOrgID = "blgdk"
	server := New(cfg, approveAll, consoleStore(t), apikey.NewMemStore(), seededConsole(), files.NewFakeClient(), nil, nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for an admin, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, marker := range []string{`id="console"`, `id="terminal"`, "data-sessions=", "data-csrf="} {
		if !strings.Contains(body, marker) {
			t.Fatalf("console page missing %q", marker)
		}
	}
	if !strings.Contains(body, "180") {
		t.Fatalf("expected the embedded session list in the page: %s", body)
	}
}

func TestDashboardShowsSpriteStatus(t *testing.T) {
	cfg := baseConfig(t)
	cfg.SpriteOrgID = "blgdk"
	server := New(cfg, approveAll, consoleStore(t), apikey.NewMemStore(), seededConsole(), files.NewFakeClient(), nil, nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/dashboard", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if !strings.Contains(rec.Body.String(), `data-sprite="igor" data-status="running" data-active="20`) {
		t.Fatalf("expected a running dot for igor: %s", rec.Body.String())
	}

	req = httptest.NewRequest("GET", "https://sprites.example.com/dashboard/statuses", nil)
	req.AddCookie(sessionCookie(t, cfg, "friend@example.com"))
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `{"igor":{"status":"running","active":"`) {
		t.Fatalf("statuses = %d %s", rec.Code, rec.Body.String())
	}
}

// The console renders to a canvas so that it needs no CSP concession: xterm's
// DOM renderer would want a runtime stylesheet, and 'unsafe-inline' would
// weaken every style on the page.
func TestConsolePageKeepsTheStrictCSP(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, approveAll, consoleStore(t), apikey.NewMemStore(), seededConsole(), files.NewFakeClient(), nil, nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "style-src 'self' https://fonts.googleapis.com 'nonce-") {
		t.Fatalf("console CSP must keep the strict style-src: %q", csp)
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Fatalf("console CSP must not relax styles or scripts: %q", csp)
	}
}

// The page is reached by a person, so its rejections are pages and redirects.
func TestConsolePageAccess(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, approveAll, consoleStore(t), apikey.NewMemStore(), seededConsole(), files.NewFakeClient(), nil, nil)

	cases := []struct {
		name  string
		email string
		path  string
		want  int
	}{
		{"admin", "allowed@example.com", "/console/igor", http.StatusOK},
		{"console user", "operator@example.com", "/console/igor", http.StatusOK},
		{"sprite access only", "friend@example.com", "/console/igor", http.StatusForbidden},
		{"anonymous", "", "/console/igor", http.StatusFound},
		{"unknown sprite", "allowed@example.com", "/console/nope", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "https://sprites.example.com"+tc.path, nil)
			if tc.email != "" {
				req.AddCookie(sessionCookie(t, cfg, tc.email))
			}
			rec := httptest.NewRecorder()
			server.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d (body %q)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want == http.StatusForbidden && !strings.Contains(rec.Body.String(), "Console access is required") {
				t.Fatalf("expected the console-access message, got %q", rec.Body.String())
			}
		})
	}
}

func TestConsolePageSurvivesAListFailure(t *testing.T) {
	cfg := baseConfig(t)
	client := seededConsole()
	client.listErr = errors.New("sprite is cold")
	server := New(cfg, approveAll, consoleStore(t), apikey.NewMemStore(), client, files.NewFakeClient(), nil, nil)

	req := httptest.NewRequest("GET", "https://sprites.example.com/console/igor", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with an inline error, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Unable to list sessions") {
		t.Fatalf("expected the list error on the page, got %q", body)
	}
	if !strings.Contains(body, `data-sessions="[]"`) {
		t.Fatalf("expected an empty session array, got %q", body)
	}
}

func TestConsoleWebsocketRejectionsHappenBeforeTheUpgrade(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, approveAll, consoleStore(t), apikey.NewMemStore(), seededConsole(), files.NewFakeClient(), nil, nil)

	cases := []struct {
		name   string
		email  string
		origin string
		path   string
		want   int
	}{
		// Opened by JavaScript, so unauthenticated is a status, never a
		// redirect to a login page.
		{"no session", "", "https://sprites.example.com", "/console/igor/ws", http.StatusUnauthorized},
		{"missing origin", "allowed@example.com", "", "/console/igor/ws", http.StatusForbidden},
		{"foreign origin", "allowed@example.com", "https://evil.example.com", "/console/igor/ws", http.StatusForbidden},
		{"not permitted", "friend@example.com", "https://sprites.example.com", "/console/igor/ws", http.StatusForbidden},
		{"unknown sprite", "allowed@example.com", "https://sprites.example.com", "/console/nope/ws", http.StatusNotFound},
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

func TestConsoleIgnoresAPIKeyAuthentication(t *testing.T) {
	cfg := baseConfig(t)
	keys := apikey.NewMemStore()
	_, plaintext := issueKey(t, keys, "igor", "operator@example.com")
	server := New(cfg, approveAll, consoleStore(t), keys, seededConsole(), files.NewFakeClient(), nil, nil)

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

// The kill route answers JSON only: fetch follows redirects, so a 302 to the
// login page would read as a successful kill.
func TestConsoleKillRequiresCSRFAndPermission(t *testing.T) {
	cfg := baseConfig(t)
	client := seededConsole()
	server := New(cfg, approveAll, consoleStore(t), apikey.NewMemStore(), client, files.NewFakeClient(), nil, nil)

	post := func(email string, csrf string) *httptest.ResponseRecorder {
		form := url.Values{"csrf": {csrf}}
		var cookie *http.Cookie
		if email != "" {
			cookie = sessionCookie(t, cfg, email)
			if csrf == "" {
				form.Set("csrf", csrfToken(cfg, cookie))
			}
		}
		return postForm(t, server, cfg, cookie, "/console/igor/sessions/180/kill", form)
	}

	if rec := post("allowed@example.com", "bogus"); rec.Code != http.StatusForbidden {
		t.Fatalf("bad CSRF: got %d, want 403", rec.Code)
	}
	if rec := post("friend@example.com", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("without console access: got %d, want 403", rec.Code)
	}
	if rec := post("", "whatever"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: got %d, want 401", rec.Code)
	}
	if killed := client.killedIDs(); len(killed) != 0 {
		t.Fatalf("a rejected request killed a session: %v", killed)
	}

	rec := post("operator@example.com", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("kill: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	if killed, _ := payload["killed"].(bool); !killed {
		t.Fatalf(`expected {"killed":true}, got %s`, rec.Body.String())
	}
	if got := client.killedIDs(); len(got) != 1 || got[0] != "180" {
		t.Fatalf("killed = %v", got)
	}
}

func TestConsoleSessionsEndpoint(t *testing.T) {
	cfg := baseConfig(t)
	client := seededConsole()
	server := New(cfg, approveAll, consoleStore(t), apikey.NewMemStore(), client, files.NewFakeClient(), nil, nil)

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
	var payload struct {
		Sessions []console.Session `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	if payload.Sessions == nil {
		t.Fatalf("sessions must always be an array: %q", rec.Body.String())
	}
	if len(payload.Sessions) != 2 {
		t.Fatalf("sessions = %+v", payload.Sessions)
	}
	first := payload.Sessions[0]
	if first.ID != "180" || first.Workdir != "/etc/apt" || !first.Active {
		t.Fatalf("first session = %+v", first)
	}
	// The API's own field names reach the browser unchanged.
	if !strings.Contains(rec.Body.String(), `"is_active":true`) || !strings.Contains(rec.Body.String(), `"last_activity"`) {
		t.Fatalf("unexpected wire shape: %s", rec.Body.String())
	}

	// Opened by JavaScript, so every rejection is a status.
	for _, tc := range []struct {
		name  string
		email string
		path  string
		want  int
	}{
		{"sprite access only", "friend@example.com", "/console/igor/sessions", http.StatusForbidden},
		{"anonymous", "", "/console/igor/sessions", http.StatusUnauthorized},
		{"unknown sprite", "allowed@example.com", "/console/nope/sessions", http.StatusNotFound},
	} {
		if rec := get(tc.email, tc.path); rec.Code != tc.want {
			t.Fatalf("%s: got %d, want %d", tc.name, rec.Code, tc.want)
		}
	}

	client.listErr = errors.New("sprite is cold")
	rec = get("allowed@example.com", "/console/igor/sessions")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("list failure: got %d, want 502", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "unable to list sessions") {
		t.Fatalf("list failure body = %q", rec.Body.String())
	}
}

func TestConsoleWebsocketBridgesToTheSprite(t *testing.T) {
	sprite := newFakeSpriteServer(t)

	cfg := baseConfig(t)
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
	handler = New(cfg, approveAll, consoleStore(t), apikey.NewMemStore(),
		console.NewHTTPClient(spriteBase, "test-token"), files.NewFakeClient(), nil, nil)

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
	mu    sync.Mutex
	query url.Values
}

func (f *fakeSpriteServer) lastQuery() url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.query
}

func newFakeSpriteServer(t *testing.T) *fakeSpriteServer {
	t.Helper()
	f := &fakeSpriteServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sprites/{sprite}/exec", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.query = r.URL.Query()
		f.mu.Unlock()
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sessions":[]}`))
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

func TestConsoleRoutesAreBaseHostOnly(t *testing.T) {
	cfg := baseConfig(t)
	server := New(cfg, approveAll, consoleStore(t), apikey.NewMemStore(), seededConsole(), files.NewFakeClient(), nil, nil)

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/console/igor", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	// The proxy path fails on the unreachable upstream rather than rendering
	// a console.
	if strings.Contains(rec.Body.String(), `id="terminal"`) {
		t.Fatalf("a subdomain served the console page: %q", rec.Body.String())
	}
}

// The Sprites API clears a sprite's times once it goes cold, so the gateway
// keeps the last time it saw the sprite active.
func TestActivityOutlivesAColdSprite(t *testing.T) {
	tracker := &activity{seen: map[string]time.Time{}}
	start := time.Date(2026, 10, 28, 15, 0, 0, 0, time.UTC)
	paused := start.Add(40 * time.Second)

	if got := tracker.observe("igor", console.SpriteStatus{Status: "cold"}, start); got != nil {
		t.Fatalf("a never-seen cold sprite has no activity, got %v", got)
	}
	if got := tracker.observe("igor", console.SpriteStatus{Status: "running"}, start); !got.Equal(start) {
		t.Fatalf("running = %v, want now", got)
	}
	if got := tracker.observe("igor", console.SpriteStatus{Status: "warm", LastWarmingAt: &paused}, start.Add(time.Minute)); !got.Equal(paused) {
		t.Fatalf("warm = %v, want when it paused", got)
	}
	if got := tracker.observe("igor", console.SpriteStatus{Status: "cold"}, start.Add(2*time.Minute)); got == nil || !got.Equal(paused) {
		t.Fatalf("cold = %v, want the remembered pause", got)
	}
}
