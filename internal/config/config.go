package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

type Route struct {
	PathPrefix string
	Upstream   *url.URL
}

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
	AuthBaseURL         *url.URL
	AuthJWKSURL         *url.URL
	AllowedEmails       map[string]struct{}
	HeaderUserEmail     string
	HeaderUserID        string
	HeaderUserName      string
	LogJSON             bool
	Routes              []Route
}

func LoadFromEnv() (*Config, error) {
	cfg := &Config{
		Port:                getenv("PORT", "3000"),
		HealthPath:          getenv("HEALTH_PATH", "/healthz"),
		SessionCookieName:   getenv("SESSION_COOKIE_NAME", "fly_neon_auth"),
		SessionCookieSecure: strings.EqualFold(getenv("SESSION_COOKIE_SECURE", "false"), "true"),
		SessionCookieDomain: os.Getenv("SESSION_COOKIE_DOMAIN"),
		SessionSecret:       os.Getenv("SESSION_SECRET"),
		SpriteToken:         os.Getenv("SPRITE_TOKEN"),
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

	if cfg.SessionSecret == "" {
		return nil, errors.New("SESSION_SECRET is required")
	}

	ttl, err := time.ParseDuration(getenv("SESSION_TTL", "8h"))
	if err != nil {
		return nil, fmt.Errorf("invalid SESSION_TTL: %w", err)
	}
	cfg.SessionTTL = ttl

	cfg.AllowedEmails = parseAllowedEmails(os.Getenv("ALLOWED_EMAILS"))
	if len(cfg.AllowedEmails) == 0 {
		return nil, errors.New("ALLOWED_EMAILS must contain at least one email")
	}

	routes, err := parseRoutes(os.Getenv("ROUTE_MAP"))
	if err != nil {
		return nil, err
	}
	if len(routes) == 0 {
		return nil, errors.New("ROUTE_MAP is required")
	}
	for _, route := range routes {
		if IsSpriteUpstream(route.Upstream) && cfg.SpriteToken == "" {
			return nil, errors.New("SPRITE_TOKEN is required for sprites.app upstreams")
		}
	}
	cfg.Routes = routes

	return cfg, nil
}

func parseRoutes(value string) ([]Route, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}

	parts := strings.Split(value, ",")
	routes := make([]Route, 0, len(parts))
	seen := map[string]struct{}{}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		pieces := strings.SplitN(part, "=", 2)
		if len(pieces) != 2 {
			return nil, fmt.Errorf("invalid ROUTE_MAP entry %q", part)
		}
		prefix := normalizePrefix(pieces[0])
		target, err := url.Parse(strings.TrimSpace(pieces[1]))
		if err != nil {
			return nil, fmt.Errorf("invalid upstream URL for %s: %w", prefix, err)
		}
		if target.Scheme != "http" && target.Scheme != "https" {
			return nil, fmt.Errorf("upstream for %s must be http or https", prefix)
		}
		if target.Host == "" {
			return nil, fmt.Errorf("upstream for %s must include host", prefix)
		}
		if target.User != nil {
			return nil, fmt.Errorf("upstream for %s must not include credentials", prefix)
		}
		if IsSpriteUpstream(target) && target.Scheme != "https" {
			return nil, fmt.Errorf("Sprite upstream for %s must use https", prefix)
		}
		if _, exists := seen[prefix]; exists {
			return nil, fmt.Errorf("duplicate route prefix %s", prefix)
		}
		seen[prefix] = struct{}{}
		routes = append(routes, Route{PathPrefix: prefix, Upstream: target})
	}
	return routes, nil
}

func IsSpriteUpstream(target *url.URL) bool {
	if target == nil {
		return false
	}
	host := strings.ToLower(target.Hostname())
	return host == "sprites.app" || strings.HasSuffix(host, ".sprites.app")
}

func normalizePrefix(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" || prefix == "/" {
		return "/"
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	return strings.TrimRight(prefix, "/")
}

func parseAllowedEmails(value string) map[string]struct{} {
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
