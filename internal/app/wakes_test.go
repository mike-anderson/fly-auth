package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"fly-auth/internal/apikey"
	"fly-auth/internal/console"
	"fly-auth/internal/files"
	"fly-auth/internal/registry"
	"fly-auth/internal/wakes"
)

type wakesHarness struct {
	server  http.Handler
	sprites *registry.MemStore
	keys    *apikey.MemStore
	wakes   *wakes.MemStore
	files   *files.FakeClient
	nudges  int
	keyA    string
	keyB    string
}

// newWakesHarness registers sprites a and b, each allowing only its owner, and
// mints each owner a key for their own sprite.
func newWakesHarness(t *testing.T) (*wakesHarness, func(method, host, path, body string, mod func(*http.Request)) *httptest.ResponseRecorder) {
	t.Helper()
	cfg := baseConfig(t)
	h := &wakesHarness{keys: apikey.NewMemStore(), wakes: wakes.NewMemStore(), files: files.NewFakeClient(), sprites: registry.NewMemStore()}
	registerSprite(t, h.sprites, "a", "https://a-org.sprites.app", "owner-a@example.com")
	registerSprite(t, h.sprites, "b", "https://b-org.sprites.app", "owner-b@example.com")
	_, h.keyA = issueKey(t, h.keys, "a", "owner-a@example.com")
	_, h.keyB = issueKey(t, h.keys, "b", "owner-b@example.com")
	h.server = New(cfg, approveAll, h.sprites, h.keys, console.NewFakeClient(), h.files, h.wakes, func() { h.nudges++ })
	do := func(method, host, path, body string, mod func(*http.Request)) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://"+host+path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if mod != nil {
			mod(req)
		}
		rec := httptest.NewRecorder()
		h.server.ServeHTTP(rec, req)
		return rec
	}
	return h, do
}

func withKey(key string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(headerAPIKey, key) }
}

const hostA, hostB = "a.sprites.example.com", "b.sprites.example.com"

func TestWakesAPIByKey(t *testing.T) {
	h, do := newWakesHarness(t)

	rec := do("POST", hostA, "/.gateway/wakes", `{"cron": "0 3 * * *", "path": "/nightly", "label": "nightly"}`, withKey(h.keyA))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	var created wakes.Wake
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.Sprite != "a" || created.CreatedBy != "owner-a@example.com" || h.nudges != 1 {
		t.Fatalf("created %+v with %d nudges", created, h.nudges)
	}

	rec = do("GET", hostA, "/.gateway/wakes", "", withKey(h.keyA))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), created.ID) {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}

	// B's key is refused on A's host, and on its own host A's wake is not B's.
	for _, rec := range []*httptest.ResponseRecorder{
		do("GET", hostA, "/.gateway/wakes", "", withKey(h.keyB)),
		do("DELETE", hostA, "/.gateway/wakes/"+created.ID, "", withKey(h.keyB)),
	} {
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("B's key on A = %d, want 401", rec.Code)
		}
	}
	if rec := do("GET", hostB, "/.gateway/wakes", "", withKey(h.keyB)); strings.Contains(rec.Body.String(), created.ID) {
		t.Fatal("B listed A's wake")
	}
	if rec := do("DELETE", hostB, "/.gateway/wakes/"+created.ID, "", withKey(h.keyB)); rec.Code != http.StatusNotFound {
		t.Fatalf("B deleting A's wake = %d, want 404", rec.Code)
	}

	if rec := do("DELETE", hostA, "/.gateway/wakes/"+created.ID, "", withKey(h.keyA)); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d", rec.Code)
	}
}

