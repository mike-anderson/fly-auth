package spriteapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}

func TestNewEndpointCopiesBase(t *testing.T) {
	base := mustParse(t, "https://api.sprites.dev")
	e := NewEndpoint(base, "tok")
	base.Host = "evil.example"
	if got := e.URL("/v1/x", nil).String(); got != "https://api.sprites.dev/v1/x" {
		t.Fatalf("URL = %q", got)
	}
}

func TestURL(t *testing.T) {
	tests := []struct {
		name  string
		base  string
		path  string
		query url.Values
		want  string
	}{
		{"no query", "https://api.sprites.dev", "/v1/sprites/a/exec", nil, "https://api.sprites.dev/v1/sprites/a/exec"},
		{"trailing slash", "https://api.sprites.dev/", "/v1/x", nil, "https://api.sprites.dev/v1/x"},
		{"base path", "https://api.sprites.dev/edge/", "/v1/x", nil, "https://api.sprites.dev/edge/v1/x"},
		{
			"query encoded",
			"https://api.sprites.dev",
			"/v1/x",
			url.Values{"path": {"/home/sprite/a b"}, "signal": {"TERM"}},
			"https://api.sprites.dev/v1/x?path=%2Fhome%2Fsprite%2Fa+b&signal=TERM",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := NewEndpoint(mustParse(t, tt.base), "")
			if got := e.URL(tt.path, tt.query).String(); got != tt.want {
				t.Fatalf("URL = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWSURL(t *testing.T) {
	tests := []struct{ base, want string }{
		{"https://api.sprites.dev", "wss://api.sprites.dev/v1/x"},
		{"http://127.0.0.1:8080", "ws://127.0.0.1:8080/v1/x"},
		{"HTTPS://api.sprites.dev", "wss://api.sprites.dev/v1/x"},
	}
	for _, tt := range tests {
		e := NewEndpoint(mustParse(t, tt.base), "")
		if got := e.WSURL("/v1/x", nil).String(); got != tt.want {
			t.Fatalf("WSURL(%q) = %q, want %q", tt.base, got, tt.want)
		}
	}
}

func TestAuthorize(t *testing.T) {
	header := http.Header{}
	NewEndpoint(mustParse(t, "https://api.sprites.dev"), "tok").Authorize(header)
	if got := header.Get("Authorization"); got != "Bearer tok" {
		t.Fatalf("Authorization = %q", got)
	}

	empty := http.Header{}
	NewEndpoint(mustParse(t, "https://api.sprites.dev"), "").Authorize(empty)
	if _, ok := empty["Authorization"]; ok {
		t.Fatal("empty token set an Authorization header")
	}
}

func TestSpritePath(t *testing.T) {
	if got := SpritePath("fly-auth-test", "/fs/list"); got != "/v1/sprites/fly-auth-test/fs/list" {
		t.Fatalf("SpritePath = %q", got)
	}
	if got := SpritePath("a/b", ""); got != "/v1/sprites/a%2Fb" {
		t.Fatalf("SpritePath = %q", got)
	}
}

func TestDialWS(t *testing.T) {
	var auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/refused" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		auth = r.Header.Get("Authorization")
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		conn.Close(websocket.StatusNormalClosure, "")
	}))
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	endpoint := NewEndpoint(mustParse(t, server.URL), "tok")
	client := &http.Client{Transport: WSTransport()}

	conn, err := endpoint.DialWS(ctx, client, endpoint.WSURL("/ok", nil))
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	conn.Close(websocket.StatusNormalClosure, "")
	if auth != "Bearer tok" {
		t.Fatalf("auth = %q", auth)
	}

	// A rejected upgrade carries no clue but its status, so the error names it.
	_, err = endpoint.DialWS(ctx, client, endpoint.WSURL("/refused", nil))
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("err = %v", err)
	}
}
