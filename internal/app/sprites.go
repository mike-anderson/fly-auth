package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"fly-auth/internal/auth"
	"fly-auth/internal/config"
	"fly-auth/internal/console"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
)

const statusTimeout = 2 * time.Second

func (a *App) handleDashboard(w http.ResponseWriter, r *http.Request) {
	session, err := a.requireSession(r)
	if err != nil {
		a.redirectToLogin(w, r)
		return
	}
	sprites, err := a.permittedSprites(r, session.Email)
	if err != nil {
		a.logger.Error("registry list failed", "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load sprites.")
		return
	}
	a.render(w, r, "dashboard", http.StatusOK, a.dashboard(r, session, sprites))
}

func (a *App) dashboard(r *http.Request, session *auth.Session, sprites []registry.Sprite) *dashboardView {
	statuses := a.statuses(r.Context(), sprites)
	rows := make([]spriteRow, 0, len(sprites))
	for _, entry := range sprites {
		rows = append(rows, spriteRow{
			Sprite:       entry,
			CanConsole:   a.canConsole(&entry, session.Email),
			CanFiles:     a.canFiles(&entry, session.Email),
			spriteStatus: statuses[entry.Name],
		})
	}
	return &dashboardView{
		Page:    a.page(r, session, "Sprites"),
		Sprites: rows,
		Domain:  a.cfg.SpriteDomain,
	}
}

// handleStatuses feeds the dashboard's status dots between page loads.
func (a *App) handleStatuses(w http.ResponseWriter, r *http.Request) {
	session, err := a.requireSession(r)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in required"})
		return
	}
	sprites, err := a.permittedSprites(r, session.Email)
	if err != nil {
		a.logger.Error("registry list failed", "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "unable to load sprites"})
		return
	}
	writeJSON(w, http.StatusOK, a.statuses(r.Context(), sprites))
}

// statuses maps each of sprites by name to its Sprites API status. It is best
// effort: the dashboard renders without dots rather than wait on a slow API.
func (a *App) statuses(ctx context.Context, sprites []registry.Sprite) map[string]spriteStatus {
	out := map[string]spriteStatus{}
	if a.console == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	byAPIName, err := a.console.Statuses(ctx)
	if err != nil {
		a.logger.Warn("sprite statuses failed", "err", err)
	}
	now := time.Now()
	for _, entry := range sprites {
		if status, ok := byAPIName[a.spriteName(&entry)]; ok {
			out[entry.Name] = spriteStatus{Status: status.Status, Active: a.activity.observe(entry.Name, status, now)}
		}
	}
	return out
}

