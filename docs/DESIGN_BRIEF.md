# fly-auth — design brief

## What the app is

fly-auth is a small authentication gateway that sits in front of private Fly "Sprites" (per-project dev machines). Every sprite is reachable at `<name>.sprites.andersonapps.ca`; the gateway checks who you are, decides whether you're allowed into that sprite, and proxies you through. The web UI is the admin/self-service layer on top of that: it is deliberately secondary to the proxy, so it should feel like a calm, compact control panel — not a product marketing surface.

Two kinds of people use it:

- **Admin** (currently one person). Registers sprites as "apps", sets which emails may reach each one, and can do everything a user can.
- **User**. Someone granted access to one or more apps. Can sign in, manage their own account, and mint API keys for machine access to the apps they're allowed into.

Brand: name is **fly-auth**. Tone: quiet, technical, trustworthy. Primary colour is **purple** (light theme ≈ `#7c3aed`, dark theme ≈ `#a78bfa`). Both a light and a dark theme are required; the app follows the OS setting and has a manual toggle in the top bar.

## Technical constraints that shape the design

- Server-rendered HTML styled with **Tailwind CSS 4 + daisyUI 5**, compiled ahead of time by the standalone Tailwind CLI (no Node) from `internal/web/css/input.css`. Tailwind utilities and daisyUI components are both available; the custom theme, tokens and the few bespoke component classes are documented in `docs/UI_CLASSES.md`. The compiled CSS is tree-shaken, so class names must appear literally in templates.
- No JavaScript framework. Small interactions use **htmx** (server returns updated HTML fragments) and **Alpine.js** (CSP build: no inline expressions). Anything that needs rich client state is out of scope.
- No icon font. Icons are inline SVG (currently: hamburger, sun, moon).
- Strict CSP: no inline `<script>` or `style=""` attributes.
- Must work on mobile. Sidebar collapses to a hamburger under 1024 px; tables scroll horizontally inside their container.
- Every form must work without JavaScript (plain POST + redirect); JS only enhances.

## Global layout (all signed-in pages)

- **Top bar**: hamburger (mobile only) · brand "fly-auth" (links home) · right side: theme toggle (sun/moon swap) · user menu showing the signed-in email, dropdown with *Account* and *Log out*.
- **Left sidebar** (persistent ≥1024 px, drawer on mobile): menu with *Apps* (admin only), *API keys*, *Account*. Current page highlighted.
- **Content area**: max-width ~64 rem, centred, ~1.25 rem vertical rhythm between blocks.
- **Flash banner** (optional, top of content): one-line success message after a redirect ("App saved.", "App deleted.", "API key revoked.").
- **Confirm modal** (shared): title-less dialog with the question text and *Cancel* / *OK*; used before destructive actions.
- Page `<h1>` is 1.5 rem semibold; sections use 1.125 rem `<h2>`.

## Pages

### 1. Sign in — `/auth/login` (no layout; standalone centred card)

Single card (~26 rem wide) centred on the page, no sidebar or top bar. The whole flow happens inside this one card by showing/hiding sections; the URL never changes.

Structure, top to bottom:

1. Heading: **Sign in**
2. Social buttons (full-width, outline): *Continue with Google*, *Continue with GitHub*
3. Divider: "or"
4. Two tabs: **Sign in** (default) · **Create account**
5. **Sign in tab**
   - Email, Password fields → primary button *Sign in*
   - Three text-link actions beneath: *Email me a sign-in link instead* (magic link) · *Use a phone code instead* (switches the form to a single Phone-number field + *Sign in*) · *Forgot password?*
6. **Create account tab**
   - Name, Email, Phone (optional — "enables sign-in by text message code"), Password (optional — "you can always sign in with an email link instead") → primary *Create account*
7. **Verification code state** (replaces the card body): "Enter the verification code sent to you." · Code input (numeric, one-time-code) · primary *Verify* · link *Resend code*. Used after sign-up (email OTP), phone sign-in, and password reset.
8. **New password state**: "Choose a new password for your account." · New password · primary *Reset password*.
9. Status line at the bottom: muted grey for progress ("Sending code…"), red for errors.