func TestWakesAPIByCookie(t *testing.T) {
	h, do := newWakesHarness(t)
	cfg := baseConfig(t)
	cookie := func(email, site string) func(*http.Request) {
		return func(r *http.Request) {
			r.AddCookie(sessionCookie(t, cfg, email))
			if site != "" {
				r.Header.Set("Sec-Fetch-Site", site)
			}
		}
	}
	body := `{"cron": "0 3 * * *"}`

	if rec := do("POST", hostA, "/.gateway/wakes", body, cookie("owner-a@example.com", "same-origin")); rec.Code != http.StatusCreated {
		t.Fatalf("owner create = %d %s", rec.Code, rec.Body)
	}
	if rec := do("POST", hostA, "/.gateway/wakes", body, cookie("allowed@example.com", "")); rec.Code != http.StatusCreated {
		t.Fatalf("admin create = %d %s", rec.Code, rec.Body)
	}
	if rec := do("POST", hostA, "/.gateway/wakes", body, cookie("owner-a@example.com", "same-site")); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site create = %d, want 403", rec.Code)
	}
	if rec := do("GET", hostA, "/.gateway/wakes", "", cookie("owner-b@example.com", "")); rec.Code != http.StatusForbidden {
		t.Fatalf("other user list = %d, want 403", rec.Code)
	}
	rec := do("GET", hostA, "/.gateway/wakes", "", nil)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("anonymous = %d %q, want a JSON 401", rec.Code, rec.Header().Get("Content-Type"))
	}
	if list, _ := h.wakes.List(context.Background(), "a"); len(list) != 2 {
		t.Fatalf("expected 2 wakes, got %d", len(list))
	}
}

