package proxy

import "net/http"

// StripSpoofableIdentityHeaders removes inbound headers the gateway owns, so
// clients cannot spoof trusted identity or authorization signals upstream.
func StripSpoofableIdentityHeaders(header http.Header, protected []string) {
	for _, key := range protected {
		header.Del(key)
	}
}
