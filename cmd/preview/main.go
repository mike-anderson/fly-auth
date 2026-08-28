// Command preview runs the gateway's UI against in-memory fake data so the
// admin panel can be iterated on and screenshotted without Neon, Postgres, or
// a real Neon Auth tenant.
//
// Everything here is fake. The registry and API-key stores are maps, the JWT
// verifier is a stub that approves anything, and a middleware auto-signs-in
// mike@andersonapps.ca so no login round-trip is needed. Never point this at
// real data and never deploy it — the Dockerfile builds ./cmd/proxy only.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/app"
	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/console"
	"fly-auth/internal/registry"
)

const (
	defaultPort   = "3001"
	previewEmail  = "mike@andersonapps.ca"
	previewUserID = "preview-user-1"
	previewName   = "Mike Anderson"
)

func main() {
	cfg := previewConfig()
	store := seedRegistry()
	keys := seedKeys()

	handler := autoSignIn(cfg, app.New(cfg, stubVerifier{}, store, keys, console.NewFakeClient()))
	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		printRoutes(cfg)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("preview server failed: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	<-stop

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
}

// previewConfig builds a complete *config.Config in code. Every field the app
// reads is set so nothing nil-derefs; the auth URLs are the real ones from
// .env.example because they are only used for links and the login page's CSP.
func previewConfig() *config.Config {
	port := os.Getenv("PORT")
	if port == "" {
		port = defaultPort
	}
	return &config.Config{
		Port:                port,
		BaseURL:             mustURL("http://localhost:" + port),
		HealthPath:          "/healthz",
		SessionCookieName:   "fly_neon_auth",
		SessionCookieSecure: false,
		SessionCookieDomain: "",
		SessionTTL:          8 * time.Hour,
		SessionSecret:       "preview-only-secret-not-for-real-use",
		SpriteToken:         "preview-sprite-token",
		SpriteDomain:        "sprites.local",
		SpriteOrgID:         "4kd91",
		SpritesAPIURL:       mustURL("https://api.sprites.dev"),
		SpritesAPIToken:     "preview-sprites-api-token",
		ConsoleIdleTimeout:  30 * time.Minute,
		ConsoleShell:        "bash",
		DatabaseURL:         "",
		AuthBaseURL:         mustURL("https://ep-long-base-axn5lgsi.neonauth.c-4.us-east-2.aws.neon.tech/neondb/auth"),
		AuthJWKSURL:         mustURL("https://ep-long-base-axn5lgsi.neonauth.c-4.us-east-2.aws.neon.tech/neondb/auth/.well-known/jwks.json"),
		AdminEmails:         map[string]struct{}{previewEmail: {}},
		HeaderUserEmail:     "x-auth-user-email",
		HeaderUserID:        "x-auth-user-id",
		HeaderUserName:      "x-auth-user-name",
		LogJSON:             false,
	}
}

func printRoutes(cfg *config.Config) {
	base := "http://localhost:" + cfg.Port
	log.Printf("preview server on %s — fake data, auto-signed-in as %s", base, previewEmail)
	for _, line := range []struct{ path, note string }{
		{"/dashboard", "admin app list"},
		{"/dashboard/new", "register an app"},
		{"/dashboard/apps/sandbox/edit", "edit an app"},
		{"/account/keys", "API keys"},
		{"/account", "account settings"},
		{"/auth/login", "real login page (not auto-signed-in)"},
		{"/dashboard/apps/does-not-exist/edit", "404 example"},
	} {
		log.Printf("  %-46s %s", base+line.path, line.note)
	}
	log.Printf("  switch user: %s/account?as=guest@andersonapps.ca", base)
}

// autoSignIn mints a session cookie for any request that lacks one, so the
// dashboard is reachable without a login round-trip. ?as=<email> re-mints the
// cookie for a different user and redirects to the same path so non-admin
// views can be previewed. /auth/login and /auth/complete are left alone so the
// real login page still renders and can be screenshotted.
func autoSignIn(cfg *config.Config, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if as := strings.TrimSpace(r.URL.Query().Get("as")); as != "" {
			setSession(w, cfg, as)
			target := *r.URL
			q := target.Query()
			q.Del("as")
			target.RawQuery = q.Encode()
			http.Redirect(w, r, target.RequestURI(), http.StatusFound)
			return
		}

		if !strings.HasPrefix(r.URL.Path, "/auth/") {
			if _, err := r.Cookie(cfg.SessionCookieName); err != nil {
				value := setSession(w, cfg, previewEmail)
				// Make the freshly minted cookie visible to this same request
				// so the first hit renders the page instead of redirecting.
				r.AddCookie(&http.Cookie{Name: cfg.SessionCookieName, Value: value})
			}
		}
		next.ServeHTTP(w, r)
	})
}

func setSession(w http.ResponseWriter, cfg *config.Config, email string) string {
	email = strings.ToLower(email)
	name := previewName
	if email != previewEmail {
		name = displayName(email)
	}
	value, err := auth.EncodeSession(auth.Session{
		AccessToken: "preview-token",
		Email:       email,
		UserID:      previewUserID,
		UserName:    name,
		ExpiresAt:   time.Now().Add(cfg.SessionTTL),
	}, cfg.SessionSecret)
	if err != nil {
		log.Printf("encode preview session: %v", err)
		return ""
	}
	http.SetCookie(w, &http.Cookie{
		Name:     cfg.SessionCookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   cfg.SessionCookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(cfg.SessionTTL.Seconds()),
	})
	return value
}

