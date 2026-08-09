---
name: private-sprite-gateway
description: Orchestrates end-to-end setup of a private Fly Sprite behind the Neon-authenticated Fly gateway. Use when creating, repairing, or auditing the complete stack.
compatibility: Requires the sprite, neon, flyctl, Go, curl, and git CLIs plus authenticated access to the corresponding accounts.
---

# Private Sprite gateway orchestrator

Execute these project skills in order:

1. `private-sprite-service`
2. `neon-gateway-auth`
3. `fly-gateway-deploy`
4. `verify-private-sprite-gateway`

Record and reuse the exact resource identifiers:

- Fly app: `andersonapps-fly-auth`
- Gateway: `https://andersonapps-fly-auth.fly.dev`
- Sprite: `fly-auth-test`
- Sprite URL: read from `sprite info fly-auth-test`; do not guess it
- Neon project: read from `.neon`/`neon status`
- Allowed email: `mike@andersonapps.ca`

## Idempotence

Inspect each resource before creating it. Reuse a matching resource, update only drifted settings, and leave unrelated resources untouched. Never destroy a Sprite, app, Neon project, user, token, or OAuth provider during a setup rerun.

## Security gates

Stop immediately if:

- Sprite URL auth is `public`
- the allowlist is empty or contains another address
- JWT verification is unverified or omits signature/issuer/audience/expiry checks
- a secret appears in source, config, output, or command arguments
- the Sprite token could be sent to a non-Sprite host
- direct anonymous Sprite access returns the diagnostic application

The stack is complete only after automated verification passes and the allowlisted user completes the interactive Google OAuth check.
