package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"fly-auth/internal/spriteapi"

	"github.com/coder/websocket"
)

// subscribeTimeout bounds the wait for the server's subscribed frame, which
// includes waking a cold sprite.
const subscribeTimeout = 15 * time.Second

// Event is one filesystem change reported by the sprite; JSON tags are the
// API's own.
type Event struct {
	Path      string    `json:"path"`
	Event     string    `json:"event"`
	Timestamp time.Time `json:"timestamp"`
	Size      int64     `json:"size,omitempty"`
	IsDir     bool      `json:"isDir,omitempty"`
}

// watchFrame is a server-to-client frame. Only "event" carries a change;
// "error" carries its reason in Message.
type watchFrame struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Event
}

// subscribeFrame asks the server for changes under Paths.
type subscribeFrame struct {
	Type      string   `json:"type"`
	Paths     []string `json:"paths"`
	Recursive bool     `json:"recursive"`
}

// Watch subscribes to changes under path.
func (c *HTTPClient) Watch(ctx context.Context, sprite, path string, recursive bool) (Watcher, error) {
	// Query parameters are ignored by the watch endpoint; the subscription
	// travels as the first frame instead.
	target := c.WSURL(spriteapi.SpritePath(sprite, "/fs/watch"), nil)
	ws, err := c.DialWS(ctx, c.dialHTTP, target)
	if err != nil {
		return nil, fmt.Errorf("watch %s: %w", path, err)
	}
	watch := &wsWatch{ws: ws, stop: make(chan struct{})}
	if err := watch.subscribe(ctx, path, recursive); err != nil {
		_ = ws.Close(websocket.StatusInternalError, "subscribe failed")
		return nil, err
	}
	go spriteapi.KeepAlive(ws, watch.stop)
	return watch, nil
}

// wsWatch is a live subscription on an upstream WebSocket.
type wsWatch struct {
	ws   *websocket.Conn
	stop chan struct{}

	closeOnce sync.Once
	closeErr  error
}

func (s *wsWatch) subscribe(ctx context.Context, path string, recursive bool) error {
	ctx, cancel := context.WithTimeout(ctx, subscribeTimeout)
	defer cancel()

	// A frame that is not JSON closes the connection, so the request is
	// marshalled rather than formatted.
	frame, err := json.Marshal(subscribeFrame{Type: "subscribe", Paths: []string{path}, Recursive: recursive})
	if err != nil {
		return fmt.Errorf("watch %s: encode: %w", path, err)
	}
	if err := s.ws.Write(ctx, websocket.MessageText, frame); err != nil {
		return fmt.Errorf("watch %s: subscribe: %w", path, err)
	}
	for {
		var answer watchFrame
		if err := s.read(ctx, &answer); err != nil {
			return fmt.Errorf("watch %s: waiting for subscribed: %w", path, err)
		}
		switch answer.Type {
		case "subscribed":
			return nil
		case "error":
			message := answer.Message
			if message == "" {
				message = "no reason given"
			}
			return fmt.Errorf("watch %s: subscribe refused: %s", path, message)
		}
	}
}

// read decodes the next text frame, skipping anything that is not JSON.
func (s *wsWatch) read(ctx context.Context, out *watchFrame) error {
	for {
		typ, data, err := s.ws.Read(ctx)
		if err != nil {
			return err
		}
		if typ != websocket.MessageText {
			continue
		}
		*out = watchFrame{}
		if json.Unmarshal(data, out) == nil {
			return nil
		}
	}
}

// Next blocks until the next change, skipping the frames that are not events.
func (s *wsWatch) Next(ctx context.Context) (Event, error) {
	for {
		var frame watchFrame
		if err := s.read(ctx, &frame); err != nil {
			return Event{}, endOfWatch(ctx, err)
		}
		if frame.Type == "event" {
			return frame.Event, nil
		}
	}
}

// endOfWatch turns a closed or shut-down socket into io.EOF, so a caller can
// tell "the subscription ended" from a real failure.
func endOfWatch(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if websocket.CloseStatus(err) != -1 || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return io.EOF
	}
	return fmt.Errorf("watch: %w", err)
}

// Close stops the keepalive and the socket. Closing a subscription the server
// already ended is not an error: a caller's deferred Close must stay quiet.
func (s *wsWatch) Close() error {
	s.closeOnce.Do(func() {
		close(s.stop)
		err := s.ws.Close(websocket.StatusNormalClosure, "")
		if err != nil && !errors.Is(err, net.ErrClosed) && websocket.CloseStatus(err) == -1 {
			s.closeErr = err
		}
	})
	return s.closeErr
}
