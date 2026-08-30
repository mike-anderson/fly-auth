package registry

import (
	"context"
	"testing"
	"time"

	"fly-auth/internal/config"
)

func TestValidateName(t *testing.T) {
	valid := []string{"igor", "a", "my-app-2", "a1"}
	for _, name := range valid {
		if err := ValidateName(name); err != nil {
			t.Errorf("ValidateName(%q) unexpected error: %v", name, err)
		}
	}
	invalid := []string{"", "-igor", "igor-", "IgOr", "ig or", "ig_or", "www", "api", "auth", "admin", "dashboard", "a.b"}
	for _, name := range invalid {
		if err := ValidateName(name); err == nil {
			t.Errorf("ValidateName(%q) expected error", name)
		}
	}
}

func TestValidateUpstream(t *testing.T) {
	valid := []string{"https://igor-abc12.sprites.app", "https://igor-abc12.sprites.app/"}
	for _, raw := range valid {
		if err := ValidateUpstream(raw, config.IsSpriteUpstream); err != nil {
			t.Errorf("ValidateUpstream(%q) unexpected error: %v", raw, err)
		}
	}
	invalid := []string{
		"http://igor-abc12.sprites.app",          // no plain http
		"https://evil.example.com",               // non-sprite host
		"https://user:pw@igor-abc12.sprites.app", // credentials
		"igor-abc12.sprites.app",                 // not absolute
		"",
	}
	for _, raw := range invalid {
		if err := ValidateUpstream(raw, config.IsSpriteUpstream); err == nil {
			t.Errorf("ValidateUpstream(%q) expected error", raw)
		}
	}
}

func TestNormalizeEmails(t *testing.T) {
	got := NormalizeEmails([]string{" A@Example.com ", "a@example.com", "", "b@example.com"})
	if len(got) != 2 || got[0] != "a@example.com" || got[1] != "b@example.com" {
		t.Fatalf("unexpected normalization: %v", got)
	}
}

func TestAllowsConsoleIsCaseInsensitive(t *testing.T) {
	entry := &Sprite{ConsoleEmails: []string{"ops@example.com"}}
	if !entry.AllowsConsole("OPS@Example.com") {
		t.Fatal("expected case-insensitive console match")
	}
	if entry.AllowsConsole("other@example.com") {
		t.Fatal("unexpected console access for unlisted email")
	}
	if entry.Allows("ops@example.com") {
		t.Fatal("console list must not grant app access")
	}
	if (&Sprite{AllowedEmails: []string{"user@example.com"}}).AllowsConsole("user@example.com") {
		t.Fatal("allowlist must not imply console access")
	}
}

func TestValidateConsoleEmailsRequiresSpriteAccess(t *testing.T) {
	allowed := []string{"a@example.com", "b@example.com"}
	if err := ValidateConsoleEmails(nil, allowed); err != nil {
		t.Fatalf("empty console list should be valid: %v", err)
	}
	if err := ValidateConsoleEmails([]string{"b@example.com"}, allowed); err != nil {
		t.Fatalf("subset should be valid: %v", err)
	}
	err := ValidateConsoleEmails([]string{"a@example.com", "c@example.com"}, allowed)
	if err == nil {
		t.Fatal("expected error for console email outside the allowlist")
	}
	if err.Error() != "console access requires sprite access: c@example.com" {
		t.Fatalf("unexpected message %q", err.Error())
	}
	if err := ValidateConsoleEmails([]string{" A@Example.com "}, allowed); err != nil {
		t.Fatalf("normalized comparison expected: %v", err)
	}
}

func TestAllowsFilesIsCaseInsensitive(t *testing.T) {
	entry := &Sprite{FilesEmails: []string{"ops@example.com"}}
	if !entry.AllowsFiles("OPS@Example.com") {
		t.Fatal("expected case-insensitive files match")
	}
	if entry.AllowsFiles("other@example.com") {
		t.Fatal("unexpected file access for unlisted email")
	}
	if entry.Allows("ops@example.com") {
		t.Fatal("files list must not grant app access")
	}
	if (&Sprite{AllowedEmails: []string{"user@example.com"}}).AllowsFiles("user@example.com") {
		t.Fatal("allowlist must not imply file access")
	}
	if (&Sprite{ConsoleEmails: []string{"user@example.com"}}).AllowsFiles("user@example.com") {
		t.Fatal("console grant must not imply file access")
	}
}

