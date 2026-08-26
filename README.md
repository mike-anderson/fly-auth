# fly-auth

Go multi-app auth gateway for private Fly Sprites, deployed on Fly.io. It authenticates users with Neon Managed Better Auth (Google and GitHub OAuth, email+password with OTP verification, magic links, phone/SMS OTP, password reset) and routes `<sprite>.sprites.andersonapps.ca` to the matching private Sprite, with per-app access control managed from a built-in admin dashboard.

## Architecture

1. `*.sprites.andersonapps.ca` is a wildcard CNAME to the `andersonapps-fly-auth` Fly app (wildcard cert via DNS-01).
2. The bare domain `sprites.andersonapps.ca` serves the admin dashboard and the auth flow (`/auth/*`, `/api/auth/*`).
3. A request to `https://<name>.sprites.andersonapps.ca/...` is resolved through the app registry (Neon Postgres, cached in-memory) to the Sprite's private URL `https://<name>-<org-id>.sprites.app`.
4. The browser logs in once on the base domain; the session cookie is scoped to `.sprites.andersonapps.ca` so it covers every app subdomain, and `return_to` preserves the original app host.
5. The gateway verifies the Neon EdDSA JWT (signature, issuer, audience, expiry, subject, email), then issues a signed, HttpOnly proxy session cookie.
6. Per-app access is enforced from the registry: each app has its own `allowed_emails` list. An unlisted user gets `403`; an unregistered subdomain gets `404`.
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

**Create account** collects name, email (required), phone (optional), password (optional). A phone number provided at sign-up is stored on the auth profile so phone OTP can sign the user in later. If the password is left blank, the account is created passwordlessly: the user receives a magic link, and email verification is confirmed on first password sign-in. Server-side gating is unchanged: the JWT must carry a verified email (`emailVerified`), and the user must be an admin (`ALLOWED_EMAILS`) or hold at least one app grant, or the gateway rejects with `403`. Open IdP sign-up does not weaken this.

All methods funnel through `/auth/complete`, which exchanges the Neon session for a JWT and POSTs it to `/auth/callback`.

## App registry and dashboard

The registry lives in the existing Neon Postgres project (table `apps`, auto-created at boot). The dashboard on the base domain lets admins (the `ALLOWED_EMAILS` list) add, edit, and delete apps: name (subdomain label), upstream URL (auto-derived from `SPRITE_ORG_ID` when blank), and per-app allowed emails.

