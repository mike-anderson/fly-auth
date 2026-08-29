---
name: private-sprite-gateway
description: Orchestrates end-to-end setup of private Fly Sprites behind the Neon-authenticated wildcard gateway at *.sprites.andersonapps.ca. Use when creating, repairing, or auditing the complete stack.
compatibility: Requires the sprite, neon, flyctl, Go, curl, and git CLIs plus authenticated access to the corresponding accounts.
---

# Private Sprite gateway orchestrator

Execute these project skills in order:

1. `neon-gateway-auth` — Neon Auth + registry database (`DATABASE_URL`)
2. `fly-gateway-deploy` — wildcard DNS/certs, secrets, deploy
3. `private-sprite-service` — provision or repair each private Sprite
4. `verify-private-sprite-gateway`

Record and reuse the exact resource identifiers:

- Fly app: `andersonapps-fly-auth`
- Gateway base: `https://sprites.andersonapps.ca` (dashboard + auth)
- App URLs: `https://<name>.sprites.andersonapps.ca`
- Sprite URL: read from `sprite info <name>`; the pattern is `https://<name>-<org-id>.sprites.app`, do not guess the org id
- Neon project: read from `.neon`/`neon status`
- Admin email: `mike@andersonapps.ca`

## Registering a new sprite

1. Create and provision the Sprite with the `sprite` CLI via `private-sprite-service` (Sprites are created out-of-band, never by the gateway).
2. Confirm `sprite info <name>` reports `Auth: sprite` and note its URL.
3. Register the sprite in the gateway dashboard (`https://sprites.andersonapps.ca/dashboard/sprites/new`): the subdomain label is the Sprite name; the upstream defaults to the derived `<name>-<org-id>.sprites.app` URL; set the per-sprite allowed emails.
4. Verify with `verify-private-sprite-gateway`.

## Idempotence

Inspect each resource before creating it. Reuse a matching resource, update only drifted settings, and leave unrelated resources untouched. Never destroy a Sprite, app, Neon project, user, token, or OAuth provider during a setup rerun.

## Security gates

Stop immediately if:

- any Sprite URL auth is `public`
- the admin allowlist is empty or contains another address
- JWT verification is unverified or omits signature/issuer/audience/expiry checks
- a secret appears in source, config, output, or command arguments
- the Sprite token could be sent to a non-Sprite host
- direct anonymous Sprite access returns the upstream application
- an unregistered subdomain proxies anywhere instead of returning 404

The stack is complete only after automated verification passes and the admin user completes the interactive Google OAuth check.
