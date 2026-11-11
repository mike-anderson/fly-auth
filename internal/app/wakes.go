package app

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strings"
	"text/template"
	"time"

	"fly-auth/internal/apikey"
	"fly-auth/internal/auth"
	"fly-auth/internal/registry"
	"fly-auth/internal/wakes"
	"fly-auth/internal/web"
)

// skillDir is where the installed gateway skill lives on a sprite, beside the
// key it authenticates with: the user skills folder of the Agent Skills
// standard, which Codex reads. Claude Code reads only claudeSkillDir, so the
// SKILL.md is written there too and points back here for the key.
const (
	skillDir       = "/home/sprite/.agents/skills/gateway"
	claudeSkillDir = "/home/sprite/.claude/skills/gateway"
)

// skillKeyLabel marks the key an install mints, so reinstalling replaces it.
const skillKeyLabel = "gateway skill"

//go:embed gateway_skill.md
var skillSource string

var skillTemplate = template.Must(template.New("skill").Parse(skillSource))

// gatewayURL is a route of the gateway's reserved /.gateway/ prefix on the
// sprite's own host, such as "wakes".
func (a *App) gatewayURL(sprite, route string) string {
	return "https://" + sprite + "." + a.cfg.SpriteDomain + "/.gateway/" + route
}

// errCommandWake refuses a command wake to a caller without console access:
// a command run on the sprite is a terminal by another name.
var errCommandWake = errors.New("command wakes need console access to this sprite")

// bookWake validates and stores a wake, then tells the scheduler.
func (a *App) bookWake(ctx context.Context, entry *registry.Sprite, email string, req wakes.Request) (*wakes.Wake, error) {
	if strings.TrimSpace(req.Command) != "" && !a.canConsole(entry, email) {
		return nil, errCommandWake
	}
	wake, err := wakes.New(entry.Name, email, req, time.Now())
	if err != nil {
		return nil, err
	}
	if err := a.wakes.Create(ctx, wake); err != nil {
		return nil, err
	}
	a.nudge()
	return wake, nil
}

// wakeErrorStatus maps a bookWake or delete failure to a status and a message
// safe to show.
func wakeErrorStatus(err error) (int, string) {
	var invalid *wakes.ValidationError
	switch {
	case errors.As(err, &invalid):
		return http.StatusBadRequest, invalid.Message
	case errors.Is(err, errCommandWake):
		return http.StatusForbidden, err.Error()
	case errors.Is(err, wakes.ErrLimit):
		return http.StatusConflict, "this sprite already holds 50 pending wakes"
	case errors.Is(err, wakes.ErrNotFound):
		return http.StatusNotFound, "wake not found"
	default:
		return http.StatusBadGateway, "unable to save wake"
	}
}

// wakesCaller authorizes the sprite-host wakes API: an API key or session of a
// user the sprite allows, or an admin. A cookie rides along on any request
// from a sibling sprite's page, so a cookie-authenticated write must come from
// this origin.
func (a *App) wakesCaller(w http.ResponseWriter, r *http.Request) (*auth.Session, *registry.Sprite, bool) {
	session, entry, ok := a.spriteHostCaller(w, r, false)
	if !ok {
		return nil, nil, false
	}
	byCookie := r.Header.Get(headerAPIKey) == ""
	if site := r.Header.Get("Sec-Fetch-Site"); byCookie && r.Method != http.MethodGet && site != "" && site != "same-origin" && site != "none" {
		writeError(w, http.StatusForbidden, "cross_site", "cross-site requests are not allowed")
		return nil, nil, false
	}
	if !a.canAccessSprite(entry, session.Email) {
		writeError(w, http.StatusForbidden, "forbidden", "user is not allowed to access this sprite")
		return nil, nil, false
	}
	return session, entry, true
}

func (a *App) apiWakesList(w http.ResponseWriter, r *http.Request) {
	_, entry, ok := a.wakesCaller(w, r)
	if !ok {
		return
	}
	list, err := a.wakes.List(r.Context(), entry.Name)
	if err != nil {
		a.logger.Error("list wakes", "sprite", entry.Name, "err", err)
		writeError(w, http.StatusBadGateway, "wakes_error", "unable to list wakes")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"wakes": list})
}

func (a *App) apiWakeCreate(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.wakesCaller(w, r)
	if !ok {
		return
	}
	// A JSON content type cannot be sent cross-origin without a preflight,
	// which this route never answers.
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type must be application/json")
		return
	}
	var req wakes.Request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "body must be {\"at\": RFC3339} or {\"cron\": \"m h dom mon dow\"}")
		return
	}
	wake, err := a.bookWake(r.Context(), entry, session.Email, req)
	if err != nil {
		status, message := wakeErrorStatus(err)
		if status == http.StatusBadGateway {
			a.logger.Error("create wake", "sprite", entry.Name, "err", err)
		}
		writeError(w, status, "invalid_wake", message)
		return
	}
	writeJSON(w, http.StatusCreated, wake)
}

func (a *App) apiWakeDelete(w http.ResponseWriter, r *http.Request) {
	_, entry, ok := a.wakesCaller(w, r)
	if !ok {
		return
	}
	if err := a.wakes.Delete(r.Context(), entry.Name, r.PathValue("id")); err != nil {
		status, message := wakeErrorStatus(err)
		writeError(w, status, "wake_error", message)
		return
	}
	a.nudge()
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) handleWakes(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.spriteAccess(w, r, true, "wakes")
	if !ok {
		return
	}
	a.renderWakes(w, r, session, entry, "")
}

