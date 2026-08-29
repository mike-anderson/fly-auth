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

// App is a registered sprite application routable by subdomain.
type App struct {
	Name          string
	UpstreamURL   string
	AllowedEmails []string
	// ConsoleEmails is the subset of AllowedEmails that may open a browser
	// TTY on the sprite. Admins bypass it.
	ConsoleEmails []string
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

// AllowsConsole reports whether the app grants console (TTY) access to the
// email. It says nothing about HTTP access, which Allows governs.
func (a *App) AllowsConsole(email string) bool {
	email = strings.ToLower(email)
	for _, granted := range a.ConsoleEmails {
		if granted == email {
			return true
		}
	}
	return false
}

// ValidateConsoleEmails enforces that console access is a subset of app
// access: a terminal is strictly more than a browser session.
func ValidateConsoleEmails(console, allowed []string) error {
	granted := map[string]struct{}{}
	for _, email := range allowed {
		granted[strings.ToLower(strings.TrimSpace(email))] = struct{}{}
	}
	for _, email := range console {
		email = strings.ToLower(strings.TrimSpace(email))
		if email == "" {
			continue
		}
		if _, ok := granted[email]; !ok {
			return fmt.Errorf("console access requires app access: %s", email)
		}
	}
	return nil
}

// Store persists and serves the app registry.
type Store interface {
	Get(ctx context.Context, name string) (*App, error)
	List(ctx context.Context) ([]App, error)
	Upsert(ctx context.Context, app *App) error
	Delete(ctx context.Context, name string) error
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

// MemStore is an in-memory Store for the preview server and tests.
type MemStore struct {
	mu   sync.RWMutex
	apps map[string]*App
}

var _ Store = (*MemStore)(nil)

func NewMemStore() *MemStore { return &MemStore{apps: map[string]*App{}} }

func (m *MemStore) Get(_ context.Context, name string) (*App, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	entry, ok := m.apps[name]
	if !ok {
		return nil, ErrNotFound
	}
	return entry, nil
}

// List returns the apps sorted by name.
func (m *MemStore) List(context.Context) ([]App, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]App, 0, len(m.apps))
	for _, entry := range m.apps {
		out = append(out, *entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MemStore) Upsert(_ context.Context, app *App) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	stored := *app
	now := time.Now()
	if stored.CreatedAt.IsZero() {
		stored.CreatedAt = now
	}
	if stored.UpdatedAt.IsZero() {
		stored.UpdatedAt = now
	}
	m.apps[stored.Name] = &stored
	return nil
}

func (m *MemStore) Delete(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.apps[name]; !ok {
		return ErrNotFound
	}
	delete(m.apps, name)
	return nil
}
