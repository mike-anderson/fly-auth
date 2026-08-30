package app

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
)

func (a *App) handleAPIKeys(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.keysAccess(w, r)
	if !ok {
		return
	}
	a.renderAPIKeys(w, r, session, entry, "", "")
}

// apiKeys assembles the page's view: the caller's own keys for this one sprite.
// newKey is the one-time plaintext shown right after creation; it is never
// persisted or re-derivable.
func (a *App) apiKeys(r *http.Request, session *auth.Session, entry *registry.Sprite, newKey, errMsg string) (*apiKeysView, error) {
	all, err := a.keys.ListForUser(r.Context(), strings.ToLower(session.Email))
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	keys := []apikey.Key{}
	for _, key := range all {
		if key.SpriteName == entry.Name {
			keys = append(keys, key)
		}
	}
	page := a.keysPage(r, session, entry)
	if errMsg != "" {
		page.Flash = &web.Flash{Kind: "error", Text: errMsg}
	}
	return &apiKeysView{
		Page:   page,
		Sprite: entry,
		Keys:   keys,
		NewKey: newKey,
	}, nil
}

func (a *App) keysPage(r *http.Request, session *auth.Session, entry *registry.Sprite) web.Page {
	page := a.page(r, session, "API keys — "+entry.Name)
	page.Crumbs = []web.Crumb{
		{Label: "Sprites", Href: "/dashboard", Icon: "sprites"},
		a.spriteCrumb(session, entry),
		{Label: "API keys", Icon: "key"},
	}
	return page
}

func (a *App) renderAPIKeys(w http.ResponseWriter, r *http.Request, session *auth.Session, entry *registry.Sprite, newKey, errMsg string) {
	view, err := a.apiKeys(r, session, entry, newKey, errMsg)
	if err != nil {
		a.logger.Error("load api keys page", "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load API keys.")
		return
	}
	status := http.StatusOK
	if errMsg != "" {
		status = http.StatusBadRequest
	}
	a.render(w, r, "api_keys", status, view)
}

func (a *App) handleAPIKeyCreate(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.keysAccess(w, r)
	if !ok || !a.checkCSRF(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		a.writeHTMLError(w, r, http.StatusBadRequest, "Unable to parse form.")
		return
	}

	expiresAt, err := parseExpiry(r.PostFormValue("expires_in_days"))
	if err != nil {
		a.renderAPIKeys(w, r, session, entry, "", err.Error())
		return
	}
	label := strings.TrimSpace(r.PostFormValue("label"))
	if len(label) > 100 {
		label = label[:100]
	}
	key, plaintext, err := apikey.Generate(entry.Name, session.Email, session.UserID, session.UserName, label, expiresAt)
	if err != nil {
		a.logger.Error("api key generation failed", "err", err)
		a.renderAPIKeys(w, r, session, entry, "", "unable to create key")
		return
	}
	if err := a.keys.Create(r.Context(), key); err != nil {
		a.logger.Error("api key create failed", "key_id", key.ID, "err", err)
		a.renderAPIKeys(w, r, session, entry, "", "unable to create key")
		return
	}
	a.logger.Info("api key created", "key_id", key.ID, "sprite", entry.Name, "user", session.Email)
	// Not a redirect: this render is the only moment the secret exists.
	a.renderAPIKeys(w, r, session, entry, plaintext, "")
}

func parseExpiry(value string) (*time.Time, error) {
	days, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || days < 0 || days > 3650 {
		return nil, errors.New("invalid expiry")
	}
	if days == 0 {
		return nil, nil
	}
	expiry := time.Now().AddDate(0, 0, days)
	return &expiry, nil
}

func (a *App) handleAPIKeyRevoke(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.keysAccess(w, r)
	if !ok || !a.checkCSRF(w, r) {
		return
	}
	id := r.PathValue("id")
	key, err := a.keys.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, apikey.ErrNotFound) {
			a.writeHTMLError(w, r, http.StatusNotFound, "API key not found.")
			return
		}
		a.logger.Error("api key lookup failed", "key_id", id, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load API key.")
		return
	}
	// Report someone else's key as missing so ids are not enumerable.
	if !strings.EqualFold(key.UserEmail, session.Email) && !a.isAdmin(session.Email) {
		a.writeHTMLError(w, r, http.StatusNotFound, "API key not found.")
		return
	}
	if err := a.keys.Delete(r.Context(), id); err != nil && !errors.Is(err, apikey.ErrNotFound) {
		a.logger.Error("api key delete failed", "key_id", id, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to revoke API key.")
		return
	}
	a.logger.Info("api key revoked", "key_id", id, "by", session.Email)
	http.Redirect(w, r, "/keys/"+entry.Name+"?ok=revoked", http.StatusSeeOther)
}
