package app

import (
	"bytes"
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

	"fly-auth/internal/apikey"
	"fly-auth/internal/config"
	"fly-auth/internal/console"
	"fly-auth/internal/files"
	"fly-auth/internal/registry"
	"github.com/coder/websocket"
)

// filesStore holds one sprite whose file list is a subset of its allowlist,
// and whose console list deliberately names somebody else.
func filesStore(t *testing.T) *registry.MemStore {
	t.Helper()
	store := registry.NewMemStore()
	if err := store.Upsert(context.Background(), &registry.Sprite{
		Name:          "igor",
		UpstreamURL:   "https://igor-blgdk.sprites.app",
		AllowedEmails: []string{"friend@example.com", "operator@example.com", "shell@example.com"},
		ConsoleEmails: []string{"shell@example.com"},
		FilesEmails:   []string{"operator@example.com"},
	}); err != nil {
		t.Fatalf("register app: %v", err)
	}
	return store
}

// filesConfig names the sprite's org so a registered upstream resolves to the
// same API name the fake filesystem is seeded under.
func filesConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := baseConfig(t)
	cfg.SpriteOrgID = "blgdk"
	return cfg
}

// failingFiles answers every call with err, so the page's cold-sprite path can
// be exercised.
type failingFiles struct {
	files.Client
	err error
}

func (f failingFiles) List(context.Context, string, string) (*files.Listing, error) {
	return nil, f.err
}

func filesRequest(t *testing.T, server http.Handler, cfg *config.Config, email, method, path string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "https://sprites.example.com"+path, body)
	if email != "" {
		cookie := sessionCookie(t, cfg, email)
		req.AddCookie(cookie)
		req.Header.Set(headerCSRFToken, csrfToken(cfg, cookie))
	}
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	return rec
}

func TestFilesPageEmbedsTheFirstListing(t *testing.T) {
	cfg := filesConfig(t)
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient())

	rec := filesRequest(t, server, cfg, "allowed@example.com", "GET", "/files/igor", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for an admin, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, marker := range []string{"data-listing=", `data-path="/home/sprite"`, "data-csrf="} {
		if !strings.Contains(body, marker) {
			t.Fatalf("files page missing %q", marker)
		}
	}
	if !strings.Contains(body, "README.md") {
		t.Fatalf("expected the embedded listing in the page: %s", body)
	}
}

func TestFilesPageSurvivesAListFailure(t *testing.T) {
	cfg := filesConfig(t)
	client := failingFiles{Client: files.NewFakeClient(), err: errors.New("sprite is cold")}
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), client)

	rec := filesRequest(t, server, cfg, "allowed@example.com", "GET", "/files/igor", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with an inline warning, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Unable to list files") {
		t.Fatalf("expected the list error on the page, got %q", body)
	}
	if !strings.Contains(body, `data-listing=""`) {
		t.Fatalf("expected an empty embedded listing, got %q", body)
	}
}

// Only the default path falls back to the root; a directory the caller asked
// for keeps its own warning instead of silently showing somewhere else.
func TestFilesPageWarnsAboutAPathItCannotList(t *testing.T) {
	cfg := filesConfig(t)
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient())

	tests := []struct {
		name string
		path string
		want string
	}{
		{"missing directory", "/home/sprite/gone", filesListError},
		{"a file", "/home/sprite/README.md", filesNotDirError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := filesRequest(t, server, cfg, "operator@example.com", "GET", "/files/igor?path="+url.QueryEscape(tt.path), nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("got %d, want 200", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tt.want) {
				t.Fatalf("expected %q on the page, got %q", tt.want, body)
			}
			if !strings.Contains(body, `data-path="`+tt.path+`"`) {
				t.Fatalf("the page moved away from the requested path: %q", body)
			}
		})
	}
}