func (a *App) renderWakes(w http.ResponseWriter, r *http.Request, session *auth.Session, entry *registry.Sprite, errMsg string) {
	list, err := a.wakes.List(r.Context(), entry.Name)
	if err != nil {
		a.logger.Error("list wakes", "sprite", entry.Name, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load wakes.")
		return
	}
	page := a.page(r, session, "Wakes — "+entry.Name)
	page.Crumbs = a.spriteTrail(r, session, entry, "wakes")
	status := http.StatusOK
	if errMsg != "" {
		page.Flash = &web.Flash{Kind: "error", Text: errMsg}
		status = http.StatusBadRequest
	}
	a.render(w, r, "wakes", status, &wakesView{
		Page:       page,
		Sprite:     entry,
		Wakes:      list,
		APIURL:     a.gatewayURL(entry.Name, "wakes"),
		CanCommand: a.canConsole(entry, session.Email),
	})
}

func (a *App) handleWakeCreate(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.spriteAccess(w, r, true, "wakes")
	if !ok || !a.checkCSRF(w, r) {
		return
	}
	req := wakes.Request{Label: r.PostFormValue("label")}
	if r.PostFormValue("action") == "command" {
		req.Command = r.PostFormValue("command")
	} else {
		req.Path = r.PostFormValue("path")
	}
	if r.PostFormValue("kind") == "cron" {
		req.Cron = r.PostFormValue("cron")
	} else if at, err := time.Parse(time.RFC3339, r.PostFormValue("at")); err == nil {
		req.At = &at
	}
	if _, err := a.bookWake(r.Context(), entry, session.Email, req); err != nil {
		status, message := wakeErrorStatus(err)
		if status == http.StatusBadGateway {
			a.logger.Error("create wake", "sprite", entry.Name, "err", err)
		}
		a.renderWakes(w, r, session, entry, message)
		return
	}
	http.Redirect(w, r, "/wakes/"+entry.Name+"?ok=booked", http.StatusSeeOther)
}

func (a *App) handleWakeDelete(w http.ResponseWriter, r *http.Request) {
	_, entry, ok := a.spriteAccess(w, r, true, "wakes")
	if !ok || !a.checkCSRF(w, r) {
		return
	}
	if err := a.wakes.Delete(r.Context(), entry.Name, r.PathValue("id")); err != nil && !errors.Is(err, wakes.ErrNotFound) {
		a.logger.Error("delete wake", "sprite", entry.Name, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to delete wake.")
		return
	}
	a.nudge()
	http.Redirect(w, r, "/wakes/"+entry.Name+"?ok=unbooked", http.StatusSeeOther)
}

// handleSkillInstall writes the gateway skill and a fresh API key for the caller
// into the sprite, then revokes the key any earlier install left. The key
// travels only gateway → Sprites API → sprite disk; the browser never sees it.
func (a *App) handleSkillInstall(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.spriteAccess(w, r, true, "files")
	if !ok || !a.checkCSRF(w, r) {
		return
	}
	ctx := r.Context()
	key, plaintext, err := apikey.Generate(entry.Name, session.Email, session.UserID, session.UserName, skillKeyLabel, nil)
	if err == nil {
		err = a.keys.Create(ctx, key)
	}
	if err != nil {
		a.logger.Error("gateway skill key", "sprite", entry.Name, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to create the skill's API key.")
		return
	}
	var skill bytes.Buffer
	_ = skillTemplate.Execute(&skill, map[string]string{"Sprite": entry.Name, "URL": a.gatewayURL(entry.Name, "wakes"), "Keys": a.gatewayURL(entry.Name, "keys"), "Dir": skillDir})
	header := "X-API-Key: " + plaintext + "\n"
	if err := a.writeSkill(ctx, a.spriteName(entry), skill.Bytes(), header); err != nil {
		a.logger.Error("gateway skill install", "sprite", entry.Name, "err", err)
		_ = a.keys.Delete(ctx, key.ID)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to write the skill to the sprite.")
		return
	}
	if old, err := a.keys.ListForUser(ctx, strings.ToLower(session.Email)); err == nil {
		for _, k := range old {
			if k.SpriteName == entry.Name && k.Label == skillKeyLabel && k.ID != key.ID {
				_ = a.keys.Delete(ctx, k.ID)
			}
		}
	}
	a.logger.Info("gateway skill installed", "sprite", entry.Name, "key_id", key.ID, "user", session.Email)
	http.Redirect(w, r, "/dashboard/sprites/"+entry.Name+"/edit?ok=installed", http.StatusSeeOther)
}

func (a *App) writeSkill(ctx context.Context, sprite string, skill []byte, header string) error {
	for _, dir := range []string{skillDir, claudeSkillDir} {
		if _, err := a.files.Write(ctx, sprite, dir+"/SKILL.md", bytes.NewReader(skill), int64(len(skill))); err != nil {
			return err
		}
	}
	// The API picks a new file's mode itself, so the key is restricted under a
	// temporary name and only then moved into place.
	keyPath := skillDir + "/api-key.header"
	tmpPath := keyPath + ".tmp"
	if _, err := a.files.Write(ctx, sprite, tmpPath, strings.NewReader(header), int64(len(header))); err != nil {
		return err
	}
	if err := a.files.Chmod(ctx, sprite, tmpPath, "600", false); err != nil {
		_ = a.files.Delete(ctx, sprite, tmpPath, false)
		return err
	}
	return a.files.Rename(ctx, sprite, tmpPath, keyPath)
}
