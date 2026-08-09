---
name: neon-gateway-auth
description: Configures Neon Managed Better Auth for the Fly gateway, including trusted domains, OAuth checks, JWKS discovery, and the single-user email allowlist.
compatibility: Requires the neon CLI authenticated to the linked project and network access to Neon.
---

# Neon gateway auth

Configure Neon Auth for this gateway without changing unrelated Neon services.

## Procedure

1. Run `neon status` and confirm Auth is enabled on the intended branch.
2. Run `neon neon-auth status`, `neon neon-auth domain list`, and `neon neon-auth oauth-provider list`.
3. Add the exact gateway origin, including `https://` and no trailing slash:
   `neon neon-auth domain add https://<gateway>.fly.dev`
   Do not add a wildcard for production.
4. For this test, the shared Google provider is acceptable. State clearly that shared credentials are not production-ready.
5. Read the Auth base URL and JWKS URL from Neon status/config. Never invent or derive a different branch URL.
6. Configure the gateway with exactly `ALLOWED_EMAILS=mike@andersonapps.ca`. Treat an empty allowlist as a failed deployment.
7. Confirm the gateway verifies EdDSA signatures, issuer, audience, expiry, subject, and email against the branch's JWKS.

## Browser flow

The gateway owns `/auth/login`, `/auth/complete`, and `/auth/callback`. Browser SDK requests use the gateway's same-origin `/api/auth/` proxy so Neon session-challenge cookies are first-party. Neon establishes its HTTP-only browser session; the browser retrieves a short-lived JWT and POSTs it to the gateway. Never place the JWT in a query string.

## Production boundary

Before calling this production-ready, replace shared Google credentials, configure branding, enable email verification as appropriate, and disable localhost access. Those changes are not required for this isolated test.

## Verification

- The gateway origin appears exactly once in trusted domains.
- Google is configured.
- The public JWKS endpoint responds successfully.
- A non-allowlisted verified email is rejected with `403`.
