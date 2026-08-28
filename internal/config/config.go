package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

type Config struct {
	Port                string
	BaseURL             *url.URL
	HealthPath          string
	SessionCookieName   string
	SessionCookieSecure bool
	SessionCookieDomain string
	SessionTTL          time.Duration
	SessionSecret       string
	SpriteToken         string
	SpriteDomain        string
	SpriteOrgID         string
	// SpritesAPIURL and SpritesAPIToken address the Sprites control API
	// (session list, exec/TTY websockets, kill). This is a *different*
	// credential from SpriteToken: SpriteToken is a FlyV1 macaroon that only
	// *.sprites.app upstreams accept, and api.sprites.dev rejects it. The API
	// token is optional — with it empty the browser console is disabled and
	// its routes answer 503.
	SpritesAPIURL   *url.URL
	SpritesAPIToken string
	// ConsoleIdleTimeout detaches a browser terminal that has sent nothing
	// for this long, so the sprite and the gateway can both go idle.
	ConsoleIdleTimeout time.Duration
	// ConsoleShell is the program a new console session runs.
	ConsoleShell    string
	DatabaseURL     string
	AuthBaseURL     *url.URL
	AuthJWKSURL     *url.URL
	AdminEmails     map[string]struct{}
	HeaderUserEmail string
	HeaderUserID    string
	HeaderUserName  string
	LogJSON         bool
}

func LoadFromEnv() (*Config, error) {
	cfg := &Config{
		Port:                getenv("PORT", "3000"),
		HealthPath:          getenv("HEALTH_PATH", "/healthz"),
		SessionCookieName:   getenv("SESSION_COOKIE_NAME", "fly_neon_auth"),
		SessionCookieSecure: strings.EqualFold(getenv("SESSION_COOKIE_SECURE", "false"), "true"),
		SessionSecret:       os.Getenv("SESSION_SECRET"),
		SpriteToken:         os.Getenv("SPRITE_TOKEN"),
		SpriteOrgID:         os.Getenv("SPRITE_ORG_ID"),
		SpritesAPIToken:     os.Getenv("SPRITES_API_TOKEN"),
		ConsoleShell:        getenv("CONSOLE_SHELL", "bash"),
		DatabaseURL:         os.Getenv("DATABASE_URL"),
		HeaderUserEmail:     getenv("IDENTITY_HEADER_EMAIL", "x-auth-user-email"),
		HeaderUserID:        getenv("IDENTITY_HEADER_ID", "x-auth-user-id"),
		HeaderUserName:      getenv("IDENTITY_HEADER_NAME", "x-auth-user-name"),
		LogJSON:             !strings.EqualFold(getenv("LOG_FORMAT", "text"), "text"),
	}

	var err error
	if cfg.BaseURL, err = parseURLRequired("APP_BASE_URL"); err != nil {
		return nil, err
	}
	if cfg.AuthBaseURL, err = parseURLRequired("NEON_AUTH_BASE_URL"); err != nil {
		return nil, err
	}
	if cfg.AuthJWKSURL, err = parseURLRequired("NEON_AUTH_JWKS_URL"); err != nil {
		return nil, err
	}

	if cfg.SpritesAPIURL, err = parseHTTPSURL("SPRITES_API_URL", defaultSpritesAPIURL); err != nil {
		return nil, err
	}

	idle, err := time.ParseDuration(getenv("CONSOLE_IDLE_TIMEOUT", "30m"))
	if err != nil {
		return nil, fmt.Errorf("invalid CONSOLE_IDLE_TIMEOUT: %w", err)
	}
	if idle <= 0 {
		return nil, errors.New("CONSOLE_IDLE_TIMEOUT must be positive")
	}
	cfg.ConsoleIdleTimeout = idle

	cfg.SpriteDomain = strings.ToLower(strings.TrimSpace(os.Getenv("SPRITE_DOMAIN")))
	if cfg.SpriteDomain == "" {
		return nil, errors.New("SPRITE_DOMAIN is required")
	}
	if strings.Contains(cfg.SpriteDomain, "/") || strings.Contains(cfg.SpriteDomain, ":") {
		return nil, errors.New("SPRITE_DOMAIN must be a bare host name (e.g. sprites.example.com)")
	}

	if cfg.SessionSecret == "" {
		return nil, errors.New("SESSION_SECRET is required")
	}
	if cfg.DatabaseURL == "" {
		return nil, errors.New("DATABASE_URL is required")
	}
	if cfg.SpriteToken == "" {
		return nil, errors.New("SPRITE_TOKEN is required for sprites.app upstreams")
	}

	ttl, err := time.ParseDuration(getenv("SESSION_TTL", "8h"))
	if err != nil {
		return nil, fmt.Errorf("invalid SESSION_TTL: %w", err)
	}
	cfg.SessionTTL = ttl

	cfg.AdminEmails = parseEmailSet(os.Getenv("ALLOWED_EMAILS"))
	if len(cfg.AdminEmails) == 0 {
		return nil, errors.New("ALLOWED_EMAILS must contain at least one admin email")
	}

	cfg.SessionCookieDomain = strings.TrimSpace(os.Getenv("SESSION_COOKIE_DOMAIN"))
	if cfg.SessionCookieDomain == "" && hostWithinDomain(cfg.BaseURL.Hostname(), cfg.SpriteDomain) {
		cfg.SessionCookieDomain = "." + cfg.SpriteDomain
	}

	return cfg, nil
}

