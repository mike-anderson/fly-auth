package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// testFS is a minimal layout/page pair so the renderer can be unit-tested
// without depending on the real templates.
func testFS() fstest.MapFS {
	return fstest.MapFS{
		"templates/layout.html": &fstest.MapFile{Data: []byte(
			`{{define "layout"}}<!doctype html><html><head><title>{{.Title}}</title></head>` +
				`<body>{{template "flash" .}}<main id="content">{{block "content" .}}{{end}}</main></body></html>{{end}}`)},
		"templates/partials/flash.html": &fstest.MapFile{Data: []byte(
			`{{define "flash"}}{{with .Flash}}<p class="{{.Kind}}">{{.Text}}</p>{{end}}{{end}}`)},
		"templates/pages/demo.html": &fstest.MapFile{Data: []byte(
			`{{define "content"}}<div id="demo">{{join .ScriptSrc ","}}</div>{{end}}`)},
		"templates/auth/layout.html": &fstest.MapFile{Data: []byte(
			`{{define "auth"}}<h1>{{.Title}}</h1>{{block "card" .}}{{end}}{{end}}`)},
		"templates/auth/pages/login.html": &fstest.MapFile{Data: []byte(`{{define "card"}}<form id="login"></form>{{end}}`)},
	}
}

func loadTest(t *testing.T) *Views {
	t.Helper()
	views, err := Load(testFS())
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	return views
}

func TestLoadEmbeddedAssets(t *testing.T) {
	views, err := Load(Assets)
	if err != nil {
		t.Fatalf("Load(Assets) error = %v", err)
	}
	if len(views.Names()) == 0 {
		t.Fatal("no pages loaded")
	}
	for _, name := range views.Names() {
		if views.pages[name].Lookup("content") == nil {
			t.Fatalf("page %s does not define content", name)
		}
	}
	for _, name := range []string{"login", "complete"} {
		if _, err := views.Auth(name); err != nil {
			t.Fatalf("auth page %s: %v", name, err)
		}
	}
	if _, err := Static.Open("app.js"); err != nil {
		t.Fatalf("static tree missing app.js: %v", err)
	}
}

// A folder page's .html files all parse into that page's set, so a partial
// defined there is visible to that page and to no other.
func TestLoadFolderPageWithLocalPartial(t *testing.T) {
	fsys := testFS()
	fsys["templates/pages/folder/folder.html"] = &fstest.MapFile{Data: []byte(
		`{{define "content"}}<div id="folder">{{template "folder-strip" .}}</div>{{end}}`)}
	fsys["templates/pages/folder/strip.html"] = &fstest.MapFile{Data: []byte(
		`{{define "folder-strip"}}<p id="strip">{{.Title}}</p>{{end}}`)}
	fsys["templates/pages/folder/lib.js"] = &fstest.MapFile{Data: []byte(`const lib = {};`)}
	views, err := Load(fsys)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	rec := httptest.NewRecorder()
	if err := views.Render(rec, httptest.NewRequest("GET", "/folder", nil), "folder", http.StatusOK, &Page{Title: "T"}); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if body := rec.Body.String(); !strings.Contains(body, `<p id="strip">T</p>`) {
		t.Fatalf("local partial did not render: %q", body)
	}
	if views.pages["demo"].Lookup("folder-strip") != nil {
		t.Fatal("folder partial leaked into another page")
	}
}

