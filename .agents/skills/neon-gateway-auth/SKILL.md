---
name: neon-gateway-auth
description: Configures Neon Managed Better Auth for the Fly gateway, including trusted domains for the wildcard sprite domain, Google/GitHub OAuth, email/password with OTP verification, magic links, phone/SMS OTP, password reset, JWKS discovery, and the admin email allowlist.
compatibility: Requires the neon CLI authenticated to the linked project and network access to Neon.
---

# Neon gateway auth

Configure Neon Auth for this gateway without changing unrelated Neon services.

## Procedure

1. Run `neon status` and confirm Auth is enabled on the intended branch.
2. Run `neon neon-auth status`, `neon neon-auth domain list`, `neon neon-auth oauth-provider list`, and `neon neon-auth plugins list`.
3. Add the gateway base origin, including `https://` and no trailing slash:
   `neon neon-auth domain add https://sprites.andersonapps.ca`
   The login and `/api/auth/` proxy flow run on the base domain only, so the bare origin is sufficient; add the wildcard origin only if a flow ever initiates from an app subdomain.
4. For this test, the shared Google provider is acceptable. State clearly that shared credentials are not production-ready.
5. Read the Auth base URL and JWKS URL from Neon status/config. Never invent or derive a different branch URL.
6. Configure the gateway with exactly `ALLOWED_EMAILS=mike@andersonapps.ca`. This is the admin allowlist (dashboard + sign-in gate); per-app access lists live in the Postgres registry and are managed through the dashboard. Treat an empty admin allowlist as a failed deployment.
7. Confirm the gateway verifies EdDSA signatures, issuer, audience, expiry, subject, and email against the branch's JWKS.
8. Provision the registry database: create (or reuse) a branch in the existing Neon project and take its pooled connection string as `DATABASE_URL`. The gateway creates the `apps` table at startup.

## Enabled auth methods (managed Better Auth)

Inspect with `neon neon-auth plugins list` and `neon neon-auth config email-password get`. Current state:

| Method | Managed support | State | Notes |
| --- | --- | --- | --- |
| Email + password | yes (`config email-password update`) | enabled | sign-up open at IdP; `require-email-verification=true`, method `otp`, `send-verification-email-on-sign-up=true`, `auto-sign-in-after-verification=true` |
| Email verification | yes | required | OTP method; OTP emailed on sign-up; resend via `emailOtp.sendVerificationOtp` |
| Password reset | yes (no CLI toggle; part of email/password + email provider) | works | endpoint is `/request-password-reset` (the legacy `/forget-password` alias 404s on this version); user lands on `/auth/login?token=...` |
| Magic link | yes (`plugins get magic_link`) | enabled | `signIn.magicLink`, 5-minute expiry, sign-up allowed |
| Phone/SMS OTP | yes (`plugins get phone_number`) | enabled; exposed in the gateway UI | "Use a phone code instead" on the sign-in tab (`phoneNumber.sendOtp` + `phoneNumber.verify`). Accounts link phone to an email profile: sign-up accepts an optional `phoneNumber` (stored on the user; verified on first phone-OTP sign-in). The gateway JWT verifier requires an `email` claim, so phone-only accounts (created purely via phone sign-up) can never pass the gate - keep account creation email-first. |
| Social: google | yes | enabled | Neon shared dev credentials (Neon branding on consent screen) |
| Social: github | yes (`oauth-provider add --provider-id github`) | enabled | custom OAuth app credentials |
| Social: vercel | yes (`oauth-provider add --provider-id vercel`) | not enabled | needs real client ID/secret from the provider; no shared app |
| Organization plugin | yes | enabled | not used by the gateway |

Key CLI commands:

```bash
neon neon-auth config email-password update --send-verification-email-on-sign-up=true
neon neon-auth config email-password get
neon neon-auth plugins list
neon neon-auth plugins get <magic_link|phone_number|email_and_password|email_provider|organization>
neon neon-auth oauth-provider add --provider-id github --oauth-client-id ... --oauth-client-secret ...
```

There is no CLI toggle for magic link or phone number beyond what `plugins list/get` reports; they are enabled by default on this managed deployment. If a method cannot be enabled, check the Neon API via `neon api <path>` and the docs at neon.com/docs/auth - the managed layer exposes only a subset of self-hosted Better Auth config.

## Browser flow

The gateway owns `/auth/login`, `/auth/complete`, and `/auth/callback` on the base domain. Browser SDK requests use the gateway's same-origin `/api/auth/` proxy so Neon session-challenge cookies are first-party. Neon establishes its HTTP-only browser session; the browser retrieves a short-lived JWT and POSTs it to the gateway. Never place the JWT in a query string. The session cookie is scoped to `.sprites.andersonapps.ca` so one login covers all app subdomains.

The login page (template + `handleAuthClient` in `internal/app/app.go`, using `@neondatabase/neon-js@0.6.2-beta/auth` via esm.sh) leads with social sign-in (Google, GitHub), then a sign-in/create-account tab toggle. Sign-in offers email+password with a "Use a phone code instead" toggle (phone OTP), "Email me a sign-in link instead" (magic link), and forgot/reset password. Create account collects name, email, optional phone (stored on the auth profile), optional password (blank = magic-link account creation). All methods end by navigating to `/auth/complete`, which fetches the JWT and POSTs it to `/auth/callback`.

## Production boundary

Before calling this production-ready:

- Replace shared Google credentials with a custom OAuth client (shared keys show Neon branding). GitHub already uses custom credentials.
- Configure a custom email/SMTP provider (`neon neon-auth config email-provider update`); transactional mail currently sends from the shared `auth@mail.myneon.app`.
- Confirm SMS delivery for phone OTP on the managed deployment (shared/test sender); evaluate a custom SMS provider for production volume.
- Configure branding and disable localhost access (`neon neon-auth domain allow-localhost`).
- Review email verification policy (currently required via OTP).

Those changes are not required for this isolated test.

## Verification

- The base gateway origin appears exactly once in trusted domains.
- Google is configured.
- `neon neon-auth config email-password get` shows enabled, verification required (otp), and verification email on sign-up.
- The public JWKS endpoint responds successfully.
- A non-allowlisted verified email with no app grant is rejected with `403`.
