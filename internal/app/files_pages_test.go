package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"fly-auth/internal/config"
	"fly-auth/internal/files"
)

func TestFileEditorAndPreviewPagesRender(t *testing.T) {
	cfg := filesConfig(t)
	server := filesServer(t, cfg, files.NewFakeClient())

	for _, tt := range []struct {
		page string
		want string
	}{
		{"editor", `x-data="fileEditor"`},
		{"preview", `x-data="filePreview"`},
	} {
		t.Run(tt.page, func(t *testing.T) {
			rec := filesRequest(t, server, cfg, "operator@example.com", "GET", "/files/igor/"+tt.page+"?path=/home/sprite/README.md", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("got %d (%q)", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if !strings.Contains(body, tt.want) {
				t.Fatalf("page %q missing its component root %q", tt.page, tt.want)
			}
			if !strings.Contains(body, `data-path="/home/sprite/README.md"`) {
				t.Fatalf("page %q missing the path: %q", tt.page, body)
			}
			csp := rec.Header().Get("Content-Security-Policy")
			if strings.Contains(csp, "unsafe-") {
				t.Fatalf("page %q CSP must not relax scripts or styles: %q", tt.page, csp)
			}
			if !strings.Contains(csp, "style-src 'self' https://fonts.googleapis.com 'nonce-") {
				t.Fatalf("page %q CSP must carry the style nonce CodeMirror needs: %q", tt.page, csp)
			}
		})
	}
}

// A bad ?path= is not worth an error page; the explorer is where such a caller
// meant to be.
func TestFilePagesRedirectABadPathToTheExplorer(t *testing.T) {
	cfg := filesConfig(t)
	server := filesServer(t, cfg, files.NewFakeClient())

	for _, path := range []string{
		"/files/igor/editor",
		"/files/igor/editor?path=relative.txt",
		"/files/igor/preview",
		"/files/igor/preview?path=relative.txt",
	} {
		t.Run(path, func(t *testing.T) {
			rec := filesRequest(t, server, cfg, "operator@example.com", "GET", path, nil)
			if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/files/igor" {
				t.Fatalf("got %d -> %q, want 302 -> /files/igor", rec.Code, rec.Header().Get("Location"))
			}
		})
	}
}

// The pages share the explorer's gate: same denials, same redirects.
func TestFilePagesAccess(t *testing.T) {
	cfg := filesConfig(t)
	server := filesServer(t, cfg, files.NewFakeClient())

	cases := []struct {
		name  string
		email string
		want  int
	}{
		{"files user", "operator@example.com", http.StatusOK},
		{"sprite access only", "friend@example.com", http.StatusForbidden},
		{"anonymous", "", http.StatusFound},
	}
	for _, tc := range cases {
		for _, page := range []string{"editor", "preview"} {
			t.Run(tc.name+" "+page, func(t *testing.T) {
				rec := filesRequest(t, server, cfg, tc.email, "GET", "/files/igor/"+page+"?path=/home/sprite/README.md", nil)
				if rec.Code != tc.want {
					t.Fatalf("got %d, want %d", rec.Code, tc.want)
				}
			})
		}
	}
}

// inlineServer seeds one file of every type the inline allowlist has an
// opinion about.
func inlineServer(t *testing.T) (http.Handler, *config.Config) {
	t.Helper()
	cfg := filesConfig(t)
	fake := files.NewFakeClient()
	for name, body := range map[string]string{
		"doc.pdf":    "%PDF-1.4 fake",
		"page.html":  "<script>alert(1)</script>",
		"page.htm":   "<script>alert(1)</script>",
		"pic.svg":    "<svg onload=alert(1)></svg>",
		"page.xhtml": "<html xmlns='http://www.w3.org/1999/xhtml'><script>alert(1)</script></html>",
		"notes.txt":  "plain",
	} {
		if _, err := fake.Write(context.Background(), "igor", "/home/sprite/"+name, strings.NewReader(body), int64(len(body))); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	return filesServer(t, cfg, fake), cfg
}

// filesRequestWithHeader is filesRequest plus the fetch metadata a browser
// would attach; a nil map is a request that carries none at all.
func filesRequestWithHeader(t *testing.T, server http.Handler, cfg *config.Config, email, method, target string, extra map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "https://sprites.example.com"+target, nil)
	cookie := sessionCookie(t, cfg, email)
	req.AddCookie(cookie)
	req.Header.Set(headerCSRFToken, csrfToken(cfg, cookie))
	for name, value := range extra {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	return rec
}

// ?inline=1 renders a PDF in the browser's own viewer and stored HTML in a
// sandboxed frame. Every other type keeps the attachment rule regardless of the
// flag, and both inline responses keep the hardening headers.
func TestFilesReadInlineAllowlist(t *testing.T) {
	server, cfg := inlineServer(t)

	read := func(name, query string, header map[string]string) http.Header {
		t.Helper()
		target := "/files/igor/read?path=" + url.QueryEscape("/home/sprite/"+name) + query
		rec := filesRequestWithHeader(t, server, cfg, "operator@example.com", "GET", target, header)
		if rec.Code != http.StatusOK {
			t.Fatalf("read %s%s: got %d (%q)", name, query, rec.Code, rec.Body.String())
		}
		return rec.Header()
	}
	frame := map[string]string{"Sec-Fetch-Dest": "iframe", "Sec-Fetch-Site": "same-origin"}

	t.Run("pdf inline keeps the PDF contract", func(t *testing.T) {
		pdf := read("doc.pdf", "&inline=1", nil)
		if got := pdf.Get("Content-Disposition"); !strings.HasPrefix(got, "inline;") {
			t.Fatalf("Content-Disposition = %q, want inline", got)
		}
		if got := pdf.Get("Content-Type"); got != "application/pdf" {
			t.Fatalf("Content-Type = %q", got)
		}
		if got := pdf.Get("Content-Security-Policy"); got != "sandbox" {
			t.Fatalf("CSP = %q, want the bare sandbox the viewer is known to render under", got)
		}
		if got := pdf.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("X-Content-Type-Options = %q", got)
		}
	})

	t.Run("html inline is sandboxed and cannot reach the network", func(t *testing.T) {
		for _, name := range []string{"page.html", "page.htm"} {
			html := read(name, "&inline=1", frame)
			if got := html.Get("Content-Disposition"); !strings.HasPrefix(got, "inline;") {
				t.Fatalf("%s Content-Disposition = %q, want inline", name, got)
			}
			if got := html.Get("Content-Type"); got != "text/html; charset=utf-8" {
				t.Fatalf("%s Content-Type = %q", name, got)
			}
			if got := html.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("%s X-Content-Type-Options = %q", name, got)
			}
			if got := html.Get("Cache-Control"); got != "no-store" {
				t.Fatalf("%s Cache-Control = %q", name, got)
			}
			if got := html.Get("Referrer-Policy"); got != "no-referrer" {
				t.Fatalf("%s Referrer-Policy = %q", name, got)
			}
			csp := html.Get("Content-Security-Policy")
			for _, want := range []string{"sandbox", "default-src 'none'", "frame-ancestors 'self'"} {
				if !strings.Contains(csp, want) {
					t.Fatalf("%s CSP %q is missing %q", name, csp, want)
				}
			}
			for _, never := range []string{"allow-scripts", "allow-same-origin", "script-src", "connect-src"} {
				if strings.Contains(csp, never) {
					t.Fatalf("%s CSP %q must never contain %q", name, csp, never)
				}
			}
		}
	})

	// The allowlist is by extension, so a scripting-capable document that is not
	// on it stays a download no matter what the caller asks for.
	t.Run("everything else stays an attachment", func(t *testing.T) {
		for _, name := range []string{"pic.svg", "page.xhtml", "notes.txt"} {
			if got := read(name, "&inline=1", frame).Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") {
				t.Fatalf("%s Content-Disposition = %q, want attachment despite inline=1", name, got)
			}
		}
	})

	t.Run("html without inline still downloads", func(t *testing.T) {
		plain := read("page.html", "", frame)
		if got := plain.Get("Content-Disposition"); !strings.HasPrefix(got, "attachment;") {
			t.Fatalf("Content-Disposition = %q, want attachment", got)
		}
		if got := plain.Get("Content-Security-Policy"); got != "sandbox" {
			t.Fatalf("CSP = %q, want the plain sandbox on the download path", got)
		}
	})

	// A top-level navigation to attacker-authored markup at a gateway URL is a
	// phishing surface even with script dead, and absent metadata must fall to
	// the safe branch rather than the permissive one.
	t.Run("inline html needs a same-origin frame load", func(t *testing.T) {
		for _, header := range []map[string]string{
			nil,
			{"Sec-Fetch-Dest": "document", "Sec-Fetch-Site": "same-origin"},
			{"Sec-Fetch-Dest": "iframe", "Sec-Fetch-Site": "cross-site"},
			{"Sec-Fetch-Dest": "iframe"},
			{"Sec-Fetch-Site": "same-origin"},
		} {
			got := read("page.html", "&inline=1", header).Get("Content-Disposition")
			if !strings.HasPrefix(got, "attachment;") {
				t.Fatalf("headers %v: Content-Disposition = %q, want attachment", header, got)
			}
		}
	})
}
