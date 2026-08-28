---
name: verify-private-sprite-gateway
description: Verifies the deployed Fly auth gateway and private Sprite boundary, including redirects, allowlisting, spoof resistance, direct-access rejection, and secret hygiene.
compatibility: Requires curl, go, git, flyctl, sprite CLI, and an interactive browser for Google OAuth.
---

# Verify private Sprite gateway

Run automated checks first, then complete the allowlisted browser check.

## Automated checks

Run `scripts/verify.sh <base-origin> <registered-app> <sprite-url>`, e.g.
`scripts/verify.sh https://sprites.andersonapps.ca fly-auth-test https://fly-auth-test-ORG-ID.sprites.app`.
Supply `SPRITE_TOKEN` only through the environment. Then run:

```bash
go test ./...
git grep -nE '(SPRITE_TOKEN=.+|SESSION_SECRET=.+|DATABASE_URL=postgres.+)' -- ':!*.example' ':!SKILL.md'
```

The script requires:

- `200` from the base-domain `/healthz`
- `302` from an anonymous app-subdomain request to the base-domain `/auth/login`, with `return_to` preserving the app host
- `404` from an unregistered subdomain
- `302` from an anonymous `/dashboard` request
- `200` from `/auth/login`
- rejection of cross-origin callback POSTs
- an auth redirect, not diagnostic content, from anonymous direct Sprite access
- diagnostic content from token-authenticated direct Sprite access

## Interactive allowlisted check

1. Open an app URL (`https://<name>.sprites.andersonapps.ca`) in a browser.
2. Sign in through Google as `mike@andersonapps.ca` on the base domain; require landing back on the app subdomain.
3. Require the diagnostic page to show `email=mike@andersonapps.ca` and non-empty user ID.
4. Open the dashboard at `https://sprites.andersonapps.ca/dashboard` and require the app list to render.
5. Reload after the Sprite has idled to verify cold wake.
6. Sign out and require the next app request to return to sign-in.

## Console check (when `SPRITES_API_TOKEN` is set)

1. As the admin, open `https://sprites.andersonapps.ca/console/<name>`; require the terminal to connect (status "connected · session N") and `echo ok` to print.
2. Close the tab, reopen the page, and require the session to be listed and **Attach** to resume it with its scrollback.
3. **Kill** the session and require it to disappear from the list.
4. As a user who is on `allowed_emails` but not `console_emails`, require `/console/<name>` to return 403 while `https://<name>.sprites.andersonapps.ca` still works.
5. Require `curl -s -o /dev/null -w '%{http_code}' -H 'Origin: https://evil.example' -H 'Upgrade: websocket' https://sprites.andersonapps.ca/console/<name>/ws` (with a valid session cookie) to be 403, and the same without a cookie to be 401.

## Negative identity check

Unit tests must prove that a verified non-allowlisted identity receives `403`, and that browser-supplied `Authorization`, `X-Auth-User-*`, `X-Forwarded-User`, and `X-Auth-Request-*` values are stripped or overwritten.

Never weaken a failed check to make verification pass.

