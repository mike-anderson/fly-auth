# Agent instructions

This repository deploys a public Go authentication gateway in front of a private Fly Sprite. The only allowed user is `mike@andersonapps.ca`.

Use the canonical Agent Skills in `.agents/skills`, especially `private-sprite-gateway`. Claude Code mirrors these from `.claude/skills`. Hermes should add this repository's `.agents/skills` directory to `skills.external_dirs`.

Security invariants:

- Keep the Sprite URL in `sprite` auth mode; never make it public.
- Never print, commit, or place `SPRITE_TOKEN` or `SESSION_SECRET` in command arguments.
- Only inject the Sprite token into HTTPS `sprites.app` upstream requests.
- Strip browser cookies before proxying to the Sprite. Use `/api/auth/` only as the same-origin Neon Auth proxy.
- Never use unverified JWT claims. Validate Neon EdDSA signatures, issuer, audience, expiration, subject, and email.
- Keep `ALLOWED_EMAILS=mike@andersonapps.ca`; an empty allowlist is invalid for deployment.
- Leave unrelated Sprites, including `igor`, untouched.

Validate Go changes with:

```bash
PATH=/home/mike/.local/go/go/bin:$PATH go test ./...
PATH=/home/mike/.local/go/go/bin:$PATH go build ./cmd/proxy
```

Locate Fly CLI at `$HOME/.fly/bin/flyctl` when it is not on `PATH`. Use `flyctl secrets import` over stdin for secret updates.
