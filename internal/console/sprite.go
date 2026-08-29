package console

import (
	"net/url"
	"strings"
)

const spriteHostSuffix = ".sprites.app"

// SpriteName derives the Sprites API name of a sprite from its registered
// upstream URL: sprite hosts are <name>-<org>.sprites.app, so a known org
// suffix is stripped. It returns ok=false for any other host.
func SpriteName(upstream string, orgID string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(upstream))
	if err != nil || u.Host == "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if !strings.HasSuffix(host, spriteHostSuffix) {
		return "", false
	}
	label := strings.TrimSuffix(host, spriteHostSuffix)
	if label == "" || strings.Contains(label, ".") {
		return "", false
	}
	if orgID != "" {
		if trimmed := strings.TrimSuffix(label, "-"+strings.ToLower(orgID)); trimmed != label && trimmed != "" {
			label = trimmed
		}
	}
	return label, true
}
