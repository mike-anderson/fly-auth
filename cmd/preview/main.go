// Command preview runs the gateway's UI against in-memory fake data, with a
// verifier that approves anything and a middleware that auto-signs-in
// previewEmail. Never point it at real data and never deploy it.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/app"
	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/console"
	"fly-auth/internal/files"
	"fly-auth/internal/registry"
	"fly-auth/internal/wakes"
	"github.com/golang-jwt/jwt/v5"
)

const (
	defaultPort   = "3001"
	previewEmail  = "mike@andersonapps.ca"
	previewUserID = "preview-user-1"
	previewName   = "Mike Anderson"
)

func main() {
	cfg := previewConfig()
	handler := autoSignIn(cfg, app.New(cfg, allowAnyToken, seedRegistry(), seedKeys(), console.NewFakeClient(), files.NewFakeClient(), seedWakes(), nil))
	server := &http.Server{
		Addr:              cfg.Addr(),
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

// allowAnyToken approves every token as the preview user, so the callback
// flow works end to end against fake data.
var allowAnyToken = auth.VerifierFunc(func(context.Context, string) (*auth.Claims, error) {
	return &auth.Claims{
		Email:         previewEmail,
		EmailVerified: true,
		Name:          previewName,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   previewUserID,
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}, nil
})

// previewConfig sets every field the app reads. The auth URLs are real ones,
// but they only feed links and the login page's CSP.
func previewConfig() *config.Config {
	port := os.Getenv("PORT")
	if port == "" {
		port = defaultPort
	}
	return &config.Config{
		Port: port,
		// Loopback-only by default: it keeps macOS from asking to allow
		// incoming connections on every rebuild. BIND_HOST="" opts back
		// into every interface.
		Host:               bindHost(),
		BaseURL:            mustURL("http://localhost:" + port),
		HealthPath:         "/healthz",
		SessionCookieName:  "fly_neon_auth",
		SessionTTL:         8 * time.Hour,
		SessionSecret:      "preview-only-secret-not-for-real-use",
		SpriteToken:        "preview-sprite-token",
		SpriteDomain:       "sprites.local",
		SpriteOrgID:        "4kd91",
		SpritesAPIURL:      mustURL("https://api.sprites.dev"),
		ConsoleIdleTimeout: 30 * time.Minute,
		ConsoleShell:       "bash",
		AuthBaseURL:        mustURL("https://ep-long-base-axn5lgsi.neonauth.c-4.us-east-2.aws.neon.tech/neondb/auth"),
		AuthJWKSURL:        mustURL("https://ep-long-base-axn5lgsi.neonauth.c-4.us-east-2.aws.neon.tech/neondb/auth/.well-known/jwks.json"),
		AdminEmails:        map[string]struct{}{previewEmail: {}},
		HeaderUserEmail:    "x-auth-user-email",
		HeaderUserID:       "x-auth-user-id",
		HeaderUserName:     "x-auth-user-name",
	}
}

// bindHost honours an explicitly empty BIND_HOST, which asks for every
// interface, so it checks presence rather than emptiness.
func bindHost() string {
	if value, ok := os.LookupEnv("BIND_HOST"); ok {
		return value
	}
	return "127.0.0.1"
}

func printRoutes(cfg *config.Config) {
	base := "http://localhost:" + cfg.Port
	log.Printf("preview server on %s — fake data, auto-signed-in as %s", base, previewEmail)
	for _, line := range []struct{ path, note string }{
		{"/dashboard", "sprite list"},
		{"/dashboard/sprites/new", "register a sprite"},
		{"/dashboard/sprites/sandbox/edit", "edit a sprite"},
		{"/console/sandbox", "browser console"},
		{"/files/sandbox", "file explorer"},
		{"/keys/sandbox", "API keys for one sprite"},
		{"/wakes/sandbox", "Scheduled wakes for one sprite"},
		{"/account", "account settings"},
		{"/auth/login", "real login page (not auto-signed-in)"},
		{"/dashboard/sprites/does-not-exist/edit", "404 example"},
	} {
		log.Printf("  %-46s %s", base+line.path, line.note)
	}
	log.Printf("  switch user: %s/account?as=guest@andersonapps.ca", base)
}

// autoSignIn mints a session cookie for any request that lacks one, so the
// dashboard is reachable without a login round-trip. ?as=<email> re-mints it
// for a different user, and /auth/ is left alone so the login page still
// renders.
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
				// Make the fresh cookie visible to this same request, so the
				// first hit renders the page instead of redirecting.
				r.AddCookie(&http.Cookie{Name: cfg.SessionCookieName, Value: setSession(w, cfg, previewEmail)})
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
	if len(fields) == 0 {
		return email
	}
	for i, f := range fields {
		fields[i] = strings.ToUpper(f[:1]) + f[1:]
	}
	return strings.Join(fields, " ")
}

func seedRegistry() *registry.MemStore {
	store := registry.NewMemStore()
	now := time.Now()
	for _, entry := range []registry.Sprite{
		{
			Name:          "sandbox",
			UpstreamURL:   "https://sandbox-4kd91.sprites.app",
			AllowedEmails: []string{previewEmail, "team@andersonapps.ca"},
			ConsoleEmails: []string{previewEmail, "team@andersonapps.ca"},
			FilesEmails:   []string{previewEmail, "team@andersonapps.ca"},
			CreatedAt:     now.Add(-30 * 24 * time.Hour),
			UpdatedAt:     now.Add(-2 * 24 * time.Hour),
		},
		{
			Name:          "notebook",
			UpstreamURL:   "https://notebook-9jz2m.sprites.app",
			AllowedEmails: []string{previewEmail},
			CreatedAt:     now.Add(-12 * 24 * time.Hour),
			UpdatedAt:     now.Add(-12 * 24 * time.Hour),
		},
		{
			Name:        "workbench",
			UpstreamURL: "https://workbench-2plq7.sprites.app",
			// team@ can reach this sprite but holds neither function on it, so
			// signing in as ?as=team@andersonapps.ca is how the preview shows
			// the trail's locked entries.
			AllowedEmails: []string{previewEmail, "guest@andersonapps.ca", "team@andersonapps.ca"},
			ConsoleEmails: []string{"guest@andersonapps.ca"},
			FilesEmails:   []string{"guest@andersonapps.ca"},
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

func seedKeys() *apikey.MemStore {
	store := apikey.NewMemStore()
	expires := time.Now().Add(90 * 24 * time.Hour)
	for _, seed := range []struct {
		spriteName string
		label      string
		expiresAt  *time.Time
		age        time.Duration
	}{
		{"sandbox", "CI runner", &expires, 20 * 24 * time.Hour},
		{"notebook", "", nil, 3 * 24 * time.Hour},
	} {
		key, _, err := apikey.Generate(seed.spriteName, previewEmail, previewUserID, previewName, seed.label, seed.expiresAt)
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

// seedWakes books one of each kind on sandbox, plus a fired one-shot whose
// request failed, so every row state shows.
func seedWakes() *wakes.MemStore {
	store := wakes.NewMemStore()
	now := time.Now()
	soon := now.Add(3 * time.Hour)
	for _, req := range []wakes.Request{
		{At: &soon, Path: "/resume", Label: "after usage reset"},
		{Cron: "CRON_TZ=America/Toronto 0 3 * * *", Command: "cd ~/supernote && ./transcribe.sh", Label: "nightly transcription"},
		{At: &soon},
	} {
		w, err := wakes.New("sandbox", previewEmail, req, now)
		if err != nil {
			log.Fatalf("seed wake: %v", err)
		}
		_ = store.Create(context.Background(), w)
		if req.Label == "" {
			// The one-shot without a label stands in for one that already fired.
			_, _ = store.Claim(context.Background(), w.ID, *w.NextFireAt, nil, now.Add(-time.Hour))
			_ = store.Record(context.Background(), w.ID, nil, "dial tcp: i/o timeout")
		}
	}
	return store
}

func mustURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil {
		log.Fatalf("bad preview URL %q: %v", raw, err)
	}
	return u
}
