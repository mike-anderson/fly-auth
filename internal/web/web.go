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

// NavItem is one entry in the sidebar menu. Icon selects the glyph the nav
// partials draw: "apps", "key" or "user", defaulting to "apps".
type NavItem struct {
	Label     string
	Path      string
	Icon      string
	AdminOnly bool
	Active    bool
}

// Crumb is one step in a page's breadcrumb trail. Tile, when set, draws a
// lettered app tile instead of Icon's glyph ("apps", "console", "key",
// "user"), and an empty Href renders the crumb as plain text.
type Crumb struct {
	Label string
	Href  string
	Icon  string
	Tile  string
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
	Current string
	Email   string
	IsAdmin bool
	CSRF    string
	Flash   *Flash
	Nav     []NavItem // filled in by Render from Views.Nav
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

// finish filters the nav for the caller and marks the active entry. The
// longest matching path wins, so /account/keys does not also light up
// /account.
func (p *Page) finish(items []NavItem) {
	nav := make([]NavItem, 0, len(items))
	active, activeLen := -1, -1
	for _, item := range items {
		if item.AdminOnly && !p.IsAdmin {
			continue
		}
		if (p.Current == item.Path || strings.HasPrefix(p.Current, item.Path+"/")) && len(item.Path) > activeLen {
			active, activeLen = len(nav), len(item.Path)
		}
		item.Active = false
		nav = append(nav, item)
	}
	if active >= 0 {
		nav[active].Active = true
	}
	p.Nav = nav
}

// CSP builds a Content-Security-Policy from complete script and connect
// origin lists ("'self'" included).
func CSP(scriptSrc, connectSrc []string) string {
	return strings.Join([]string{
		"default-src 'self'",
		"script-src " + strings.Join(scriptSrc, " "),
		"style-src 'self' https://fonts.googleapis.com",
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

// Views holds one parsed template set per page, plus the standalone auth page.
type Views struct {
	// Nav is the site-wide menu registry, set by the app package.
	Nav []NavItem

	pages map[string]*template.Template
	auth  *template.Template
}

var funcs = template.FuncMap{
	"join": strings.Join,
	// mod cycles per-row tile hues; the tree-shaken CSS forbids building class
	// names from parts.
	"mod": func(a, b int) int {
		if b == 0 {
			return 0
		}
		return a % b
	},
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

// Load parses templates/layout.html plus templates/partials/*.html into a base
// set, then clones it once per templates/pages/*.html. A page's name is its
// filename without the extension, and every page must define "content".
func Load(fsys fs.FS) (*Views, error) {
	patterns := []string{"templates/layout.html"}
	partials, err := fs.Glob(fsys, "templates/partials/*.html")
	if err != nil {
		return nil, fmt.Errorf("glob partials: %w", err)
	}
	patterns = append(patterns, partials...)

	base, err := template.New("layout").Funcs(funcs).ParseFS(fsys, patterns...)
	if err != nil {
		return nil, fmt.Errorf("parse layout: %w", err)
	}
	if base.Lookup("layout") == nil {
		return nil, errors.New(`templates/layout.html must define "layout"`)
	}

	files, err := fs.Glob(fsys, "templates/pages/*.html")
	if err != nil {
		return nil, fmt.Errorf("glob pages: %w", err)
	}
	if len(files) == 0 {
		return nil, errors.New("no page templates found under templates/pages")
	}
	views := &Views{pages: make(map[string]*template.Template, len(files))}
	for _, file := range files {
		name := strings.TrimSuffix(pathBase(file), ".html")
		// Check the page file on its own: the layout's {{block "content"}}
		// would otherwise mask a page that never overrides it.
		probe, err := template.New(name).Funcs(funcs).ParseFS(fsys, file)
		if err != nil {
			return nil, fmt.Errorf("parse page %s: %w", name, err)
		}
		if probe.Lookup("content") == nil {
			return nil, fmt.Errorf(`page %s does not define "content"`, name)
		}
		set, err := base.Clone()
		if err != nil {
			return nil, fmt.Errorf("clone base for %s: %w", name, err)
		}
		if set, err = set.ParseFS(fsys, file); err != nil {
			return nil, fmt.Errorf("parse page %s: %w", name, err)
		}
		views.pages[name] = set
	}

	auth, err := template.New("auth.html").Funcs(funcs).ParseFS(fsys, append([]string{"templates/auth.html"}, partials...)...)
	if err != nil {
		return nil, fmt.Errorf("parse auth page: %w", err)
	}
	views.auth = auth
	return views, nil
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

// Auth returns the standalone login template, which has its own layout and
// shares nothing with the admin pages.
func (v *Views) Auth() *template.Template { return v.auth }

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
	p.finish(v.Nav)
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

func pathBase(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}
