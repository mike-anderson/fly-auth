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
	entry := &App{ConsoleEmails: []string{"ops@example.com"}}
	if !entry.AllowsConsole("OPS@Example.com") {
		t.Fatal("expected case-insensitive console match")
	}
	if entry.AllowsConsole("other@example.com") {
		t.Fatal("unexpected console access for unlisted email")
	}
	// Console access is independent of HTTP access, in both directions.
	if entry.Allows("ops@example.com") {
		t.Fatal("console list must not grant app access")
	}
	if (&App{AllowedEmails: []string{"user@example.com"}}).AllowsConsole("user@example.com") {
		t.Fatal("allowlist must not imply console access")
	}
}

func TestValidateConsoleEmailsRequiresAppAccess(t *testing.T) {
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
	if err.Error() != "console access requires app access: c@example.com" {
		t.Fatalf("unexpected message %q", err.Error())
	}
	// Case and surrounding space must not smuggle an entry past the check.
	if err := ValidateConsoleEmails([]string{" A@Example.com "}, allowed); err != nil {
		t.Fatalf("normalized comparison expected: %v", err)
	}
}

type countingStore struct {
	inner *memStore
	gets  int
}

func (c *countingStore) Get(ctx context.Context, name string) (*App, error) {
	c.gets++
	return c.inner.Get(ctx, name)
}
func (c *countingStore) List(ctx context.Context) ([]App, error) { return c.inner.List(ctx) }
func (c *countingStore) Upsert(ctx context.Context, app *App) error {
	return c.inner.Upsert(ctx, app)
}
func (c *countingStore) Delete(ctx context.Context, name string) error {
	return c.inner.Delete(ctx, name)
}

type memStore struct{ apps map[string]*App }

func (m *memStore) Get(_ context.Context, name string) (*App, error) {
	entry, ok := m.apps[name]
	if !ok {
		return nil, ErrNotFound
	}
	return entry, nil
}
func (m *memStore) List(context.Context) ([]App, error) { return nil, nil }
func (m *memStore) Upsert(_ context.Context, app *App) error {
	m.apps[app.Name] = app
	return nil
}
func (m *memStore) Delete(_ context.Context, name string) error {
	delete(m.apps, name)
	return nil
}

func TestCachedStoreCachesAndInvalidates(t *testing.T) {
	inner := &memStore{apps: map[string]*App{}}
	counting := &countingStore{inner: inner}
	cache := NewCachedStore(counting, time.Minute)
	ctx := context.Background()

	entry := &App{Name: "igor", UpstreamURL: "https://igor-x.sprites.app", AllowedEmails: []string{"a@example.com"}}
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
	inner := &memStore{apps: map[string]*App{"igor": {Name: "igor", UpstreamURL: "https://igor-x.sprites.app"}}}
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
