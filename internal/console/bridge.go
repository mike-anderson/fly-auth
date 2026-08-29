package console

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// defaultMaxFrame bounds a single browser frame. Terminal input is keystrokes
// and pastes; anything larger is not a terminal.
const defaultMaxFrame = 64 << 10

// allowedSignals is the set a browser may send. It is an allowlist because a
// signal name goes straight to the remote process.
var allowedSignals = map[string]bool{
	"INT": true, "TERM": true, "HUP": true, "QUIT": true, "KILL": true, "WINCH": true,
}

// Bridge reasons.
const (
	ReasonExit      = "exit"
	ReasonIdle      = "idle"
	ReasonBrowser   = "browser_closed"
	ReasonUpstream  = "upstream_closed"
	ReasonCancelled = "cancelled"
)

// BridgeOptions tunes one relay.
type BridgeOptions struct {
	// IdleTimeout detaches a browser that has sent nothing for this long, so
	// both the sprite and the gateway machine can go idle. Zero disables it.
	IdleTimeout time.Duration
	Logger      *slog.Logger
	// MaxFrame is the largest browser frame accepted, in bytes.
	MaxFrame int
}

// BridgeResult is what the handler logs when the relay ends.
type BridgeResult struct {
	BytesToUpstream int64
	BytesToBrowser  int64
	// Dropped counts browser frames rejected by control validation.
	Dropped int64
	Reason  string
	// ExitCode is -1 unless the server sent an exit message.
	ExitCode int
}

