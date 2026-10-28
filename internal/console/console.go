// Package console speaks the Fly Sprites exec/TTY WebSocket protocol on behalf
// of a browser terminal: an API client, a Conn that hides the session_info
// handshake and keepalive pings, and a Bridge that relays frames between a
// browser socket and an upstream session. Protocol reference:
// docs/CONSOLE_PROTOCOL.md.
package console

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"fly-auth/internal/spriteapi"

	"github.com/coder/websocket"
)

// Session is one exec session on a sprite. It is relayed to the browser
// unchanged, so the JSON tags are the Sprites API's own.
type Session struct {
	ID           string    `json:"id"`
	Command      string    `json:"command"`
	Workdir      string    `json:"workdir"`
	Active       bool      `json:"is_active"`
	Created      time.Time `json:"created"`
	LastActivity time.Time `json:"last_activity"`
}

type sessionList struct {
	Sessions []Session `json:"sessions"`
}

// DialOptions describes the session to open. A non-empty SessionID attaches to
// an existing session and every other field is ignored.
type DialOptions struct {
	SessionID string
	Cmd       []string
	Rows      int
	Cols      int
	Env       []string
	Dir       string
}

// Client is the slice of the Sprites API the console feature needs.
type Client interface {
	ListSessions(ctx context.Context, sprite string) ([]Session, error)
	Dial(ctx context.Context, sprite string, opts DialOptions) (*Conn, error)
	Kill(ctx context.Context, sprite, id string) error
	// Statuses maps each sprite's API name to its state.
	Statuses(ctx context.Context) (map[string]SpriteStatus, error)
}

// SpriteStatus is one sprite's state as the Sprites API lists it. Status is
// cold, warm or running; the API clears both times once a sprite goes cold.
type SpriteStatus struct {
	Status        string     `json:"status"`
	LastRunningAt *time.Time `json:"last_running_at"`
	LastWarmingAt *time.Time `json:"last_warming_at"`
}

// Frame is one WebSocket message: raw PTY bytes when Binary, otherwise a JSON
// control message.
type Frame struct {
	Binary bool
	Data   []byte
}

// Message types carried by text frames.
const (
	msgSessionInfo = "session_info"
	msgExit        = "exit"
	msgError       = "error"
	msgResize      = "resize"
	msgSignal      = "signal"
	msgDetached    = "detached"
)

// serverMessage is the union of the text frames the server sends.
type serverMessage struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id,omitempty"`
	TTY       bool   `json:"tty,omitempty"`
	ExitCode  int    `json:"exit_code,omitempty"`
	Error     string `json:"error,omitempty"`
}

// controlMessage is a client-to-server text frame.
type controlMessage struct {
	Type   string `json:"type"`
	Cols   int    `json:"cols,omitempty"`
	Rows   int    `json:"rows,omitempty"`
	Signal string `json:"signal,omitempty"`
}

// sessionInfoTimeout bounds the wait for the server's first text frame, which
// includes waking a cold sprite.
const sessionInfoTimeout = 15 * time.Second

// Conn wraps an upstream exec WebSocket. It is safe for one reader and one
// writer goroutine, which is exactly what Bridge uses.
type Conn struct {
	SessionID string
	// SessionInfo is the raw session_info frame. The server sends more fields
	// than the gateway models, so the bridge replays these bytes rather than a
	// reconstruction.
	SessionInfo []byte

	ws *websocket.Conn
	// pending holds frames that arrived before session_info, so no output is
	// lost to the handshake.
	pending []Frame

	closeOnce sync.Once
	stop      chan struct{}
}

func newConn(ws *websocket.Conn) *Conn {
	// Terminal output is unbounded; the default read limit would kill the
	// session on a large burst.
	ws.SetReadLimit(-1)
	c := &Conn{ws: ws, stop: make(chan struct{})}
	go spriteapi.KeepAlive(ws, c.stop)
	return c
}

// Read returns the next frame, replaying anything buffered during the
// session_info handshake first.
func (c *Conn) Read(ctx context.Context) (Frame, error) {
	if len(c.pending) > 0 {
		frame := c.pending[0]
		c.pending = c.pending[1:]
		return frame, nil
	}
	typ, data, err := c.ws.Read(ctx)
	if err != nil {
		return Frame{}, err
	}
	return Frame{Binary: typ == websocket.MessageBinary, Data: data}, nil
}

func (c *Conn) Write(ctx context.Context, frame Frame) error {
	typ := websocket.MessageText
	if frame.Binary {
		typ = websocket.MessageBinary
	}
	return c.ws.Write(ctx, typ, frame.Data)
}

// Close closes the upstream socket. It never kills the remote session: a TTY
// session outlives its client so a detached browser can re-attach.
func (c *Conn) Close(code websocket.StatusCode, reason string) error {
	var err error
	c.closeOnce.Do(func() {
		close(c.stop)
		err = c.ws.Close(code, reason)
	})
	return err
}

// waitSessionInfo consumes frames until the server announces the session.
func (c *Conn) waitSessionInfo(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, sessionInfoTimeout)
	defer cancel()
	for {
		typ, data, err := c.ws.Read(ctx)
		if err != nil {
			return fmt.Errorf("waiting for session_info: %w", err)
		}
		if typ == websocket.MessageBinary {
			c.pending = append(c.pending, Frame{Binary: true, Data: append([]byte(nil), data...)})
			continue
		}
		var msg serverMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		switch msg.Type {
		case msgSessionInfo:
			c.SessionID = msg.SessionID
			c.SessionInfo = append([]byte(nil), data...)
			return nil
		case msgError:
			return fmt.Errorf("sprite refused the session: %s", msg.Error)
		default:
			c.pending = append(c.pending, Frame{Data: append([]byte(nil), data...)})
		}
	}
}

// WaitExit reads the session until the command exits, discarding its output,
// and returns the exit code. It fails with ctx's error if the command is
// still running when ctx ends.
func (c *Conn) WaitExit(ctx context.Context) (int, error) {
	for {
		frame, err := c.Read(ctx)
		if err != nil {
			return 0, err
		}
		if frame.Binary {
			continue
		}
		var msg serverMessage
		if json.Unmarshal(frame.Data, &msg) == nil && msg.Type == msgExit {
			return msg.ExitCode, nil
		}
	}
}
