package console

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"fly-auth/internal/spriteapi"

	"github.com/coder/websocket"
)

// Kill parameters. Interactive bash ignores TERM, so the escalation window is
// short enough to keep the UI responsive.
const (
	killSignal  = "TERM"
	killTimeout = 2 * time.Second
)

// HTTPClient talks to the Sprites API over HTTPS and WSS.
type HTTPClient struct {
	spriteapi.Endpoint

	// http serves the JSON endpoints; dialHTTP carries the exec upgrade and is
	// pinned to HTTP/1.1 (see spriteapi.WSTransport).
	http     *http.Client
	dialHTTP *http.Client
}

var _ Client = (*HTTPClient)(nil)

// NewHTTPClient builds a client for base. Every request URL is derived from
// base and Go drops Authorization on a cross-host redirect, so the token never
// leaves base's own host.
func NewHTTPClient(base *url.URL, token string) *HTTPClient {
	return &HTTPClient{
		Endpoint: spriteapi.NewEndpoint(base, token),
		http:     &http.Client{},
		dialHTTP: &http.Client{Transport: spriteapi.WSTransport()},
	}
}

// ListSessions returns the sprite's exec sessions. A cold sprite wakes on
// this request, so the timeout is generous.
func (c *HTTPClient) ListSessions(ctx context.Context, sprite string) ([]Session, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	target := c.URL(spriteapi.SpritePath(sprite, "/exec"), nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	c.Authorize(req.Header)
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

// Statuses lists the org's sprites without waking any. It reads only the
// first page of 50; a sprite past it shows no status.
func (c *HTTPClient) Statuses(ctx context.Context) (map[string]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL("/v1/sprites", nil).String(), nil)
	if err != nil {
		return nil, err
	}
	c.Authorize(req.Header)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("list sprites: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("list sprites: unexpected status %d", resp.StatusCode)
	}
	var list struct {
		Sprites []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"sprites"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&list); err != nil {
		return nil, fmt.Errorf("list sprites: decode: %w", err)
	}
	out := make(map[string]string, len(list.Sprites))
	for _, s := range list.Sprites {
		out[s.Name] = s.Status
	}
	return out, nil
}

// Kill signals a session. 2xx means the signal was delivered; 410 means the
// session had already exited, which is the same outcome for a caller.
func (c *HTTPClient) Kill(ctx context.Context, sprite, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := url.Values{"signal": {killSignal}, "timeout": {killTimeout.String()}}
	target := c.URL(spriteapi.SpritePath(sprite, "/exec/"+url.PathEscape(id)+"/kill"), query)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), nil)
	if err != nil {
		return err
	}
	c.Authorize(req.Header)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("kill session: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode == http.StatusGone || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	return fmt.Errorf("kill session: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
}

// Dial opens a new TTY session or attaches to an existing one and waits for
// the server's session_info frame.
func (c *HTTPClient) Dial(ctx context.Context, sprite string, opts DialOptions) (*Conn, error) {
	target := c.newSessionURL(sprite, opts)
	if opts.SessionID != "" {
		target = c.attachURL(sprite, opts)
	}
	ws, err := c.DialWS(ctx, c.dialHTTP, target)
	if err != nil {
		return nil, err
	}
	session := newConn(ws)
	if err := session.waitSessionInfo(ctx); err != nil {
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
func (c *HTTPClient) newSessionURL(sprite string, opts DialOptions) *url.URL {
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
	query.Set("rows", strconv.Itoa(opts.Rows))
	query.Set("cols", strconv.Itoa(opts.Cols))
	return c.WSURL(spriteapi.SpritePath(sprite, "/exec"), query)
}

// attachURL re-attaches to a running session. The path form is used because
// the ?id= endpoint accepts the upgrade for a session that does not exist and
// then hangs silently.
func (c *HTTPClient) attachURL(sprite string, opts DialOptions) *url.URL {
	query := url.Values{
		"tty":  {"true"},
		"rows": {strconv.Itoa(opts.Rows)},
		"cols": {strconv.Itoa(opts.Cols)},
	}
	return c.WSURL(spriteapi.SpritePath(sprite, "/exec/"+url.PathEscape(opts.SessionID)), query)
}