// Bridge relays frames between a browser socket and an attached upstream
// session until one side closes, the process exits, or the browser goes idle.
//
// TTY framing is raw: binary frames pass through verbatim in both directions.
// Text frames are control messages — the browser's are validated and
// re-serialised (so nothing unrecognised reaches the sprite), and the
// server's are forwarded only for the three types the page understands.
func Bridge(ctx context.Context, browser *websocket.Conn, upstream *Conn, opts BridgeOptions) BridgeResult {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	maxFrame := opts.MaxFrame
	if maxFrame <= 0 {
		maxFrame = defaultMaxFrame
	}
	// An oversized frame fails the read outright rather than being truncated
	// or counted: terminal input is keystrokes and pastes, so anything past
	// the limit is not a terminal and the session is better ended than
	// half-delivered.
	browser.SetReadLimit(int64(maxFrame))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		toUpstream atomic.Int64
		toBrowser  atomic.Int64
		dropped    atomic.Int64
		exitCode   atomic.Int64
		reasonMu   sync.Mutex
		reason     string
	)
	exitCode.Store(-1)
	setReason := func(r string) {
		reasonMu.Lock()
		if reason == "" {
			reason = r
		}
		reasonMu.Unlock()
	}

	writeBrowser := func(binary bool, data []byte) error {
		typ := websocket.MessageText
		if binary {
			typ = websocket.MessageBinary
		}
		writeCtx, writeCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer writeCancel()
		return browser.Write(writeCtx, typ, data)
	}

	// The page learns its session id from the upstream session_info, replayed
	// here as the very first frame it sees. The server's own bytes are used
	// when available so fields the gateway does not model (command, created,
	// cols, rows, is_owner) still reach the page. On a path-form attach the
	// server then replays the session's scrollback as ordinary binary frames;
	// those need no special handling, they are relayed like any other output.
	info := upstream.SessionInfo
	if len(info) == 0 {
		info, _ = json.Marshal(serverMessage{Type: msgSessionInfo, SessionID: upstream.SessionID, TTY: true})
	}
	if len(info) > 0 {
		if err := writeBrowser(false, info); err != nil {
			logger.Debug("console: browser closed before session_info", "err", err)
		}
	}

	activity := make(chan struct{}, 1)
	touch := func() {
		select {
		case activity <- struct{}{}:
		default:
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)

	// Browser -> upstream: keystrokes verbatim, control messages validated.
	go func() {
		defer wg.Done()
		defer func() {
			_ = upstream.Close(websocket.StatusNormalClosure, "browser detached")
		}()
		for {
			typ, data, err := browser.Read(ctx)
			if err != nil {
				// Only claim the browser ended the session if it did: closing
				// the upstream first makes this read fail too, and the reason
				// the caller logs should name whichever side really went.
				setReason(ReasonBrowser)
				return
			}
			touch()
			if typ == websocket.MessageBinary {
				if err := upstream.Write(ctx, Frame{Binary: true, Data: data}); err != nil {
					return
				}
				toUpstream.Add(int64(len(data)))
				continue
			}
			control, ok := validateControl(data)
			if !ok {
				dropped.Add(1)
				continue
			}
			if err := upstream.Write(ctx, Frame{Data: control}); err != nil {
				return
			}
		}
	}()

	// Upstream -> browser: output verbatim, known control frames forwarded.
	go func() {
		defer wg.Done()
		defer func() {
			_ = browser.Close(websocket.StatusNormalClosure, "upstream closed")
		}()
		for {
			frame, err := upstream.Read(ctx)
			if err != nil {
				// Same as the browser pump: name this side only when its own
				// read failed, not when it was torn down by the other one.
				setReason(ReasonUpstream)
				return
			}
			if frame.Binary {
				if err := writeBrowser(true, frame.Data); err != nil {
					return
				}
				toBrowser.Add(int64(len(frame.Data)))
				continue
			}
			var msg serverMessage
			if err := json.Unmarshal(frame.Data, &msg); err != nil {
				continue
			}
			switch msg.Type {
			case msgSessionInfo, msgError:
				_ = writeBrowser(false, frame.Data)
			case msgExit:
				exitCode.Store(int64(msg.ExitCode))
				setReason(ReasonExit)
				_ = writeBrowser(false, frame.Data)
				_ = browser.Close(websocket.StatusNormalClosure, "exited")
				return
			default:
				// Port notifications and anything else the page has no use
				// for stop here.
			}
		}
	}()

	pumpsDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(pumpsDone)
	}()

	if opts.IdleTimeout > 0 {
		timer := time.NewTimer(opts.IdleTimeout)
	idle:
		for {
			select {
			case <-pumpsDone:
				break idle
			case <-ctx.Done():
				setReason(ReasonCancelled)
				break idle
			case <-activity:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(opts.IdleTimeout)
			case <-timer.C:
				setReason(ReasonIdle)
				if detached, err := json.Marshal(map[string]string{"type": msgDetached, "reason": "idle"}); err == nil {
					_ = writeBrowser(false, detached)
				}
				_ = browser.Close(websocket.StatusNormalClosure, "idle")
				// The upstream socket closes, the session does not: a TTY
				// session survives a detached client and can be re-attached.
				_ = upstream.Close(websocket.StatusNormalClosure, "idle")
				break idle
			}
		}
		timer.Stop()
	}

	<-pumpsDone
	_ = browser.Close(websocket.StatusNormalClosure, "closed")
	_ = upstream.Close(websocket.StatusNormalClosure, "closed")

	reasonMu.Lock()
	final := reason
	reasonMu.Unlock()
	return BridgeResult{
		BytesToUpstream: toUpstream.Load(),
		BytesToBrowser:  toBrowser.Load(),
		Dropped:         dropped.Load(),
		Reason:          final,
		ExitCode:        int(exitCode.Load()),
	}
}

// validateControl parses a browser text frame and returns a canonical
// re-serialisation of it. Anything malformed, out of range, or outside the
// two supported types is rejected: the sprite only ever sees fields the
// gateway itself wrote.
func validateControl(data []byte) ([]byte, bool) {
	var msg controlMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, false
	}
	switch msg.Type {
	case msgResize:
		if msg.Rows < 1 || msg.Rows > 500 || msg.Cols < 1 || msg.Cols > 500 {
			return nil, false
		}
		out, err := json.Marshal(controlMessage{Type: msgResize, Cols: msg.Cols, Rows: msg.Rows})
		return out, err == nil
	case msgSignal:
		if !allowedSignals[msg.Signal] {
			return nil, false
		}
		out, err := json.Marshal(controlMessage{Type: msgSignal, Signal: msg.Signal})
		return out, err == nil
	default:
		return nil, false
	}
}
