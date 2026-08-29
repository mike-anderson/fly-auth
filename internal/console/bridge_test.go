package console

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// bridged stands up a gateway-shaped server: it accepts a browser socket,
// dials the fake sprite, and relays between them. The returned channel
// carries the BridgeResult once the relay ends.
func bridged(t *testing.T, f *fakeSprite, opts BridgeOptions) (*websocket.Conn, <-chan BridgeResult) {
	t.Helper()
	client := testClient(t, f)
	results := make(chan BridgeResult, 1)

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		browser, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			t.Errorf("accept browser: %v", err)
			return
		}
		defer browser.CloseNow()
		upstream, err := client.Dial(r.Context(), "sprite", DialOptions{Cmd: []string{"bash"}})
		if err != nil {
			t.Errorf("dial upstream: %v", err)
			return
		}
		results <- Bridge(r.Context(), browser, upstream, opts)
	}))
	t.Cleanup(gateway.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(gateway.URL, "http"), nil)
	if err != nil {
		t.Fatalf("browser dial: %v", err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn, results
}

func readText(t *testing.T, conn *websocket.Conn) serverMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg serverMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatalf("decode %q: %v", data, err)
		}
		return msg
	}
}

func writeFrame(t *testing.T, conn *websocket.Conn, typ websocket.MessageType, data string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, typ, []byte(data)); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func TestBridgeAnnouncesSessionAndRelaysBothWays(t *testing.T) {
	f := newFakeSprite(t)
	browser, results := bridged(t, f, BridgeOptions{Logger: slog.New(slog.DiscardHandler)})

	if info := readText(t, browser); info.Type != msgSessionInfo || info.SessionID != "new-1" {
		t.Fatalf("first frame = %+v, want session_info for new-1", info)
	}

	writeFrame(t, browser, websocket.MessageBinary, "ls -la\r")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	typ, echoed, err := browser.Read(ctx)
	if err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if typ != websocket.MessageBinary || string(echoed) != "ls -la\r" {
		t.Fatalf("echo = (%v, %q)", typ, echoed)
	}

	browser.Close(websocket.StatusNormalClosure, "done")
	result := <-results
	if result.Reason != ReasonBrowser {
		t.Fatalf("reason = %q, want %q", result.Reason, ReasonBrowser)
	}
	if result.BytesToUpstream != 7 || result.BytesToBrowser != 7 {
		t.Fatalf("byte counters = %d/%d", result.BytesToUpstream, result.BytesToBrowser)
	}
	if result.ExitCode != -1 {
		t.Fatalf("ExitCode = %d, want -1 (no exit observed)", result.ExitCode)
	}
	if len(f.kills) != 0 {
		t.Fatal("a detaching browser must not kill the session")
	}
}

func TestBridgeForwardsValidControlAndDropsTheRest(t *testing.T) {
	f := newFakeSprite(t)
	browser, results := bridged(t, f, BridgeOptions{Logger: slog.New(slog.DiscardHandler)})
	readText(t, browser) // session_info

	// Dropped: not JSON, unknown type, out-of-range resize, unlisted signal.
	writeFrame(t, browser, websocket.MessageText, "not json")
	writeFrame(t, browser, websocket.MessageText, `{"type":"exec","cmd":"rm -rf /"}`)
	writeFrame(t, browser, websocket.MessageText, `{"type":"resize","cols":100000,"rows":24}`)
	writeFrame(t, browser, websocket.MessageText, `{"type":"resize","cols":0,"rows":0}`)
	writeFrame(t, browser, websocket.MessageText, `{"type":"signal","signal":"USR1"}`)
	// Accepted.
	writeFrame(t, browser, websocket.MessageText, `{"type":"resize","cols":120,"rows":40,"extra":"ignored"}`)

	if ack := readText(t, browser); ack.Type != msgError || ack.Error != "resized 120x40" {
		t.Fatalf("resize ack = %+v", ack)
	}
	writeFrame(t, browser, websocket.MessageText, `{"type":"signal","signal":"INT"}`)
	// Round-trip another resize so the signal is guaranteed to have landed.
	writeFrame(t, browser, websocket.MessageText, `{"type":"resize","cols":80,"rows":24}`)
	if ack := readText(t, browser); ack.Error != "resized 80x24" {
		t.Fatalf("second resize ack = %+v", ack)
	}

	browser.Close(websocket.StatusNormalClosure, "done")
	result := <-results
	if result.Dropped != 5 {
		t.Fatalf("Dropped = %d, want 5", result.Dropped)
	}

	f.mu.Lock()
	got := append([]string(nil), f.controls...)
	f.mu.Unlock()
	want := []string{
		`{"type":"resize","cols":120,"rows":40}`,
		`{"type":"signal","signal":"INT"}`,
		`{"type":"resize","cols":80,"rows":24}`,
	}
	if len(got) != len(want) {
		t.Fatalf("sprite saw %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("control %d = %s, want %s", i, got[i], want[i])
		}
	}
}

