package config

import (
	"os"
	"testing"
)

func TestLoadFromEnvParsesRoutesAndAllowlist(t *testing.T) {
	t.Setenv("APP_BASE_URL", "https://proxy.example.com")
	t.Setenv("NEON_AUTH_BASE_URL", "https://auth.example.com/neondb/auth")
	t.Setenv("NEON_AUTH_JWKS_URL", "https://auth.example.com/neondb/auth/.well-known/jwks.json")
	t.Setenv("SESSION_SECRET", "secret")
	t.Setenv("ROUTE_MAP", "/app=http://app.internal:8080,/docs=http://docs.internal:9090")
	t.Setenv("ALLOWED_EMAILS", "Alice@example.com, bob@example.com ")

	cfg, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv() error = %v", err)
	}
	if len(cfg.Routes) != 2 {
		t.Fatalf("expected 2 routes, got %d", len(cfg.Routes))
	}
	if _, ok := cfg.AllowedEmails["alice@example.com"]; !ok {
		t.Fatalf("expected normalized allowlist entry")
	}
	if cfg.Routes[0].PathPrefix != "/app" {
		t.Fatalf("unexpected first route prefix %q", cfg.Routes[0].PathPrefix)
	}
}

func TestLoadFromEnvRejectsDuplicateRoutePrefixes(t *testing.T) {
	_ = os.Unsetenv("ROUTE_MAP")
	t.Setenv("APP_BASE_URL", "https://proxy.example.com")
	t.Setenv("NEON_AUTH_BASE_URL", "https://auth.example.com/neondb/auth")
	t.Setenv("NEON_AUTH_JWKS_URL", "https://auth.example.com/neondb/auth/.well-known/jwks.json")
	t.Setenv("SESSION_SECRET", "secret")
	t.Setenv("ALLOWED_EMAILS", "allowed@example.com")
	t.Setenv("ROUTE_MAP", "/app=http://one.internal:8080,/app/=http://two.internal:8080")

	_, err := LoadFromEnv()
	if err == nil {
		t.Fatal("expected duplicate route error")
	}
}

func TestLoadFromEnvRequiresTokenForHTTPSpriteUpstream(t *testing.T) {
	t.Setenv("APP_BASE_URL", "https://proxy.example.com")
	t.Setenv("NEON_AUTH_BASE_URL", "https://auth.example.com/neondb/auth")
	t.Setenv("NEON_AUTH_JWKS_URL", "https://auth.example.com/neondb/auth/.well-known/jwks.json")
	t.Setenv("SESSION_SECRET", "secret")
	t.Setenv("ALLOWED_EMAILS", "allowed@example.com")
	t.Setenv("ROUTE_MAP", "/=https://test-org.sprites.app")

	if _, err := LoadFromEnv(); err == nil {
		t.Fatal("expected missing Sprite token error")
	}

	t.Setenv("SPRITE_TOKEN", "org/token")
	cfg, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv() error = %v", err)
	}
	if cfg.SpriteToken != "org/token" {
		t.Fatal("expected Sprite token")
	}
}

func TestLoadFromEnvRejectsInsecureSpriteUpstream(t *testing.T) {
	t.Setenv("APP_BASE_URL", "https://proxy.example.com")
	t.Setenv("NEON_AUTH_BASE_URL", "https://auth.example.com/neondb/auth")
	t.Setenv("NEON_AUTH_JWKS_URL", "https://auth.example.com/neondb/auth/.well-known/jwks.json")
	t.Setenv("SESSION_SECRET", "secret")
	t.Setenv("ALLOWED_EMAILS", "allowed@example.com")
	t.Setenv("SPRITE_TOKEN", "org/token")
	t.Setenv("ROUTE_MAP", "/=http://test-org.sprites.app")

	if _, err := LoadFromEnv(); err == nil {
		t.Fatal("expected insecure Sprite upstream error")
	}
}

func TestLoadFromEnvRejectsEmptyAllowlist(t *testing.T) {
	t.Setenv("APP_BASE_URL", "https://proxy.example.com")
	t.Setenv("NEON_AUTH_BASE_URL", "https://auth.example.com/neondb/auth")
	t.Setenv("NEON_AUTH_JWKS_URL", "https://auth.example.com/neondb/auth/.well-known/jwks.json")
	t.Setenv("SESSION_SECRET", "secret")
	t.Setenv("ROUTE_MAP", "/=http://internal.internal:8080")

	if _, err := LoadFromEnv(); err == nil {
		t.Fatal("expected empty allowlist error")
	}
}
