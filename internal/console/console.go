// Package console speaks the Fly Sprites exec/TTY WebSocket protocol on
// behalf of a browser terminal. It owns three things: an HTTP/WebSocket
// client for the Sprites API (list, attach, kill), a Conn that hides the
// session_info handshake and keepalive pings, and Bridge, which relays frames
// between a browser socket and an upstream session.
//
// Protocol reference: docs/CONSOLE_PROTOCOL.md and docs/CONSOLE_SPIKE.md.
// Two facts from the spike drive the design:
//
//  1. Console sessions must allocate a TTY. Non-TTY sessions die with their
//     client; TTY sessions survive a detach and can be re-attached by id.
//  2. In TTY mode the binary framing is *raw* PTY bytes in both directions —
//     no stream-id prefix. Text frames carry JSON control messages.
package console

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Session is one exec session on a sprite, as reported by
// GET /v1/sprites/{sprite}/exec. The JSON tags match the API exactly.
type Session struct {
	ID             string    `json:"id"`
	Command        string    `json:"command"`
	Workdir        string    `json:"workdir"`
	Created        time.Time `json:"created"`
	LastActivity   time.Time `json:"last_activity"`
	TTY            bool      `json:"tty"`
	Active         bool      `json:"is_active"`
	BytesPerSecond float64   `json:"bytes_per_second"`
}

// sessionList is the list endpoint's envelope. count is redundant with the
// array but the API sends it, so it is modelled rather than ignored.
type sessionList struct {
	Count    int       `json:"count"`
	Sessions []Session `json:"sessions"`
}

// DialOptions describes the session to open. A non-empty SessionID attaches
// to an existing session and every other field is ignored, mirroring the
// server: cmd/env/dir are new-session parameters only.
type DialOptions struct {
	SessionID string
	Cmd       []string
	Rows      int
	Cols      int
	Env       []string
	Dir       string
}

// Client is the slice of the Sprites API the console feature needs. The app
// package depends on this interface so tests and the preview server can
// substitute fakes.
type Client interface {
	ListSessions(ctx context.Context, sprite string) ([]Session, error)
	Dial(ctx context.Context, sprite string, opts DialOptions) (*Conn, error)
	Kill(ctx context.Context, sprite, id, signal string, timeout time.Duration) error
}

// Frame is one WebSocket message. In TTY mode binary frames are raw PTY
// bytes and text frames are JSON control messages.
type Frame struct {
	Binary bool
	Data   []byte
}

// Server-to-client message types the gateway understands. Anything else
// (port_opened, port_closed, future additions) is dropped by the bridge
// rather than forwarded, so the browser never has to parse the open set.
const (
	msgSessionInfo = "session_info"
	msgExit        = "exit"
	msgError       = "error"
	msgResize      = "resize"
	msgSignal      = "signal"
	msgDetached    = "detached"
)

// serverMessage is the union of the text frames the server sends. Fields not
// present in a given type stay zero.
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

// sessionInfoTimeout bounds the wait for the server's first text frame. A
// cold sprite takes 1-2s to wake, so this is deliberately generous.
const sessionInfoTimeout = 15 * time.Second

// pingInterval matches the SDK's cadence (docs/CONSOLE_PROTOCOL.md §9).
const pingInterval = 15 * time.Second

// Conn wraps an upstream exec WebSocket. It is safe for one reader and one
// writer goroutine, which is exactly what Bridge uses.
type Conn struct {
	// SessionID is filled from the server's session_info frame before Dial
	// returns, so callers always know which session they are attached to.
	SessionID string
	// SessionInfo is the raw session_info frame. The server sends more than
	// the gateway models (command, created, cols, rows, is_owner), so the
	// bridge replays these bytes to the browser rather than a reconstruction.
	SessionInfo []byte

	ws *websocket.Conn

	// pending holds frames that arrived before session_info (TTY scrollback
	// and unrecognised text) so no output is lost to the handshake.
	pending []Frame

	closeOnce sync.Once
	stop      chan struct{}
}

func newConn(ws *websocket.Conn) *Conn {
	// Terminal output is unbounded; the default 32KiB read limit would kill
	// the session on a large burst.
	ws.SetReadLimit(-1)
	c := &Conn{ws: ws, stop: make(chan struct{})}
	go c.pingLoop()
	return c
}

// pingLoop keeps the upstream connection alive (and the sprite awake) for as
// long as the session is attached.
func (c *Conn) pingLoop() {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := c.ws.Ping(ctx)
			cancel()
			if err != nil {
				return
			}
		}
	}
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

// Write sends one frame upstream.
func (c *Conn) Write(ctx context.Context, frame Frame) error {
	typ := websocket.MessageText
	if frame.Binary {
		typ = websocket.MessageBinary
	}
	return c.ws.Write(ctx, typ, frame.Data)
}

// Close closes the upstream socket. It never kills the remote session: a TTY
// session outlives its client on purpose, so a detached browser can come
// back to it.
func (c *Conn) Close(code websocket.StatusCode, reason string) error {
	var err error
	c.closeOnce.Do(func() {
		close(c.stop)
		err = c.ws.Close(code, reason)
	})
	return err
}

// waitSessionInfo consumes frames until the server announces the session.
// Binary frames seen during this phase are TTY scrollback and are buffered.
func (c *Conn) waitSessionInfo(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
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