func TestBridgePropagatesExit(t *testing.T) {
	f := newFakeSprite(t)
	browser, results := bridged(t, f, BridgeOptions{Logger: slog.New(slog.DiscardHandler)})
	readText(t, browser) // session_info

	writeFrame(t, browser, websocket.MessageBinary, "exit\r")
	exit := readText(t, browser)
	if exit.Type != msgExit || exit.ExitCode != 7 {
		t.Fatalf("exit frame = %+v", exit)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := browser.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("expected a normal closure after exit, got %v", err)
	}

	result := <-results
	if result.Reason != ReasonExit || result.ExitCode != 7 {
		t.Fatalf("result = %+v", result)
	}
}

func TestBridgeDetachesOnIdleWithoutKillingTheSession(t *testing.T) {
	f := newFakeSprite(t)
	browser, results := bridged(t, f, BridgeOptions{
		IdleTimeout: 100 * time.Millisecond,
		Logger:      slog.New(slog.DiscardHandler),
	})
	readText(t, browser) // session_info

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	typ, data, err := browser.Read(ctx)
	if err != nil {
		t.Fatalf("read detached: %v", err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("expected a text frame, got %v", typ)
	}
	var msg struct {
		Type   string `json:"type"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("decode %q: %v", data, err)
	}
	if msg.Type != msgDetached || msg.Reason != "idle" {
		t.Fatalf("detach frame = %+v", msg)
	}
	if _, _, err := browser.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("expected a normal closure after the idle detach, got %v", err)
	}

	result := <-results
	if result.Reason != ReasonIdle {
		t.Fatalf("reason = %q, want %q", result.Reason, ReasonIdle)
	}
	// The upstream socket closed, but nothing killed the session: a TTY
	// session must survive a detached browser.
	f.mu.Lock()
	closed, kills := f.closedSessions, len(f.kills)
	f.mu.Unlock()
	if closed != 1 {
		t.Fatalf("upstream sessions closed = %d, want 1", closed)
	}
	if kills != 0 {
		t.Fatalf("idle detach must not kill the session (kills=%d)", kills)
	}
}

func TestBridgeIdleTimerResetsOnBrowserActivity(t *testing.T) {
	f := newFakeSprite(t)
	browser, results := bridged(t, f, BridgeOptions{
		IdleTimeout: 200 * time.Millisecond,
		Logger:      slog.New(slog.DiscardHandler),
	})
	readText(t, browser) // session_info

	for i := 0; i < 4; i++ {
		writeFrame(t, browser, websocket.MessageBinary, "x")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if _, _, err := browser.Read(ctx); err != nil {
			cancel()
			t.Fatalf("echo %d: %v", i, err)
		}
		cancel()
		time.Sleep(80 * time.Millisecond)
	}

	browser.Close(websocket.StatusNormalClosure, "done")
	if result := <-results; result.Reason != ReasonBrowser {
		t.Fatalf("reason = %q, want %q (typing must hold the session open)", result.Reason, ReasonBrowser)
	}
}

func TestValidateControl(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`{"type":"resize","cols":80,"rows":24}`, `{"type":"resize","cols":80,"rows":24}`},
		{`{"type":"resize","cols":500,"rows":500}`, `{"type":"resize","cols":500,"rows":500}`},
		{`{"type":"signal","signal":"KILL"}`, `{"type":"signal","signal":"KILL"}`},
		{`{"type":"resize","cols":501,"rows":24}`, ""},
		{`{"type":"resize","cols":80}`, ""},
		{`{"type":"signal","signal":"USR1"}`, ""},
		{`{"type":"signal","signal":""}`, ""},
		{`{"type":"session_info"}`, ""},
		{`nonsense`, ""},
		{``, ""},
	}
	for _, tc := range cases {
		got, ok := validateControl([]byte(tc.in))
		if tc.want == "" {
			if ok {
				t.Errorf("validateControl(%q) accepted it as %s", tc.in, got)
			}
			continue
		}
		if !ok || string(got) != tc.want {
			t.Errorf("validateControl(%q) = (%s, %v), want %s", tc.in, got, ok, tc.want)
		}
	}
}
