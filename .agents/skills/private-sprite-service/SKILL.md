---
name: private-sprite-service
description: Creates and configures the private diagnostic Fly Sprite used behind the fly-auth gateway. Use when provisioning, repairing, or inspecting the gateway's Sprite upstream.
compatibility: Requires the sprite CLI, Sprites organization access, Python 3 in the Sprite, and network access to api.sprites.dev.
---

# Private Sprite service

Provision a dedicated Sprite without modifying unrelated Sprites.

## Inputs

- Sprite name: use `fly-auth-test` unless the user supplies another purpose-specific name.
- Sprites org: use the CLI's selected org unless the user explicitly supplies one.

## Procedure

1. Run `sprite org list` and `sprite info <name>`. Authenticate with `sprite org auth` only if needed.
2. Create the Sprite with `sprite create <name> --skip-console` only when it does not exist.
3. Run `scripts/provision.sh <name>`. The script uploads the diagnostic server, creates or restarts its supervised HTTP service, and enforces private URL auth.
4. Run `sprite info <name>` and confirm URL auth is `sprite`, never `public`.
5. Verify the service from outside with a scoped org token. Feed the authorization header through `curl --config -` on stdin so the token never appears in process arguments.
6. Verify the same URL without authorization returns an authentication failure or redirect, not the diagnostic page.

## Security invariants

- Never run `sprite config update --url-auth public`.
- Never print, persist, or commit `SPRITE_TOKEN`.
- Do not expose environment variables, files, process lists, request authorization, or arbitrary headers.
- Do not destroy or repurpose an existing Sprite. In particular, leave `igor` untouched.
- Use a Sprite Service for cold-wake behavior; do not rely on `nohup` or a detached shell.

## Verification

The authenticated response must contain only `email`, `user_id`, `user_name`, `method`, and `path`. The URL must still report `url-auth: sprite`.