// A file lists as itself, which the page would draw as a one-row directory.
func TestFilesListRejectsAFile(t *testing.T) {
	cfg := filesConfig(t)
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient())

	rec := filesRequest(t, server, cfg, "operator@example.com", "GET", "/files/igor/list?path=/home/sprite/README.md", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400 (%q)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "not a directory") {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

// The page renders no inline script or style of its own, so the strict CSP
// must survive it.
func TestFilesPageKeepsTheStrictCSP(t *testing.T) {
	cfg := filesConfig(t)
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient())

	rec := filesRequest(t, server, cfg, "allowed@example.com", "GET", "/files/igor", nil)
	csp := rec.Header().Get("Content-Security-Policy")
	if strings.Contains(csp, "unsafe-") {
		t.Fatalf("files CSP must not relax scripts or styles: %q", csp)
	}
}

// The page is reached by a person; the JSON routes are opened by JavaScript,
// which cannot follow a redirect to a login page.
func TestFilesAccess(t *testing.T) {
	cfg := filesConfig(t)
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient())

	cases := []struct {
		name     string
		email    string
		path     string
		wantPage int
		wantJSON int
	}{
		{"admin", "allowed@example.com", "igor", http.StatusOK, http.StatusOK},
		{"files user", "operator@example.com", "igor", http.StatusOK, http.StatusOK},
		{"sprite access only", "friend@example.com", "igor", http.StatusForbidden, http.StatusForbidden},
		{"console access only", "shell@example.com", "igor", http.StatusForbidden, http.StatusForbidden},
		{"anonymous", "", "igor", http.StatusFound, http.StatusUnauthorized},
		{"unknown sprite", "allowed@example.com", "nope", http.StatusNotFound, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := filesRequest(t, server, cfg, tc.email, "GET", "/files/"+tc.path, nil)
			if rec.Code != tc.wantPage {
				t.Fatalf("page: got %d, want %d", rec.Code, tc.wantPage)
			}
			if tc.wantPage == http.StatusForbidden && !strings.Contains(rec.Body.String(), "File access is required") {
				t.Fatalf("expected the file-access message, got %q", rec.Body.String())
			}
			rec = filesRequest(t, server, cfg, tc.email, "GET", "/files/"+tc.path+"/list?path=/home/sprite", nil)
			if rec.Code != tc.wantJSON {
				t.Fatalf("list: got %d, want %d", rec.Code, tc.wantJSON)
			}
		})
	}
}

