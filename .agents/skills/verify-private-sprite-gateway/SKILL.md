---
name: verify-private-sprite-gateway
description: Verifies the deployed Fly auth gateway and private Sprite boundary, including redirects, allowlisting, spoof resistance, direct-access rejection, and secret hygiene.
compatibility: Requires curl, go, git, flyctl, sprite CLI, and an interactive browser for Google OAuth.
---

# Verify private Sprite gateway

Run automated checks first, then complete the allowlisted browser check.

## Automated checks

Run `scripts/verify.sh <gateway-origin> <sprite-url>`. Supply `SPRITE_TOKEN` only through the environment. Then run:

```bash
go test ./...
git grep -nE '(SPRITE_TOKEN=.+|SESSION_SECRET=.+)' -- ':!*.example' ':!SKILL.md'
```

The script requires:

- `200` from gateway `/healthz`
- `302` from an anonymous gateway request to local `/auth/login`
- `200` from `/auth/login`
- rejection of cross-origin callback POSTs
- an auth redirect, not diagnostic content, from anonymous direct Sprite access
- diagnostic content from token-authenticated direct Sprite access

## Interactive allowlisted check

1. Open the gateway root in a browser.
2. Sign in through Google as `mike@andersonapps.ca`.
3. Require the diagnostic page to show `email=mike@andersonapps.ca` and non-empty user ID.
4. Reload after the Sprite has idled to verify cold wake.
5. Sign out and require the next root request to return to sign-in.

## Negative identity check

Unit tests must prove that a verified non-allowlisted identity receives `403`, and that browser-supplied `Authorization`, `X-Auth-User-*`, `X-Forwarded-User`, and `X-Auth-Request-*` values are stripped or overwritten.

Never weaken a failed check to make verification pass.

