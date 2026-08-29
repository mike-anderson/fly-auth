package console

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fakeSprite is an httptest server that speaks the sprite exec protocol:
// session_info on connect, raw binary echo, a text ack on resize, an exit
// message when the client types "exit", plus the list and kill endpoints.
type fakeSprite struct {
	*httptest.Server

	mu sync.Mutex
	// requests records every exec dial as "METHOD path?query".
	requests []recordedRequest
	kills    []recordedKill
	controls []string
	// closedSessions counts sessions whose upstream socket was closed by the
	// client. A closed socket must not imply a killed session.
	closedSessions int

	attachFails bool
	killStatus  int
	listBody    string
	// scrollback is replayed as a binary frame right after session_info, the
	// way a path-form attach behaves against the real API.
	scrollback string
	// sessionInfo overrides the announcement frame.
	sessionInfo string
}

type recordedRequest struct {
	Path  string
	Query url.Values
	Auth  string
}

type recordedKill struct {
	Sprite  string
	ID      string
	Signal  string
	Timeout string
	Auth    string
}

func newFakeSprite(t *testing.T) *fakeSprite {
	t.Helper()
	f := &fakeSprite{killStatus: http.StatusOK, listBody: `{"count":0,"sessions":[]}`}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sprites/{sprite}/exec", func(w http.ResponseWriter, r *http.Request) {
		if !isUpgrade(r) {
			f.record(r)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, f.list())
			return
		}
		f.record(r)
		id := r.URL.Query().Get("id")
		if id == "" {
			id = "new-1"
		}
		f.serveSession(t, w, r, id)
	})
	mux.HandleFunc("GET /v1/sprites/{sprite}/exec/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		if f.attachFailing() {
			http.Error(w, "no such session", http.StatusBadRequest)
			return
		}
		f.serveSession(t, w, r, r.PathValue("id"))
	})
	mux.HandleFunc("POST /v1/sprites/{sprite}/exec/{id}/kill", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.kills = append(f.kills, recordedKill{
			Sprite:  r.PathValue("sprite"),
			ID:      r.PathValue("id"),
			Signal:  r.URL.Query().Get("signal"),
			Timeout: r.URL.Query().Get("timeout"),
			Auth:    r.Header.Get("Authorization"),
		})
		status := f.killStatus
		f.mu.Unlock()
		w.WriteHeader(status)
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Server.Close)
	return f
}

func isUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

func (f *fakeSprite) record(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, recordedRequest{
		Path:  r.URL.Path,
		Query: r.URL.Query(),
		Auth:  r.Header.Get("Authorization"),
	})
}

func (f *fakeSprite) list() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listBody
}

func (f *fakeSprite) attachFailing() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attachFails
}

func (f *fakeSprite) lastRequest() recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return recordedRequest{}
	}
	return f.requests[len(f.requests)-1]
}

func (f *fakeSprite) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.requests))
	for _, req := range f.requests {
		out = append(out, req.Path)
	}
	return out
}

func (f *fakeSprite) serveSession(t *testing.T, w http.ResponseWriter, r *http.Request, id string) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		t.Logf("fake sprite accept: %v", err)
		return
	}
	conn.SetReadLimit(-1)
	ctx := r.Context()
	defer func() {
		f.mu.Lock()
		f.closedSessions++
		f.mu.Unlock()
		conn.CloseNow()
	}()
	f.mu.Lock()
	info := f.sessionInfo
	scrollback := f.scrollback
	f.mu.Unlock()
	if info == "" {
		encoded, _ := json.Marshal(serverMessage{Type: msgSessionInfo, SessionID: id, TTY: true})
		info = string(encoded)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(info)); err != nil {
		return
	}
	if scrollback != "" {
		if err := conn.Write(ctx, websocket.MessageBinary, []byte(scrollback)); err != nil {
			return
		}
	}
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageText {
			f.mu.Lock()
			f.controls = append(f.controls, string(data))
			f.mu.Unlock()
			var msg controlMessage
			if err := json.Unmarshal(data, &msg); err == nil && msg.Type == msgResize {
				ack, _ := json.Marshal(serverMessage{Type: msgError, Error: fmt.Sprintf("resized %dx%d", msg.Cols, msg.Rows)})
				_ = conn.Write(ctx, websocket.MessageText, ack)
			}
			continue
		}
		if bytes.Contains(data, []byte("exit\r")) || bytes.Contains(data, []byte("exit\n")) {
			bye, _ := json.Marshal(serverMessage{Type: msgExit, SessionID: id, ExitCode: 7})
			_ = conn.Write(ctx, websocket.MessageText, bye)
			_ = conn.Close(websocket.StatusNormalClosure, "exited")
			return
		}
		if err := conn.Write(ctx, websocket.MessageBinary, data); err != nil {
			return
		}
	}
}

