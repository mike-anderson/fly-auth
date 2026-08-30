package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
)

type Config struct {
	Port string
	// Host is the interface the server binds to. Empty means every
	// interface, which is what Fly needs. Local dev sets BIND_HOST to
	// 127.0.0.1: a loopback-only listener does not trip the macOS
	// "accept incoming connections" prompt, which otherwise fires on every
	// rebuild because each `go build` writes a differently-signed binary.
	Host                string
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
	// SpritesAPIURL is the Sprites control API behind the browser console.
	// SpriteToken authenticates there as well as on the sprite upstreams.
	SpritesAPIURL *url.URL
	// ConsoleIdleTimeout detaches a browser terminal that has sent nothing
	// for this long, so the sprite and the gateway can both go idle.
	ConsoleIdleTimeout time.Duration
	ConsoleShell       string
	DatabaseURL        string
	AuthBaseURL        *url.URL
	AuthJWKSURL        *url.URL
	AdminEmails        map[string]struct{}
	HeaderUserEmail    string
	HeaderUserID       string
	HeaderUserName     string
}

func LoadFromEnv() (*Config, error) {
	cfg := &Config{
		Port:                getenv("PORT", "3000"),
		Host:                os.Getenv("BIND_HOST"),
		HealthPath:          getenv("HEALTH_PATH", "/healthz"),
		SessionCookieName:   getenv("SESSION_COOKIE_NAME", "fly_neon_auth"),
		SessionCookieSecure: strings.EqualFold(getenv("SESSION_COOKIE_SECURE", "false"), "true"),
		SessionSecret:       os.Getenv("SESSION_SECRET"),
		SpriteToken:         os.Getenv("SPRITE_TOKEN"),
		SpriteOrgID:         os.Getenv("SPRITE_ORG_ID"),
		ConsoleShell:        getenv("CONSOLE_SHELL", "bash"),
		DatabaseURL:         os.Getenv("DATABASE_URL"),
		HeaderUserEmail:     getenv("IDENTITY_HEADER_EMAIL", "x-auth-user-email"),
		HeaderUserID:        getenv("IDENTITY_HEADER_ID", "x-auth-user-id"),
		HeaderUserName:      getenv("IDENTITY_HEADER_NAME", "x-auth-user-name"),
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
	// The signed cookie is the only session state, so nothing IdP-side (a
	// sign-out, a password reset) can end a session before its cookie
	// expires. SESSION_TTL is the bound on that window.
	if ttl <= 0 || ttl > maxSessionTTL {
		return nil, fmt.Errorf("SESSION_TTL %v must be positive and at most %v", ttl, maxSessionTTL)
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
	// A browser refuses a Domain attribute that is not a suffix of the host
	// that set the cookie, so a base host outside SPRITE_DOMAIN can never hand
	// the sprite subdomains a session: every sign-in would bounce straight back
	// to the login page. Loopback development has no sprite subdomains to
	// reach, so it is exempt.
	if cfg.SessionCookieDomain == "" && !isLoopbackHost(cfg.BaseURL.Hostname()) {
		return nil, fmt.Errorf("APP_BASE_URL host %q is outside SPRITE_DOMAIN %q: the session cookie cannot reach the sprite subdomains, so sign-in would loop", cfg.BaseURL.Hostname(), cfg.SpriteDomain)
	}

	return cfg, nil
}

// SpriteLabelFromHost extracts the sprite subdomain label from a request host. It
// returns ok=false for the base domain itself, foreign hosts, and multi-label
// subdomains.
func SpriteLabelFromHost(spriteDomain, host string) (string, bool) {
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

func (c *Config) IsBaseHost(host string) bool {
	return normalizeHost(host) == strings.ToLower(c.BaseURL.Hostname())
}

func (c *Config) HostWithinSpriteDomain(host string) bool {
	return hostWithinDomain(host, c.SpriteDomain)
}

func normalizeHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	// No port. Unbracket a bare IPv6 literal ("[::1]", or "::1" straight from
	// url.Hostname); a colon-free host passes through untouched.
	return strings.Trim(host, "[]")
}

// isLoopbackHost reports whether a host is local development rather than a
// deployment, where no sprite subdomain is served.
func isLoopbackHost(host string) bool {
	host = normalizeHost(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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

const defaultSpritesAPIURL = "https://api.sprites.dev"

// maxSessionTTL caps how long a stolen or stale session cookie stays usable.
const maxSessionTTL = 24 * time.Hour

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

// Addr is the listen address for net/http, "<Host>:<Port>".
func (c *Config) Addr() string {
	return c.Host + ":" + c.Port
}
