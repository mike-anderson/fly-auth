# Agent instructions

This repository deploys a public Go multi-app authentication gateway in front of private Fly Sprites. Apps are routed by subdomain: `<sprite>.sprites.andersonapps.ca` → the registered private Sprite URL. The admin allowlist contains only `mike@andersonapps.ca`; per-app access lists live in the registry (Neon Postgres) and are managed through the gateway's dashboard.

Use the canonical Agent Skills in `.agents/skills`, especially `private-sprite-gateway`. Claude Code mirrors these from `.claude/skills`. Hermes should add this repository's `.agents/skills` directory to `skills.external_dirs`.

Security invariants:

- Keep every Sprite URL in `sprite` auth mode; never make one public.
- Never print, commit, or place `SPRITE_TOKEN`, `SPRITES_API_TOKEN`, `SESSION_SECRET`, or `DATABASE_URL` in command arguments. `.env` values may contain spaces (Fly macaroons do); read them with grep/cut rather than sourcing the file.
- Only inject the Sprite token into HTTPS `sprites.app` upstream requests. `SPRITES_API_TOKEN` (a different credential) goes only to `SPRITES_API_URL` (`https://api.sprites.dev`), server-side, from the console routes.
- Strip browser cookies before proxying to a Sprite. Use `/api/auth/` only as the same-origin Neon Auth proxy.
- Never use unverified JWT claims. Validate Neon EdDSA signatures, issuer, audience, expiration, subject, and email.
- Keep `ALLOWED_EMAILS=mike@andersonapps.ca`; an empty allowlist is invalid for deployment. This list is the admin allowlist; per-app access is enforced from the registry.
- Registry upstreams must validate as HTTPS `*.sprites.app` URLs; never store or route to other hosts.
- Leave unrelated Sprites, including `igor`, untouched unless they are explicitly registered through the dashboard.

Validate Go changes with:

```bash
PATH=/home/mike/.local/go/go/bin:$PATH go test ./...
PATH=/home/mike/.local/go/go/bin:$PATH go build ./cmd/proxy
```

Locate Fly CLI at `$HOME/.fly/bin/flyctl` when it is not on `PATH`. Use `flyctl secrets import` over stdin for secret updates.
