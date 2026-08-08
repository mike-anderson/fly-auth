package proxy

import (
	"net/http"
	"strings"

	"fly-auth/internal/config"
)

func MatchRoute(routes []config.Route, path string) *config.Route {
	var best *config.Route
	for i := range routes {
		route := &routes[i]
		if route.PathPrefix == "/" {
			if best == nil {
				best = route
			}
			continue
		}
		if path == route.PathPrefix || strings.HasPrefix(path, route.PathPrefix+"/") {
			if best == nil || len(route.PathPrefix) > len(best.PathPrefix) {
				best = route
			}
		}
	}
	return best
}

func StripSpoofableIdentityHeaders(header http.Header, protected []string) {
	for _, key := range protected {
		header.Del(key)
	}
}
