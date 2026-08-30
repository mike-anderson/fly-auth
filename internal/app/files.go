package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"fly-auth/internal/auth"
	"fly-auth/internal/files"
	"fly-auth/internal/registry"
	"fly-auth/internal/web"
	"github.com/coder/websocket"
)

const (
	// defaultFilesPath is a sprite's home directory, where the explorer opens.
	defaultFilesPath = "/home/sprite"
	// maxPathBytes matches the kernel's PATH_MAX; a longer path can only be a
	// mistake or an attempt to bloat an upstream request.
	maxPathBytes = 4096
	// maxJSONBody bounds a mutation body. It leaves room for two paths at
	// maxPathBytes and the JSON around them, and nothing else is ever sent.
	maxJSONBody = 16 << 10
	// filesListError is shown on the page when the first listing fails.
	filesListError = "Unable to list files on this sprite. It may be waking up — reload to try again."
	// filesNotDirError is shown when the requested path is a file: the page
	// draws directories.
	filesNotDirError = "That path is a file, not a directory."
)

// maxUpload bounds one uploaded file. It is a variable so a test can shrink it.
var maxUpload int64 = 64 << 20

// modePattern accepts an octal file mode with or without its leading zero,
// since the API reports modes without one and accepts either.
var modePattern = regexp.MustCompile(`^0?[0-7]{3,4}$`)

// filePath validates and cleans a caller-supplied path. There is deliberately
// no jail: a file grant on a sprite is access to that sprite's whole
// filesystem, exactly like the console's shell, so the only rules are that the
// path is absolute and can travel in a query parameter.
func filePath(raw string) (string, bool) {
	if raw == "" || !strings.HasPrefix(raw, "/") {
		return "", false
	}
	if len(raw) > maxPathBytes || strings.ContainsRune(raw, 0) {
		return "", false
	}
	return path.Clean(raw), true
}

// handleFiles renders the explorer with the first directory listing embedded,
// so the table paints before its first fetch.
func (a *App) handleFiles(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.filesAccess(w, r, true)
	if !ok {
		return
	}
	// A ?path= that does not validate is not worth an error page; the home
	// directory is where the explorer opens anyway.
	dir, ok := filePath(r.URL.Query().Get("path"))
	if !ok {
		dir = defaultFilesPath
	}
	view := &filesView{Page: a.filesPage(r, session, entry), Sprite: entry, Path: dir}

	sprite := a.spriteName(entry)
	listing, err := a.files.List(r.Context(), sprite, dir)
	// Not every sprite has a home directory; the root always exists. Only the
	// default falls back — a path the caller chose keeps its own warning.
	var apiErr *files.Error
	if errors.As(err, &apiErr) && apiErr.IsNotFound() && dir == defaultFilesPath {
		dir = "/"
		view.Path = dir
		listing, err = a.files.List(r.Context(), sprite, dir)
	}
	switch {
	// A cold sprite can fail this call and be reachable a moment later, so the
	// page renders with the error rather than becoming one.
	case err != nil:
		a.logger.Warn("files list failed", "sprite", entry.Name, "path", dir, "err", err)
		view.Error = filesListError
	case listing.IsFile():
		view.Error = filesNotDirError
	default:
		sortEntries(listing.Entries)
		if encoded, err := json.Marshal(listing); err == nil {
			view.ListingJSON = string(encoded)
		}
	}
	a.render(w, r, "files", http.StatusOK, view)
}

func (a *App) filesPage(r *http.Request, session *auth.Session, entry *registry.Sprite) web.Page {
	page := a.page(r, session, "Files — "+entry.Name)
	page.Crumbs = []web.Crumb{
		{Label: "Sprites", Href: "/dashboard", Icon: "sprites"},
		a.spriteCrumb(session, entry),
		{Label: "Files", Icon: "files"},
	}
	return page
}

// handleFilesList answers one directory listing, sorted for display.
func (a *App) handleFilesList(w http.ResponseWriter, r *http.Request) {
	_, entry, ok := a.filesAccess(w, r, false)
	if !ok {
		return
	}
	target, ok := queryPath(w, r)
	if !ok {
		return
	}
	listing, err := a.files.List(r.Context(), a.spriteName(entry), target)
	if err != nil {
		a.filesError(w, "list", entry, target, err)
		return
	}
	// A file lists as itself, which the page would draw as a one-row
	// directory; it belongs on the read route instead.
	if listing.IsFile() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "that path is a file, not a directory"})
		return
	}
	sortEntries(listing.Entries)
	writeJSON(w, http.StatusOK, listing)
}

// queryPath reads the ?path= parameter every file route takes, answering 400
// when it is missing or not absolute.
func queryPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	target, ok := filePath(r.URL.Query().Get("path"))
	if !ok {
		badPath(w)
		return "", false
	}
	return target, true
}

// badPath answers the 400 every route shares for an unusable path.
func badPath(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "path must be absolute"})
}

