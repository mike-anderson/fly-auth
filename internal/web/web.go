// Package web owns every byte of HTML, CSS, and browser JavaScript the
// gateway serves. Templates and static assets are embedded in the binary, so
// the only build step remains Go compilation.
package web

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"
)

//go:embed templates static
var Assets embed.FS

// Static is the embedded asset tree rooted at static/, ready for
// http.FileServerFS.
var Static fs.FS = mustSub(Assets, "static")

// NavItem is one entry in the sidebar menu. Active is computed per request.
// Icon names the glyph and the tile hue the nav partials render: "apps"
// (purple grid), "key" (pink) or "user" (teal). An unknown or empty Icon
// falls back to "apps".
type NavItem struct {
	Label     string
	Path      string
	Icon      string
	AdminOnly bool
	Active    bool
}

// Crumb is one step in a page's breadcrumb trail, rendered by the
// "breadcrumbs" partial. Exactly one glyph is drawn per crumb: Tile, when
// set, draws the dashboard's lettered app tile (pass the app's initial);
// otherwise Icon names the glyph the way NavItem.Icon does ("apps",
// "console", "key", "user"). An empty Href makes the crumb plain text, which
// is what the last (current) crumb wants.
type Crumb struct {
	Label string
	Href  string
	Icon  string
	Tile  string
	// Title is the crumb's tooltip, for detail that would otherwise need its
	// own line on the page.
	Title string
}

// Flash is a one-shot banner rendered above the page content. Kind is one of
// "success", "error", "info", "warning".
type Flash struct {
	Kind string
	Text string
}

// Page carries everything the layout needs. Every view embeds it.
type Page struct {
	Title   string
	Current string // nav key for the current request, e.g. "/dashboard"
	Email   string
	IsAdmin bool
	CSRF    string
	Flash   *Flash
	Nav     []NavItem // computed by Render from Views.Nav
	// Crumbs draws the breadcrumb trail above the page content. Pages that
	// leave it empty render no trail.
	Crumbs []Crumb

	// ScriptSrc, ConnectSrc, and StyleSrc add page-specific sources to the
	// CSP. StyleSrc exists for the console: xterm.js renders a terminal with
	// a generated stylesheet and per-row inline style attributes, both of
	// which a strict style-src drops silently, leaving unreadable text.
	ScriptSrc  []string
	ConnectSrc []string
	StyleSrc   []string
}

// View is anything the renderer can execute: embedding Page satisfies it.
type View interface {
	base() *Page
}

func (p *Page) base() *Page { return p }

// Initial is the single uppercase letter shown in the top bar's avatar. It is
// the first letter or digit of the signed-in email; anything else (an empty
// address, a leading quote or symbol) falls back to "?" so the circle is never
// blank.
func (p *Page) Initial() string {
	for _, r := range p.Email {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return strings.ToUpper(string(r))
		}
	}
	return "?"
}

// finish filters the nav for the caller and marks the active entry. Only the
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

// csp builds the page's Content-Security-Policy. There are no inline scripts
// and no 'unsafe-eval': Alpine's CSP build and the theme bootstrap are both
// external files.
func (p *Page) csp() string {
	script := append([]string{"'self'", "https://cdn.jsdelivr.net"}, p.ScriptSrc...)
	connect := append([]string{"'self'"}, p.ConnectSrc...)
	style := append([]string{"'self'", "https://fonts.googleapis.com"}, p.StyleSrc...)
	return strings.Join([]string{
		"default-src 'self'",
		"script-src " + strings.Join(script, " "),
		"style-src " + strings.Join(style, " "),
		"img-src 'self' data:",
		"font-src 'self' https://fonts.gstatic.com",
		"connect-src " + strings.Join(connect, " "),
		"frame-ancestors 'none'",
		"base-uri 'self'",
		"form-action 'self'",
	}, "; ")
}

// Views holds one parsed template set per page, plus the standalone auth page.
type Views struct {
	// Nav is the site-wide menu registry, set by the app package.
	Nav []NavItem

	pages map[string]*template.Template
	auth  *template.Template
}

var funcs = template.FuncMap{
	"join": strings.Join,
	// mod cycles per-row values (tile hues) without building class names from
	// parts, which the tree-shaken CSS forbids.
	"mod": func(a, b int) int {
		if b == 0 {
			return 0
		}
		return a % b
	},
	"fmtdate": func(t any) string {
		switch v := t.(type) {
		case time.Time:
			return v.Format("2006-01-02")
		case *time.Time:
			if v == nil {
				return ""
			}
			return v.Format("2006-01-02")
		}
		return ""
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

// Auth returns the standalone login/complete template, which has its own
// layout and CSP and shares nothing with the admin pages.
func (v *Views) Auth() *template.Template { return v.auth }

// Render writes a full page. The template is executed into a buffer first, so
// a template error never leaves a half-written response and the headers are
// always set before the status code.
func (v *Views) Render(w http.ResponseWriter, r *http.Request, page string, status int, data View) error {
	return v.execute(w, r, page, "layout", status, data)
}

// Fragment writes a single named template from a page's set, for htmx swaps.
func (v *Views) Fragment(w http.ResponseWriter, r *http.Request, page, fragment string, status int, data View) error {
	return v.execute(w, r, page, fragment, status, data)
}

func (v *Views) execute(w http.ResponseWriter, _ *http.Request, page, name string, status int, data View) error {
	set, ok := v.pages[page]
	if !ok {
		return fmt.Errorf("unknown page %q", page)
	}
	p := data.base()
	p.finish(v.Nav)

	var buf bytes.Buffer
	if err := set.ExecuteTemplate(&buf, name, data); err != nil {
		return fmt.Errorf("execute %s/%s: %w", page, name, err)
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

// IsHTMX reports whether the request came from htmx, so a handler can answer
// with a fragment instead of a whole document.
func IsHTMX(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true"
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
