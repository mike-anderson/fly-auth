package apikey

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func mint(t *testing.T) (*Key, string) {
	t.Helper()
	key, plaintext, err := Generate("igor", "User@Example.com", "user-123", "Test User", "ci", nil)
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	return key, plaintext
}

func TestGenerateParseMatchRoundTrip(t *testing.T) {
	key, plaintext := mint(t)

	if !strings.HasPrefix(plaintext, Prefix+"_") {
		t.Fatalf("plaintext %q missing %q prefix", plaintext, Prefix)
	}
	if key.UserEmail != "user@example.com" {
		t.Fatalf("email not normalized: %q", key.UserEmail)
	}

	id, secret, ok := Parse(plaintext)
	if !ok {
		t.Fatalf("Parse(%q) failed", plaintext)
	}
	if id != key.ID {
		t.Fatalf("Parse id = %q, want %q", id, key.ID)
	}
	if !key.Matches(secret) {
		t.Fatal("Matches() rejected the secret it was minted with")
	}
}

// base64url includes "_" in its alphabet, so a secret containing one must
// still survive the round trip.
func TestParseHandlesUnderscoreInSecret(t *testing.T) {
	for i := 0; i < 200; i++ {
		key, plaintext := mint(t)
		id, secret, ok := Parse(plaintext)
		if !ok || id != key.ID || !key.Matches(secret) {
			t.Fatalf("round trip failed for %q", plaintext)
		}
	}
}

func TestParseRejectsMalformed(t *testing.T) {
	cases := []string{
		"", "garbage", "sk_", "sk__", "sk_abc", "xx_deadbeef_secret",
		"sk_nothex_secret", "deadbeef_secret",
	}
	for _, presented := range cases {
		if _, _, ok := Parse(presented); ok {
			t.Fatalf("Parse(%q) = ok, want rejected", presented)
		}
	}
}

func TestMatchesRejectsWrongSecret(t *testing.T) {
	key, plaintext := mint(t)
	_, secret, _ := Parse(plaintext)

	if key.Matches(secret + "x") {
		t.Fatal("Matches() accepted an extended secret")
	}
	if key.Matches("") {
		t.Fatal("Matches() accepted an empty secret")
	}
}

func TestMatchesRejectsAnotherKeysSecret(t *testing.T) {
	first, _ := mint(t)
	_, secondPlaintext := mint(t)
	_, secondSecret, ok := Parse(secondPlaintext)
	if !ok {
		t.Fatal("Parse failed")
	}
	if first.Matches(secondSecret) {
		t.Fatal("Matches() accepted a different key's secret")
	}
}

func TestExpired(t *testing.T) {
	now := time.Now()
	past, future := now.Add(-time.Hour), now.Add(time.Hour)

	key := &Key{}
	if key.Expired(now) {
		t.Fatal("key without expiry should never expire")
	}
	key.ExpiresAt = &future
	if key.Expired(now) {
		t.Fatal("key expiring in the future reported as expired")
	}
	key.ExpiresAt = &past
	if !key.Expired(now) {
		t.Fatal("key expiring in the past reported as valid")
	}
}

// countingStore records how often the inner Get is reached, mirroring the
// registry package's cache test.
type countingStore struct {
	mu    sync.Mutex
	keys  map[string]*Key
	gets  int
	dels  int
	crete int
}

func newCountingStore(keys ...*Key) *countingStore {
	c := &countingStore{keys: map[string]*Key{}}
	for _, key := range keys {
		c.keys[key.ID] = key
	}
	return c
}

func (c *countingStore) Get(_ context.Context, id string) (*Key, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets++
	key, ok := c.keys[id]
	if !ok {
		return nil, ErrNotFound
	}
	return key, nil
}

func (c *countingStore) ListForUser(context.Context, string) ([]Key, error) { return nil, nil }

func (c *countingStore) Create(_ context.Context, key *Key) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.crete++
	c.keys[key.ID] = key
	return nil
}

func (c *countingStore) Delete(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dels++
	if _, ok := c.keys[id]; !ok {
		return ErrNotFound
	}
	delete(c.keys, id)
	return nil
}

func TestCachedStoreServesFromMemoryWithinTTL(t *testing.T) {
	key, _ := mint(t)
	inner := newCountingStore(key)
	cached := NewCachedStore(inner, time.Minute)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if _, err := cached.Get(ctx, key.ID); err != nil {
			t.Fatalf("Get() error = %v", err)
		}
	}
	if inner.gets != 1 {
		t.Fatalf("inner Get called %d times, want 1", inner.gets)
	}
}

func TestCachedStoreExpiresEntries(t *testing.T) {
	key, _ := mint(t)
	inner := newCountingStore(key)
	cached := NewCachedStore(inner, time.Millisecond)
	ctx := context.Background()

	if _, err := cached.Get(ctx, key.ID); err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := cached.Get(ctx, key.ID); err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if inner.gets != 2 {
		t.Fatalf("inner Get called %d times, want 2 after TTL expiry", inner.gets)
	}
}

// Revocation must take effect immediately on the machine that served it,
// without waiting out the TTL.
func TestCachedStoreDeleteEvictsImmediately(t *testing.T) {
	key, _ := mint(t)
	inner := newCountingStore(key)
	cached := NewCachedStore(inner, time.Hour)
	ctx := context.Background()

	if _, err := cached.Get(ctx, key.ID); err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if err := cached.Delete(ctx, key.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := cached.Get(ctx, key.ID); err != ErrNotFound {
		t.Fatalf("Get() after Delete = %v, want ErrNotFound", err)
	}
}

// A flood of bogus ids must not grow the cache.
func TestCachedStoreDoesNotCacheMisses(t *testing.T) {
	inner := newCountingStore()
	cached := NewCachedStore(inner, time.Hour)
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		if _, err := cached.Get(ctx, "missing"); err != ErrNotFound {
			t.Fatalf("Get() = %v, want ErrNotFound", err)
		}
	}
	if inner.gets != 5 {
		t.Fatalf("inner Get called %d times, want 5 (misses must not be cached)", inner.gets)
	}
	if len(cached.cache) != 0 {
		t.Fatalf("cache holds %d entries after misses, want 0", len(cached.cache))
	}
}
