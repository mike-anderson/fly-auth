# fly-auth

Go multi-sprite auth gateway for private Fly Sprites, deployed on Fly.io. It authenticates users with Neon Managed Better Auth (Google and GitHub OAuth, email+password with OTP verification, magic links, phone/SMS OTP, password reset) and routes `<sprite>.sprites.andersonapps.ca` to the matching private Sprite, with per-sprite access control managed from a built-in admin dashboard.

## Architecture

1. `*.sprites.andersonapps.ca` is a wildcard CNAME to the `andersonapps-fly-auth` Fly app (wildcard cert via DNS-01).
2. The bare domain `sprites.andersonapps.ca` serves the admin dashboard and the auth flow (`/auth/*`, `/api/auth/*`).
3. A request to `https://<name>.sprites.andersonapps.ca/...` is resolved through the sprite registry (Neon Postgres, cached in-memory) to the Sprite's private URL `https://<name>-<org-id>.sprites.app`.
4. The browser logs in once on the base domain; the session cookie is scoped to `.sprites.andersonapps.ca` so it covers every sprite subdomain, and `return_to` preserves the original sprite host.
5. The gateway verifies the Neon EdDSA JWT (signature, issuer, audience, expiry, subject, email), then issues a signed, HttpOnly proxy session cookie.
6. Per-sprite access is enforced from the registry: each sprite has its own `allowed_emails` list. An unlisted user gets `403`; an unregistered subdomain gets `404`.
7. Upstream requests strip browser cookies and spoofable identity headers, inject the Sprites org token (only to HTTPS `*.sprites.app` hosts), and pass trusted identity headers:
   - `x-auth-user-email`
   - `x-auth-user-id`
   - `x-auth-user-name`

## Sign-in methods

The login page at `/auth/login` leads with the social providers and offers every method the managed Neon Auth deployment supports:

- **Google OAuth** - Neon's shared development credentials (shows Neon branding on the consent screen).
- **GitHub OAuth** - custom OAuth app credentials.
- **Email + password** - open sign-up at the IdP, with **email verification required** (6-digit OTP emailed on sign-up; auto sign-in after verification) and **password reset** via emailed link (`/auth/login?token=...` renders the reset form).
- **Magic link** - passwordless email sign-in link (sign-up allowed).
- **Phone/SMS OTP** - "Use a phone code instead" on the sign-in tab texts a code (`phoneNumber.sendOtp` / `phoneNumber.verify`). Phone OTP only works for accounts that also have a verified email, because the gateway's JWT verifier requires an `email` claim.

**Create account** collects name, email (required), phone (optional), password (optional). A phone number provided at sign-up is stored on the auth profile so phone OTP can sign the user in later. If the password is left blank, the account is created passwordlessly: the user receives a magic link, and email verification is confirmed on first password sign-in. Server-side gating is unchanged: the JWT must carry a verified email (`emailVerified`), and the user must be an admin (`ALLOWED_EMAILS`) or hold at least one sprite grant, or the gateway rejects with `403`. Open IdP sign-up does not weaken this.

All methods funnel through `/auth/complete`, which exchanges the Neon session for a JWT and POSTs it to `/auth/callback`.

## Sprite registry and dashboard

The registry lives in the existing Neon Postgres project (table `apps`, auto-created at boot). The dashboard on the base domain lets admins (the `ALLOWED_EMAILS` list) add, edit, and delete sprites: name (subdomain label), upstream URL (auto-derived from `SPRITE_ORG_ID` when blank), and per-sprite allowed emails.