There is also `/auth/complete` — same card, heading **Completing sign-in**, body is just "Completing sign-in…" while the session is established. Think of it as a loading state.

### 2. Apps (dashboard) — `/dashboard`, admin only

Purpose: the registry of sprites the gateway knows about.

- Header row: **Sprite apps** · primary button *Add app* (right-aligned)
- Table (zebra): **Name** (link to `https://<name>.sprites.andersonapps.ca`) · **Upstream** (monospace URL) · **Allowed emails** (comma-separated) · actions: small *Edit* button, small red *Delete* button.
- Empty state: muted "No apps registered yet."
- *Delete* opens the confirm modal ("Delete app X? The sprite itself is not destroyed."); on confirm only the table re-renders (htmx), no full page reload.

### 3. Add / Edit app — `/dashboard/new`, `/dashboard/apps/<name>/edit`, admin only

Purpose: a single form to register or update an app.

- Heading: **Add app** or **Edit app <name>**
- Validation error (if any): red alert above the form.
- Card-style form with three fields, each with a legend and a muted helper line:
  - **Name** — "Subdomain label; lowercase letters, digits, hyphens." (read-only when editing)
  - **Upstream URL** — "Leave blank to derive https://<name>-<org>.sprites.app"
  - **Allowed emails** — "Comma-separated."
- Primary *Save*. Success redirects to Apps with the "App saved." flash.

### 4. API keys — `/account/keys`, any signed-in user

Purpose: mint and revoke long-lived keys so scripts/CI can reach an app without a browser login. A key is scoped to exactly one app.

- Heading: **API keys**
- Explanatory paragraph: "Send a key as the `X-API-Key` header to reach an app without a browser sign-in. Each key works for one app only, and stops working if you lose access to that app."
- Error alert (red) if creation failed.
- **New-key banner** (warning/amber, shown once right after creating a key): "Copy this key now — it will not be shown again." followed by the key in monospace. This is the most important moment on the page; make it unmissable.
- Table (zebra): **App** · **Label** (or "—") · **ID** (muted monospace) · **Created** · **Expires** (date or "never") · small red *Revoke* (confirm modal, table re-renders in place).
- Empty state: "No API keys yet."
- **Create a key** card-form: App (select of the apps this user may access) · Label (optional, "helps you tell keys apart") · Expires (30 days / 90 days [default] / 365 days / Never) · primary *Create key*.
- If the user has no apps: muted "You do not have access to any apps yet, so there is nothing to create a key for." instead of the form.

### 5. Account — `/account`, any signed-in user

Purpose: self-service credentials. Talks to the auth service directly from the browser; results show in a status line, not a page reload.

- Header row: **Account** · right side: muted email · small *API keys* button · small *Log out* button
- Card-form **Update password**: Current password · New password · Confirm new password · primary *Update password*
- Card-form **Update phone number**: Phone number · primary *Save phone number*
- Status line under the forms (grey for success, red for errors).

### 6. Error page — any browser-route failure (403, 404, 502…)

Inside the normal layout so the user isn't stranded: heading with a red status badge (e.g. **403** Forbidden), a red alert with a plain-language sentence ("Admin access is required for this page."), and a primary *Back home* button.

### 7. Planned: Console — `/console/<app>` (not built yet; design for it)

A permission-gated browser terminal (xterm.js) attached to a sprite. Expect: heading **<app> console** with an *admin* badge, a full-width dark terminal panel filling the remaining viewport height, and a thin toolbar (connection status dot, reconnect, clear). Should reuse the same layout/sidebar; it may be linked per-row from the Apps table rather than from the sidebar.

## Things to keep

- Element IDs on the sign-in and account pages are wired to JavaScript and tests; visual redesign is fine, restructuring the DOM is not.
- Heading text "Sprite apps", "Update password", "Update phone number", "Log out" are asserted by tests.
- Destructive buttons are red (`btn-error`); the single primary action per page is purple.
