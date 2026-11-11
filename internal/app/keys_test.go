package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"fly-auth/internal/apikey"
	"fly-auth/internal/registry"
)

func TestAPIKeyCreateRejectsSpriteWithoutGrant(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "someone-else@example.com")
	keys := apikey.NewMemStore()
	server := newServer(cfg, store, keys)

	cookie := sessionCookie(t, cfg, "outsider@example.com")
	rec := postForm(t, server, cfg, cookie, "/keys/igor", url.Values{"expires_in_days": {"90"}})

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
	if got := countKeys(t, keys, "outsider@example.com"); got != 0 {
		t.Fatalf("expected no key to be created, got %d", got)
	}
}

func TestAPIKeyRevokeRejectsAnotherUsersKey(t *testing.T) {
	cfg := baseConfig(t)
	store := registry.NewMemStore()
	registerSprite(t, store, "igor", "https://igor-org.sprites.app", "owner@example.com", "other@example.com")
	keys := apikey.NewMemStore()
	id, _ := issueKey(t, keys, "igor", "owner@example.com")
	server := newServer(cfg, store, keys)

	rec := postForm(t, server, cfg, sessionCookie(t, cfg, "other@example.com"), "/keys/igor/"+id+"/revoke", url.Values{})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for another user's key, got %d", rec.Code)
	}
	if countKeys(t, keys, "owner@example.com") != 1 {
		t.Fatal("key was revoked by a non-owner")
	}
}

func TestGatewayKeyMint(t *testing.T) {
	h, do := newWakesHarness(t)
	cfg := baseConfig(t)
	cookie := func(email, site string) func(*http.Request) {
		return func(r *http.Request) {
			r.AddCookie(sessionCookie(t, cfg, email))
			if site != "" {
				r.Header.Set("Sec-Fetch-Site", site)
			}
		}
	}
	body := `{"label": "Fitness PWA"}`

	rec := do("POST", hostA, "/.gateway/keys", body, cookie("owner-a@example.com", "same-origin"))
	var minted struct {
		Key, ID, Label string
		ExpiresAt      string `json:"expires_at"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &minted)
	if rec.Code != http.StatusCreated || minted.Label != "Fitness PWA" || minted.ExpiresAt == "" {
		t.Fatalf("mint = %d %s", rec.Code, rec.Body)
	}
	if rec := do("GET", hostA, "/.gateway/wakes", "", withKey(minted.Key)); rec.Code != http.StatusOK {
		t.Fatalf("minted key on its sprite = %d", rec.Code)
	}
	if key, _ := h.keys.Get(context.Background(), minted.ID); key == nil || key.SpriteName != "a" {
		t.Fatalf("stored key = %+v", key)
	}

	for name, c := range map[string]struct {
		mod  func(*http.Request)
		want int
	}{
		"api key":     {withKey(h.keyA), http.StatusForbidden},
		"cross-site":  {cookie("owner-a@example.com", "same-site"), http.StatusForbidden},
		"not allowed": {cookie("owner-b@example.com", ""), http.StatusForbidden},
		"no session":  {nil, http.StatusUnauthorized},
	} {
		rec := do("POST", hostA, "/.gateway/keys", body, c.mod)
		if rec.Code != c.want || rec.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s = %d %q, want JSON %d", name, rec.Code, rec.Header().Get("Content-Type"), c.want)
		}
	}

	// An empty body takes the defaults. owner-a holds the harness key and the
	// one above, so eight more reach the cap and the next is refused.
	emptyJSON := func(r *http.Request) {
		cookie("owner-a@example.com", "same-origin")(r)
		r.Header.Set("Content-Type", "application/json")
	}
	for i := range maxMintedKeys - 2 {
		if rec := do("POST", hostA, "/.gateway/keys", "", emptyJSON); rec.Code != http.StatusCreated {
			t.Fatalf("mint %d = %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := do("POST", hostA, "/.gateway/keys", "", emptyJSON); rec.Code != http.StatusConflict {
		t.Fatalf("mint past the cap = %d, want 409", rec.Code)
	}
}
