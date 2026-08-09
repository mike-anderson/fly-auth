---
name: fly-gateway-deploy
description: Deploys the Go fly-auth gateway with Neon Auth and a private Sprite upstream. Use for first deployment, secret rotation, configuration changes, or gateway recovery.
compatibility: Requires flyctl, an authenticated Fly account, Docker or a remote builder, and securely supplied deployment secrets.
---

# Fly gateway deploy

Deploy the public gateway while keeping the Sprite and all credentials private.

## Preflight

1. Locate `flyctl` as `fly`, `flyctl`, or `$HOME/.fly/bin/flyctl`; install from Fly's official installer only when absent.
2. Run `go test ./...`, `go build ./cmd/proxy`, and `flyctl config validate`.
3. Confirm the route target is an exact HTTPS `*.sprites.app` URL and the Sprite reports `Auth: sprite`.
4. Confirm `ALLOWED_EMAILS` is exactly `mike@andersonapps.ca`.

## Required secrets

- `SESSION_SECRET`
- `APP_BASE_URL`
- `NEON_AUTH_BASE_URL`
- `NEON_AUTH_JWKS_URL`
- `ALLOWED_EMAILS`
- `ROUTE_MAP`
- `SPRITE_TOKEN`

Import secrets through stdin with `flyctl secrets import`; do not put them in `fly.toml`, command arguments, logs, or tracked files. Use an org-scoped Sprites token. Never extract a browser cookie or expose the token to the user.

## Deploy

1. Create the Fly app only if `flyctl status -a andersonapps-fly-auth` says it does not exist.
2. Stage or import all secrets.
3. Run `flyctl deploy -a andersonapps-fly-auth --remote-only`.
4. Scale to exactly one Machine with `flyctl scale count 1 -a andersonapps-fly-auth`.
5. Check `flyctl status -a andersonapps-fly-auth`, `flyctl checks list -a andersonapps-fly-auth`, and recent logs.
6. Request `/healthz` and require `200`.

## Failure rules

- Do not deploy with a public Sprite.
- Do not deploy with a missing/empty allowlist.
- Do not send `SPRITE_TOKEN` to any host other than HTTPS `sprites.app` or its subdomains.
- If secret import fails, stop; never fall back to a value in source control.
