package registry

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// App is a registered sprite application routable by subdomain.
type App struct {
	Name          string
	UpstreamURL   string
	AllowedEmails []string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

var ErrNotFound = errors.New("app not found")

var namePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

var reservedNames = map[string]struct{}{
	"www": {}, "api": {}, "auth": {}, "admin": {}, "dashboard": {},
}

// IsReservedName reports whether a subdomain label is reserved for gateway
// infrastructure and can never route to an app.
func IsReservedName(name string) bool {
	_, ok := reservedNames[name]
	return ok
}

// ValidateName enforces DNS-label-safe sprite names.
func ValidateName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("invalid app name %q: use 1-63 lowercase letters, digits, and hyphens", name)
	}
	if IsReservedName(name) {
		return fmt.Errorf("app name %q is reserved", name)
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

// Allows reports whether the app grants access to the email.
func (a *App) Allows(email string) bool {
	email = strings.ToLower(email)
	for _, allowed := range a.AllowedEmails {
		if allowed == email {
			return true
		}
	}
	return false
}

// Store persists and serves the app registry.
type Store interface {
	Get(ctx context.Context, name string) (*App, error)
	List(ctx context.Context) ([]App, error)
	Upsert(ctx context.Context, app *App) error
	Delete(ctx context.Context, name string) error
	Close()
}

type cacheEntry struct {
	app       *App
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

func (s *CachedStore) Get(ctx context.Context, name string) (*App, error) {
	s.mu.RLock()
	entry, ok := s.cache[name]
	s.mu.RUnlock()
	if ok && time.Now().Before(entry.expiresAt) {
		return entry.app, nil
	}

	app, err := s.inner.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.cache[name] = cacheEntry{app: app, expiresAt: time.Now().Add(s.ttl)}
	s.mu.Unlock()
	return app, nil
}

func (s *CachedStore) List(ctx context.Context) ([]App, error) {
	return s.inner.List(ctx)
}

func (s *CachedStore) Upsert(ctx context.Context, app *App) error {
	if err := s.inner.Upsert(ctx, app); err != nil {
		return err
	}
	s.Invalidate(app.Name)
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

func (s *CachedStore) Close() {
	s.inner.Close()
}
