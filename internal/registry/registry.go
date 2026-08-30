package registry

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Sprite is a registered sprite application routable by subdomain.
type Sprite struct {
	Name          string
	UpstreamURL   string
	AllowedEmails []string
	// ConsoleEmails is the subset of AllowedEmails that may open a browser
	// TTY on the sprite. Admins bypass it.
	ConsoleEmails []string
	// FilesEmails is the subset of AllowedEmails that may browse, upload, and
	// download the sprite's files. Admins bypass it.
	FilesEmails []string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

var ErrNotFound = errors.New("sprite not found")

var namePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

var reservedNames = map[string]struct{}{
	"www": {}, "api": {}, "auth": {}, "admin": {}, "dashboard": {},
}

// IsReservedName reports whether a subdomain label is reserved for gateway
// infrastructure and can never route to an sprite.
func IsReservedName(name string) bool {
	_, ok := reservedNames[name]
	return ok
}

// ValidateName enforces DNS-label-safe sprite names.
func ValidateName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("invalid sprite name %q: use 1-63 lowercase letters, digits, and hyphens", name)
	}
	if IsReservedName(name) {
		return fmt.Errorf("sprite name %q is reserved", name)
	}
	return nil
}

// NormalizeEmails lowercases, trims, and dedupes an email list.
func NormalizeEmails(emails []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(emails))
	for _, email := range emails {
		email = strings.TrimSpace(strings.ToLower(email))
		if email == "" {
			continue
		}
		if _, ok := seen[email]; ok {
			continue
		}
		seen[email] = struct{}{}
		out = append(out, email)
	}
	return out
}

// ValidateUpstream enforces the sprite upstream constraints: absolute HTTPS
// URL on *.sprites.app with no credentials.
func ValidateUpstream(raw string, isSpriteHost func(*url.URL) bool) error {
	target, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid upstream URL: %w", err)
	}
	if target.Scheme != "https" || target.Host == "" {
		return errors.New("upstream must be an absolute https URL")
	}
	if target.User != nil {
		return errors.New("upstream must not include credentials")
	}
	if !isSpriteHost(target) {
		return errors.New("upstream must be a *.sprites.app host")
	}
	return nil
}

// listsEmail reports whether a grant list names the email, case-insensitively.
func listsEmail(list []string, email string) bool {
	email = strings.ToLower(email)
	for _, granted := range list {
		if granted == email {
			return true
		}
	}
	return false
}

// validateSubset enforces that a grant list stays inside the sprite allowlist,
// reporting the failure as "<kind> access requires sprite access: <email>".
func validateSubset(kind string, grants, allowed []string) error {
	granted := map[string]struct{}{}
	for _, email := range allowed {
		granted[strings.ToLower(strings.TrimSpace(email))] = struct{}{}
	}
	for _, email := range grants {
		email = strings.ToLower(strings.TrimSpace(email))
		if email == "" {
			continue
		}
		if _, ok := granted[email]; !ok {
			return fmt.Errorf("%s access requires sprite access: %s", kind, email)
		}
	}
	return nil
}

// Allows reports whether the sprite grants access to the email.
func (a *Sprite) Allows(email string) bool {
	return listsEmail(a.AllowedEmails, email)
}

// AllowsConsole reports whether the sprite grants console (TTY) access to the
// email. It says nothing about HTTP access, which Allows governs.
func (a *Sprite) AllowsConsole(email string) bool {
	return listsEmail(a.ConsoleEmails, email)
}

// AllowsFiles reports whether the sprite grants file access to the email. It
// says nothing about HTTP access, which Allows governs.
func (a *Sprite) AllowsFiles(email string) bool {
	return listsEmail(a.FilesEmails, email)
}

// ValidateConsoleEmails enforces that console access is a subset of sprite
// access: a terminal is strictly more than a browser session.
func ValidateConsoleEmails(console, allowed []string) error {
	return validateSubset("console", console, allowed)
}

// ValidateFilesEmails enforces that file access is a subset of sprite access:
// reading and writing the disk is strictly more than a browser session.
func ValidateFilesEmails(files, allowed []string) error {
	return validateSubset("file", files, allowed)
}

// Store persists and serves the sprite registry.
type Store interface {
	Get(ctx context.Context, name string) (*Sprite, error)
	List(ctx context.Context) ([]Sprite, error)
	Upsert(ctx context.Context, sprite *Sprite) error
	Delete(ctx context.Context, name string) error
}

type cacheEntry struct {
	sprite    *Sprite
	expiresAt time.Time
}

// CachedStore wraps a Store with a short-TTL in-memory cache so the proxy
// path avoids a database round-trip per request. Writes invalidate entries.
type CachedStore struct {
	inner Store
	ttl   time.Duration

	mu    sync.RWMutex
	cache map[string]cacheEntry
}

func NewCachedStore(inner Store, ttl time.Duration) *CachedStore {
	return &CachedStore{inner: inner, ttl: ttl, cache: map[string]cacheEntry{}}
}

func (s *CachedStore) Get(ctx context.Context, name string) (*Sprite, error) {
	s.mu.RLock()
	entry, ok := s.cache[name]
	s.mu.RUnlock()
	if ok && time.Now().Before(entry.expiresAt) {
		return entry.sprite, nil
	}

	sprite, err := s.inner.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.cache[name] = cacheEntry{sprite: sprite, expiresAt: time.Now().Add(s.ttl)}
	s.mu.Unlock()
	return sprite, nil
}

func (s *CachedStore) List(ctx context.Context) ([]Sprite, error) {
	return s.inner.List(ctx)
}

func (s *CachedStore) Upsert(ctx context.Context, sprite *Sprite) error {
	if err := s.inner.Upsert(ctx, sprite); err != nil {
		return err
	}
	s.Invalidate(sprite.Name)
	return nil
}

func (s *CachedStore) Delete(ctx context.Context, name string) error {
	if err := s.inner.Delete(ctx, name); err != nil {
		return err
	}
	s.Invalidate(name)
	return nil
}

func (s *CachedStore) Invalidate(name string) {
	s.mu.Lock()
	delete(s.cache, name)
	s.mu.Unlock()
}

// MemStore is an in-memory Store for the preview server and tests.
type MemStore struct {
	mu      sync.RWMutex
	sprites map[string]*Sprite
}

var _ Store = (*MemStore)(nil)

func NewMemStore() *MemStore { return &MemStore{sprites: map[string]*Sprite{}} }

func (m *MemStore) Get(_ context.Context, name string) (*Sprite, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	entry, ok := m.sprites[name]
	if !ok {
		return nil, ErrNotFound
	}
	return entry, nil
}

// List returns the sprites sorted by name.
func (m *MemStore) List(context.Context) ([]Sprite, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Sprite, 0, len(m.sprites))
	for _, entry := range m.sprites {
		out = append(out, *entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MemStore) Upsert(_ context.Context, sprite *Sprite) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	stored := *sprite
	now := time.Now()
	if stored.CreatedAt.IsZero() {
		stored.CreatedAt = now
	}
	if stored.UpdatedAt.IsZero() {
		stored.UpdatedAt = now
	}
	m.sprites[stored.Name] = &stored
	return nil
}

func (m *MemStore) Delete(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.sprites[name]; !ok {
		return ErrNotFound
	}
	delete(m.sprites, name)
	return nil
}