func testClient(t *testing.T, f *fakeSprite) *HTTPClient {
	t.Helper()
	base, err := url.Parse(f.URL)
	if err != nil {
		t.Fatalf("parse fake sprite URL: %v", err)
	}
	return NewHTTPClient(base, "test-token", slog.New(slog.DiscardHandler))
}

func TestNewSessionURLCarriesEveryParam(t *testing.T) {
	f := newFakeSprite(t)
	client := testClient(t, f)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := client.Dial(ctx, "fly-auth-test", DialOptions{
		Cmd:  []string{"bash", "-l"},
		Env:  []string{"TERM=xterm-256color"},
		Dir:  "/srv",
		Rows: 40,
		Cols: 120,
	})
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	if conn.SessionID != "new-1" {
		t.Fatalf("SessionID = %q, want new-1", conn.SessionID)
	}
	req := f.lastRequest()
	if req.Path != "/v1/sprites/fly-auth-test/exec" {
		t.Fatalf("path = %q", req.Path)
	}
	if got := req.Query["cmd"]; len(got) != 2 || got[0] != "bash" || got[1] != "-l" {
		t.Fatalf("cmd = %v", got)
	}
	for key, want := range map[string]string{
		"path":  "bash",
		"env":   "TERM=xterm-256color",
		"dir":   "/srv",
		"tty":   "true",
		"stdin": "true",
		"rows":  "40",
		"cols":  "120",
	} {
		if got := req.Query.Get(key); got != want {
			t.Errorf("query %s = %q, want %q", key, got, want)
		}
	}
	if req.Auth != "Bearer test-token" {
		t.Fatalf("Authorization = %q", req.Auth)
	}
}

