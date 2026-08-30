package files

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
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
	if got := strings.Join(names(home), ","); got != ".bashrc,README.md,app" {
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

func TestFakeListFile(t *testing.T) {
	f := NewFakeClient()
	listing := list(t, f, "/home/sprite/README.md")
	if listing.Count != 1 || len(listing.Entries) != 1 {
		t.Fatalf("listing = %+v", listing)
	}
	entry := listing.Entries[0]
	if entry.Name != "README.md" || entry.IsDir || entry.Size == 0 {
		t.Fatalf("entry = %+v", entry)
	}
}

func TestFakeListMissing(t *testing.T) {
	f := NewFakeClient()
	_, err := f.List(context.Background(), "demo", "/nope")
	var apiErr *Error
	if !errors.As(err, &apiErr) || !apiErr.IsNotFound() {
		t.Fatalf("err = %v", err)
	}
	if apiErr.Message != "open /nope: no such file or directory" || apiErr.Path != "/nope" {
		t.Fatalf("error = %+v", apiErr)
	}
}

func TestFakeReadDirectory(t *testing.T) {
	f := NewFakeClient()
	_, _, err := f.Read(context.Background(), "demo", "/home/sprite")
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Code != "EISDIR" {
		t.Fatalf("err = %v", err)
	}
}

func TestFakeWriteRoundTrip(t *testing.T) {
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
	if got := strings.Join(names(list(t, f, "/home/sprite/deep/nested")), ","); got != "new.txt" {
		t.Fatalf("nested = %q", got)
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

	if _, err := f.Write(ctx, "demo", "/home/sprite/deep/nested/new.txt", strings.NewReader("bye"), 3); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	body, _, err = f.Read(ctx, "demo", "/home/sprite/deep/nested/new.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	data, _ = io.ReadAll(body)
	if string(data) != "bye" {
		t.Fatalf("after overwrite = %q", data)
	}
}

func TestFakeMkdir(t *testing.T) {
	f := NewFakeClient()
	ctx := context.Background()

	if err := f.Mkdir(ctx, "demo", "/home/sprite/made/deep"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if got := strings.Join(names(list(t, f, "/home/sprite/made")), ","); got != "deep" {
		t.Fatalf("/home/sprite/made = %q", got)
	}
	if entry := list(t, f, "/home/sprite/made").Entries[0]; !entry.IsDir || entry.Mode != "755" {
		t.Fatalf("entry = %+v", entry)
	}
	if entries := list(t, f, "/home/sprite/made/deep").Entries; len(entries) != 0 {
		t.Fatalf("new directory is not empty: %+v", entries)
	}

	// A directory that already holds a .keep must survive being re-created.
	if _, err := f.Write(ctx, "demo", "/home/sprite/made/.keep", strings.NewReader("mine"), 4); err != nil {
		t.Fatalf("Write .keep: %v", err)
	}
	if err := f.Mkdir(ctx, "demo", "/home/sprite/made"); err != nil {
		t.Fatalf("Mkdir of an existing directory: %v", err)
	}
	if got := strings.Join(names(list(t, f, "/home/sprite/made")), ","); got != ".keep,deep" {
		t.Fatalf("existing directory changed = %q", got)
	}

	var apiErr *Error
	if err := f.Mkdir(ctx, "demo", "/home/sprite/README.md"); !errors.As(err, &apiErr) || apiErr.Code != "EEXIST" {
		t.Fatalf("mkdir over a file: %v", err)
	}
}

func TestFakeDelete(t *testing.T) {
	f := NewFakeClient()
	ctx := context.Background()

	if err := f.Delete(ctx, "demo", "/home/sprite/README.md", false); err != nil {
		t.Fatalf("Delete file: %v", err)
	}
	if got := strings.Join(names(list(t, f, "/home/sprite")), ","); got != ".bashrc,app" {
		t.Fatalf("after delete = %q", got)
	}

	var apiErr *Error
	err := f.Delete(ctx, "demo", "/home/sprite/app", false)
	if !errors.As(err, &apiErr) || !apiErr.IsNotFound() || apiErr.Message != "nothing deleted" {
		t.Fatalf("non-empty directory without recursive: %v", err)
	}
	if err := f.Delete(ctx, "demo", "/home/sprite/gone", true); !errors.As(err, &apiErr) || apiErr.Message != "nothing deleted" {
		t.Fatalf("missing path: %v", err)
	}

	if err := f.Delete(ctx, "demo", "/home/sprite/app", true); err != nil {
		t.Fatalf("recursive delete: %v", err)
	}
	if _, err := f.List(ctx, "demo", "/home/sprite/app/main.go"); !errors.As(err, &apiErr) || !apiErr.IsNotFound() {
		t.Fatalf("child survived recursive delete: %v", err)
	}
}

func TestFakeRenameAndCopy(t *testing.T) {
	f := NewFakeClient()
	ctx := context.Background()

	if err := f.Copy(ctx, "demo", "/home/sprite/app", "/home/sprite/app-copy"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if got := strings.Join(names(list(t, f, "/home/sprite/app-copy")), ","); got != "go.mod,main.go" {
		t.Fatalf("copied subtree = %q", got)
	}
	if got := strings.Join(names(list(t, f, "/home/sprite/app")), ","); got != "go.mod,main.go" {
		t.Fatalf("source changed = %q", got)
	}

	if err := f.Rename(ctx, "demo", "/home/sprite/app-copy", "/home/sprite/app2"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if got := strings.Join(names(list(t, f, "/home/sprite/app2")), ","); got != "go.mod,main.go" {
		t.Fatalf("renamed subtree = %q", got)
	}
	var apiErr *Error
	if _, err := f.List(ctx, "demo", "/home/sprite/app-copy"); !errors.As(err, &apiErr) || !apiErr.IsNotFound() {
		t.Fatalf("rename left the source behind: %v", err)
	}
	if err := f.Rename(ctx, "demo", "/home/sprite/missing", "/tmp/x"); !errors.As(err, &apiErr) || !apiErr.IsNotFound() {
		t.Fatalf("rename of a missing path: %v", err)
	}
	// Moving a directory under itself would otherwise delete the copy along
	// with the source and leave nothing behind.
	err := f.Rename(ctx, "demo", "/home/sprite/app", "/home/sprite/app/inner")
	if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Code != "EINVAL" {
		t.Fatalf("rename into its own subtree: %v", err)
	}
	if got := strings.Join(names(list(t, f, "/home/sprite/app")), ","); got != "go.mod,main.go" {
		t.Fatalf("source emptied = %q", got)
	}
}

func TestFakeChmod(t *testing.T) {
	f := NewFakeClient()
	ctx := context.Background()

	if err := f.Chmod(ctx, "demo", "/home/sprite/README.md", "0600", false); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	if mode := list(t, f, "/home/sprite/README.md").Entries[0].Mode; mode != "600" {
		t.Fatalf("mode = %q", mode)
	}

	if err := f.Chmod(ctx, "demo", "/home/sprite/app", "700", true); err != nil {
		t.Fatalf("recursive Chmod: %v", err)
	}
	for _, entry := range list(t, f, "/home/sprite/app").Entries {
		if entry.Mode != "700" {
			t.Fatalf("%s mode = %q", entry.Name, entry.Mode)
		}
	}

	var apiErr *Error
	if err := f.Chmod(ctx, "demo", "/nope", "644", false); !errors.As(err, &apiErr) || apiErr.Message != "nothing changed" {
		t.Fatalf("missing path: %v", err)
	}
}
