// Package web renders the gateway's HTML pages and serves its embedded static
// assets.
package web

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"sort"
	"strings"
	"unicode"
)

//go:embed templates static
var Assets embed.FS

// Static is the embedded asset tree rooted at static/.
var Static fs.FS = mustSub(Assets, "static")

// PageModules is the embedded tree rooted at templates/pages/, from which a
// page folder's .js modules are served (see IsPageModule).
var PageModules fs.FS = mustSub(Assets, "templates/pages")

// IsPageModule reports whether name is a path PageModules may serve: exactly
// <page>/<file>.js, so a folder's templates are never handed to a browser.
func IsPageModule(name string) bool {
	dir, file, ok := strings.Cut(name, "/")
	return ok && dir != "" && !strings.Contains(file, "/") && strings.HasSuffix(file, ".js") && len(file) > 3
}

// Crumb is one step in a page's breadcrumb trail, and also one entry inside a
// step's menu. Tile, when set, draws a lettered sprite tile instead of Icon's
// glyph ("console", "files", "key", "edit").
//
// A step with Options is a switcher, drawn as a megamenu over the places that
// step could go instead; a step without them is plain text. Href belongs to the
// options, which are links — a step is never one, since it stands for the page
// you are already on.
type Crumb struct {
	Label   string
	Href    string
	Icon    string
	Tile    string
	Options []Crumb

	// Current marks the option the viewer is already on; Locked one they may
	// reach on some other sprite but not in this combination, which still
	// navigates and lands on the permission-denied page.
	Current bool
	Locked  bool
}

// Flash is a one-shot banner. Kind is one of "success", "error", "info",
// "warning".
type Flash struct {
	Kind string
	Text string
}

// Page carries everything the layout needs; every view embeds it.
type Page struct {
	Title   string
	Email   string
	IsAdmin bool
	CSRF    string
	Flash   *Flash
	Crumbs  []Crumb

	// ScriptSrc and ConnectSrc add page-specific origins to the CSP.
	ScriptSrc  []string
	ConnectSrc []string
	// Nonce is set per response; an inline <script nonce="{{.Nonce}}"> is the
	// only inline script the CSP allows.
	Nonce string
}

// View is anything the renderer can execute; embedding Page satisfies it.
type View interface {
	base() *Page
}

func (p *Page) base() *Page { return p }

// Initial is the uppercase first letter or digit of the signed-in email, or
// "?" when it has none.
func (p *Page) Initial() string {
	for _, r := range p.Email {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return strings.ToUpper(string(r))
		}
	}
	return "?"
}

// CSP builds a Content-Security-Policy from complete script, style and connect
// origin lists ("'self'" included).
func CSP(scriptSrc, styleSrc, connectSrc []string) string {
	return strings.Join([]string{
		"default-src 'self'",
		"script-src " + strings.Join(scriptSrc, " "),
		"style-src " + strings.Join(styleSrc, " "),
		"img-src 'self' data:",
		"font-src 'self' https://fonts.gstatic.com",
		"connect-src " + strings.Join(connectSrc, " "),
		"frame-ancestors 'none'",
		"base-uri 'self'",
		"form-action 'self'",
	}, "; ")
}

func (p *Page) csp() string {
	return CSP(
		append(append([]string{"'self'", "https://cdn.jsdelivr.net"}, p.ScriptSrc...), NonceSource(p.Nonce)),
		// The style nonce is for libraries that inject their styles as <style>
		// elements at runtime (CodeMirror's cspNonce facet); 'self' still covers
		// app.css.
		[]string{"'self'", "https://fonts.googleapis.com", NonceSource(p.Nonce)},
		append([]string{"'self'"}, p.ConnectSrc...),
	)
}

// Nonce returns a fresh CSP nonce for one response.
func Nonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(b[:])
}

// NonceSource formats a nonce as a CSP script-src entry.
func NonceSource(nonce string) string { return "'nonce-" + nonce + "'" }

// Views holds one parsed template set per page, and one per standalone auth
// page.
type Views struct {
	pages map[string]*template.Template
	auth  map[string]*template.Template
}

var funcs = template.FuncMap{
	"join": strings.Join,
	// dict builds a map from alternating key/value arguments, so a partial can
	// take more than the single value a pipeline carries.
	"dict": func(pairs ...any) (map[string]any, error) {
		if len(pairs)%2 != 0 {
			return nil, errors.New("dict requires an even number of arguments")
		}
		out := make(map[string]any, len(pairs)/2)
		for i := 0; i < len(pairs); i += 2 {
			key, ok := pairs[i].(string)
			if !ok {
				return nil, fmt.Errorf("dict key %d is not a string", i/2)
			}
			out[key] = pairs[i+1]
		}
		return out, nil
	},
}

