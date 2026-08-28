---
name: fly-gateway-deploy
description: Deploys the Go fly-auth multi-app gateway with Neon Auth, the Postgres app registry, and wildcard sprite subdomains. Use for first deployment, secret rotation, configuration changes, or gateway recovery.
compatibility: Requires flyctl, an authenticated Fly account, Docker or a remote builder, DNS provider access for the wildcard records, and securely supplied deployment secrets.
---

# Fly gateway deploy

Deploy the public gateway while keeping every Sprite and all credentials private.

## Preflight

1. Locate `flyctl` as `fly`, `flyctl`, or `$HOME/.fly/bin/flyctl`; install from Fly's official installer only when absent.
2. Run `go test ./...`, `go build ./cmd/proxy`, and `flyctl config validate`.
3. Confirm every registered Sprite upstream is an HTTPS `*.sprites.app` URL and each Sprite reports `Auth: sprite` (`sprite info <name>`).
4. Confirm `ALLOWED_EMAILS` is exactly `mike@andersonapps.ca`.

## Required secrets

- `SESSION_SECRET`
- `APP_BASE_URL` — `https://sprites.andersonapps.ca`
- `SPRITE_DOMAIN` — `sprites.andersonapps.ca`
- `SPRITE_ORG_ID` — the org hash in `<name>-<org-id>.sprites.app`; read it from `sprite info <any-sprite>`
- `DATABASE_URL` — pooled Neon Postgres connection string for the app registry
- `NEON_AUTH_BASE_URL`
- `NEON_AUTH_JWKS_URL`
- `ALLOWED_EMAILS`
- `SPRITE_TOKEN`
- `SPRITES_API_TOKEN` — optional; a Sprites org token for `api.sprites.dev` that enables the browser console (see README "Console"). Without it the console routes return 503.

Import secrets through stdin with `flyctl secrets import`; do not put them in `fly.toml`, command arguments, logs, or tracked files. Use an org-scoped Sprites token. Never extract a browser cookie or expose the token to the user.

## DNS and certificates (one-time)

1. Add a wildcard CNAME: `*.sprites.andersonapps.ca` → `andersonapps-fly-auth.fly.dev`, plus a CNAME (or A/AAAA) for the bare `sprites.andersonapps.ca`.
2. Run `flyctl certs add 'sprites.andersonapps.ca' -a andersonapps-fly-auth` and `flyctl certs add '*.sprites.andersonapps.ca' -a andersonapps-fly-auth`.
3. The wildcard cert requires DNS-01: create the `_acme-challenge.sprites.andersonapps.ca` CNAME shown by `flyctl certs show '*.sprites.andersonapps.ca' -a andersonapps-fly-auth`, then wait for issuance (`flyctl certs list -a andersonapps-fly-auth`).

## Deploy

1. Create the Fly app only if `flyctl status -a andersonapps-fly-auth` says it does not exist.
2. Stage or import all secrets.
3. Run `flyctl deploy -a andersonapps-fly-auth --remote-only`.
4. Scale to exactly one Machine with `flyctl scale count 1 -a andersonapps-fly-auth`.
5. Check `flyctl status -a andersonapps-fly-auth`, `flyctl checks list -a andersonapps-fly-auth`, and recent logs.
6. Request `https://sprites.andersonapps.ca/healthz` and require `200`.

The registry schema (`apps` table) is created automatically at startup against `DATABASE_URL`.

## Failure rules

- Do not deploy with a public Sprite.
- Do not deploy with a missing/empty admin allowlist.
- Do not send `SPRITE_TOKEN` to any host other than HTTPS `sprites.app` or its subdomains, and do not send `SPRITES_API_TOKEN` anywhere but `https://api.sprites.dev`.
- If secret import fails, stop; never fall back to a value in source control.
