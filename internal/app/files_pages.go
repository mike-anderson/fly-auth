package app

import (
	"net/http"
	"path"

	"fly-auth/internal/auth"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
)

// handleFilesEditor renders the text editor shell for one file. The content
// itself is fetched by the page from the read route, so a cold sprite still
// renders and shows its own error state.
func (a *App) handleFilesEditor(w http.ResponseWriter, r *http.Request) {
	session, entry, target, ok := a.filePageAccess(w, r)
	if !ok {
		return
	}
	view := &fileEditorView{Page: a.filePage(r, session, entry, "Edit — "+path.Base(target)), Sprite: entry, Path: target}
	// CodeMirror loads from esm.sh, resolved through the import map the editor
	// template renders: one URL per package, so every CM package shares one
	// @codemirror/state instance (see pages/editor/cm.js).
	view.ScriptSrc = []string{"https://esm.sh"}
	a.render(w, r, "editor", http.StatusOK, view)
}

// handleFilesPreview renders the viewer shell for one file; like the editor,
// the bytes come from the read route after the page loads.
func (a *App) handleFilesPreview(w http.ResponseWriter, r *http.Request) {
	session, entry, target, ok := a.filePageAccess(w, r)
	if !ok {
		return
	}
	view := &filePreviewView{Page: a.filePage(r, session, entry, "Preview — "+path.Base(target)), Sprite: entry, Path: target}
	a.render(w, r, "preview", http.StatusOK, view)
}

// filePageAccess runs the checks the per-file pages share: file access plus a
// valid ?path=. A missing or invalid path is not worth an error page — the
// explorer is where such a caller meant to be.
func (a *App) filePageAccess(w http.ResponseWriter, r *http.Request) (*auth.Session, *registry.Sprite, string, bool) {
	session, entry, ok := a.filesAccess(w, r, true)
	if !ok {
		return nil, nil, "", false
	}
	target, ok := filePath(r.URL.Query().Get("path"))
	if !ok {
		http.Redirect(w, r, "/files/"+r.PathValue("sprite"), http.StatusFound)
		return nil, nil, "", false
	}
	return session, entry, target, true
}

func (a *App) filePage(r *http.Request, session *auth.Session, entry *registry.Sprite, title string) web.Page {
	page := a.page(r, session, title)
	page.Crumbs = a.spriteTrail(r, session, entry, "files")
	return page
}
