package app

import (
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
