package files

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// watchServer accepts one watch upgrade, records the subscribe frame and
// replays send after answering "subscribed".
type watchServer struct {
	*httptest.Server

	// hold keeps the socket open after the last frame; without it the handler
	// returns and the client sees a closed subscription.
	hold bool
	// answer is the first frame the server sends back, which the client waits
	// for before Watch returns.
	answer    string
	auth      string
	subscribe subscribeFrame
	send      []string
	accepted  chan struct{}
}

func newWatchServer(t *testing.T, send ...string) *watchServer {
	t.Helper()
	s := &watchServer{
		send:     send,
		hold:     true,
		answer:   `{"type":"subscribed","paths":["/home/sprite"]}`,
		accepted: make(chan struct{}),
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sprites/demo/fs/watch" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		s.auth = r.Header.Get("Authorization")
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if err := json.Unmarshal(data, &s.subscribe); err != nil {
			t.Errorf("subscribe frame %q: %v", data, err)
			return
		}
		close(s.accepted)
		for _, frame := range append([]string{s.answer}, s.send...) {
			if err := conn.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
				return
			}
		}
		// Reading until the client goes away keeps the socket open and lets
		// the library answer the client's close frame.
		for s.hold {
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *watchServer) client(t *testing.T) *HTTPClient {
	t.Helper()
	base, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	return NewHTTPClient(base, "tok")
}

func TestWatch(t *testing.T) {
	server := newWatchServer(t,
		`{"type":"ping"}`,
		`{"type":"event","path":"/home/sprite/new.txt","event":"chmod","timestamp":"2026-08-30T01:18:54Z","size":1}`,
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	watcher, err := server.client(t).Watch(ctx, "demo", "/home/sprite", true)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer watcher.Close()

	<-server.accepted
	if server.auth != "Bearer tok" {
		t.Fatalf("auth = %q", server.auth)
	}
	want := subscribeFrame{Type: "subscribe", Paths: []string{"/home/sprite"}, Recursive: true}
	if server.subscribe.Type != want.Type || server.subscribe.Recursive != want.Recursive ||
		strings.Join(server.subscribe.Paths, ",") != "/home/sprite" {
		t.Fatalf("subscribe = %+v", server.subscribe)
	}

	// The "ping" frame is not an event and must be skipped.
	event, err := watcher.Next(ctx)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if event.Path != "/home/sprite/new.txt" || event.Event != "chmod" || event.Size != 1 {
		t.Fatalf("event = %+v", event)
	}
	if event.Timestamp.Format(time.RFC3339) != "2026-08-30T01:18:54Z" {
		t.Fatalf("timestamp = %v", event.Timestamp)
	}
}

// A refusal must end the wait for "subscribed" instead of blocking until the
// subscribe timeout.
func TestWatchSubscribeRefused(t *testing.T) {
	tests := []struct {
		name  string
		frame string
		want  string
	}{
		{"with a message", `{"type":"error","message":"watch limit reached"}`, "watch limit reached"},
		{"without one", `{"type":"error"}`, "no reason given"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newWatchServer(t)
			server.answer = tt.frame
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			_, err := server.client(t).Watch(ctx, "demo", "/home/sprite", true)
			if err == nil {
				t.Fatal("Watch accepted a refused subscription")
			}
			if !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "/home/sprite") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestWatchClosedUpstream(t *testing.T) {
	server := newWatchServer(t)
	server.hold = false
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	watcher, err := server.client(t).Watch(ctx, "demo", "/home/sprite", false)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	<-server.accepted
	if server.subscribe.Recursive {
		t.Fatal("recursive was sent as true")
	}
	if _, err := watcher.Next(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("Next after close = %v, want io.EOF", err)
	}
	if err := watcher.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestFakeWatch(t *testing.T) {
	f := NewFakeClient()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	watcher, err := f.Watch(ctx, "demo", "/home/sprite", true)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer watcher.Close()

	if _, err := f.Write(ctx, "demo", "/home/sprite/app/new.txt", strings.NewReader("x"), 1); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Chmod(ctx, "demo", "/home/sprite/README.md", "600", false); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	// A change on another sprite must not reach this subscription.
	if _, err := f.Write(ctx, "other", "/home/sprite/x", strings.NewReader("x"), 1); err != nil {
		t.Fatalf("Write other: %v", err)
	}
	if err := f.Delete(ctx, "demo", "/home/sprite/README.md", false); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	want := []Event{
		{Path: "/home/sprite/app/new.txt", Event: "create"},
		{Path: "/home/sprite/README.md", Event: "chmod"},
		{Path: "/home/sprite/README.md", Event: "remove"},
	}
	for _, expected := range want {
		event, err := watcher.Next(ctx)
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if event.Path != expected.Path || event.Event != expected.Event {
			t.Fatalf("event = %+v, want %+v", event, expected)
		}
	}
}

func TestFakeWatchNonRecursive(t *testing.T) {
	f := NewFakeClient()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	watcher, err := f.Watch(ctx, "demo", "/home/sprite", false)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer watcher.Close()

	if _, err := f.Write(ctx, "demo", "/home/sprite/app/deep.txt", strings.NewReader("x"), 1); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := f.Write(ctx, "demo", "/home/sprite/top.txt", strings.NewReader("x"), 1); err != nil {
		t.Fatalf("Write: %v", err)
	}
	event, err := watcher.Next(ctx)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if event.Path != "/home/sprite/top.txt" {
		t.Fatalf("event = %+v; a nested change must not match", event)
	}
}

func TestFakeWatchCloseEndsNext(t *testing.T) {
	f := NewFakeClient()
	watcher, err := f.Watch(context.Background(), "demo", "/home/sprite", true)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if err := watcher.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := watcher.Next(context.Background()); !errors.Is(err, io.EOF) {
		t.Fatalf("Next after Close = %v, want io.EOF", err)
	}
	// A closed watcher must not receive, and Close must stay idempotent.
	if _, err := f.Write(context.Background(), "demo", "/home/sprite/x", strings.NewReader("x"), 1); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := watcher.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}