// sortEntries puts directories first, then names in the order a person reads
// them, which is not the order the sprite's OS returns.
func sortEntries(entries []files.Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		left, right := entries[i], entries[j]
		if left.IsDir != right.IsDir {
			return left.IsDir
		}
		lower, rlower := strings.ToLower(left.Name), strings.ToLower(right.Name)
		if lower != rlower {
			return lower < rlower
		}
		return left.Name < right.Name
	})
}

// handleFilesRead streams a file to the browser. It is always an attachment:
// the bytes come from a sprite other people can write to, and rendering them
// inline on the gateway's own origin would be stored XSS against every session
// cookie this host holds.
func (a *App) handleFilesRead(w http.ResponseWriter, r *http.Request) {
	_, entry, ok := a.filesAccess(w, r, false)
	if !ok {
		return
	}
	target, ok := queryPath(w, r)
	if !ok {
		return
	}
	body, size, err := a.files.Read(r.Context(), a.spriteName(entry), target)
	if err != nil {
		a.filesError(w, "read", entry, target, err)
		return
	}
	defer body.Close()

	name := path.Base(target)
	header := w.Header()
	header.Set("Content-Disposition", contentDisposition(name))
	header.Set("Content-Type", contentType(name))
	if size >= 0 {
		header.Set("Content-Length", strconv.FormatInt(size, 10))
	}
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cache-Control", "no-store")
	// Belt and braces: a sandboxed document has an opaque origin even if a
	// browser is talked into rendering it.
	header.Set("Content-Security-Policy", "sandbox")
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, body); err != nil {
		a.logger.Warn("files read stream failed", "sprite", entry.Name, "err", err)
	}
}

// contentDisposition names the download twice: a quoted ASCII fallback for old
// clients and the RFC 5987 form every current browser prefers.
func contentDisposition(name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	if ascii == "" {
		ascii = "download"
	}
	return fmt.Sprintf("attachment; filename=%q; filename*=UTF-8''%s", ascii, url.PathEscape(name))
}

func contentType(name string) string {
	if typ := mime.TypeByExtension(path.Ext(name)); typ != "" {
		return typ
	}
	return "application/octet-stream"
}

// handleFilesWrite stores an uploaded file. The body is the file itself, so
// the CSRF token travels in a header.
func (a *App) handleFilesWrite(w http.ResponseWriter, r *http.Request) {
	_, entry, ok := a.filesAccess(w, r, false)
	if !ok {
		return
	}
	if !a.csrfValid(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid form token"})
		return
	}
	target, ok := queryPath(w, r)
	if !ok {
		return
	}
	// An announced length is refused before a byte of it is read; an
	// unannounced one is caught by the reader below.
	if r.ContentLength > maxUpload {
		filesTooLarge(w)
		return
	}
	body := http.MaxBytesReader(w, r.Body, maxUpload)
	result, err := a.files.Write(r.Context(), a.spriteName(entry), target, body, r.ContentLength)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		filesTooLarge(w)
	case err != nil:
		a.filesError(w, "write", entry, target, err)
	default:
		writeJSON(w, http.StatusOK, result)
	}
}

// filesTooLarge names the limit from maxUpload, so the message cannot drift
// from what is enforced.
func filesTooLarge(w http.ResponseWriter) {
	writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{
		"error": fmt.Sprintf("file is larger than %d MiB", maxUpload>>20),
	})
}

// filesMutation runs the checks every JSON mutation shares — access, CSRF and
// a bounded JSON body — and decodes the body into request. ok=false means the
// response is already written.
func (a *App) filesMutation(w http.ResponseWriter, r *http.Request, request any) (*registry.Sprite, bool) {
	_, entry, ok := a.filesAccess(w, r, false)
	if !ok {
		return nil, false
	}
	if !a.csrfValid(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid form token"})
		return nil, false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "valid JSON body is required"})
		return nil, false
	}
	return entry, true
}

// filesPaths validates each caller-supplied path in place, answering 400 on
// the first bad one.
func filesPaths(w http.ResponseWriter, targets ...*string) bool {
	for _, target := range targets {
		clean, ok := filePath(*target)
		if !ok {
			badPath(w)
			return false
		}
		*target = clean
	}
	return true
}

func (a *App) handleFilesMkdir(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Path string `json:"path"`
	}
	entry, ok := a.filesMutation(w, r, &request)
	if !ok || !filesPaths(w, &request.Path) {
		return
	}
	a.filesDone(w, "mkdir", entry, request.Path, a.files.Mkdir(r.Context(), a.spriteName(entry), request.Path))
}

func (a *App) handleFilesDelete(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Path      string `json:"path"`
		Recursive bool   `json:"recursive"`
	}
	entry, ok := a.filesMutation(w, r, &request)
	if !ok || !filesPaths(w, &request.Path) {
		return
	}
	a.filesDone(w, "delete", entry, request.Path, a.files.Delete(r.Context(), a.spriteName(entry), request.Path, request.Recursive))
}

func (a *App) handleFilesRename(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Source string `json:"source"`
		Dest   string `json:"dest"`
	}
	entry, ok := a.filesMutation(w, r, &request)
	if !ok || !filesPaths(w, &request.Source, &request.Dest) {
		return
	}
	a.filesDone(w, "rename", entry, request.Source, a.files.Rename(r.Context(), a.spriteName(entry), request.Source, request.Dest))
}

