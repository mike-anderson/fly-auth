package config

import (
	"net/url"
	"testing"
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