func TestDialDefaultsTerminalSize(t *testing.T) {
	f := newFakeSprite(t)
	client := testClient(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := client.Dial(ctx, "sprite", DialOptions{Cmd: []string{"bash"}})
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	req := f.lastRequest()
	if req.Query.Get("rows") != "24" || req.Query.Get("cols") != "80" {
		t.Fatalf("default size = %sx%s, want 24x80", req.Query.Get("rows"), req.Query.Get("cols"))
	}
}

func TestAttachUsesPathForm(t *testing.T) {
	f := newFakeSprite(t)
	client := testClient(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := client.Dial(ctx, "sprite", DialOptions{SessionID: "180", Rows: 24, Cols: 80})
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	if conn.SessionID != "180" {
		t.Fatalf("SessionID = %q", conn.SessionID)
	}
	req := f.lastRequest()
	if req.Path != "/v1/sprites/sprite/exec/180" {
		t.Fatalf("attach path = %q", req.Path)
	}
	if req.Query.Get("tty") != "true" {
		t.Fatalf("attach must request a tty, got %v", req.Query)
	}
	// cmd/env/dir are new-session parameters and must not appear on attach.
	for _, key := range []string{"cmd", "path", "env", "dir"} {
		if req.Query.Has(key) {
			t.Errorf("attach must not send %s", key)
		}
	}
}

// The legacy ?id= attach endpoint is deliberately not used: against the real
// API it upgrades a nonexistent session to 101 and then hangs. A failed
// handshake on the path form is an error the caller must see.
func TestAttachFailsInsteadOfFallingBack(t *testing.T) {
	f := newFakeSprite(t)
	f.attachFails = true
	client := testClient(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := client.Dial(ctx, "sprite", DialOptions{SessionID: "180"}); err == nil {
		t.Fatal("expected an error when the attach handshake fails")
	}
	if paths := f.paths(); len(paths) != 1 || paths[0] != "/v1/sprites/sprite/exec/180" {
		t.Fatalf("expected exactly one path-form attach, got %v", paths)
	}
}

// A path-form attach replays scrollback as ordinary binary frames around
// session_info. Nothing may be lost to the handshake.
func TestAttachReplaysScrollback(t *testing.T) {
	f := newFakeSprite(t)
	f.scrollback = "last output\r\n"
	client := testClient(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := client.Dial(ctx, "sprite", DialOptions{SessionID: "180"})
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	frame, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	if !frame.Binary || string(frame.Data) != "last output\r\n" {
		t.Fatalf("first frame = %+v, want the buffered scrollback", frame)
	}
}

// The real session_info carries fields the gateway does not model; they must
// survive to the page untouched.
func TestSessionInfoIsKeptVerbatim(t *testing.T) {
	f := newFakeSprite(t)
	f.sessionInfo = `{"type":"session_info","session_id":"192","command":"bash","created":1787948345,"cols":120,"rows":40,"is_owner":true,"tty":true}`
	client := testClient(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := client.Dial(ctx, "sprite", DialOptions{Cmd: []string{"bash"}})
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	if conn.SessionID != "192" {
		t.Fatalf("SessionID = %q, want 192", conn.SessionID)
	}
	if string(conn.SessionInfo) != f.sessionInfo {
		t.Fatalf("SessionInfo = %s", conn.SessionInfo)
	}
}

func TestBearerHeaderOnlyOnTheAPIHost(t *testing.T) {
	base, _ := url.Parse("https://api.sprites.dev")
	client := NewHTTPClient(base, "secret-token", slog.New(slog.DiscardHandler))

	cases := map[string]bool{
		"https://api.sprites.dev/v1/sprites/x/exec": true,
		"wss://api.sprites.dev/v1/sprites/x/exec":   true, // the same endpoint
		"http://api.sprites.dev/v1/sprites/x/exec":  false,
		"https://api.sprites.dev.evil.net/v1":       false,
		"https://evil.example.com/v1":               false,
	}
	for raw, want := range cases {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		header := http.Header{}
		if got := client.authorize(header, u); got != want {
			t.Errorf("authorize(%q) = %v, want %v", raw, got, want)
		}
		if want && header.Get("Authorization") != "Bearer secret-token" {
			t.Errorf("authorize(%q) did not set the header", raw)
		}
		if !want && header.Get("Authorization") != "" {
			t.Errorf("authorize(%q) leaked the token", raw)
		}
	}
}

func TestListSessionsParsesTheEnvelope(t *testing.T) {
	f := newFakeSprite(t)
	f.listBody = `{"count":2,"sessions":[
		{"id":"180","command":"bash","workdir":"/home/sprite","created":"2026-08-28T19:58:36Z",
		 "last_activity":"2026-08-28T20:01:00Z","tty":true,"is_active":true,"bytes_per_second":12.5},
		{"id":"186","command":"sleep 900","workdir":"/","created":"2026-08-28T19:00:00Z",
		 "last_activity":"2026-08-28T19:00:05Z","tty":false,"is_active":false,"bytes_per_second":0}]}`
	client := testClient(t, f)

	sessions, err := client.ListSessions(context.Background(), "sprite")
	if err != nil {
		t.Fatalf("ListSessions() error = %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("got %d sessions, want 2", len(sessions))
	}
	first := sessions[0]
	if first.ID != "180" || first.Command != "bash" || first.Workdir != "/home/sprite" {
		t.Fatalf("first session = %+v", first)
	}
	if !first.TTY || !first.Active || first.BytesPerSecond != 12.5 {
		t.Fatalf("first session flags = %+v", first)
	}
	if first.Created.IsZero() || first.LastActivity.IsZero() {
		t.Fatalf("timestamps not parsed: %+v", first)
	}
	if f.lastRequest().Auth != "Bearer test-token" {
		t.Fatal("list request was not authorized")
	}
}

func TestListSessionsRejectsErrorStatus(t *testing.T) {
	f := newFakeSprite(t)
	f.Server.Close()
	client := testClient(t, f)
	if _, err := client.ListSessions(context.Background(), "sprite"); err == nil {
		t.Fatal("expected an error from a dead sprite")
	}
}

func TestKillTreats200And410AsSuccess(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusGone} {
		f := newFakeSprite(t)
		f.killStatus = status
		client := testClient(t, f)
		if err := client.Kill(context.Background(), "sprite", "180", "TERM", 10*time.Second); err != nil {
			t.Fatalf("Kill() with status %d error = %v", status, err)
		}
		if len(f.kills) != 1 {
			t.Fatalf("expected one kill, got %d", len(f.kills))
		}
		kill := f.kills[0]
		if kill.Sprite != "sprite" || kill.ID != "180" || kill.Signal != "TERM" || kill.Timeout != "10s" {
			t.Fatalf("kill = %+v", kill)
		}
		if kill.Auth != "Bearer test-token" {
			t.Fatal("kill request was not authorized")
		}
	}
}

func TestKillReportsOtherStatuses(t *testing.T) {
	f := newFakeSprite(t)
	f.killStatus = http.StatusInternalServerError
	client := testClient(t, f)
	if err := client.Kill(context.Background(), "sprite", "180", "TERM", 0); err == nil {
		t.Fatal("expected an error for a 500")
	}
}

func TestSpriteName(t *testing.T) {
	cases := []struct {
		upstream string
		orgID    string
		want     string
		ok       bool
	}{
		{"https://fly-auth-test-blgdk.sprites.app", "blgdk", "fly-auth-test", true},
		{"https://fly-auth-test-blgdk.sprites.app", "", "fly-auth-test-blgdk", true},
		{"https://fly-auth-test-blgdk.sprites.app", "other", "fly-auth-test-blgdk", true},
		{"https://igor-abc12.sprites.app/", "abc12", "igor", true},
		{"https://example.com", "blgdk", "", false},
		{"https://sprites.app", "", "", false},
		{"https://a.b.sprites.app", "", "", false},
		{"", "", "", false},
	}
	for _, tc := range cases {
		got, ok := SpriteName(tc.upstream, tc.orgID)
		if got != tc.want || ok != tc.ok {
			t.Errorf("SpriteName(%q, %q) = (%q, %v), want (%q, %v)", tc.upstream, tc.orgID, got, ok, tc.want, tc.ok)
		}
	}
}

func TestFakeClientListsAndKills(t *testing.T) {
	fake := NewFakeClient()
	sessions, err := fake.ListSessions(context.Background(), "sandbox")
	if err != nil || len(sessions) != 2 {
		t.Fatalf("ListSessions() = %d sessions, err = %v", len(sessions), err)
	}
	if err := fake.Kill(context.Background(), "sandbox", sessions[0].ID, "TERM", time.Second); err != nil {
		t.Fatalf("Kill() error = %v", err)
	}
	remaining, _ := fake.ListSessions(context.Background(), "sandbox")
	if len(remaining) != 1 {
		t.Fatalf("expected one session left, got %d", len(remaining))
	}
	if _, err := fake.Dial(context.Background(), "sandbox", DialOptions{}); err == nil {
		t.Fatal("FakeClient.Dial must fail")
	}
}
