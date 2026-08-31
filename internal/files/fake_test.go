package files

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func names(listing *Listing) []string {
	out := make([]string, 0, len(listing.Entries))
	for _, entry := range listing.Entries {
		out = append(out, entry.Name)
	}
	return out
}

func list(t *testing.T, f *FakeClient, path string) *Listing {
	t.Helper()
	listing, err := f.List(context.Background(), "demo", path)
	if err != nil {
		t.Fatalf("List %s: %v", path, err)
	}
	return listing
}

func TestFakeSeed(t *testing.T) {
	f := NewFakeClient()
	home := list(t, f, "/home/sprite")
	if got := strings.Join(names(home), ","); got != ".bashrc,README.md,app,guide.pdf,logo.svg,report.html" {
		t.Fatalf("/home/sprite = %q", got)
	}
	if home.Count != len(home.Entries) {
		t.Fatalf("count = %d", home.Count)
	}
	for _, entry := range home.Entries {
		wantMode := "644"
		if entry.IsDir {
			wantMode = "755"
		}
		if entry.Mode != wantMode || (entry.Type == "directory") != entry.IsDir {
			t.Fatalf("entry = %+v", entry)
		}
		if entry.ModTime.IsZero() {
			t.Fatalf("entry %s has no modTime", entry.Name)
		}
	}
	if got := strings.Join(names(list(t, f, "/srv/demo/logs")), ","); got != "app.log" {
		t.Fatalf("/srv/demo/logs = %q", got)
	}
	if got := strings.Join(names(list(t, f, "/etc")), ","); got != "hostname" {
		t.Fatalf("/etc = %q", got)
	}
}

// A file lists as itself, which is the shape IsFile has to recognise.
func TestFakeListFile(t *testing.T) {
	f := NewFakeClient()
	listing := list(t, f, "/home/sprite/README.md")
	if !listing.IsFile() || listing.Count != 1 {
		t.Fatalf("listing = %+v", listing)
	}
	if entry := listing.Entries[0]; entry.Name != "README.md" || entry.IsDir || entry.Size == 0 {
		t.Fatalf("entry = %+v", entry)
	}
	if list(t, f, "/home/sprite").IsFile() {
		t.Fatal("a directory listing reported itself as a file")
	}
}

func TestFakeErrors(t *testing.T) {
	f := NewFakeClient()
	ctx := context.Background()

	var apiErr *Error
	_, err := f.List(ctx, "demo", "/nope")
	if !errors.As(err, &apiErr) || !apiErr.IsNotFound() {
		t.Fatalf("List of a missing path = %v", err)
	}
	if apiErr.Message != "open /nope: no such file or directory" || apiErr.Path != "/nope" {
		t.Fatalf("error = %+v", apiErr)
	}

	if _, _, err := f.Read(ctx, "demo", "/home/sprite"); !errors.As(err, &apiErr) ||
		apiErr.Status != 400 || apiErr.Code != "EISDIR" {
		t.Fatalf("Read of a directory = %v", err)
	}
}

// The mutations run as one flow: each step's tree is the next step's fixture,
// which is how the explorer drives the client.
func TestFakeMutationRoundTrip(t *testing.T) {
	f := NewFakeClient()
	ctx := context.Background()

	result, err := f.Write(ctx, "demo", "/home/sprite/deep/nested/new.txt", strings.NewReader("hello\n"), 6)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if result.Path != "/home/sprite/deep/nested/new.txt" || result.Size != 6 || result.Mode != "644" {
		t.Fatalf("result = %+v", result)
	}
	// The parents must have appeared as directories.
	if got := strings.Join(names(list(t, f, "/home/sprite/deep")), ","); got != "nested" {
		t.Fatalf("/home/sprite/deep = %q", got)
	}

	body, size, err := f.Read(ctx, "demo", "/home/sprite/deep/nested/new.txt")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello\n" || size != 6 {
		t.Fatalf("read %q (%d bytes)", data, size)
	}

	if err := f.Mkdir(ctx, "demo", "/home/sprite/made/deep"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if entry := list(t, f, "/home/sprite/made").Entries[0]; entry.Name != "deep" || !entry.IsDir || entry.Mode != "755" {
		t.Fatalf("entry = %+v", entry)
	}
	var apiErr *Error
	if err := f.Mkdir(ctx, "demo", "/home/sprite/README.md"); !errors.As(err, &apiErr) || apiErr.Code != "EEXIST" {
		t.Fatalf("mkdir over a file: %v", err)
	}

	if err := f.Rename(ctx, "demo", "/home/sprite/app", "/home/sprite/app2"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if got := strings.Join(names(list(t, f, "/home/sprite/app2")), ","); got != "go.mod,main.go" {
		t.Fatalf("renamed subtree = %q", got)
	}
	if _, err := f.List(ctx, "demo", "/home/sprite/app"); !errors.As(err, &apiErr) || !apiErr.IsNotFound() {
		t.Fatalf("rename left the source behind: %v", err)
	}

	if err := f.Delete(ctx, "demo", "/home/sprite/app2", true); err != nil {
		t.Fatalf("recursive delete: %v", err)
	}
	if _, err := f.List(ctx, "demo", "/home/sprite/app2/main.go"); !errors.As(err, &apiErr) || !apiErr.IsNotFound() {
		t.Fatalf("child survived recursive delete: %v", err)
	}
	if err := f.Delete(ctx, "demo", "/home/sprite/app2", false); !errors.As(err, &apiErr) || apiErr.Message != "nothing deleted" {
		t.Fatalf("delete of a missing path: %v", err)
	}
}

func TestFakeWatchNonRecursive(t *testing.T) {
	f := NewFakeClient()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	watcher, err := f.Watch(ctx, "demo", "/home/sprite", false)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer watcher.Close()

	if _, err := f.Write(ctx, "demo", "/home/sprite/app/deep.txt", strings.NewReader("x"), 1); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := f.Write(ctx, "demo", "/home/sprite/top.txt", strings.NewReader("x"), 1); err != nil {
		t.Fatalf("Write: %v", err)
	}
	event, err := watcher.Next(ctx)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if event.Path != "/home/sprite/top.txt" {
		t.Fatalf("event = %+v; a nested change must not match", event)
	}
}