func TestCommandWakesNeedConsole(t *testing.T) {
	h, do := newWakesHarness(t)
	body := `{"cron": "0 3 * * *", "command": "./nightly.sh"}`
	if rec := do("POST", hostA, "/.gateway/wakes", body, withKey(h.keyA)); rec.Code != http.StatusForbidden {
		t.Fatalf("command wake without console = %d, want 403", rec.Code)
	}
	entry, _ := h.sprites.Get(context.Background(), "a")
	entry.ConsoleEmails = []string{"owner-a@example.com"}
	_ = h.sprites.Upsert(context.Background(), entry)
	if rec := do("POST", hostA, "/.gateway/wakes", body, withKey(h.keyA)); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"command":"./nightly.sh"`) {
		t.Fatalf("command wake with console = %d %s", rec.Code, rec.Body)
	}
}

func TestWakesAPIRejects(t *testing.T) {
	h, do := newWakesHarness(t)
	for body, want := range map[string]int{
		`{"at": "2001-01-01T00:00:00Z"}`:          http.StatusBadRequest,
		`{"cron": "* * * * *"}`:                   http.StatusBadRequest,
		`{"cron": "0 3 * * *", "path": "//x"}`:    http.StatusBadRequest,
		`{"cron": "0 3 * * *", "path": "http:x"}`: http.StatusBadRequest,
		`not json`: http.StatusBadRequest,
	} {
		if rec := do("POST", hostA, "/.gateway/wakes", body, withKey(h.keyA)); rec.Code != want {
			t.Errorf("%s = %d, want %d", body, rec.Code, want)
		}
	}
	plain := func(r *http.Request) { withKey(h.keyA)(r); r.Header.Set("Content-Type", "text/plain") }
	if rec := do("POST", hostA, "/.gateway/wakes", `{"cron": "0 3 * * *"}`, plain); rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain = %d, want 415", rec.Code)
	}
	for range wakes.MaxPerSprite {
		do("POST", hostA, "/.gateway/wakes", `{"cron": "0 3 * * *"}`, withKey(h.keyA))
	}
	if rec := do("POST", hostA, "/.gateway/wakes", `{"cron": "0 3 * * *"}`, withKey(h.keyA)); rec.Code != http.StatusConflict {
		t.Errorf("over the limit = %d, want 409", rec.Code)
	}
	if rec := do("GET", hostA, "/.gateway/other", "", withKey(h.keyA)); rec.Code != http.StatusNotFound {
		t.Errorf("unknown gateway route = %d, want 404", rec.Code)
	}
}

func TestWakesDashboardBookAndDelete(t *testing.T) {
	h, _ := newWakesHarness(t)
	cfg := baseConfig(t)
	cookie := sessionCookie(t, cfg, "owner-a@example.com")

	rec := postForm(t, h.server, cfg, cookie, "/wakes/a", url.Values{"kind": {"cron"}, "cron": {"30 4 * * *"}, "label": {"nightly"}, "action": {"command"}, "command": {"./nightly.sh"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "need console access") {
		t.Fatalf("command wake without console = %d, want the form back with the reason", rec.Code)
	}
	rec = postForm(t, h.server, cfg, cookie, "/wakes/a", url.Values{"kind": {"cron"}, "cron": {"30 4 * * *"}, "label": {"nightly"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("book = %d %s", rec.Code, rec.Body)
	}
	list, _ := h.wakes.List(context.Background(), "a")
	if len(list) != 1 || list[0].Label != "nightly" {
		t.Fatalf("wakes = %+v", list)
	}
	if rec := postForm(t, h.server, cfg, cookie, "/wakes/a", url.Values{"kind": {"at"}, "at": {"yesterday"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad at = %d, want 400", rec.Code)
	}
	if rec := postForm(t, h.server, cfg, cookie, "/wakes/a/"+list[0].ID+"/delete", url.Values{}); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete = %d", rec.Code)
	}
	if list, _ := h.wakes.List(context.Background(), "a"); len(list) != 0 {
		t.Fatal("wake was not deleted")
	}
}

func TestSkillInstallWritesSkillAndRotatesKey(t *testing.T) {
	h, _ := newWakesHarness(t)
	cfg := baseConfig(t)
	cookie := sessionCookie(t, cfg, "allowed@example.com")
	skillKeys := func() []apikey.Key {
		all, _ := h.keys.ListForUser(context.Background(), "allowed@example.com")
		return all
	}

	for range 2 {
		if rec := postForm(t, h.server, cfg, cookie, "/dashboard/sprites/a/skill", url.Values{}); rec.Code != http.StatusSeeOther {
			t.Fatalf("install = %d %s", rec.Code, rec.Body)
		}
	}
	// The files go to the Sprites API name, from the upstream URL, not to the
	// registry name.
	const apiName = "a-org"
	keys := skillKeys()
	if len(keys) != 1 || keys[0].Label != skillKeyLabel || keys[0].SpriteName != "a" {
		t.Fatalf("keys after two installs = %+v", keys)
	}
	body, _, err := h.files.Read(context.Background(), apiName, skillDir+"/api-key.header")
	if err != nil {
		t.Fatal(err)
	}
	header, _ := io.ReadAll(body)
	if !strings.HasPrefix(string(header), "X-API-Key: sk_"+keys[0].ID+"_") {
		t.Fatalf("header file = %q", header)
	}
	listing, _ := h.files.List(context.Background(), apiName, skillDir+"/api-key.header")
	if listing.Entries[0].Mode != "600" {
		t.Fatalf("key file mode = %s, want 600", listing.Entries[0].Mode)
	}
	for _, dir := range []string{skillDir, claudeSkillDir} {
		skill, _, err := h.files.Read(context.Background(), apiName, dir+"/SKILL.md")
		if err != nil {
			t.Fatal(err)
		}
		text, _ := io.ReadAll(skill)
		if !strings.Contains(string(text), "https://a.sprites.example.com/.gateway/wakes") || !strings.Contains(string(text), skillDir+"/api-key.header") {
			t.Fatalf("%s/SKILL.md does not name the endpoint and the key", dir)
		}
	}

	// Installing needs files access, which owner-a lacks.
	if rec := postForm(t, h.server, cfg, sessionCookie(t, cfg, "owner-a@example.com"), "/dashboard/sprites/a/skill", url.Values{}); rec.Code != http.StatusForbidden {
		t.Fatalf("install without files access = %d, want 403", rec.Code)
	}
}
