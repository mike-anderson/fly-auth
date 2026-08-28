package config

import (
	"net/url"
	"testing"
	"time"
)

func TestAppLabelFromHost(t *testing.T) {
	cases := []struct {
		host      string
		wantLabel string
		wantOK    bool
	}{
		{"igor.sprites.example.com", "igor", true},
		{"IGOR.sprites.example.com", "igor", true},
		{"sprites.example.com", "", false},
		{"a.b.sprites.example.com", "", false},
		{"evil-example.com", "", false},
		{"notsprites.example.com", "", false},
		{"sprites.example.com.evil.net", "", false},
		{"igor.sprites.example.com:443", "igor", true},
	}
	for _, tc := range cases {
		label, ok := AppLabelFromHost("sprites.example.com", tc.host)
		if label != tc.wantLabel || ok != tc.wantOK {
			t.Errorf("AppLabelFromHost(%q) = (%q, %v), want (%q, %v)", tc.host, label, ok, tc.wantLabel, tc.wantOK)
		}
	}
}

func TestIsSpriteUpstream(t *testing.T) {
	cases := map[string]bool{
		"https://igor-abc12.sprites.app":  true,
		"https://sprites.app":             true,
		"https://sprites.app.evil.net":    false,
		"https://evilsprites.app":         false,
		"http://igor-abc12.sprites.app":   true, // scheme checked separately at registration
		"https://internal.internal:8080/": false,
	}
	for raw, want := range cases {
		u := mustParse(t, raw)
		if got := IsSpriteUpstream(u); got != want {
			t.Errorf("IsSpriteUpstream(%q) = %v, want %v", raw, got, want)
		}
	}
}

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}

// setConsoleEnv installs the minimum viable environment for LoadFromEnv.
func setConsoleEnv(t *testing.T, overrides map[string]string) {
	t.Helper()
	base := map[string]string{
		"APP_BASE_URL":         "https://sprites.example.com",
		"NEON_AUTH_BASE_URL":   "https://auth.example.com/neondb/auth",
		"NEON_AUTH_JWKS_URL":   "https://auth.example.com/neondb/auth/.well-known/jwks.json",
		"SPRITE_DOMAIN":        "sprites.example.com",
		"SESSION_SECRET":       "secret",
		"DATABASE_URL":         "postgres://localhost/db",
		"SPRITE_TOKEN":         "macaroon",
		"ALLOWED_EMAILS":       "admin@example.com",
		"SPRITES_API_URL":      "",
		"SPRITES_API_TOKEN":    "",
		"CONSOLE_IDLE_TIMEOUT": "",
		"CONSOLE_SHELL":        "",
	}
	for key, value := range base {
		if override, ok := overrides[key]; ok {
			value = override
		}
		t.Setenv(key, value)
	}
}

func TestConsoleConfigDefaults(t *testing.T) {
	setConsoleEnv(t, nil)
	cfg, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv() error = %v", err)
	}
	if got := cfg.SpritesAPIURL.String(); got != "https://api.sprites.dev" {
		t.Errorf("SpritesAPIURL = %q", got)
	}
	// An empty API token is valid: it disables the console feature.
	if cfg.SpritesAPIToken != "" {
		t.Errorf("SpritesAPIToken = %q, want empty", cfg.SpritesAPIToken)
	}
	if cfg.ConsoleIdleTimeout != 30*time.Minute {
		t.Errorf("ConsoleIdleTimeout = %v, want 30m", cfg.ConsoleIdleTimeout)
	}
	if cfg.ConsoleShell != "bash" {
		t.Errorf("ConsoleShell = %q, want bash", cfg.ConsoleShell)
	}
}

func TestConsoleConfigOverrides(t *testing.T) {
	setConsoleEnv(t, map[string]string{
		"SPRITES_API_URL":      "https://api.staging.sprites.dev",
		"SPRITES_API_TOKEN":    "sk-test",
		"CONSOLE_IDLE_TIMEOUT": "5m",
		"CONSOLE_SHELL":        "zsh",
	})
	cfg, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv() error = %v", err)
	}
	if cfg.SpritesAPIURL.Host != "api.staging.sprites.dev" {
		t.Errorf("SpritesAPIURL = %q", cfg.SpritesAPIURL)
	}
	if cfg.SpritesAPIToken != "sk-test" {
		t.Error("SPRITES_API_TOKEN was not read")
	}
	if cfg.ConsoleIdleTimeout != 5*time.Minute || cfg.ConsoleShell != "zsh" {
		t.Errorf("console overrides not applied: %v %q", cfg.ConsoleIdleTimeout, cfg.ConsoleShell)
	}
}

func TestConsoleConfigRejectsBadValues(t *testing.T) {
	cases := map[string]map[string]string{
		"non-https api": {"SPRITES_API_URL": "http://api.sprites.dev"},
		"relative api":  {"SPRITES_API_URL": "/v1"},
		"bad idle":      {"CONSOLE_IDLE_TIMEOUT": "soon"},
		"zero idle":     {"CONSOLE_IDLE_TIMEOUT": "0s"},
		"negative idle": {"CONSOLE_IDLE_TIMEOUT": "-1m"},
	}
	for name, overrides := range cases {
		t.Run(name, func(t *testing.T) {
			setConsoleEnv(t, overrides)
			if _, err := LoadFromEnv(); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

func TestIsSpritesAPI(t *testing.T) {
	cfg := &Config{SpritesAPIURL: mustParse(t, "https://api.sprites.dev")}
	cases := map[string]bool{
		"https://api.sprites.dev/v1/sprites/x/exec": true,
		"https://API.SPRITES.DEV/v1":                true,
		"http://api.sprites.dev/v1":                 false,
		"https://api.sprites.dev.evil.net/v1":       false,
		"https://evil.example.com/v1":               false,
	}
	for raw, want := range cases {
		if got := cfg.IsSpritesAPI(mustParse(t, raw)); got != want {
			t.Errorf("IsSpritesAPI(%q) = %v, want %v", raw, got, want)
		}
	}
	if cfg.IsSpritesAPI(nil) {
		t.Error("IsSpritesAPI(nil) must be false")
	}
	if (&Config{}).IsSpritesAPI(mustParse(t, "https://api.sprites.dev")) {
		t.Error("an unconfigured API must never match")
	}
}
