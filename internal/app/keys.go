package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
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
	page.Crumbs = a.spriteTrail(r, session, entry, "keys")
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

// maxMintedKeys caps the live keys one user holds on one sprite, so a buggy
// or hostile page script cannot mint without bound.
const maxMintedKeys = 10

// apiKeyMint lets a signed-in browser on a sprite's own origin, such as an
// installed PWA, mint a key for that sprite. It takes the session cookie only,
// so a key can never mint another key.
func (a *App) apiKeyMint(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(headerAPIKey) != "" {
		writeError(w, http.StatusForbidden, "session_required", "keys are minted with a session, not an API key")
		return
	}
	session, entry, ok := a.wakesCaller(w, r)
	if !ok {
		return
	}
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json")
		return
	}
	req := struct {
		Label       string `json:"label"`
		ExpiresDays int    `json:"expires_days"`
	}{ExpiresDays: 365}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); (err != nil && !errors.Is(err, io.EOF)) || req.ExpiresDays < 1 || req.ExpiresDays > 3650 {
		writeError(w, http.StatusBadRequest, "invalid_request", `body must be {"label": "...", "expires_days": 1-3650}`)
		return
	}
	label := strings.TrimSpace(req.Label)
	if len(label) > 100 {
		label = label[:100]
	}
	expiresAt := time.Now().AddDate(0, 0, req.ExpiresDays)
	held, err := a.keys.ListForUser(r.Context(), strings.ToLower(session.Email))
	if err != nil {
		a.logger.Error("api key mint list", "sprite", entry.Name, "err", err)
		writeError(w, http.StatusBadGateway, "keys_error", "unable to create key")
		return
	}
	live := 0
	for _, k := range held {
		if k.SpriteName == entry.Name && !k.Expired(time.Now()) {
			live++
		}
	}
	if live >= maxMintedKeys {
		writeError(w, http.StatusConflict, "key_limit", fmt.Sprintf("you already hold %d keys for this sprite; revoke one at /keys/%s", maxMintedKeys, entry.Name))
		return
	}
	key, plaintext, err := apikey.Generate(entry.Name, session.Email, session.UserID, session.UserName, label, &expiresAt)
	if err == nil {
		err = a.keys.Create(r.Context(), key)
	}
	if err != nil {
		a.logger.Error("api key mint failed", "sprite", entry.Name, "err", err)
		writeError(w, http.StatusBadGateway, "keys_error", "unable to create key")
		return
	}
	a.logger.Info("api key created", "key_id", key.ID, "sprite", entry.Name, "user", session.Email)
	writeJSON(w, http.StatusCreated, map[string]any{"key": plaintext, "id": key.ID, "label": key.Label, "expires_at": key.ExpiresAt})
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
