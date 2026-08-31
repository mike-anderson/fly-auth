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
	// maxMutationBody bounds a mutation body. It leaves room for two paths at
	// maxPathBytes and the JSON around them, and nothing else is ever sent.
	maxMutationBody = 16 << 10
	filesListError  = "Unable to list files on this sprite. It may be waking up — reload to try again."
	// The page draws directories, so a file path is a warning rather than a
	// listing.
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
	// A cold sprite recovers; the page renders with the error rather than
	// becoming one.
	case err != nil:
		a.logger.Warn("files list failed", "sprite", entry.Name, "path", dir, "err", err)
		view.Flash = &web.Flash{Kind: "warning", Text: filesListError}
	case listing.IsFile():
		view.Flash = &web.Flash{Kind: "warning", Text: filesNotDirError}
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
	page.Crumbs = a.spriteTrail(r, session, entry, "files")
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

const (
	pdfType  = "application/pdf"
	htmlType = "text/html; charset=utf-8"
	// sandboxCSP gives even a document a browser is talked into rendering an
	// opaque origin, so it can never touch this host's cookies or storage.
	sandboxCSP = "sandbox"
	// htmlCSP is what makes inline HTML survivable. sandbox without
	// allow-scripts and without allow-same-origin kills script and gives the
	// document an opaque origin; the header form is what matters, since it binds
	// even when someone opens the URL in a top-level tab, where an iframe's
	// sandbox attribute cannot reach. default-src 'none' then removes every
	// network fetch the document could make, so a stored file cannot beacon that
	// it was viewed or exfiltrate anything through a subresource URL. Only two
	// things are handed back, both inert and both needed for a stored page to
	// look like itself: inline <style> (external sheets stay blocked, and CSS
	// url() egress lands on img-src/font-src, which are data: only) and data:
	// images. base-uri, form-action and frame-ancestors are belt to sandbox's
	// braces — sandbox already forbids forms and top-level navigation, and
	// frame-ancestors keeps another origin from embedding this response.
	htmlCSP = sandboxCSP + "; default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"
)

// inlineTypes is the entire allowlist for ?inline=1, keyed by extension so the
// declared type is ours rather than whatever a sprite's filename talks the mime
// table into. Nothing else may ever render on this origin: .svg and .xhtml are
// scripting-capable document formats and stay attachments, SVG being previewed
// safely as an <img> instead.
var inlineTypes = map[string]string{
	".pdf":  pdfType,
	".html": htmlType,
	".htm":  htmlType,
}

// readPolicy decides how one file is served: attachment unless the caller asked
// for inline mode and the extension is on the allowlist. PDF is safe inline
// because nosniff plus a declared application/pdf type can only ever reach the
// browser's PDF viewer, which cannot script against this origin. HTML is the
// document type the attachment rule exists to stop, so it is inline only under
// htmlCSP and only for a same-origin frame load — a top-level navigation to
// attacker-authored markup sitting at a gateway URL is a phishing surface even
// with script dead, so it downloads instead. A request without fetch metadata
// falls to the attachment branch.
func readPolicy(r *http.Request, name string) (disposition, typ, csp string) {
	typ = contentType(name)
	if r.URL.Query().Get("inline") != "1" {
		return "attachment", typ, sandboxCSP
	}
	switch inline := inlineTypes[strings.ToLower(path.Ext(name))]; inline {
	case pdfType:
		return "inline", inline, sandboxCSP
	case htmlType:
		if r.Header.Get("Sec-Fetch-Dest") == "iframe" && r.Header.Get("Sec-Fetch-Site") == "same-origin" {
			return "inline", inline, htmlCSP
		}
	}
	return "attachment", typ, sandboxCSP
}