// AppLabelFromHost extracts the app subdomain label from a request host. It
// returns ok=false for the base domain itself, foreign hosts, and multi-label
// subdomains.
func AppLabelFromHost(spriteDomain, host string) (string, bool) {
	host = normalizeHost(host)
	suffix := "." + spriteDomain
	if !strings.HasSuffix(host, suffix) {
		return "", false
	}
	label := strings.TrimSuffix(host, suffix)
	if label == "" || strings.Contains(label, ".") {
		return "", false
	}
	return label, true
}

// IsSpritesAPI reports whether u addresses the configured Sprites API. It is
// the guard on the API token: nothing else may ever receive it.
func (c *Config) IsSpritesAPI(u *url.URL) bool {
	if u == nil || c.SpritesAPIURL == nil {
		return false
	}
	return strings.EqualFold(u.Scheme, c.SpritesAPIURL.Scheme) &&
		strings.EqualFold(u.Host, c.SpritesAPIURL.Host)
}

// IsBaseHost reports whether host matches the gateway's base URL host.
func (c *Config) IsBaseHost(host string) bool {
	return normalizeHost(host) == strings.ToLower(c.BaseURL.Hostname())
}

// HostWithinSpriteDomain reports whether host is the sprite domain or any
// of its subdomains.
func (c *Config) HostWithinSpriteDomain(host string) bool {
	return hostWithinDomain(host, c.SpriteDomain)
}

func normalizeHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if i := strings.LastIndex(host, ":"); i > -1 && !strings.Contains(host, "]") {
		host = host[:i]
	}
	return host
}

func hostWithinDomain(host, domain string) bool {
	host = normalizeHost(host)
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func IsSpriteUpstream(target *url.URL) bool {
	if target == nil {
		return false
	}
	host := strings.ToLower(target.Hostname())
	return host == "sprites.app" || strings.HasSuffix(host, ".sprites.app")
}

func parseEmailSet(value string) map[string]struct{} {
	out := map[string]struct{}{}
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(strings.ToLower(item))
		if item == "" {
			continue
		}
		out[item] = struct{}{}
	}
	return out
}

// defaultSpritesAPIURL is the public Sprites control API.
const defaultSpritesAPIURL = "https://api.sprites.dev"

// parseHTTPSURL reads an optional absolute https URL with a default.
func parseHTTPSURL(key, fallback string) (*url.URL, error) {
	raw := getenv(key, fallback)
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", key, err)
	}
	if u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%s must be an absolute https URL", key)
	}
	return u, nil
}

func parseURLRequired(key string) (*url.URL, error) {
	value := os.Getenv(key)
	if value == "" {
		return nil, fmt.Errorf("%s is required", key)
	}
	u, err := url.Parse(value)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", key, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("%s must be an absolute URL", key)
	}
	return u, nil
}

func getenv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
