package console

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// HTTPClient talks to the Sprites API over HTTPS and WSS.
type HTTPClient struct {
	base   *url.URL
	token  string
	logger *slog.Logger

	// http serves the JSON endpoints; dialHTTP is pinned to HTTP/1.1 because
	// a WebSocket upgrade cannot travel over an HTTP/2 connection (the SDK
	// does the same).
	http     *http.Client
	dialHTTP *http.Client
}

var _ Client = (*HTTPClient)(nil)

// NewHTTPClient builds a client for base (typically https://api.sprites.dev).
// The token is a Sprites API token; it is only ever sent to base's own
// scheme+host.
func NewHTTPClient(base *url.URL, token string, logger *slog.Logger) *HTTPClient {
	if logger == nil {
		logger = slog.Default()
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// An empty (non-nil) TLSNextProto disables HTTP/2 for this transport.
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	transport.ForceAttemptHTTP2 = false
	normalized := *base
	return &HTTPClient{
		base:     &normalized,
		token:    token,
		logger:   logger,
		http:     &http.Client{},
		dialHTTP: &http.Client{Transport: transport},
	}
}

// isAPIEndpoint reports whether u addresses the configured API. The token is
// attached only when this is true, so a redirect or a mis-built URL can never
// leak the credential to another host. ws/wss are compared as their http
// equivalents because a WebSocket dial URL is the same endpoint.
func (c *HTTPClient) isAPIEndpoint(u *url.URL) bool {
	if u == nil || c.base == nil {
		return false
	}
	return normalizeScheme(u.Scheme) == normalizeScheme(c.base.Scheme) &&
		strings.EqualFold(u.Host, c.base.Host)
}

func normalizeScheme(scheme string) string {
	switch strings.ToLower(scheme) {
	case "ws":
		return "http"
	case "wss":
		return "https"
	default:
		return strings.ToLower(scheme)
	}
}

// authorize sets the bearer header when, and only when, the request targets
// the API. It reports whether the header was set.
func (c *HTTPClient) authorize(header http.Header, u *url.URL) bool {
	if c.token == "" || !c.isAPIEndpoint(u) {
		return false
	}
	header.Set("Authorization", "Bearer "+c.token)
	return true
}

// apiURL builds an API URL with the given path and query.
func (c *HTTPClient) apiURL(path string, query url.Values) *url.URL {
	u := *c.base
	u.Path = strings.TrimRight(c.base.Path, "/") + path
	u.RawQuery = query.Encode()
	return &u
}

// wsURL is apiURL with the scheme swapped to ws/wss.
func (c *HTTPClient) wsURL(path string, query url.Values) *url.URL {
	u := c.apiURL(path, query)
	switch strings.ToLower(u.Scheme) {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	return u
}

// ListSessions returns the sprite's exec sessions. A cold sprite wakes on
// this request, so the timeout is generous.
func (c *HTTPClient) ListSessions(ctx context.Context, sprite string) ([]Session, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	target := c.apiURL("/v1/sprites/"+url.PathEscape(sprite)+"/exec", nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	c.authorize(req.Header, target)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("list sessions: unexpected status %d", resp.StatusCode)
	}
	var list sessionList
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("list sessions: decode: %w", err)
	}
	if list.Sessions == nil {
		list.Sessions = []Session{}
	}
	return list.Sessions, nil
}

// Kill signals a session. 2xx means the signal was delivered; 410 means the
// session had already exited, which is the same outcome for a caller.
func (c *HTTPClient) Kill(ctx context.Context, sprite, id, signal string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if signal == "" {
		signal = "TERM"
	}
	query := url.Values{}
	query.Set("signal", signal)
	query.Set("timeout", timeout.String())
	target := c.apiURL("/v1/sprites/"+url.PathEscape(sprite)+"/exec/"+url.PathEscape(id)+"/kill", query)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), nil)
	if err != nil {
		return err
	}
	c.authorize(req.Header, target)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("kill session: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusGone:
		return nil
	default:
		return fmt.Errorf("kill session: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
}

// Dial opens a new TTY session or attaches to an existing one and waits for
// the server's session_info frame.
func (c *HTTPClient) Dial(ctx context.Context, sprite string, opts DialOptions) (*Conn, error) {
	rows, cols := opts.Rows, opts.Cols
	if rows <= 0 {
		rows = 24
	}
	if cols <= 0 {
		cols = 80
	}

	var conn *websocket.Conn
	var err error
	if opts.SessionID == "" {
		conn, err = c.dial(ctx, c.newSessionURL(sprite, opts, rows, cols))
	} else {
		conn, err = c.attach(ctx, sprite, opts.SessionID, rows, cols)
	}
	if err != nil {
		return nil, err
	}

	session := newConn(conn)
	if err := session.waitSessionInfo(ctx, sessionInfoTimeout); err != nil {
		_ = session.Close(websocket.StatusInternalError, "no session_info")
		return nil, err
	}
	if session.SessionID == "" {
		session.SessionID = opts.SessionID
	}
	return session, nil
}

// newSessionURL builds the exec URL for a brand-new session. Every parameter
// mirrors the SDK's buildWebSocketURL (docs/CONSOLE_PROTOCOL.md §1).
func (c *HTTPClient) newSessionURL(sprite string, opts DialOptions, rows, cols int) *url.URL {
	query := url.Values{}
	for i, arg := range opts.Cmd {
		query.Add("cmd", arg)
		if i == 0 {
			query.Set("path", arg)
		}
	}
	for _, env := range opts.Env {
		query.Add("env", env)
	}
	if opts.Dir != "" {
		query.Set("dir", opts.Dir)
	}
	query.Set("tty", "true")
	query.Set("stdin", "true")
	query.Set("rows", strconv.Itoa(rows))
	query.Set("cols", strconv.Itoa(cols))
	return c.wsURL("/v1/sprites/"+url.PathEscape(sprite)+"/exec", query)
}

// attach re-attaches to a running session. Only the path form is used: the
// live spike showed that the legacy ?id= endpoint accepts the upgrade (101)
// for a session that does not exist and then hangs silently, while the path
// form fails the handshake outright. A failed handshake is a real error and
// is surfaced to the browser.
func (c *HTTPClient) attach(ctx context.Context, sprite, id string, rows, cols int) (*websocket.Conn, error) {
	query := url.Values{}
	query.Set("tty", "true")
	query.Set("rows", strconv.Itoa(rows))
	query.Set("cols", strconv.Itoa(cols))
	return c.dial(ctx, c.wsURL("/v1/sprites/"+url.PathEscape(sprite)+"/exec/"+url.PathEscape(id), query))
}

func (c *HTTPClient) dial(ctx context.Context, target *url.URL) (*websocket.Conn, error) {
	header := http.Header{}
	c.authorize(header, target)
	conn, resp, err := websocket.Dial(ctx, target.String(), &websocket.DialOptions{
		HTTPClient: c.dialHTTP,
		HTTPHeader: header,
	})
	if resp != nil && resp.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
	}
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		return nil, &dialError{status: status, err: err}
	}
	return conn, nil
}

// dialError carries the handshake status into the error message, so a failed
// attach says what the server answered.
type dialError struct {
	status int
	err    error
}

func (e *dialError) Error() string {
	if e.status != 0 {
		return fmt.Sprintf("websocket dial failed (HTTP %d): %v", e.status, e.err)
	}
	return fmt.Sprintf("websocket dial failed: %v", e.err)
}

func (e *dialError) Unwrap() error { return e.err }
