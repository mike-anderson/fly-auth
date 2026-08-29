package console

import (
	"net/url"
	"strings"
)

const spriteHostSuffix = ".sprites.app"

// SpriteName derives the Sprites API name of an app from its registered
// upstream URL. Sprite URLs are <name>-<org>.sprites.app, so the org suffix
// is stripped when it is known; without it the label is returned as-is.
//
// It returns ok=false for anything that is not a *.sprites.app host, which is
// the same constraint the registry enforces at write time.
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