func TestLoadRejectsBadFolderPages(t *testing.T) {
	cases := map[string]fstest.MapFS{
		"two content definitions": {
			"templates/pages/two/a.html": &fstest.MapFile{Data: []byte(`{{define "content"}}a{{end}}`)},
			"templates/pages/two/b.html": &fstest.MapFile{Data: []byte(`{{define "content"}}b{{end}}`)},
		},
		"no content definition": {
			"templates/pages/none/a.html": &fstest.MapFile{Data: []byte(`{{define "x"}}a{{end}}`)},
		},
		"empty folder": {
			"templates/pages/empty/lib.js": &fstest.MapFile{Data: []byte(``)},
		},
		"file and folder share a name": {
			"templates/pages/demo/demo.html": &fstest.MapFile{Data: []byte(`{{define "content"}}a{{end}}`)},
		},
	}
	for name, extra := range cases {
		fsys := testFS()
		for path, file := range extra {
			fsys[path] = file
		}
		if _, err := Load(fsys); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestIsPageModule(t *testing.T) {
	for name, want := range map[string]bool{
		"files/api.js":      true,
		"files/files.html":  false,
		"files/":            false,
		"api.js":            false,
		"files/sub/x.js":    false,
		"files/.js":         false,
		"/files/api.js":     false,
		"files/api.js.html": false,
	} {
		if got := IsPageModule(name); got != want {
			t.Errorf("IsPageModule(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestLoadRejectsPageWithoutContent(t *testing.T) {
	fsys := testFS()
	fsys["templates/pages/broken.html"] = &fstest.MapFile{Data: []byte(`<p>no define here</p>`)}
	if _, err := Load(fsys); err == nil {
		t.Fatal("expected error for page without a content block")
	}
}

// headerRecorder captures the header map as it stood when WriteHeader was
// called, which is the only way to catch a header set too late.
type headerRecorder struct {
	*httptest.ResponseRecorder
	atStatus http.Header
}

func (h *headerRecorder) WriteHeader(status int) {
	h.atStatus = h.Header().Clone()
	h.ResponseRecorder.WriteHeader(status)
}

func TestRenderSetsHeadersBeforeStatus(t *testing.T) {
	views := loadTest(t)
	rec := &headerRecorder{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest("GET", "/demo", nil)

	page := &Page{Title: "Demo", ScriptSrc: []string{"https://esm.sh"}, ConnectSrc: []string{"https://auth.example.com"}}
	if err := views.Render(rec, req, "demo", http.StatusBadRequest, page); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	if got := rec.atStatus.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("content type at WriteHeader = %q", got)
	}
	if got := rec.atStatus.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("nosniff at WriteHeader = %q", got)
	}
	if got := rec.atStatus.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache-control at WriteHeader = %q", got)
	}
	if got := rec.atStatus.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("referrer-policy at WriteHeader = %q", got)
	}
	csp := rec.atStatus.Get("Content-Security-Policy")
	for _, want := range []string{
		"default-src 'self'",
		"script-src 'self' https://cdn.jsdelivr.net https://esm.sh",
		"style-src 'self' https://fonts.googleapis.com 'nonce-",
		"font-src 'self' https://fonts.gstatic.com",
		"connect-src 'self' https://auth.example.com",
		"frame-ancestors 'none'",
		"form-action 'self'",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP %q missing %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-eval") || strings.Contains(csp, "unsafe-inline") || !strings.Contains(csp, "'nonce-") {
		t.Fatalf("CSP must allow inline scripts only by nonce: %q", csp)
	}
	if body := rec.Body.String(); !strings.Contains(body, `id="content"`) || !strings.Contains(body, `id="demo"`) {
		t.Fatalf("unexpected body %q", body)
	}
}

func TestRenderUnknownPageWritesNothing(t *testing.T) {
	views := loadTest(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/nope", nil)
	if err := views.Render(rec, req, "nope", http.StatusOK, &Page{}); err == nil {
		t.Fatal("expected error for unknown page")
	}
	if rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "" {
		t.Fatalf("expected nothing written, got %q", rec.Body.String())
	}
}

func TestDictBuildsAMapForPartials(t *testing.T) {
	fsys := testFS()
	fsys["templates/pages/demo.html"] = &fstest.MapFile{Data: []byte(
		`{{define "content"}}<div id="demo">{{template "pair" (dict "k" "v" "n" 2)}}</div>{{end}}` +
			`{{define "pair"}}{{.k}}{{.n}}{{end}}`)}
	views, err := Load(fsys)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	rec := httptest.NewRecorder()
	if err := views.Render(rec, httptest.NewRequest("GET", "/demo", nil), "demo", http.StatusOK, &Page{}); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if !strings.Contains(rec.Body.String(), "v2") {
		t.Fatalf("dict did not reach the partial: %q", rec.Body.String())
	}

	fsys["templates/pages/demo.html"] = &fstest.MapFile{Data: []byte(
		`{{define "content"}}{{template "pair" (dict "k")}}{{end}}{{define "pair"}}{{.k}}{{end}}`)}
	if views, err = Load(fsys); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if err := views.Render(httptest.NewRecorder(), httptest.NewRequest("GET", "/demo", nil), "demo", http.StatusOK, &Page{}); err == nil {
		t.Fatal("expected an error for an odd argument count")
	}
}

func TestPageInitial(t *testing.T) {
	cases := map[string]string{
		"":                     "?",
		"mike@andersonapps.ca": "M",
		"Zoe@example.com":      "Z",
		"7up@example.com":      "7",
		"_hidden@example.com":  "H",
		"@@@":                  "?",
		"éowyn@example.com":    "É",
	}
	for email, want := range cases {
		if got := (&Page{Email: email}).Initial(); got != want {
			t.Errorf("Initial(%q) = %q, want %q", email, got, want)
		}
	}
}