// activity remembers when each sprite was last active, because the Sprites
// API clears its times once a sprite goes cold. It learns only while
// dashboards load or poll, and a gateway restart forgets it.
type activity struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// observe records what status says about when name was last active (now,
// while running; when it paused, while warm) and returns the latest time
// known, or nil.
func (t *activity) observe(name string, status console.SpriteStatus, now time.Time) *time.Time {
	var at *time.Time
	switch {
	case status.Status == "running":
		at = &now
	case status.LastWarmingAt != nil:
		at = status.LastWarmingAt
	default:
		at = status.LastRunningAt
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if at != nil && at.After(t.seen[name]) {
		t.seen[name] = *at
	}
	seen, ok := t.seen[name]
	if !ok {
		return nil
	}
	return &seen
}

func (a *App) handleAccount(w http.ResponseWriter, r *http.Request) {
	session, err := a.requireSession(r)
	if err != nil {
		a.redirectToLogin(w, r)
		return
	}
	page := a.page(r, session, "Account")
	// The Neon auth SDK is fetched from esm.sh and talks to the auth service.
	page.ScriptSrc = []string{"https://esm.sh"}
	page.ConnectSrc = []string{a.cfg.AuthBaseURL.Scheme + "://" + a.cfg.AuthBaseURL.Host}
	a.render(w, r, "account", http.StatusOK, &accountView{Page: page, Name: session.UserName})
}

func (a *App) handleSpriteNew(w http.ResponseWriter, r *http.Request) {
	session, ok := a.requireAdmin(w, r)
	if !ok {
		return
	}
	a.renderSpriteForm(w, r, session, &registry.Sprite{}, false, "")
}

func (a *App) handleSpriteEdit(w http.ResponseWriter, r *http.Request) {
	session, ok := a.requireAdmin(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	entry, err := a.registry.Get(r.Context(), name)
	if err != nil {
		if errors.Is(err, registry.ErrNotFound) {
			a.writeHTMLError(w, r, http.StatusNotFound, "Sprite not found.")
			return
		}
		a.logger.Error("registry get failed", "sprite", name, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to load sprite.")
		return
	}
	a.renderSpriteForm(w, r, session, entry, true, "")
}

func (a *App) handleSpriteCreate(w http.ResponseWriter, r *http.Request) {
	a.handleSpriteSave(w, r, false)
}
func (a *App) handleSpriteUpdate(w http.ResponseWriter, r *http.Request) {
	a.handleSpriteSave(w, r, true)
}

func (a *App) handleSpriteSave(w http.ResponseWriter, r *http.Request, editing bool) {
	session, ok := a.requireAdminPost(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		a.writeHTMLError(w, r, http.StatusBadRequest, "Unable to parse form.")
		return
	}
	name := strings.ToLower(strings.TrimSpace(r.PostFormValue("name")))
	if editing {
		name = r.PathValue("name")
	}
	entry := &registry.Sprite{
		Name:          name,
		UpstreamURL:   strings.TrimSpace(r.PostFormValue("upstream_url")),
		AllowedEmails: registry.NormalizeEmails(strings.Split(r.PostFormValue("allowed_emails"), ",")),
		ConsoleEmails: registry.NormalizeEmails(strings.Split(r.PostFormValue("console_emails"), ",")),
		FilesEmails:   registry.NormalizeEmails(strings.Split(r.PostFormValue("files_emails"), ",")),
	}
	if (entry.UpstreamURL == "" || strings.Contains(entry.UpstreamURL, "<name>")) && a.cfg.SpriteOrgID != "" {
		entry.UpstreamURL = fmt.Sprintf("https://%s-%s.sprites.app", entry.Name, a.cfg.SpriteOrgID)
	}
	if err := validateSprite(entry); err != nil {
		a.renderSpriteForm(w, r, session, entry, editing, err.Error())
		return
	}
	if err := a.registry.Upsert(r.Context(), entry); err != nil {
		a.logger.Error("registry upsert failed", "sprite", entry.Name, "err", err)
		a.renderSpriteForm(w, r, session, entry, editing, "unable to save sprite")
		return
	}
	http.Redirect(w, r, "/dashboard?ok=saved", http.StatusSeeOther)
}

func validateSprite(entry *registry.Sprite) error {
	if err := registry.ValidateName(entry.Name); err != nil {
		return err
	}
	if err := registry.ValidateUpstream(entry.UpstreamURL, config.IsSpriteUpstream); err != nil {
		return err
	}
	if len(entry.AllowedEmails) == 0 {
		return errors.New("at least one allowed email is required")
	}
	if err := registry.ValidateGrants("console", entry.ConsoleEmails, entry.AllowedEmails); err != nil {
		return err
	}
	return registry.ValidateGrants("file", entry.FilesEmails, entry.AllowedEmails)
}

// renderSpriteForm draws the add/edit form. A validation message re-renders the
// submitted values with a 400.
func (a *App) renderSpriteForm(w http.ResponseWriter, r *http.Request, session *auth.Session, entry *registry.Sprite, editing bool, errMsg string) {
	status := http.StatusOK
	if errMsg != "" {
		status = http.StatusBadRequest
	}
	// A new sprite has no name to switch over, so that form gets a plain crumb
	// rather than the two-step switcher every existing sprite's pages carry.
	title, crumbs := "Add sprite", []web.Crumb{{Label: "Add sprite", Icon: "plus"}}
	if editing && entry.Name != "" {
		title = "Edit sprite " + entry.Name
		crumbs = a.spriteTrail(r, session, entry, "edit")
	}
	page := a.page(r, session, title)
	page.Crumbs = crumbs
	if errMsg != "" {
		page.Flash = &web.Flash{Kind: "error", Text: errMsg}
	}
	a.render(w, r, "sprite_form", status, &spriteFormView{
		Page:        page,
		Sprite:      entry,
		Editing:     editing,
		OrgID:       a.cfg.SpriteOrgID,
		Suggestions: a.knownEmails(r),
	})
}

// knownEmails is the sorted union of every sprite's allowlist. It is best effort:
// a registry failure costs the form's suggestions, never the page.
func (a *App) knownEmails(r *http.Request) []string {
	sprites, err := a.registry.List(r.Context())
	if err != nil {
		a.logger.Error("registry list failed", "err", err)
		return nil
	}
	seen := map[string]struct{}{}
	emails := []string{}
	for _, entry := range sprites {
		for _, email := range entry.AllowedEmails {
			if _, ok := seen[email]; ok {
				continue
			}
			seen[email] = struct{}{}
			emails = append(emails, email)
		}
	}
	sort.Strings(emails)
	return emails
}

func (a *App) handleSpriteDelete(w http.ResponseWriter, r *http.Request) {
	_, ok := a.requireAdminPost(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if err := a.registry.Delete(r.Context(), name); err != nil && !errors.Is(err, registry.ErrNotFound) {
		a.logger.Error("registry delete failed", "sprite", name, "err", err)
		a.writeHTMLError(w, r, http.StatusBadGateway, "Unable to delete sprite.")
		return
	}
	// The sprite's wakes went with it, by cascade.
	a.nudge()
	http.Redirect(w, r, "/dashboard?ok=deleted", http.StatusSeeOther)
}