func (a *App) handleFilesCopy(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Source string `json:"source"`
		Dest   string `json:"dest"`
	}
	entry, ok := a.filesMutation(w, r, &request)
	if !ok || !filesPaths(w, &request.Source, &request.Dest) {
		return
	}
	a.filesDone(w, "copy", entry, request.Source, a.files.Copy(r.Context(), a.spriteName(entry), request.Source, request.Dest))
}

func (a *App) handleFilesChmod(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Path      string `json:"path"`
		Mode      string `json:"mode"`
		Recursive bool   `json:"recursive"`
	}
	entry, ok := a.filesMutation(w, r, &request)
	if !ok || !filesPaths(w, &request.Path) {
		return
	}
	if !modePattern.MatchString(request.Mode) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mode must be octal, e.g. 644"})
		return
	}
	a.filesDone(w, "chmod", entry, request.Path, a.files.Chmod(r.Context(), a.spriteName(entry), request.Path, request.Mode, request.Recursive))
}

// filesDone answers a mutation: {"ok":true}, or the mapped failure.
func (a *App) filesDone(w http.ResponseWriter, op string, entry *registry.Sprite, target string, err error) {
	if err != nil {
		a.filesError(w, op, entry, target, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// filesError answers a failed call. The upstream message can name paths and
// internals, so it is logged rather than returned; the browser gets a short
// generic one under "error", which is the only key the page reads.
func (a *App) filesError(w http.ResponseWriter, op string, entry *registry.Sprite, target string, err error) {
	a.logger.Warn("files "+op+" failed", "sprite", entry.Name, "path", target, "err", err)
	status, message := http.StatusBadGateway, "the sprite could not complete that request"
	var apiErr *files.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusNotFound:
			status, message = http.StatusNotFound, "that path does not exist"
		case http.StatusBadRequest:
			status, message = http.StatusBadRequest, "the sprite rejected that path"
		}
	}
	writeJSON(w, status, map[string]string{"error": message})
}

// handleFilesWatch relays the sprite's change events to the page, which uses
// them only as "something here changed". Every rejection happens before the
// upgrade.
func (a *App) handleFilesWatch(w http.ResponseWriter, r *http.Request) {
	session, entry, ok := a.filesAccess(w, r, false)
	if !ok {
		return
	}
	target, valid := filePath(r.URL.Query().Get("path"))
	if !valid {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	browser, ok := a.acceptWS(w, r, "files")
	if !ok {
		return
	}
	defer browser.CloseNow()

	// Not recursive: the page shows one directory at a time.
	watcher, err := a.files.Watch(r.Context(), a.spriteName(entry), target, false)
	if err != nil {
		a.logger.Warn("files watch failed", "sprite", entry.Name, "path", target, "err", err)
		_ = browser.Close(websocket.StatusInternalError, "watch failed")
		return
	}
	defer watcher.Close()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	// The page never sends anything; reading is only how a closed browser
	// becomes a cancelled context here.
	go func() {
		defer cancel()
		for {
			if _, _, err := browser.Read(ctx); err != nil {
				return
			}
		}
	}()

	a.logger.Info("files watch started", "sprite", entry.Name, "user", session.Email, "path", target)
	reason := relayFileEvents(ctx, browser, watcher, a.cfg.ConsoleIdleTimeout)
	a.logger.Info("files watch ended", "sprite", entry.Name, "user", session.Email, "path", target, "reason", reason)
}

// relayFileEvents forwards events until the browser goes, the subscription
// ends, or no change arrives for idleTimeout. The deadline is taken per event
// rather than once: the watch pings keep the sprite awake, so a forgotten tab
// has to let go eventually, but a tab in use never should. Event paths are
// metadata; file contents never travel here.
func relayFileEvents(ctx context.Context, browser *websocket.Conn, watcher files.Watcher, idleTimeout time.Duration) string {
	nextDeadline := func() (context.Context, context.CancelFunc) {
		if idleTimeout <= 0 {
			return ctx, func() {}
		}
		return context.WithTimeout(ctx, idleTimeout)
	}
	for {
		deadline, stop := nextDeadline()
		event, err := watcher.Next(deadline)
		idle := deadline.Err() != nil && ctx.Err() == nil
		stop()
		if err != nil {
			switch {
			case idle:
				_ = browser.Close(websocket.StatusNormalClosure, "idle")
				return "idle"
			case ctx.Err() != nil:
				return "browser_closed"
			default:
				_ = browser.Close(websocket.StatusInternalError, "upstream closed")
				return "upstream_closed"
			}
		}
		// The event travels in the API's own shape: the page reads it as
		// "something under this directory changed" and nothing more.
		frame, err := json.Marshal(event)
		if err != nil {
			continue
		}
		if err := browser.Write(ctx, websocket.MessageText, frame); err != nil {
			return "browser_closed"
		}
	}
}