// Load parses the two page trees.
//
// Admin pages clone templates/layout.html plus templates/partials/*.html once
// per page under templates/pages/, and every page defines "content". A page is
// either a single file, pages/<name>.html, or a folder, pages/<name>/, whose
// .html files all parse into that page's set: one of them defines "content"
// and the rest are partials visible only to that page.
//
// The standalone auth pages mirror that tree under templates/auth/:
// auth/layout.html (which defines "auth") plus the partials, cloned once per
// page under auth/pages/, each defining "card".
func Load(fsys fs.FS) (*Views, error) {
	partials, err := fs.Glob(fsys, "templates/partials/*.html")
	if err != nil {
		return nil, fmt.Errorf("glob partials: %w", err)
	}

	pages, err := loadPages(fsys, "templates/layout.html", "layout", partials, "templates/pages", "content")
	if err != nil {
		return nil, err
	}
	auth, err := loadPages(fsys, "templates/auth/layout.html", "auth", partials, "templates/auth/pages", "card")
	if err != nil {
		return nil, err
	}
	return &Views{pages: pages, auth: auth}, nil
}

// loadPages parses shell (which must define root) and the partials into a base
// set, then clones it once per page under dir. Every page must define slot
// exactly once across its files.
func loadPages(fsys fs.FS, shell, root string, partials []string, dir, slot string) (map[string]*template.Template, error) {
	base, err := template.New(root).Funcs(funcs).ParseFS(fsys, append([]string{shell}, partials...)...)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", shell, err)
	}
	if base.Lookup(root) == nil {
		return nil, fmt.Errorf("%s must define %q", shell, root)
	}

	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	pages := make(map[string]*template.Template, len(entries))
	for _, entry := range entries {
		var name string
		var files []string
		switch {
		case entry.IsDir():
			name = entry.Name()
			if files, err = fs.Glob(fsys, dir+"/"+name+"/*.html"); err != nil {
				return nil, fmt.Errorf("glob page %s: %w", name, err)
			}
			if len(files) == 0 {
				return nil, fmt.Errorf("page folder %s has no templates", name)
			}
		case strings.HasSuffix(entry.Name(), ".html"):
			name = strings.TrimSuffix(entry.Name(), ".html")
			files = []string{dir + "/" + entry.Name()}
		default:
			continue
		}
		if _, dup := pages[name]; dup {
			return nil, fmt.Errorf("page %s is both a file and a folder", name)
		}

		// Probe each file on its own: the shell's {{block}} would otherwise
		// mask a page that never overrides the slot, and a folder with two
		// definitions would silently keep the last one parsed.
		defined := 0
		for _, file := range files {
			probe, err := template.New(name).Funcs(funcs).ParseFS(fsys, file)
			if err != nil {
				return nil, fmt.Errorf("parse page %s: %w", name, err)
			}
			if probe.Lookup(slot) != nil {
				defined++
			}
		}
		if defined != 1 {
			return nil, fmt.Errorf("page %s must define %q exactly once, found %d", name, slot, defined)
		}

		set, err := base.Clone()
		if err != nil {
			return nil, fmt.Errorf("clone base for %s: %w", name, err)
		}
		if set, err = set.ParseFS(fsys, files...); err != nil {
			return nil, fmt.Errorf("parse page %s: %w", name, err)
		}
		pages[name] = set
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("no pages found under %s", dir)
	}
	return pages, nil
}

// Names returns the page names, sorted.
func (v *Views) Names() []string {
	names := make([]string, 0, len(v.pages))
	for name := range v.pages {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Auth returns a standalone auth page's template set; execute its "auth"
// root. It shares the partials with the admin pages and nothing else.
func (v *Views) Auth(name string) (*template.Template, error) {
	set, ok := v.auth[name]
	if !ok {
		return nil, fmt.Errorf("unknown auth page %q", name)
	}
	return set, nil
}

// Render writes a full page. It buffers the rendered template so a template
// error never leaves a half-written response.
func (v *Views) Render(w http.ResponseWriter, r *http.Request, page string, status int, data View) error {
	return v.execute(w, r, page, status, data)
}

func (v *Views) execute(w http.ResponseWriter, _ *http.Request, page string, status int, data View) error {
	set, ok := v.pages[page]
	if !ok {
		return fmt.Errorf("unknown page %q", page)
	}
	p := data.base()
	p.Nonce = Nonce()

	var buf bytes.Buffer
	if err := set.ExecuteTemplate(&buf, "layout", data); err != nil {
		return fmt.Errorf("execute %s: %w", page, err)
	}

	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Content-Security-Policy", p.csp())
	w.WriteHeader(status)
	_, err := w.Write(buf.Bytes())
	return err
}

func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}
