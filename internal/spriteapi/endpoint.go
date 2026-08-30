// Package spriteapi holds what every Sprites API client shares: the base URL,
// the org token, and the WebSocket plumbing the exec and watch sockets both
// need.
package spriteapi

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// pingInterval matches the SDK's keepalive cadence
// (docs/CONSOLE_PROTOCOL.md §9).
const pingInterval = 15 * time.Second

// Endpoint is one Sprites API base URL and the token that authorizes calls to
// it. The fields are unexported so an embedding client cannot leak the org
// token through a field access or a %+v log line.
type Endpoint struct {
	base  *url.URL
	token string
}

// NewEndpoint copies base so a later mutation by the caller cannot redirect
// the token to another host.
func NewEndpoint(base *url.URL, token string) Endpoint {
	normalized := *base
	return Endpoint{base: &normalized, token: token}
}

// URL builds an absolute API URL for path under the endpoint's base.
func (e Endpoint) URL(path string, query url.Values) *url.URL {
	u := *e.base
	u.Path = strings.TrimRight(e.base.Path, "/") + path
	u.RawQuery = query.Encode()
	return &u
}

// WSURL is URL with the scheme swapped to ws/wss.
func (e Endpoint) WSURL(path string, query url.Values) *url.URL {
	u := e.URL(path, query)
	switch strings.ToLower(u.Scheme) {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	return u
}

// Authorize adds the bearer token to h, or nothing when the endpoint has no
// token.
func (e Endpoint) Authorize(h http.Header) {
	if e.token != "" {
		h.Set("Authorization", "Bearer "+e.token)
	}
}

// SpritePath builds the API path for one sprite, e.g. SpritePath("a", "/exec").
func SpritePath(sprite, suffix string) string {
	return "/v1/sprites/" + url.PathEscape(sprite) + suffix
}

// DialWS opens an authorized WebSocket to target over client, draining the
// handshake response so the connection can be reused, and names the HTTP
// status in the error because a rejected upgrade carries no other clue.
func (e Endpoint) DialWS(ctx context.Context, client *http.Client, target *url.URL) (*websocket.Conn, error) {
	header := http.Header{}
	e.Authorize(header)
	conn, resp, err := websocket.Dial(ctx, target.String(), &websocket.DialOptions{
		HTTPClient: client,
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
		return nil, fmt.Errorf("websocket dial failed (HTTP %d): %w", status, err)
	}
	return conn, nil
}

// WSTransport is HTTP/1.1-pinned: a WebSocket upgrade cannot travel over an
// HTTP/2 connection.
func WSTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// An empty (non-nil) TLSNextProto disables HTTP/2 for this transport.
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	transport.ForceAttemptHTTP2 = false
	return transport
}

// KeepAlive pings ws until stop is closed or a ping fails, which keeps both
// the socket and the sprite from going idle underneath a live session. It
// blocks, so callers run it as a goroutine.
func KeepAlive(ws *websocket.Conn, stop <-chan struct{}) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := ws.Ping(ctx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}