All HTML lives in `internal/web/templates`, embedded in the binary: `layout.html` (header, flash), `partials/`, one page per entry under `pages/`, and the standalone auth pages, which mirror that tree under `auth/` (`auth/layout.html` is their shell, `auth/pages/login.html` and `auth/pages/complete.html` fill it). CSS and browser JS are embedded too, under `internal/web/static`, and served from `/static/` with a 5-minute cache. Styling is Tailwind CSS 4 with the [daisyUI 5.7.22](https://daisyui.com) plugin, compiled ahead of time by the standalone Tailwind CLI (no Node) from `internal/web/css/input.css` into the committed `internal/web/static/app.css` — see "CSS build" below and `docs/UI_CLASSES.md` for the design tokens and component recipes. Interactivity is plain forms plus the [Alpine 3.16.3 CSP build](https://alpinejs.dev/advanced/csp) with its Persist and Resize plugins for local UI state (theme picker, allowed-email chips, copy-key button, the console terminal, the file explorer), from jsDelivr. The CSP build keeps `'unsafe-eval'` off pages that mint API keys. The Go build itself remains plain `go build`; the CSS step only runs when `input.css` or templates change.

### Pages, page folders, and modules

The unit that stays together is **a component and its markup**: every Alpine `x-data` is registered in a `<script nonce="{{.Nonce}}">` block in the same template file whose markup names it (the nonce is minted per response and is the only inline script the CSP admits). A page starts as one file, `pages/<name>.html`, and stays one file while it fits comfortably under **330 lines**.

A page that outgrows that becomes a **folder**, `pages/<name>/`, and is split by concern, never by markup:

- `<name>.html` — `title`, `content`, `scripts`, and the page's top-level component.
- **Page-local partials** — a sub-component that owns state and behaviour of its own (an upload queue, a prompt dialog), as `<thing>.html` defining `<name>-<thing>` (markup) and `<name>-<thing>-scripts` (its component). Every `.html` in the folder parses into that page's template set and no other's.
- **Page modules** — the page's pure logic (`this`-free: formatters, API calls, socket/upload plumbing) as `<subject>.js`, each exposing one frozen namespace object, served from `/static/pages/<name>/<subject>.js` and loaded as classic scripts at the top of `{{define "scripts"}}` (not `type="module"`, which would run after the deferred Alpine CDN).

`static/app.js` holds only what the layout owns — the pre-paint theme bootstrap, the theme button, the confirm dialog, and the `combobox` component behind the reusable `combobox` partial. Logic two pages share gets a named module under `static/` (`neon.js` wraps the Neon auth SDK for the auth and account pages); it never lands in `app.js`. Components talk through an explicit contract: parent → child by `Alpine.$data(this.$refs.x).method(args)`, child → parent by `$dispatch` bound in the parent's markup.

Adding a page is three touches: a template (or folder) in `internal/web/templates/pages/`, a view struct plus handler, and a `mux` line in `internal/app/app.go`. There is no site menu — pages are reached from the header brand link, the account dropdown, or the sprites list, and locate themselves with a `web.Crumb` trail.

Sprites themselves are created out-of-band with the `sprite` CLI (see the `private-sprite-service` skill); the dashboard only records routing and access. A user must be an admin or hold at least one sprite grant to sign in at all.

## API keys

Machine clients reach a sprite with a key instead of a browser session:

```bash
curl -H "X-API-Key: sk_<id>_<secret>" https://<sprite>.sprites.andersonapps.ca/
```

Any signed-in user mints their own keys at `/keys/<sprite>`, for a sprite they already have access to, with an optional label, and an expiry (30/90/365 days, or never). The secret is shown exactly once at creation and is never recoverable — only its SHA-256 digest is stored, in the `api_keys` table (auto-created at boot, foreign-keyed to `apps` so deleting a sprite drops its keys).

A page on the sprite itself, such as an installed PWA, can mint its own key with `POST /.gateway/keys` and a body of `{"label": "...", "expires_days": 365}` (1–3650, default 365). An empty body takes the defaults. It answers `201 {"key", "id", "label", "expires_at"}`, or `409` once the user holds 10 live keys for the sprite. It takes the session cookie only (a request with `X-API-Key` gets `403`), with the same origin, JSON and access checks as `/.gateway/wakes`, and the key it returns is listed and revocable at `/keys/<sprite>`.

A key is scoped to one `(user, sprite)` pair and is never more powerful than the user who minted it: every request still re-checks that sprite's `allowed_emails`. There are three ways to kill one:

| Action | Takes effect |
| --- | --- |
| Revoke the key at `/keys/<sprite>` | Immediately on the machine serving the revoke; see the caveat below |
| Remove the user from the sprite's allowed emails | Within 30s (registry cache TTL), on every machine |
| Delete the sprite | Immediately (cascades) |

**Cache caveat.** Key lookups are cached in memory for 5 minutes to keep a database round-trip off the proxy hot path, and revoking evicts the entry only on the machine that served the revoke. The gateway runs a single machine today (`min_machines_running = 1`, kept alive for the wakes scheduler), so revocation is effectively immediate — but if it is ever scaled past one machine, a revoked key can keep working on the others for up to 5 minutes. Removing the user from `allowed_emails` is the fast, global kill switch, because that path re-reads the shared registry.

Keys authenticate sprite subdomains only. They do nothing on the dashboard, the account page, or `/api/auth/*`, and the header is stripped at the gateway so it never reaches a Sprite. An invalid key returns a JSON `401`, never an HTML login redirect.

## Console

Users with the **console** permission on a sprite can open an interactive shell on its sprite from the dashboard host at `/console/<sprite>` (the Sprites table links each row there). Console access is a second per-sprite list, `console_emails`. Because it can only ever be a subset of `allowed_emails`, the sprite form edits it as a *Console* checkbox on each allowed-email row rather than as its own list; the two comma-separated fields still go over the wire, and the server re-checks the subset rule on save. Admins always have console access. The permission gates only the console routes — proxying never consults it.

The page is an [xterm.js](https://xtermjs.org) terminal. The browser opens a same-origin websocket to `/console/<sprite>/ws`, and the gateway bridges it to a TTY session on the sprite through the Sprites API (`wss://api.sprites.dev/v1/sprites/<sprite>/exec`). Binary frames are raw terminal bytes in both directions; text frames are JSON control messages (`resize`, `signal` from the browser; `session_info`, `exit`, `error`, `detached` to it). The browser never sees the API token, and the websocket route checks the `Origin` header because a websocket carries no CSRF token.

Sessions live on the sprite, not in the gateway, which is what makes them survive both the browser and this gateway's scale-to-zero:

| Event | Effect on the session |
| --- | --- |
| Browser tab closes or loses the connection | Session keeps running; it is listed on the page and can be attached again (scrollback replays) |
| No keystrokes for `CONSOLE_IDLE_TIMEOUT` (default 30m) | The gateway detaches the browser (status "detached") so the sprite and the gateway machine can idle; the session survives |
| Sprite warm-pauses (~30s idle) | Session survives; attaching wakes the sprite in well under a second |
| Sprite cold-pauses | Processes restart fresh, so the session is gone; it simply stops appearing in the list |
| `exit` in the shell, or **Kill** on the page | Session ends (kill sends `TERM`, then `KILL` after 2s) |

The session list on the page is always fetched live from the Sprites API, so it is the source of truth; the gateway stores nothing. The wire protocol is in `docs/CONSOLE_PROTOCOL.md`.

The terminal renders to a **canvas** ([`@xterm/addon-canvas`](https://www.npmjs.com/package/@xterm/addon-canvas)) rather than to per-cell DOM. That is a CSP decision, not a performance one: xterm's default DOM renderer takes its colours and font from a stylesheet it generates at runtime, which the site-wide `style-src` drops without raising an error — the terminal then paints in the page's own font and text colour, unreadable on the dark panel. Buying that back with `'unsafe-inline'` would weaken every style on the page, so the console keeps the same strict CSP as everywhere else and lets the canvas renderer take its colours from the theme in JavaScript instead.

**Credential.** The console reuses `SPRITE_TOKEN`: a scoped Sprites organization token authenticates both the private `*.sprites.app` upstreams and the Sprites API. It is only ever sent server-side, to those two hosts, and never reaches a browser.

## Files

Users with the **files** permission on a sprite can browse, upload, download, and reorganise its filesystem from `/files/<sprite>` (linked from the Sprites table). Files access is a third per-sprite list, `files_emails`, a subset of `allowed_emails` like `console_emails`; the sprite form edits it as a *Files* checkbox alongside *Console* on each allowed-email row. Admins always have files access, and the permission gates only the files routes.

The page renders the current directory listing server-side on first load, then drives itself from three same-origin JSON routes proxied through the gateway to the Sprites filesystem API (`docs/FILES_API.md`): `GET /files/<sprite>/list?path=` to browse, `GET /files/<sprite>/read?path=` for downloads (served as an attachment, never inline), and `PUT /files/<sprite>/write?path=` to upload — 64 MiB per file, parent directories created automatically. A per-row action menu adds `POST` routes for `mkdir`, `delete`, `rename`, `copy`, and `chmod`, each guarded by the CSRF header like every other mutating route.

The listing stays live: the page opens a same-origin websocket to `GET /files/<sprite>/watch?path=` (cookie-authenticated, same shape as the console socket) that the gateway bridges to the Sprites filesystem watch API. Change events are treated only as "something under this directory changed" — the page debounces them into a plain refetch of the listing rather than trying to patch rows in place — and it reconnects with backoff while the tab is visible, showing a small live/connecting/offline/paused dot in the toolbar. The gateway ends an idle watch itself so a forgotten tab stops keeping the sprite awake; the page marks it "paused" rather than reconnecting, and resumes only on user intent — the status button, a listing refresh, or the tab becoming visible again.

## Scheduled wakes

A sprite pauses about 30 seconds after its last activity, and nothing inside it can wake it again. The gateway is always on (`min_machines_running = 1` in `fly.toml`), so it books **wakes** for it: a one-shot (`at`) or recurring (`cron`) action, which is either a `GET <upstream_url><path>`, sent with the Sprites token exactly as the proxy would, or a **command** run on the sprite. Any HTTP response counts as woken; a network error is retried with backoff for about 10 minutes, then recorded.

A command wake (`"command"` instead of `"path"`) runs `$CONSOLE_SHELL -lc <command>` in a new TTY session through the Sprites exec API, the same one the console uses, with `GATEWAY_WAKE=<id>` in its environment. The gateway waits 30 seconds: an exit within that window is recorded as the exit code, and anything longer keeps running in its session, shown as running. Booking one needs **console** access, since it is a terminal by another name; the creator's console access is checked again at every fire, so revoking it stops their command wakes.

The sprite books its own on its subdomain, under the reserved prefix `/.gateway/`, which is never proxied:

```bash
curl -H "X-API-Key: sk_..." -H 'Content-Type: application/json' \
  -d '{"at": "2026-11-02T14:05:00Z", "path": "/resume", "label": "after usage reset"}' \
  https://<sprite>.sprites.andersonapps.ca/.gateway/wakes        # 201, the wake
curl -H "X-API-Key: sk_..." https://<sprite>.sprites.andersonapps.ca/.gateway/wakes   # {"wakes": [...]}
curl -X DELETE -H "X-API-Key: sk_..." https://<sprite>.sprites.andersonapps.ca/.gateway/wakes/<id>   # 204
```

Callers are an API key or session of someone in the sprite's `allowed_emails`, or an admin; a key only ever reaches its own sprite. A session-cookie write must come from the sprite's own origin (`Sec-Fetch-Site`), and every create must be `application/json`, so a sibling sprite's page cannot book wakes with a visitor's cookie. Errors are JSON, never a login redirect. Rules: `at` within 30 days, a cron schedule (5 fields, UTC unless prefixed `CRON_TZ=<zone> `) no more often than every 5 minutes, `path` starting with a single `/` and naming no host, and at most 50 pending wakes per sprite.

People manage the same wakes at `/wakes/<sprite>` (linked from the Sprites table). The sprite's edit page has **Install skill**, which writes a `gateway` skill covering wakes and `/.gateway/keys` into `~/.agents/skills/gateway/` on the sprite — the user skills folder Codex reads — holding a `SKILL.md` describing the API and `api-key.header` (mode 600), a fresh key for the installing user labelled `gateway skill`, used with `curl -H @api-key.header` so it never appears on a command line. Claude Code reads only `~/.claude/skills`, so the same `SKILL.md` is written to `~/.claude/skills/gateway/` as well, pointing at the one key. Reinstalling revokes the previous one; revoking it on the API keys page disables the skill.

Wakes live in the `wakes` table (auto-created at boot, foreign-keyed to `apps` so deleting a sprite drops them). A fired one-shot stays listed with its result, `next_fire_at` null, for 7 days. The scheduler is a goroutine that keeps only the earliest `next_fire_at` in memory and compares it with the wall clock every 30 seconds; it queries Neon only at boot, after a write, and when a wake is due, so the database still scales to zero. A due wake is claimed with a compare-and-swap on `next_fire_at`, so a second machine can never fire it twice, and a wake missed while the gateway was down fires once at boot, without replaying every missed cron run. `WAKES_TEST_DATABASE_URL` runs the store's Postgres test against a scratch database.

## Resources

| Resource | Value |
| --- | --- |
| Fly app | `andersonapps-fly-auth` |
| Gateway base | `https://sprites.andersonapps.ca` |
| Sprite pattern | `https://<name>.sprites.andersonapps.ca` |
| Sprites org | `mike-anderson-515` |
| Neon project | `muddy-breeze-57038090` |
| Neon branch | `main` / `br-summer-rice-ax1wrmol` |
| Neon region | `aws-us-east-2` |
| Admin user | `mike@andersonapps.ca` |

The existing Sprite `igor` is unrelated and must remain untouched unless it is explicitly registered.

The Fly app runs one shared-CPU Machine with `auto_stop_machines = "stop"`, automatic start enabled, and zero minimum running Machines.

## DNS and certificates (one-time)

```bash
# DNS provider:
#   *.sprites.andersonapps.ca            CNAME andersonapps-fly-auth.fly.dev
#   sprites.andersonapps.ca              CNAME andersonapps-fly-auth.fly.dev (or A/AAAA)
#   _acme-challenge.sprites.andersonapps.ca  CNAME <target from flyctl certs add>

flyctl certs add 'sprites.andersonapps.ca' -a andersonapps-fly-auth
flyctl certs add '*.sprites.andersonapps.ca' -a andersonapps-fly-auth
```

Wildcard certificates use the DNS-01 challenge; add the `_acme-challenge` CNAME shown by `flyctl certs add` / `flyctl certs show`.

## Repository layout

- `cmd/proxy` - process startup, shared database pool, and graceful shutdown
- `cmd/preview` - DB-free, auth-free UI preview server with fake in-memory data (development only)
- `internal/apikey` - API keys: generation, verification, Postgres store, 5-minute cache
- `internal/app` - login pages, callback flow, auth gate, admin dashboard, API key page, and reverse proxy (including spoofable-header stripping)
- `internal/auth` - signed proxy sessions and JWKS-backed JWT validation
- `internal/config` - environment parsing, sprite-domain host matching, upstream constraints
- `internal/console` - Sprites API client (sessions, exec websocket, kill) and the browser↔sprite bridge
- `internal/wakes` - scheduled wakes: validation, Postgres store, scheduler, and the wake request
- `internal/registry` - sprite registry: Postgres store, in-memory cache, name/upstream validation
- `internal/web` - embedded templates and static assets, plus the renderer (layout, nav, flash, CSP)
- `internal/web/css` - Tailwind source `input.css` and the pinned daisyUI plugin bundles; compiled to `internal/web/static/app.css`
- `.agents/skills` - canonical portable setup and verification skills
- `.claude/skills` - Claude Code links to the canonical skills
- `AGENTS.md` - repository-wide safety and validation instructions

## Local development

Both dev loops use [air](https://github.com/air-verse/air) to auto-recompile and
restart on change. This is a rebuild-and-restart loop, not hot reload: templates
and static assets are `go:embed`'ed into the binary, so `.html`/`.css`/`.js`
edits need a rebuild just like `.go` edits do. Install air once:

```bash
make air-install   # go install github.com/air-verse/air@latest
```

It lands in `$(go env GOPATH)/bin`; the Makefile uses that absolute path and
falls back to whatever `air` is on `PATH`.

### Git hooks

`make hooks` points `core.hooksPath` at `.githooks` (one-time, per clone). Its
`pre-commit` rebuilds the stylesheet whenever a commit touches
`internal/web/templates`, `internal/web/static` or `internal/web/css`, and adds
the result to the commit — Tailwind tree-shakes against those trees, so a class
*or a comment that uses a daisyUI component's name as an ordinary word* can
change `app.css`. It refuses the commit if those sources have unstaged edits,
since the stylesheet it built would then describe something other than the
commit. `make check` remains the after-the-fact guard.

### CSS build

The stylesheet is **compiled**, not pulled from a CDN. `internal/web/css/input.css`
is built by the [Tailwind standalone CLI](https://daisyui.com/docs/install/standalone/)
(no Node required) with the daisyUI plugin, into `internal/web/static/app.css`.

```bash
make tools   # downloads .tools/tailwindcss (pinned v4.1.18) for this host
make css     # input.css -> static/app.css, minified
make css-watch
```

Pinned versions and layout:

- **Tailwind CSS v4.1.18** - standalone binary at `.tools/tailwindcss`, ~75MB,
  gitignored; `make tools` fetches the right asset for macOS/Linux on
  arm64/x64 and clears the macOS quarantine attribute.
- **daisyUI 5.7.22** - plugin bundles `internal/web/css/daisyui.mjs` and
  `internal/web/css/daisyui-theme.mjs`, ~385KB total and **committed**, so a
  clean checkout only needs the binary.

`internal/web/static/app.css` is a generated file that is **committed on
purpose**: `internal/web` embeds it with `go:embed`, so `go build`, `go test`,
and the Dockerfile keep working with no CSS toolchain present. That means
**after changing `input.css`, a template, or anything else the `@source` globs
scan, run `make css` and commit the result.** `make check` recompiles and fails
if the committed output is stale, so a forgotten rebuild cannot reach main.

`make dev`, `make preview`, and `make build` all depend on `css`, and both air
configs run `make css` as part of their build command, so the embedded
stylesheet is always fresh while iterating. The generated `app.css` is excluded
from air's watch list — it is a build output, and watching it would make every
rebuild trigger another one.

### `make preview` - UI iteration without a database

```bash
make preview   # http://localhost:3001
```

`cmd/preview` runs the real handlers and real templates against **fake,
in-memory data**. No `.env`, no Postgres, no Neon Auth, no Sprites - so the
admin panel can be iterated on and screenshotted with nothing provisioned. It
seeds three sprites (`sandbox`, `notebook`, `workbench`) and two API keys, and
create/delete/revoke all work against the in-memory stores, so every form flow can be
exercised end to end. Changes are lost on restart.

You are auto-signed-in as `mike@andersonapps.ca` (an admin): any request without
a session cookie gets one minted for it, so no login round-trip is needed.

- `?as=<email>` switches the signed-in user and redirects back to the same path,
  e.g. `http://localhost:3001/account?as=guest@andersonapps.ca` to preview the
  non-admin views. The sprites list is visible to everyone, scoped to the sprites that
  user may reach, with the admin-only controls (add/edit/delete, the allowed
  emails column) hidden - as in production.
- `/auth/login` still renders the real login page rather than auto-signing-in,
  so it can be screenshotted. Because auto-sign-in runs on every request,
  `/auth/logout` clears the cookie but the next request simply mints a new one -
  use `?as=` to change identity instead of logging out.
- `PORT` overrides the default `3001`.

Pages worth looking at (the server prints these on start): `/dashboard`,
`/dashboard/sprites/new`, `/dashboard/sprites/sandbox/edit`, `/keys/sandbox`, `/account`,
`/auth/login`, and `/dashboard/sprites/does-not-exist/edit` for the 404 page.

The preview binary is a development tool only - the `Dockerfile` builds
`./cmd/proxy` and nothing else.

### `make dev` - the real gateway

```bash
make dev   # http://localhost:3000
```

Runs `./cmd/proxy` under air with the variables from `.env` exported into the
process (`set -a; . ./.env; set +a`), since `config.LoadFromEnv` reads the real
environment. This needs a working `DATABASE_URL`, `SESSION_SECRET`, and
`SPRITE_TOKEN`.

Copy `.env.example` to an ignored `.env` and replace placeholders. For local
subdomain testing, add `/etc/hosts` entries such as `127.0.0.1
igor.sprites.local`, set `SPRITE_DOMAIN=sprites.local` and
`APP_BASE_URL=http://sprites.local:3000`. Never commit a real `SESSION_SECRET`,
`SPRITE_TOKEN`, or `DATABASE_URL`.

### Checks and builds

```bash
make check   # make css + staleness check, then build, vet, test
make test
go build -o bin/proxy ./cmd/proxy
```

air builds into `tmp/`, which is gitignored.

## Required environment

- `APP_BASE_URL` - e.g. `https://sprites.andersonapps.ca`
- `SPRITE_DOMAIN` - bare base host, e.g. `sprites.andersonapps.ca`
- `SPRITE_ORG_ID` - Sprites org id (the hash in `<name>-<org-id>.sprites.app`), used for upstream derivation
- `DATABASE_URL` - pooled Neon Postgres connection string for the registry
- `SESSION_SECRET`
- `NEON_AUTH_BASE_URL`
- `NEON_AUTH_JWKS_URL`
- `ALLOWED_EMAILS` - admin allowlist; must be `mike@andersonapps.ca` for this deployment
- `SPRITE_TOKEN` - Sprites org token for the `*.sprites.app` upstreams and the Sprites API, stored only as a Fly secret
- `SPRITES_API_URL` - optional, default `https://api.sprites.dev`
- `CONSOLE_IDLE_TIMEOUT` - optional, default `30m`; `CONSOLE_SHELL` - optional, default `bash`

Optional cookie, header, health, logging, and port settings are documented in `.env.example`.

## Agent Skills

Invoke `private-sprite-gateway` for the end-to-end workflow. It coordinates:

- `private-sprite-service`
- `neon-gateway-auth`
- `fly-gateway-deploy`
- `verify-private-sprite-gateway`

The canonical skills follow the Agent Skills specification under `.agents/skills`.

- GitHub Copilot CLI discovers `.agents/skills` directly.
- Claude Code uses the corresponding links under `.claude/skills`.
- Hermes should add the absolute path to this repository's `.agents/skills` under `skills.external_dirs` in its profile config.

## Test versus production

The current Google provider uses Neon's shared development credentials, and transactional email (verification OTPs, magic links, password resets) is sent through Neon's shared email provider (`auth@mail.myneon.sprite`). Both are suitable for this test deployment, but production requires:

- Custom Google OAuth credentials (shared keys show Neon branding on the consent screen). GitHub already uses custom sprite credentials.
- A custom SMTP/email provider (`neon neon-auth config email-provider update`) for deliverability and branding; transactional mail currently sends from the shared `auth@mail.myneon.sprite`.
- Confirming how SMS is delivered for phone OTP on the managed deployment (shared/test sender) and whether a custom SMS provider is needed for production volume.
- Branding configuration and disabling localhost access.
- Reviewing Neon's Auth production checklist, including email verification policy (currently required, OTP method).

## Security invariants

- Never make a Sprite URL public.
- Never forward browser-supplied authorization or identity headers.
- Never parse JWT claims without signature and claim validation.
- Never deploy with an empty admin allowlist.
- Never send `SPRITE_TOKEN` anywhere but a `sprites.app` host or `SPRITES_API_URL`; it never reaches a browser.
- Console access is a subset of sprite access and is checked on every console route; websocket upgrades require a matching `Origin`.
- Never put access tokens in URLs.
- Registry upstreams must be HTTPS `*.sprites.app` URLs; validation happens at registration.
- Unregistered subdomains return `404`; sprites with an empty allowlist deny everyone.
- Paths under `/.gateway/` on a sprite host are answered by the gateway and never proxied; a wake's `path` can only name the sprite's own registered upstream.
- Never forward `X-API-Key` upstream; it is consumed at the gateway like `Authorization`.
- Never log an API key secret; log the key id only.
- API keys store a SHA-256 digest, never the secret, and are re-authorized against the sprite allowlist on every request.
