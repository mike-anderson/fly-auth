package files

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

type recorded struct {
	Method      string
	Path        string
	RawQuery    string
	Auth        string
	ContentType string
	Length      int64
	Body        string
}

// newTestClient serves handler and returns a client pointed at it plus the
// last request it saw.
func newTestClient(t *testing.T, handler http.HandlerFunc) (*HTTPClient, *recorded) {
	t.Helper()
	got := &recorded{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*got = recorded{
			Method:      r.Method,
			Path:        r.URL.Path,
			RawQuery:    r.URL.RawQuery,
			Auth:        r.Header.Get("Authorization"),
			ContentType: r.Header.Get("Content-Type"),
			Length:      r.ContentLength,
			Body:        string(body),
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return NewHTTPClient(base, "tok"), got
}

func TestList(t *testing.T) {
	client, got := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"path":"/home/sprite","count":1,"entries":[{"name":".bashrc","path":"/home/sprite/.bashrc","type":"file","size":3771,"mode":"644","modTime":"2026-02-13T12:16:08Z","isDir":false}]}`)
	})

	listing, err := client.List(context.Background(), "fly auth", "/home/sprite")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if got.Method != http.MethodGet || got.Path != "/v1/sprites/fly%20auth/fs/list" {
		t.Fatalf("request = %s %s", got.Method, got.Path)
	}
	if got.RawQuery != "path=%2Fhome%2Fsprite" {
		t.Fatalf("query = %q", got.RawQuery)
	}
	if got.Auth != "Bearer tok" {
		t.Fatalf("auth = %q", got.Auth)
	}
	if listing.Path != "/home/sprite" || listing.Count != 1 || len(listing.Entries) != 1 {
		t.Fatalf("listing = %+v", listing)
	}
	entry := listing.Entries[0]
	if entry.Name != ".bashrc" || entry.Size != 3771 || entry.Mode != "644" || entry.IsDir {
		t.Fatalf("entry = %+v", entry)
	}
	if entry.ModTime.Format("2006-01-02T15:04:05Z") != "2026-02-13T12:16:08Z" {
		t.Fatalf("modTime = %v", entry.ModTime)
	}
}

func TestListEntriesNeverNil(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"path":"/tmp","count":0}`)
	})
	listing, err := client.List(context.Background(), "s", "/tmp")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if listing.Entries == nil {
		t.Fatal("Entries is nil")
	}
}

func TestRead(t *testing.T) {
	client, got := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.WriteString(w, "hello\n")
	})

	body, size, err := client.Read(context.Background(), "s", "/home/sprite/a b.txt")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	defer body.Close()
	if got.Path != "/v1/sprites/s/fs/read" || got.RawQuery != "path=%2Fhome%2Fsprite%2Fa+b.txt" {
		t.Fatalf("request = %s?%s", got.Path, got.RawQuery)
	}
	if size != 6 {
		t.Fatalf("size = %d", size)
	}
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello\n" {
		t.Fatalf("body = %q", data)
	}
}

func TestReadDirectory(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"cannot read directory","code":"EISDIR","path":"/tmp"}`)
	})

	_, _, err := client.Read(context.Background(), "s", "/tmp")
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v", err)
	}
	if apiErr.Status != 400 || apiErr.Code != "EISDIR" || apiErr.Path != "/tmp" {
		t.Fatalf("error = %+v", apiErr)
	}
	if apiErr.IsNotFound() {
		t.Fatal("EISDIR reported as not found")
	}
}

func TestListNotFound(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"open /x: no such file or directory","path":"/x"}`)
	})

	_, err := client.List(context.Background(), "s", "/x")
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v", err)
	}
	if !apiErr.IsNotFound() || apiErr.Message != "open /x: no such file or directory" || apiErr.Path != "/x" {
		t.Fatalf("error = %+v", apiErr)
	}
}