func TestFilesRoutesAreBaseHostOnly(t *testing.T) {
	cfg := filesConfig(t)
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient())

	req := httptest.NewRequest("GET", "https://igor.sprites.example.com/files/igor", nil)
	req.AddCookie(sessionCookie(t, cfg, "allowed@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	// The proxy path fails on the unreachable upstream rather than rendering
	// the explorer.
	if strings.Contains(rec.Body.String(), "data-listing=") {
		t.Fatalf("a subdomain served the files page: %q", rec.Body.String())
	}
}

func TestFilesListSortsDirectoriesFirst(t *testing.T) {
	cfg := filesConfig(t)
	fake := files.NewFakeClient()
	ctx := context.Background()
	for _, name := range []string{"/home/sprite/Zebra.txt", "/home/sprite/apple.txt", "/home/sprite/beta/x", "/home/sprite/Alpha/y"} {
		if _, err := fake.Write(ctx, "igor", name, strings.NewReader("x"), 1); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), fake)

	rec := filesRequest(t, server, cfg, "operator@example.com", "GET", "/files/igor/list?path=/home/sprite", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: got %d (%q)", rec.Code, rec.Body.String())
	}
	var payload struct {
		Path    string        `json:"path"`
		Entries []files.Entry `json:"entries"`
		Count   int           `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	if payload.Path != "/home/sprite" || payload.Count != len(payload.Entries) {
		t.Fatalf("payload = %+v", payload)
	}
	var order []string
	seenFile := false
	for _, entry := range payload.Entries {
		order = append(order, entry.Name)
		if !entry.IsDir {
			seenFile = true
		} else if seenFile {
			t.Fatalf("a directory follows a file: %v", order)
		}
	}
	dirs := order[:3]
	if dirs[0] != "Alpha" || dirs[1] != "app" || dirs[2] != "beta" {
		t.Fatalf("directories are not in case-insensitive order: %v", order)
	}
}

func TestFilesListRejectsARelativePath(t *testing.T) {
	cfg := filesConfig(t)
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient())

	rec := filesRequest(t, server, cfg, "operator@example.com", "GET", "/files/igor/list?path=home/sprite", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400 (%q)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("error body = %q", rec.Body.String())
	}
}

// Files come from a sprite other people can write to, so a download is never
// rendered on the gateway's own origin.
func TestFilesReadIsAlwaysAnAttachment(t *testing.T) {
	cfg := filesConfig(t)
	fake := files.NewFakeClient()
	if _, err := fake.Write(context.Background(), "igor", "/home/sprite/notes page.html", strings.NewReader("<script>alert(1)</script>"), 25); err != nil {
		t.Fatalf("seed: %v", err)
	}
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), fake)

	rec := filesRequest(t, server, cfg, "operator@example.com", "GET", "/files/igor/read?path="+url.QueryEscape("/home/sprite/notes page.html"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("read: got %d (%q)", rec.Code, rec.Body.String())
	}
	header := rec.Header()
	disposition := header.Get("Content-Disposition")
	if !strings.HasPrefix(disposition, "attachment;") || !strings.Contains(disposition, "filename*=UTF-8''notes%20page.html") {
		t.Fatalf("Content-Disposition = %q", disposition)
	}
	if got := header.Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("Content-Type = %q, want it from the extension", got)
	}
	if header.Get("X-Content-Type-Options") != "nosniff" || header.Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("missing hardening headers: %v", header)
	}
	if header.Get("Cache-Control") != "no-store" || header.Get("Content-Length") != "25" {
		t.Fatalf("Cache-Control/Content-Length = %q/%q", header.Get("Cache-Control"), header.Get("Content-Length"))
	}
}

func TestFilesReadRejectsADirectory(t *testing.T) {
	cfg := filesConfig(t)
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient())

	rec := filesRequest(t, server, cfg, "operator@example.com", "GET", "/files/igor/read?path=/home/sprite", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400 (%q)", rec.Code, rec.Body.String())
	}
	rec = filesRequest(t, server, cfg, "operator@example.com", "GET", "/files/igor/read?path=/home/sprite/missing.txt", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing file: got %d, want 404", rec.Code)
	}
}

func TestFilesWriteStoresTheBody(t *testing.T) {
	cfg := filesConfig(t)
	fake := files.NewFakeClient()
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), fake)
	content := "package main\n\x00binary\xff\n"

	rec := filesRequest(t, server, cfg, "operator@example.com", "PUT", "/files/igor/write?path=/home/sprite/up.bin", strings.NewReader(content))
	if rec.Code != http.StatusOK {
		t.Fatalf("write: got %d (%q)", rec.Code, rec.Body.String())
	}
	var result files.WriteResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	if result.Path != "/home/sprite/up.bin" || result.Size != int64(len(content)) {
		t.Fatalf("result = %+v", result)
	}

	body, _, err := fake.Read(context.Background(), "igor", "/home/sprite/up.bin")
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	defer body.Close()
	stored, _ := io.ReadAll(body)
	if string(stored) != content {
		t.Fatalf("stored %q, want %q", stored, content)
	}
}

func TestFilesWriteRequiresTheCSRFHeader(t *testing.T) {
	cfg := filesConfig(t)
	fake := files.NewFakeClient()
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), fake)

	req := httptest.NewRequest("PUT", "https://sprites.example.com/files/igor/write?path=/home/sprite/nope.txt", strings.NewReader("x"))
	req.AddCookie(sessionCookie(t, cfg, "operator@example.com"))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403 (%q)", rec.Code, rec.Body.String())
	}
	if _, _, err := fake.Read(context.Background(), "igor", "/home/sprite/nope.txt"); err == nil {
		t.Fatalf("a request without a token wrote the file")
	}
}

func TestFilesWriteRejectsAnOversizedUpload(t *testing.T) {
	cfg := filesConfig(t)
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient())

	original := maxUpload
	maxUpload = 8
	t.Cleanup(func() { maxUpload = original })

	rec := filesRequest(t, server, cfg, "operator@example.com", "PUT", "/files/igor/write?path=/home/sprite/big.bin", bytes.NewReader(make([]byte, 64)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d, want 413 (%q)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "larger than") {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

// countingReader reports whether an oversized body was read at all.
type countingReader struct{ reads int }

func (c *countingReader) Read(p []byte) (int, error) {
	c.reads++
	p[0] = 'x'
	return 1, nil
}

func TestFilesWriteRejectsADeclaredOversizeBeforeReadingIt(t *testing.T) {
	cfg := filesConfig(t)
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient())

	original := maxUpload
	maxUpload = 8
	t.Cleanup(func() { maxUpload = original })

	body := &countingReader{}
	req := httptest.NewRequest("PUT", "https://sprites.example.com/files/igor/write?path=/home/sprite/big.bin", body)
	req.ContentLength = 1 << 30
	cookie := sessionCookie(t, cfg, "operator@example.com")
	req.AddCookie(cookie)
	req.Header.Set(headerCSRFToken, csrfToken(cfg, cookie))
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d, want 413 (%q)", rec.Code, rec.Body.String())
	}
	if body.reads != 0 {
		t.Fatalf("the oversized body was read %d times", body.reads)
	}
}

func TestFilesMutations(t *testing.T) {
	cfg := filesConfig(t)
	fake := files.NewFakeClient()
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), fake)
	ctx := context.Background()

	post := func(t *testing.T, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		return filesRequest(t, server, cfg, "operator@example.com", "POST", "/files/igor"+path, strings.NewReader(body))
	}
	exists := func(t *testing.T, name string) bool {
		t.Helper()
		_, err := fake.List(ctx, "igor", name)
		return err == nil
	}

	for _, tc := range []struct {
		name  string
		path  string
		body  string
		check func(t *testing.T)
	}{
		{"mkdir", "/mkdir", `{"path":"/home/sprite/made"}`, func(t *testing.T) {
			if !exists(t, "/home/sprite/made") {
				t.Fatalf("mkdir created nothing")
			}
		}},
		{"copy", "/copy", `{"source":"/home/sprite/README.md","dest":"/home/sprite/COPY.md"}`, func(t *testing.T) {
			if !exists(t, "/home/sprite/COPY.md") {
				t.Fatalf("copy created nothing")
			}
		}},
		{"rename", "/rename", `{"source":"/home/sprite/COPY.md","dest":"/home/sprite/MOVED.md"}`, func(t *testing.T) {
			if exists(t, "/home/sprite/COPY.md") || !exists(t, "/home/sprite/MOVED.md") {
				t.Fatalf("rename left the tree wrong")
			}
		}},
		{"chmod", "/chmod", `{"path":"/home/sprite/MOVED.md","mode":"0600","recursive":false}`, func(t *testing.T) {
			listing, err := fake.List(ctx, "igor", "/home/sprite/MOVED.md")
			if err != nil {
				t.Fatalf("stat: %v", err)
			}
			if listing.Entries[0].Mode != "600" {
				t.Fatalf("mode = %q", listing.Entries[0].Mode)
			}
		}},
		{"delete", "/delete", `{"path":"/home/sprite/MOVED.md","recursive":false}`, func(t *testing.T) {
			if exists(t, "/home/sprite/MOVED.md") {
				t.Fatalf("delete removed nothing")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := post(t, tc.path, tc.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("got %d, want 200 (%q)", rec.Code, rec.Body.String())
			}
			var payload map[string]bool
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || !payload["ok"] {
				t.Fatalf(`expected {"ok":true}, got %q`, rec.Body.String())
			}
			tc.check(t)
		})
	}

	t.Run("relative path", func(t *testing.T) {
		if rec := post(t, "/mkdir", `{"path":"home/sprite/relative"}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("got %d, want 400 (%q)", rec.Code, rec.Body.String())
		}
	})

	t.Run("bad mode", func(t *testing.T) {
		if rec := post(t, "/chmod", `{"path":"/home/sprite/README.md","mode":"rwx"}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("got %d, want 400 (%q)", rec.Code, rec.Body.String())
		}
	})

	t.Run("without a csrf token", func(t *testing.T) {
		req := httptest.NewRequest("POST", "https://sprites.example.com/files/igor/delete", strings.NewReader(`{"path":"/home/sprite/README.md"}`))
		req.AddCookie(sessionCookie(t, cfg, "operator@example.com"))
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("got %d, want 403 (%q)", rec.Code, rec.Body.String())
		}
		if !exists(t, "/home/sprite/README.md") {
			t.Fatalf("a request without a token deleted the file")
		}
	})
}

func TestFilesWatchRejectsAForeignOriginBeforeTheUpgrade(t *testing.T) {
	cfg := filesConfig(t)
	server := New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), files.NewFakeClient())

	for _, origin := range []string{"", "https://evil.example.com"} {
		req := httptest.NewRequest("GET", "https://sprites.example.com/files/igor/watch?path=/home/sprite", nil)
		req.AddCookie(sessionCookie(t, cfg, "operator@example.com"))
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("origin %q: got %d, want 403", origin, rec.Code)
		}
	}
}

// dialFilesWatch starts a gateway around fake and opens the watch socket a
// browser would, returning it and the context every read shares.
func dialFilesWatch(t *testing.T, fake *files.FakeClient, idleTimeout time.Duration) (*websocket.Conn, context.Context) {
	t.Helper()
	cfg := filesConfig(t)
	var handler http.Handler
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(gateway.Close)

	base, err := url.Parse(gateway.URL)
	if err != nil {
		t.Fatalf("parse gateway URL: %v", err)
	}
	cfg.BaseURL = base
	cfg.ConsoleIdleTimeout = idleTimeout
	handler = New(cfg, approveAll, filesStore(t), apikey.NewMemStore(), console.NewFakeClient(), fake)

	cookie := sessionCookie(t, cfg, "operator@example.com")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(gateway.URL, "http")+"/files/igor/watch?path=/home/sprite", &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Origin": {gateway.URL},
			"Cookie": {cookie.Name + "=" + cookie.Value},
		},
	})
	if err != nil {
		t.Fatalf("browser dial: %v", err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn, ctx
}

// waitForFirstEvent retries the change until a frame arrives: the subscription
// is registered as the handler runs, so the first write can race the upgrade.
func waitForFirstEvent(t *testing.T, conn *websocket.Conn, ctx context.Context, fake *files.FakeClient, name string) []byte {
	t.Helper()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				_, _ = fake.Write(ctx, "igor", name, strings.NewReader("hi"), 2)
			}
		}
	}()
	typ, frame, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read event: %v", err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("frame type = %v, want text", typ)
	}
	return frame
}

func TestFilesWatchBridgesAnEventToTheBrowser(t *testing.T) {
	fake := files.NewFakeClient()
	conn, ctx := dialFilesWatch(t, fake, 10*time.Second)
	frame := waitForFirstEvent(t, conn, ctx, fake, "/home/sprite/live.txt")

	var event files.Event
	if err := json.Unmarshal(frame, &event); err != nil {
		t.Fatalf("decode %q: %v", frame, err)
	}
	if event.Path != "/home/sprite/live.txt" || event.Event != "create" {
		t.Fatalf("frame = %q", frame)
	}
	conn.Close(websocket.StatusNormalClosure, "done")
}

// The idle timeout measures silence, not the life of the socket: a page being
// used must never be dropped, and a forgotten one must be.
func TestFilesWatchIdleTimeoutRestartsOnEveryEvent(t *testing.T) {
	const idle = 400 * time.Millisecond
	fake := files.NewFakeClient()
	conn, ctx := dialFilesWatch(t, fake, idle)
	waitForFirstEvent(t, conn, ctx, fake, "/home/sprite/live.txt")

	// Three quiet gaps that each stay under the timeout add up to more than
	// it, so a socket that survives them is not on a fixed lifetime.
	for i := 0; i < 3; i++ {
		time.Sleep(idle / 2)
		if _, err := fake.Write(ctx, "igor", "/home/sprite/live.txt", strings.NewReader("hi"), 2); err != nil {
			t.Fatalf("write: %v", err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
	}

	// Nothing more happens, so the gateway lets go.
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("read after the idle timeout = %v, want a normal close", err)
	}
}