All HTML lives in `internal/web/templates`, embedded in the binary: `layout.html` (drawer, navbar, flash), `partials/`, one file per page under `pages/`, and the standalone `auth.html` for the login flow. CSS and browser JS are embedded too, under `internal/web/static`, and served from `/static/` with a 5-minute cache. Styling is [daisyUI 5.7.22](https://daisyui.com) loaded from jsDelivr, with [htmx 2.0.10](https://htmx.org) for server-rendered fragment swaps (delete app, revoke key) and the [Alpine 3.16.3 CSP build](https://alpinejs.dev/advanced/csp) for local UI state such as the dark-mode toggle. The CSP build keeps `'unsafe-eval'` off pages that mint API keys, so Alpine components are registered in `static/app.js` and templates only name them. Nothing is vendored or compiled: the only build step remains `go build`.

Adding a page is four touches: a template in `internal/web/templates/pages/`, a view struct plus handler, a `mux` line in `internal/app/app.go`, and a `web.NavItem` in `internal/app/views.go`.

Sprites themselves are created out-of-band with the `sprite` CLI (see the `private-sprite-service` skill); the dashboard only records routing and access. A user must be an admin or hold at least one app grant to sign in at all.

## API keys

Machine clients reach an app with a key instead of a browser session:

```bash
curl -H "X-API-Key: sk_<id>_<secret>" https://<app>.sprites.andersonapps.ca/
```

Any signed-in user mints their own keys at `/account/keys`, choosing one app they already have access to, an optional label, and an expiry (30/90/365 days, or never). The secret is shown exactly once at creation and is never recoverable — only its SHA-256 digest is stored, in the `api_keys` table (auto-created at boot, foreign-keyed to `apps` so deleting an app drops its keys).

A key is scoped to one `(user, app)` pair and is never more powerful than the user who minted it: every request still re-checks that app's `allowed_emails`. There are three ways to kill one:

| Action | Takes effect |
| --- | --- |
| Revoke the key at `/account/keys` | Immediately on the machine serving the revoke; see the caveat below |
| Remove the user from the app's allowed emails | Within 30s (registry cache TTL), on every machine |
| Delete the app | Immediately (cascades) |

**Cache caveat.** Key lookups are cached in memory for 5 minutes to keep a database round-trip off the proxy hot path, and revoking evicts the entry only on the machine that served the revoke. The gateway runs a single machine today (`min_machines_running = 0`), so revocation is effectively immediate — but if it is ever scaled past one machine, a revoked key can keep working on the others for up to 5 minutes. Removing the user from `allowed_emails` is the fast, global kill switch, because that path re-reads the shared registry.

Keys authenticate app subdomains only. They do nothing on the dashboard, the account page, or `/api/auth/*`, and the header is stripped at the gateway so it never reaches a Sprite. An invalid key returns a JSON `401`, never an HTML login redirect.

## Resources

| Resource | Value |
| --- | --- |
| Fly app | `andersonapps-fly-auth` |
| Gateway base | `https://sprites.andersonapps.ca` |
| App pattern | `https://<name>.sprites.andersonapps.ca` |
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
- `internal/apikey` - API keys: generation, verification, Postgres store, 5-minute cache
- `internal/app` - login pages, callback flow, auth gate, admin dashboard, API key page, and reverse proxy
- `internal/auth` - signed proxy sessions and JWKS-backed JWT validation
- `internal/config` - environment parsing, sprite-domain host matching, upstream constraints
- `internal/proxy` - spoofable-header stripping
- `internal/registry` - app registry: Postgres store, in-memory cache, name/upstream validation
- `internal/web` - embedded templates and static assets, plus the renderer (layout, nav, flash, CSP)
- `.agents/skills` - canonical portable setup and verification skills
- `.claude/skills` - Claude Code links to the canonical skills
- `AGENTS.md` - repository-wide safety and validation instructions

## Local development

Copy `.env.example` to an ignored `.env` and replace placeholders. For local subdomain testing, add `/etc/hosts` entries such as `127.0.0.1 igor.sprites.local`, set `SPRITE_DOMAIN=sprites.local` and `APP_BASE_URL=http://sprites.local:3000`. Never commit a real `SESSION_SECRET`, `SPRITE_TOKEN`, or `DATABASE_URL`.

```bash
PATH=/home/mike/.local/go/go/bin:$PATH go test ./...
PATH=/home/mike/.local/go/go/bin:$PATH go run ./cmd/proxy
```

Build:

```bash
PATH=/home/mike/.local/go/go/bin:$PATH go build -o bin/proxy ./cmd/proxy
```

## Required environment

- `APP_BASE_URL` - e.g. `https://sprites.andersonapps.ca`
- `SPRITE_DOMAIN` - bare base host, e.g. `sprites.andersonapps.ca`
- `SPRITE_ORG_ID` - Sprites org id (the hash in `<name>-<org-id>.sprites.app`), used for upstream derivation
- `DATABASE_URL` - pooled Neon Postgres connection string for the registry
- `SESSION_SECRET`
- `NEON_AUTH_BASE_URL`
- `NEON_AUTH_JWKS_URL`
- `ALLOWED_EMAILS` - admin allowlist; must be `mike@andersonapps.ca` for this deployment
- `SPRITE_TOKEN` - Sprites org token, stored only as a Fly secret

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

The current Google provider uses Neon's shared development credentials, and transactional email (verification OTPs, magic links, password resets) is sent through Neon's shared email provider (`auth@mail.myneon.app`). Both are suitable for this test deployment, but production requires:

- Custom Google OAuth credentials (shared keys show Neon branding on the consent screen). GitHub already uses custom app credentials.
- A custom SMTP/email provider (`neon neon-auth config email-provider update`) for deliverability and branding; transactional mail currently sends from the shared `auth@mail.myneon.app`.
- Confirming how SMS is delivered for phone OTP on the managed deployment (shared/test sender) and whether a custom SMS provider is needed for production volume.
- Branding configuration and disabling localhost access.
- Reviewing Neon's Auth production checklist, including email verification policy (currently required, OTP method).

## Security invariants

- Never make a Sprite URL public.
- Never forward browser-supplied authorization or identity headers.
- Never parse JWT claims without signature and claim validation.
- Never deploy with an empty admin allowlist.
- Never send the Sprite token to a non-`sprites.app` host.
- Never put access tokens in URLs.
- Registry upstreams must be HTTPS `*.sprites.app` URLs; validation happens at registration.
- Unregistered subdomains return `404`; apps with an empty allowlist deny everyone.
- Never forward `X-API-Key` upstream; it is consumed at the gateway like `Authorization`.
- Never log an API key secret; log the key id only.
- API keys store a SHA-256 digest, never the secret, and are re-authorized against the app allowlist on every request.
