# fly-auth

Go reverse proxy deployed at [andersonapps-fly-auth.fly.dev](https://andersonapps-fly-auth.fly.dev). It authenticates users with Neon Managed Better Auth, allows only `mike@andersonapps.ca`, and proxies authenticated requests to a private Fly Sprite.

## Deployed architecture

1. The public `fly-auth` Fly app serves the login flow and reverse proxy.
2. The browser calls Neon Auth through the gateway's same-origin `/api/auth/` proxy so secure session-challenge cookies are not blocked as third-party cookies.
3. Google OAuth establishes a Neon Auth browser session; the browser retrieves a short-lived Neon JWT and POSTs it to the gateway.
4. The gateway verifies the EdDSA signature, issuer, audience, expiry, subject, and email against Neon's JWKS.
5. The gateway stores the verified identity in a signed, HttpOnly proxy cookie whose lifetime cannot exceed the JWT.
6. Allowed requests are forwarded to `https://fly-auth-test-blgdk.sprites.app`.
7. The Sprite URL remains in private `sprite` auth mode. The gateway removes browser cookies and replaces inbound authorization with its Sprites org token.
8. The diagnostic service receives only these trusted identity headers:
   - `x-auth-user-email`
   - `x-auth-user-id`
   - `x-auth-user-name`

The diagnostic service displays those identity values plus request method/path. It does not expose authorization, environment variables, files, or arbitrary headers.

## Resources

| Resource | Value |
| --- | --- |
| Fly app | `andersonapps-fly-auth` |
| Gateway | `https://andersonapps-fly-auth.fly.dev` |
| Sprite | `fly-auth-test` |
| Sprite URL | `https://fly-auth-test-blgdk.sprites.app` (`Auth: sprite`) |
| Sprites org | `mike-anderson-515` |
| Neon project | `muddy-breeze-57038090` |
| Neon branch | `main` / `br-summer-rice-ax1wrmol` |
| Neon region | `aws-us-east-2` |
| Allowed user | `mike@andersonapps.ca` |

The existing Sprite `igor` is unrelated and must remain untouched.

The Fly app runs one shared-CPU Machine with `auto_stop_machines = "stop"`, automatic start enabled, and zero minimum running Machines.

## Repository layout

- `cmd/proxy` - process startup and graceful shutdown
- `internal/app` - login pages, callback flow, auth gate, and reverse proxy
- `internal/auth` - signed proxy sessions and JWKS-backed JWT validation
- `internal/config` - environment parsing and Sprite upstream constraints
- `internal/proxy` - route matching and spoofable-header stripping
- `.agents/skills` - canonical portable setup and verification skills
- `.claude/skills` - Claude Code links to the canonical skills
- `AGENTS.md` - repository-wide safety and validation instructions

## Local development

Copy `.env.example` to an ignored `.env` and replace placeholders. Never commit a real `SESSION_SECRET` or `SPRITE_TOKEN`.

```bash
PATH=/home/mike/.local/go/go/bin:$PATH go test ./...
PATH=/home/mike/.local/go/go/bin:$PATH go run ./cmd/proxy
```

Build:

```bash
PATH=/home/mike/.local/go/go/bin:$PATH go build -o bin/proxy ./cmd/proxy
```

## Required environment

- `APP_BASE_URL`
- `SESSION_SECRET`
- `NEON_AUTH_BASE_URL`
- `NEON_AUTH_JWKS_URL`
- `ALLOWED_EMAILS` - must be `mike@andersonapps.ca` for this deployment
- `ROUTE_MAP` - maps `/` to the exact private Sprite HTTPS URL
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

The current Google provider uses Neon's shared development credentials. That is suitable for this test deployment, but production requires custom Google OAuth credentials and branding. Review Neon's Auth production checklist before production use, including email verification policy and disabling localhost access.

## Security invariants

- Never make the Sprite URL public.
- Never forward browser-supplied authorization or identity headers.
- Never parse JWT claims without signature and claim validation.
- Never deploy with an empty allowlist.
- Never send the Sprite token to a non-`sprites.app` host.
- Never put access tokens in URLs.