func TestNonJSONError(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "<html>bad gateway</html>")
	})

	_, err := client.List(context.Background(), "s", "/home/sprite")
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v", err)
	}
	if apiErr.Status != 502 || apiErr.Message != "HTTP 502" || apiErr.Code != "" {
		t.Fatalf("error = %+v", apiErr)
	}
	if apiErr.Path != "/home/sprite" {
		t.Fatalf("path = %q", apiErr.Path)
	}
}

func TestWrite(t *testing.T) {
	client, got := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"path":"/home/sprite/new.txt","size":6,"mode":"644"}`)
	})

	result, err := client.Write(context.Background(), "s", "/home/sprite/new.txt", strings.NewReader("hello\n"), 6)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got.Method != http.MethodPut || got.Path != "/v1/sprites/s/fs/write" {
		t.Fatalf("request = %s %s", got.Method, got.Path)
	}
	if got.RawQuery != "path=%2Fhome%2Fsprite%2Fnew.txt" {
		t.Fatalf("query = %q; mode/mkdir/asRoot must not be sent", got.RawQuery)
	}
	if got.ContentType != "application/octet-stream" || got.Length != 6 || got.Body != "hello\n" {
		t.Fatalf("body = %+v", got)
	}
	if *result != (WriteResult{Path: "/home/sprite/new.txt", Size: 6, Mode: "644"}) {
		t.Fatalf("result = %+v", result)
	}
}

func TestWriteUnknownSize(t *testing.T) {
	client, got := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"path":"/x","size":3,"mode":"644"}`)
	})

	if _, err := client.Write(context.Background(), "s", "/x", strings.NewReader("abc"), -1); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got.Body != "abc" {
		t.Fatalf("body = %q", got.Body)
	}
}

// placeholderPattern is what Mkdir must write: a name no real file can have,
// so the cleanup delete cannot hit one.
var placeholderPattern = regexp.MustCompile(`^/home/sprite/new/\.mkdir-[0-9a-f]{16}$`)

func TestMkdir(t *testing.T) {
	var written string
	client, got := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"open /home/sprite/new: no such file or directory"}`)
		case http.MethodPut:
			written = r.URL.Query().Get("path")
			_, _ = io.WriteString(w, `{"path":"`+written+`","size":0,"mode":"644"}`)
		default:
			_, _ = io.WriteString(w, `{"deleted":["`+written+`"],"count":1}`)
		}
	})
	if err := client.Mkdir(context.Background(), "s", "/home/sprite/new"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if !placeholderPattern.MatchString(written) {
		t.Fatalf("placeholder = %q", written)
	}
	// The recorder holds the last request, which is the placeholder cleanup.
	if got.Method != http.MethodDelete || got.Path != "/v1/sprites/s/fs/delete" {
		t.Fatalf("cleanup request = %s %s", got.Method, got.Path)
	}
	if got.ContentType != "application/json" || got.Body != `{"path":"`+written+`","recursive":false}` {
		t.Fatalf("cleanup body = %+v", got)
	}
	if got.Auth != "Bearer tok" {
		t.Fatalf("auth = %q", got.Auth)
	}
}

// A directory that is already there must not be written into: the placeholder
// would land beside real files, and a collision would delete one.
func TestMkdirOfAnExistingPath(t *testing.T) {
	tests := []struct {
		name     string
		listing  string
		wantCode string
	}{
		{
			"directory",
			`{"path":"/x","count":1,"entries":[{"name":".keep","path":"/x/.keep","type":"file","isDir":false}]}`,
			"",
		},
		{
			"empty directory",
			`{"path":"/x","count":0,"entries":[]}`,
			"",
		},
		{
			"file",
			`{"path":"/x","count":1,"entries":[{"name":"x","path":"/x","type":"file","isDir":false}]}`,
			"EEXIST",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mutated := false
			client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					mutated = true
				}
				_, _ = io.WriteString(w, tt.listing)
			})
			err := client.Mkdir(context.Background(), "s", "/x")
			var apiErr *Error
			switch {
			case tt.wantCode == "" && err != nil:
				t.Fatalf("Mkdir: %v", err)
			case tt.wantCode != "" && (!errors.As(err, &apiErr) || apiErr.Code != tt.wantCode):
				t.Fatalf("err = %v, want %s", err, tt.wantCode)
			}
			if mutated {
				t.Fatal("Mkdir wrote to a path that already existed")
			}
		})
	}
}

// A list that fails for any reason other than 404 says nothing about whether
// the directory is there, so the placeholder write must not follow it.
func TestMkdirDoesNotWriteAfterAFailedList(t *testing.T) {
	mutated := false
	client, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mutated = true
		}
		http.Error(w, "upstream is unwell", http.StatusBadGateway)
	})
	err := client.Mkdir(context.Background(), "s", "/x")
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadGateway {
		t.Fatalf("err = %v, want the 502", err)
	}
	if mutated {
		t.Fatal("Mkdir wrote after a list it could not trust")
	}
}

func TestDeleteNothingDeleted(t *testing.T) {
	client, got := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"deleted":null,"count":0}`)
	})

	err := client.Delete(context.Background(), "s", "/home/sprite/app", false)
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v", err)
	}
	if !apiErr.IsNotFound() || apiErr.Message != "nothing deleted" || apiErr.Path != "/home/sprite/app" {
		t.Fatalf("error = %+v", apiErr)
	}
	if got.RawQuery != "" {
		t.Fatalf("query = %q; the path travels in the body", got.RawQuery)
	}
	if got.Body != `{"path":"/home/sprite/app","recursive":false}` {
		t.Fatalf("body = %q", got.Body)
	}
}

