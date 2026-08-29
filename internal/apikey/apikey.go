// Package apikey issues and verifies long-lived credentials that let
// non-browser clients reach a registered sprite through the gateway. A key is
// scoped to one (user, sprite) pair and is never more powerful than the user who
// minted it: the proxy re-checks the sprite's allowed_emails on every request.
package apikey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Prefix marks a gateway API key so leaked credentials are recognizable.
const Prefix = "sk"

const (
	idBytes     = 12
	secretBytes = 32
)

// Key is an issued credential. Only the secret's SHA-256 digest is stored.
// UserID and UserName are snapshots taken at issuance; UserEmail is the field
// re-authorized against the sprite registry on every request.
type Key struct {
	ID         string
	SpriteName string
	UserEmail  string
	UserID     string
	UserName   string
	Label      string
	TokenHash  []byte
	CreatedAt  time.Time
	ExpiresAt  *time.Time
}

var ErrNotFound = errors.New("api key not found")

// Generate mints a key for the given (user, sprite) pair. The returned plaintext
// is the only copy of the secret and is not recoverable afterwards.
func Generate(spriteName, userEmail, userID, userName, label string, expiresAt *time.Time) (*Key, string, error) {
	id, err := randomHex(idBytes)
	if err != nil {
		return nil, "", fmt.Errorf("generate key id: %w", err)
	}
	secret, err := randomSecret(secretBytes)
	if err != nil {
		return nil, "", fmt.Errorf("generate key secret: %w", err)
	}
	sum := sha256.Sum256([]byte(secret))
	key := &Key{
		ID:         id,
		SpriteName: spriteName,
		UserEmail:  strings.ToLower(strings.TrimSpace(userEmail)),
		UserID:     userID,
		UserName:   userName,
		Label:      label,
		TokenHash:  sum[:],
		CreatedAt:  time.Now(),
		ExpiresAt:  expiresAt,
	}
	return key, Prefix + "_" + id + "_" + secret, nil
}

// Parse splits a presented credential into its lookup id and secret. SplitN
// keeps the secret intact even though base64url includes "_" in its alphabet.
func Parse(presented string) (id, secret string, ok bool) {
	parts := strings.SplitN(strings.TrimSpace(presented), "_", 3)
	if len(parts) != 3 || parts[0] != Prefix || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}
	if _, err := hex.DecodeString(parts[1]); err != nil {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// Matches reports whether secret is the one this key was minted with. The
// secret is 256 bits of CSPRNG output, so a digest comparison is sufficient
// and no password-hashing KDF is needed on the proxy hot path.
func (k *Key) Matches(secret string) bool {
	sum := sha256.Sum256([]byte(secret))
	return subtle.ConstantTimeCompare(sum[:], k.TokenHash) == 1
}

// Expired reports whether the key has passed its expiry. Keys without an
// expiry never expire.
func (k *Key) Expired(now time.Time) bool {
	return k.ExpiresAt != nil && now.After(*k.ExpiresAt)
}

// Store persists issued keys.
type Store interface {
	Get(ctx context.Context, id string) (*Key, error)
	ListForUser(ctx context.Context, userEmail string) ([]Key, error)
	Create(ctx context.Context, key *Key) error
	Delete(ctx context.Context, id string) error
}

type cacheEntry struct {
	key       *Key
	expiresAt time.Time
}

// CachedStore wraps a Store with a short-TTL in-memory cache so the proxy path
// avoids a database round-trip per request. Revocation invalidates the entry
// only on the machine that served it.
type CachedStore struct {
	inner Store
	ttl   time.Duration

	mu    sync.RWMutex
	cache map[string]cacheEntry
}

func NewCachedStore(inner Store, ttl time.Duration) *CachedStore {
	return &CachedStore{inner: inner, ttl: ttl, cache: map[string]cacheEntry{}}
}

// Get caches only successful lookups, so a flood of bogus ids cannot grow the
// map beyond the number of keys that actually exist.
func (s *CachedStore) Get(ctx context.Context, id string) (*Key, error) {
	s.mu.RLock()
	entry, ok := s.cache[id]
	s.mu.RUnlock()
	if ok && time.Now().Before(entry.expiresAt) {
		return entry.key, nil
	}

	key, err := s.inner.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.cache[id] = cacheEntry{key: key, expiresAt: time.Now().Add(s.ttl)}
	s.mu.Unlock()
	return key, nil
}

func (s *CachedStore) ListForUser(ctx context.Context, userEmail string) ([]Key, error) {
	return s.inner.ListForUser(ctx, userEmail)
}

func (s *CachedStore) Create(ctx context.Context, key *Key) error {
	return s.inner.Create(ctx, key)
}

func (s *CachedStore) Delete(ctx context.Context, id string) error {
	if err := s.inner.Delete(ctx, id); err != nil {
		return err
	}
	s.Invalidate(id)
	return nil
}

func (s *CachedStore) Invalidate(id string) {
	s.mu.Lock()
	delete(s.cache, id)
	s.mu.Unlock()
}

func randomHex(n int) (string, error) {
	buf, err := randomBytes(n)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func randomSecret(n int) (string, error) {
	buf, err := randomBytes(n)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func randomBytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// MemStore is an in-memory Store for the preview server and tests.
type MemStore struct {
	mu   sync.RWMutex
	keys map[string]*Key
}

var _ Store = (*MemStore)(nil)

func NewMemStore() *MemStore { return &MemStore{keys: map[string]*Key{}} }

func (m *MemStore) Get(_ context.Context, id string) (*Key, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	key, ok := m.keys[id]
	if !ok {
		return nil, ErrNotFound
	}
	return key, nil
}

// ListForUser returns the user's keys, newest first.
func (m *MemStore) ListForUser(_ context.Context, userEmail string) ([]Key, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Key{}
	for _, key := range m.keys {
		if strings.EqualFold(key.UserEmail, userEmail) {
			out = append(out, *key)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemStore) Create(_ context.Context, key *Key) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys[key.ID] = key
	return nil
}

func (m *MemStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.keys[id]; !ok {
		return ErrNotFound
	}
	delete(m.keys, id)
	return nil
}