// displayName turns guest@andersonapps.ca into "Guest" for readable previews.
func displayName(email string) string {
	local, _, _ := strings.Cut(email, "@")
	local = strings.NewReplacer(".", " ", "-", " ", "_", " ").Replace(local)
	fields := strings.Fields(local)
	for i, f := range fields {
		fields[i] = strings.ToUpper(f[:1]) + f[1:]
	}
	if len(fields) == 0 {
		return email
	}
	return strings.Join(fields, " ")
}

// stubVerifier approves every access token and returns no claims, which leaves
// the session's own email/name intact (see app.requireSession).
type stubVerifier struct{}

func (stubVerifier) VerifyAccessToken(context.Context, string) (*auth.Claims, error) {
	return nil, nil
}

func seedRegistry() *memStore {
	store := newMemStore()
	now := time.Now()
	for _, entry := range []registry.App{
		{
			Name:          "sandbox",
			UpstreamURL:   "https://sandbox-4kd91.sprites.app",
			AllowedEmails: registry.NormalizeEmails([]string{previewEmail, "team@andersonapps.ca"}),
			ConsoleEmails: registry.NormalizeEmails([]string{previewEmail, "team@andersonapps.ca"}),
			CreatedAt:     now.Add(-30 * 24 * time.Hour),
			UpdatedAt:     now.Add(-2 * 24 * time.Hour),
		},
		{
			Name:          "notebook",
			UpstreamURL:   "https://notebook-9jz2m.sprites.app",
			AllowedEmails: registry.NormalizeEmails([]string{previewEmail}),
			CreatedAt:     now.Add(-12 * 24 * time.Hour),
			UpdatedAt:     now.Add(-12 * 24 * time.Hour),
		},
		{
			Name:          "workbench",
			UpstreamURL:   "https://workbench-2plq7.sprites.app",
			AllowedEmails: registry.NormalizeEmails([]string{previewEmail, "guest@andersonapps.ca"}),
			ConsoleEmails: registry.NormalizeEmails([]string{"guest@andersonapps.ca"}),
			CreatedAt:     now.Add(-5 * 24 * time.Hour),
			UpdatedAt:     now.Add(-1 * time.Hour),
		},
	} {
		if err := store.Upsert(context.Background(), &entry); err != nil {
			log.Fatalf("seed registry: %v", err)
		}
	}
	return store
}

func seedKeys() *memKeyStore {
	store := newMemKeyStore()
	expires := time.Now().Add(90 * 24 * time.Hour)
	for _, seed := range []struct {
		appName   string
		label     string
		expiresAt *time.Time
		age       time.Duration
	}{
		{"sandbox", "CI runner", &expires, 20 * 24 * time.Hour},
		{"notebook", "", nil, 3 * 24 * time.Hour},
	} {
		key, _, err := apikey.Generate(seed.appName, previewEmail, previewUserID, previewName, seed.label, seed.expiresAt)
		if err != nil {
			log.Fatalf("seed api key: %v", err)
		}
		key.CreatedAt = time.Now().Add(-seed.age)
		if err := store.Create(context.Background(), key); err != nil {
			log.Fatalf("seed api key: %v", err)
		}
	}
	return store
}

// memStore is an in-memory registry.Store. It mirrors the helper in
// internal/app/app_test.go, which is not importable from here, and adds a
// mutex because the preview server serves concurrent requests.
type memStore struct {
	mu   sync.RWMutex
	apps map[string]*registry.App
}

func newMemStore() *memStore { return &memStore{apps: map[string]*registry.App{}} }

func (m *memStore) Get(_ context.Context, name string) (*registry.App, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	entry, ok := m.apps[name]
	if !ok {
		return nil, registry.ErrNotFound
	}
	return entry, nil
}

func (m *memStore) List(context.Context) ([]registry.App, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]registry.App, 0, len(m.apps))
	for _, entry := range m.apps {
		out = append(out, *entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *memStore) Upsert(_ context.Context, entry *registry.App) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	stored := *entry
	if stored.CreatedAt.IsZero() {
		stored.CreatedAt = time.Now()
	}
	if stored.UpdatedAt.IsZero() {
		stored.UpdatedAt = time.Now()
	}
	m.apps[stored.Name] = &stored
	return nil
}

func (m *memStore) Delete(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.apps[name]; !ok {
		return registry.ErrNotFound
	}
	delete(m.apps, name)
	return nil
}

// memKeyStore is an in-memory apikey.Store.
type memKeyStore struct {
	mu   sync.RWMutex
	keys map[string]*apikey.Key
}

func newMemKeyStore() *memKeyStore { return &memKeyStore{keys: map[string]*apikey.Key{}} }

func (m *memKeyStore) Get(_ context.Context, id string) (*apikey.Key, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	key, ok := m.keys[id]
	if !ok {
		return nil, apikey.ErrNotFound
	}
	return key, nil
}

func (m *memKeyStore) ListForUser(_ context.Context, email string) ([]apikey.Key, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []apikey.Key{}
	for _, key := range m.keys {
		if strings.EqualFold(key.UserEmail, email) {
			out = append(out, *key)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *memKeyStore) Create(_ context.Context, key *apikey.Key) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys[key.ID] = key
	return nil
}

func (m *memKeyStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.keys[id]; !ok {
		return apikey.ErrNotFound
	}
	delete(m.keys, id)
	return nil
}

func mustURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil {
		log.Fatalf("bad preview URL %q: %v", raw, err)
	}
	return u
}