func TestValidateFilesEmailsRequiresSpriteAccess(t *testing.T) {
	allowed := []string{"a@example.com", "b@example.com"}
	if err := ValidateFilesEmails(nil, allowed); err != nil {
		t.Fatalf("empty files list should be valid: %v", err)
	}
	if err := ValidateFilesEmails([]string{"b@example.com"}, allowed); err != nil {
		t.Fatalf("subset should be valid: %v", err)
	}
	err := ValidateFilesEmails([]string{"a@example.com", "c@example.com"}, allowed)
	if err == nil {
		t.Fatal("expected error for files email outside the allowlist")
	}
	if err.Error() != "file access requires sprite access: c@example.com" {
		t.Fatalf("unexpected message %q", err.Error())
	}
	if err := ValidateFilesEmails([]string{" A@Example.com "}, allowed); err != nil {
		t.Fatalf("normalized comparison expected: %v", err)
	}
}

func TestMemStoreRoundTripsGrantLists(t *testing.T) {
	store := NewMemStore()
	ctx := context.Background()
	entry := &Sprite{
		Name:          "igor",
		UpstreamURL:   "https://igor-x.sprites.app",
		AllowedEmails: []string{"ops@example.com", "friend@example.com"},
		ConsoleEmails: []string{"ops@example.com"},
		FilesEmails:   []string{"friend@example.com"},
	}
	if err := store.Upsert(ctx, entry); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, err := store.Get(ctx, "igor")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !got.AllowsFiles("friend@example.com") || got.AllowsFiles("ops@example.com") {
		t.Fatalf("files list did not round trip: %+v", got.FilesEmails)
	}
	if !got.AllowsConsole("ops@example.com") {
		t.Fatalf("console list did not round trip: %+v", got.ConsoleEmails)
	}
	listed, err := store.List(ctx)
	if err != nil || len(listed) != 1 {
		t.Fatalf("list: %v %+v", err, listed)
	}
	if !listed[0].AllowsFiles("friend@example.com") {
		t.Fatalf("files list missing from List: %+v", listed[0])
	}
}

type countingStore struct {
	inner *memStore
	gets  int
}

func (c *countingStore) Get(ctx context.Context, name string) (*Sprite, error) {
	c.gets++
	return c.inner.Get(ctx, name)
}
func (c *countingStore) List(ctx context.Context) ([]Sprite, error) { return c.inner.List(ctx) }
func (c *countingStore) Upsert(ctx context.Context, app *Sprite) error {
	return c.inner.Upsert(ctx, app)
}
func (c *countingStore) Delete(ctx context.Context, name string) error {
	return c.inner.Delete(ctx, name)
}

type memStore struct{ apps map[string]*Sprite }

func (m *memStore) Get(_ context.Context, name string) (*Sprite, error) {
	entry, ok := m.apps[name]
	if !ok {
		return nil, ErrNotFound
	}
	return entry, nil
}
func (m *memStore) List(context.Context) ([]Sprite, error) { return nil, nil }
func (m *memStore) Upsert(_ context.Context, app *Sprite) error {
	m.apps[app.Name] = app
	return nil
}
func (m *memStore) Delete(_ context.Context, name string) error {
	delete(m.apps, name)
	return nil
}

func TestCachedStoreCachesAndInvalidates(t *testing.T) {
	inner := &memStore{apps: map[string]*Sprite{}}
	counting := &countingStore{inner: inner}
	cache := NewCachedStore(counting, time.Minute)
	ctx := context.Background()

	entry := &Sprite{Name: "igor", UpstreamURL: "https://igor-x.sprites.app", AllowedEmails: []string{"a@example.com"}}
	if err := cache.Upsert(ctx, entry); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := cache.Get(ctx, "igor"); err != nil {
			t.Fatalf("get: %v", err)
		}
	}
	if counting.gets != 1 {
		t.Fatalf("expected 1 inner get, got %d", counting.gets)
	}

	cache.Invalidate("igor")
	if _, err := cache.Get(ctx, "igor"); err != nil {
		t.Fatalf("get after invalidate: %v", err)
	}
	if counting.gets != 2 {
		t.Fatalf("expected refetch after invalidate, got %d gets", counting.gets)
	}

	if err := cache.Delete(ctx, "igor"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := cache.Get(ctx, "igor"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestCachedStoreExpiresEntries(t *testing.T) {
	inner := &memStore{apps: map[string]*Sprite{"igor": {Name: "igor", UpstreamURL: "https://igor-x.sprites.app"}}}
	counting := &countingStore{inner: inner}
	cache := NewCachedStore(counting, time.Nanosecond)
	ctx := context.Background()

	if _, err := cache.Get(ctx, "igor"); err != nil {
		t.Fatalf("get: %v", err)
	}
	time.Sleep(time.Millisecond)
	if _, err := cache.Get(ctx, "igor"); err != nil {
		t.Fatalf("get: %v", err)
	}
	if counting.gets != 2 {
		t.Fatalf("expected expired entry refetched, got %d gets", counting.gets)
	}
}
