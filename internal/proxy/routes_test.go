package proxy

import (
	"net/http"
	"testing"

	"fly-auth/internal/config"
)

func TestMatchRouteChoosesLongestPrefix(t *testing.T) {
	routes := []config.Route{
		{PathPrefix: "/"},
		{PathPrefix: "/app"},
		{PathPrefix: "/app/admin"},
	}

	route := MatchRoute(routes, "/app/admin/settings")
	if route == nil || route.PathPrefix != "/app/admin" {
		t.Fatalf("unexpected route match: %#v", route)
	}
}

func TestStripSpoofableIdentityHeaders(t *testing.T) {
	header := http.Header{}
	header.Set("X-Auth-User-Email", "spoof@example.com")
	header.Set("X-Auth-User-Name", "mallory")
	header.Set("X-Other", "ok")

	StripSpoofableIdentityHeaders(header, []string{"X-Auth-User-Email", "X-Auth-User-Name"})

	if got := header.Get("X-Auth-User-Email"); got != "" {
		t.Fatalf("expected spoofed email header to be removed, got %q", got)
	}
	if got := header.Get("X-Other"); got != "ok" {
		t.Fatalf("expected unrelated header preserved, got %q", got)
	}
}
