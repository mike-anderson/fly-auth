# fly-auth

Small Go reverse proxy for Fly.io that sits on the public edge, validates **Neon Managed Better Auth** access tokens server-side, applies an optional email allowlist, strips spoofable identity headers, and forwards trusted identity headers to private Fly upstream apps.

## Architecture

- Public Fly app runs this Go proxy.
- Users authenticate with **Neon Managed Better Auth**.
- The proxy validates the Neon JWT against the Neon Auth JWKS URL and stores a signed proxy session cookie.
- Authenticated requests are proxied to configured internal Fly services only.
- Upstreams receive trusted identity headers:
  - `x-auth-user-email`
  - `x-auth-user-id`
  - `x-auth-user-name`

## Repository layout

- `cmd/proxy/main.go` - server startup and graceful shutdown
- `internal/app` - HTTP handlers, callback flow, auth gate, reverse proxy
- `internal/auth` - signed proxy session encoding and JWT verification boundary
- `internal/config` - env/config parsing
- `internal/proxy` - route matching and spoofable header stripping

## TDD sequence used

1. Red: config + route matching tests
2. Green: config loader and route selection
3. Red: auth/session boundary and malformed bearer parsing tests
4. Green: signed session handling and JWT claim extraction boundary
5. Red: unauthenticated redirect, allowlist denial, spoof stripping, trusted header injection, callback redirect validation
6. Green: HTTP handlers and reverse proxy behavior

## Neon work completed

Provisioned a dedicated Neon project and enabled Managed Better Auth:

| Item | Value |
| --- | --- |
| Org | `org-dry-violet-43013273` |
| Project | `muddy-breeze-57038090` (`fly-auth`) |
| Region | `aws-us-east-2` |
| Branch | `main` / `br-summer-rice-ax1wrmol` |
| Auth base URL | `https://ep-long-base-axn5lgsi.neonauth.c-4.us-east-2.aws.neon.tech/neondb/auth` |
| JWKS URL | `https://ep-long-base-axn5lgsi.neonauth.c-4.us-east-2.aws.neon.tech/neondb/auth/.well-known/jwks.json` |
| Localhost access | enabled |
| OAuth providers | Google shared development provider present |

## Remaining Neon/manual auth setup

Managed Better Auth is provisioned, but production sign-in still needs one of these app-facing flows:

1. **Recommended:** add a small frontend or upstream login page that signs users in with Neon Auth and redirects back to `/auth/callback?access_token=...`.
2. For production OAuth, add your real trusted domain(s) and your own provider credentials:
   ```bash
   neon neon-auth domain add https://your-app.fly.dev --project-id muddy-breeze-57038090 --branch main
   neon neon-auth oauth-provider add --provider-id google --oauth-client-id <id> --oauth-client-secret <secret> --project-id muddy-breeze-57038090 --branch main
   ```
3. Disable localhost access before production:
   ```bash
   neon neon-auth domain allow-localhost disable --project-id muddy-breeze-57038090 --branch main
   ```

## Required environment

Copy and edit:

```bash
cp .env.example .env
```

Required variables:

- `APP_BASE_URL` - public base URL of the proxy
- `SESSION_SECRET` - strong random secret for signing the proxy cookie
- `NEON_AUTH_BASE_URL`
- `NEON_AUTH_JWKS_URL`
- `ROUTE_MAP` - prefix to private Fly upstream mapping
- `ALLOWED_EMAILS` - optional allowlist

## Local commands

Run tests:

```bash
PATH=/home/mike/.local/go/go/bin:$PATH go test ./...
```

Run locally:

```bash
PATH=/home/mike/.local/go/go/bin:$PATH go run ./cmd/proxy
```

Build binary:

```bash
PATH=/home/mike/.local/go/go/bin:$PATH go build -o bin/proxy ./cmd/proxy
```

## Fly deployment

Set secrets:

```bash
fly secrets set \
  SESSION_SECRET="$(openssl rand -hex 32)" \
  APP_BASE_URL="https://<your-app>.fly.dev" \
  NEON_AUTH_BASE_URL="https://ep-long-base-axn5lgsi.neonauth.c-4.us-east-2.aws.neon.tech/neondb/auth" \
  NEON_AUTH_JWKS_URL="https://ep-long-base-axn5lgsi.neonauth.c-4.us-east-2.aws.neon.tech/neondb/auth/.well-known/jwks.json" \
  ALLOWED_EMAILS="alice@example.com,bob@example.com" \
  ROUTE_MAP="/=http://private-app.internal:8080,/docs=http://docs.internal:8080"
```

Deploy:

```bash
fly launch --no-deploy
fly deploy
```

## Security notes

- The proxy removes inbound spoofable identity headers before forwarding.
- Only configure upstreams as Fly private `.internal` services.
- The proxy session cookie is `HttpOnly` and supports `Secure` + `SameSite=Lax`.
- Redirect targets are constrained to the configured app origin.