// handleFilesRead streams a file to the browser. It is an attachment unless
// readPolicy says otherwise: the bytes come from a sprite other people can
// write to, and rendering them inline on the gateway's own origin would be
// stored XSS against every session cookie this host holds.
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
	disposition, typ, csp := readPolicy(r, name)
	header := w.Header()
	header.Set("Content-Disposition", contentDisposition(disposition, name))
	header.Set("Content-Type", typ)
	if size >= 0 {
		header.Set("Content-Length", strconv.FormatInt(size, 10))
	}
	// nosniff is what pins the browser to the type above, so bytes can never be
	// re-read as a scripting-capable document the allowlist did not sanction.
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Content-Security-Policy", csp)
	if _, err := io.Copy(w, body); err != nil {
		a.logger.Warn("files read stream failed", "sprite", entry.Name, "err", err)
	}
}

// contentDisposition names the download twice: a quoted ASCII fallback for old
// clients and the RFC 5987 form every current browser prefers.
func contentDisposition(disposition, name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	if ascii == "" {
		ascii = "download"
	}
	return fmt.Sprintf("%s; filename=%q; filename*=UTF-8''%s", disposition, ascii, url.PathEscape(name))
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

// filesTooLarge names the limit from maxUpload.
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
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMutationBody)).Decode(request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "valid JSON body is required"})
		return nil, false
	}
	return entry, true
}

// filesPaths cleans each path in place and answers 400 on the first bad one.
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
	var request struct{ Path string }
	entry, ok := a.filesMutation(w, r, &request)
	if !ok || !filesPaths(w, &request.Path) {
		return
	}
	a.filesDone(w, "mkdir", entry, request.Path, a.files.Mkdir(r.Context(), a.spriteName(entry), request.Path))
}

func (a *App) handleFilesDelete(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Path      string
		Recursive bool
	}
	entry, ok := a.filesMutation(w, r, &request)
	if !ok || !filesPaths(w, &request.Path) {
		return
	}
	a.filesDone(w, "delete", entry, request.Path, a.files.Delete(r.Context(), a.spriteName(entry), request.Path, request.Recursive))
}

// handleFilesMove serves the two-path mutations, which differ only in the
// client call they make.
func (a *App) handleFilesMove(w http.ResponseWriter, r *http.Request, op string, move func(ctx context.Context, sprite, source, dest string) error) {
	var request struct {
		Source string
		Dest   string
	}
	entry, ok := a.filesMutation(w, r, &request)
	if !ok || !filesPaths(w, &request.Source, &request.Dest) {
		return
	}
	a.filesDone(w, op, entry, request.Source, move(r.Context(), a.spriteName(entry), request.Source, request.Dest))
}

func (a *App) handleFilesChmod(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Path      string
		Mode      string
		Recursive bool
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
	// The watch shares the console's idle budget: both are a browser holding a
	// sprite awake.
	reason := relayFileEvents(ctx, browser, watcher, a.cfg.ConsoleIdleTimeout)
	a.logger.Info("files watch ended", "sprite", entry.Name, "user", session.Email, "path", target, "reason", reason)
}

// relayFileEvents forwards events until the browser goes, the subscription
// ends, or no change arrives for idleTimeout. The deadline is taken per event
// rather than once: the watch pings keep the sprite awake, so a forgotten tab
// has to let go eventually, but a tab in use never should. Event paths are
// metadata; file contents never travel here.
func relayFileEvents(ctx context.Context, browser *websocket.Conn, watcher files.Watcher, idleTimeout time.Duration) string {
	for {
		deadline, stop := ctx, func() {}
		if idleTimeout > 0 {
			deadline, stop = context.WithTimeout(ctx, idleTimeout)
		}
		event, err := watcher.Next(deadline)
		// Read before stop(): a cancelled per-event deadline with a live ctx is
		// the only way to tell idleness from a closed browser.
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
		frame, err := json.Marshal(event)
		if err != nil {
			continue
		}
		if err := browser.Write(ctx, websocket.MessageText, frame); err != nil {
			return "browser_closed"
		}
	}
}