func TestDeleteRecursive(t *testing.T) {
	client, got := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"deleted":["/a","/a/b"],"count":2}`)
	})

	if err := client.Delete(context.Background(), "s", "/a", true); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got.Body != `{"path":"/a","recursive":true}` {
		t.Fatalf("body = %q", got.Body)
	}
}

func TestRename(t *testing.T) {
	client, got := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"source":"/a","dest":"/b"}`)
	})

	if err := client.Rename(context.Background(), "s", "/a", "/b"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if got.Method != http.MethodPost || got.Path != "/v1/sprites/s/fs/rename" {
		t.Fatalf("request = %s %s", got.Method, got.Path)
	}
	if got.Body != `{"source":"/a","dest":"/b"}` || got.ContentType != "application/json" {
		t.Fatalf("body = %+v", got)
	}
}

func TestCopyIsRecursive(t *testing.T) {
	client, got := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"copied":[{"source":"/a","dest":"/b"}],"count":1,"totalBytes":3}`)
	})

	if err := client.Copy(context.Background(), "s", "/a", "/b"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if got.Path != "/v1/sprites/s/fs/copy" || got.Body != `{"source":"/a","dest":"/b","recursive":true}` {
		t.Fatalf("request = %+v", got)
	}
}

func TestChmod(t *testing.T) {
	client, got := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"affected":[{"path":"/a","mode":"600"}],"count":1}`)
	})

	if err := client.Chmod(context.Background(), "s", "/a", "0600", true); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	if got.Path != "/v1/sprites/s/fs/chmod" || got.Body != `{"path":"/a","mode":"0600","recursive":true}` {
		t.Fatalf("request = %+v", got)
	}
}

func TestChmodNothingChanged(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"affected":null,"count":0}`)
	})

	err := client.Chmod(context.Background(), "s", "/a", "644", false)
	var apiErr *Error
	if !errors.As(err, &apiErr) || !apiErr.IsNotFound() || apiErr.Message != "nothing changed" {
		t.Fatalf("err = %v", err)
	}
}

func TestMutationErrorDecoding(t *testing.T) {
	client, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"strconv.ParseUint: parsing \"zz\": invalid syntax","code":"EINVAL"}`)
	})

	err := client.Chmod(context.Background(), "s", "/a", "zz", false)
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Code != "EINVAL" {
		t.Fatalf("err = %v", err)
	}
	if apiErr.Path != "/a" {
		t.Fatalf("path = %q; it should fall back to the requested path", apiErr.Path)
	}
}
