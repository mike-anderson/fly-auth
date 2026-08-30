# fly-auth — design brief

## What the app is

fly-auth is a small authentication gateway that sits in front of private Fly "Sprites" (per-project dev machines). Every sprite is reachable at `<name>.sprites.andersonapps.ca`; the gateway checks who you are, decides whether you're allowed into that sprite, and proxies you through. The web UI is the admin/self-service layer on top of that: it is deliberately secondary to the proxy, so it should feel like a calm, compact control panel — not a product marketing surface.

Two kinds of people use it:

- **Admin** (currently one person). Registers sprites as "sprites", sets which emails may reach each one, and can do everything a user can.
- **User**. Someone granted access to one or more sprites. Can sign in, manage their own account, and mint API keys for machine access to the sprites they're allowed into.

Brand: name is **fly-auth**. Tone: quiet, technical, trustworthy. Primary colour is **purple** (light theme ≈ `#7c3aed`, dark theme ≈ `#a78bfa`). Both a light and a dark theme are required; the app follows the OS setting and has a manual toggle in the top bar.

## Technical constraints that shape the design

- Server-rendered HTML styled with **Tailwind CSS 4 + daisyUI 5**, compiled ahead of time by the standalone Tailwind CLI (no Node) from `internal/web/css/input.css`. Tailwind utilities and daisyUI components are both available; the custom theme, tokens and the few bespoke component classes are documented in `docs/UI_CLASSES.md`. The compiled CSS is tree-shaken, so class names must appear literally in templates.
- No JavaScript framework. Forms post and redirect; local UI state uses **Alpine.js** (CSP build: expressions are interpreted, never `eval`ed — operators, ternaries and method calls work; arrow functions do not). Anything that needs rich client state is out of scope.
- No icon font. Icons are inline SVG (currently: sun, moon, monitor, and the section/crumb glyphs).
- Strict CSP: no inline `<script>` or `style=""` attributes.
- Must work on mobile. There is no sidebar at any width; tables scroll horizontally inside their container.
- Every form must work without JavaScript (plain POST + redirect); JS only enhances.

## Global layout (all signed-in pages)

- **Top bar**: brand "SPRITES" (links to the sprites list) · right side: theme toggle (system/sun/moon cycle) · user menu showing the signed-in email, dropdown with *Account* and *Log out*.
- **No site menu.** Every page is reached from the brand link, the account dropdown, or the sprites list; sprite-scoped pages (console, files, API keys, sprite edit) carry a two-step trail instead, *\<sprite\> › \<page\>*, where both steps are menus: the first switches sprite, the second switches page. You see a sprite if you have any access to it, and a page if you hold it on any sprite — so a combination you do not hold is offered dimmed with a lock, and following it lands on a 403 that keeps both menus rather than dead-ending.
- **Content area**: max-width ~64 rem, ~1.25 rem vertical rhythm between blocks.
- **Flash banner** (optional, top of content): one-line success message after a redirect ("Sprite saved.", "Sprite deleted.", "API key revoked.").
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

### 2. Sprites (dashboard) — `/dashboard`, any signed-in user

Purpose: the sprites the viewer can reach, and for an admin the registry of every sprite. It is the landing page and the jumping-off point to each sprite's console and keys.

- Header row: **Sprites** · primary button *Add sprite* (right-aligned, admin only)
- Table (zebra): **Name** (link to `https://<name>.sprites.andersonapps.ca`) · **Allowed emails** (comma-separated, admin only) · actions: *Console* (only where the viewer holds TTY access), *API keys*, and admin-only *Edit* and red *Delete*. The upstream URL is deliberately not shown.
- Empty state: muted "No sprites registered yet." for an admin, "You do not have access to any sprites yet." otherwise.
- *Delete* opens the confirm modal ("Delete sprite X? The sprite itself is not destroyed."); on confirm the form posts and the page reloads with a flash.

### 3. Add / Edit sprite — `/dashboard/sprites/new`, `/dashboard/sprites/<name>/edit`, admin only

Purpose: a single form to register or update a sprite.

- Heading: **Add sprite** or **Edit sprite <name>**
- Validation error (if any): red alert above the form.
- First card, two fields, each with a legend and a muted helper line:
  - **Name** — "Subdomain label; lowercase letters, digits, hyphens." (read-only when editing)
  - **Upstream URL** — "Leave blank to derive https://<name>-<org>.sprites.app"
- Second card, **Allowed emails**: a suggestion combobox plus *Add*, then a table with one row per person. The combobox filters every address already known to the gateway as you type, is drivable by keyboard (arrows highlight, Enter takes the highlight or the typed text, Escape closes), and accepts an address nobody has used before. The table has an `EMAIL | CONSOLE | FILES` header row; each row carries the address and two checkboxes, **Console** and **Files**, plus a red remove button. Both are checkboxes rather than separate lists because each can only ever be a subset of the allowed list; removing a person takes their console and files grants with them. Empty state: "No one added yet — start typing an email above."
- Without JavaScript the same section degrades to three labelled comma-separated inputs (*Allowed*, *Console*, *Files*), which are the fields actually submitted.
- Primary *Save*. Success redirects to Sprites with the "Sprite saved." flash.

### 4. API keys — `/keys/<sprite>`, anyone with access to that sprite

Purpose: mint and revoke long-lived keys so scripts/CI can reach one sprite without a browser login. The page is sprite-scoped, like the console, and lists only the viewer's own keys for that sprite.

- Trail: *\<sprite\> › API keys*
- Heading: **API keys**
- Explanatory paragraph: "Send a key as the `X-API-Key` header to reach **<sprite>** without a browser sign-in. These keys work for this sprite only, and stop working if you lose access to it."
- Error alert (red) if creation failed.
- **New-key banner** (warning/amber, shown once right after creating a key): "Copy this key now — it will not be shown again." followed by the key in monospace. This is the most important moment on the page; make it unmissable.
- Table (zebra): **Label** (or "—") · **ID** (muted monospace) · **Created** · **Expires** (date or "never") · small red *Revoke* (confirm modal, table re-renders in place).
- Empty state: "No API keys for \<sprite\> yet."
- **Create a key** card-form: Label (optional, "helps you tell keys apart") · Expires (30 days / 90 days [default] / 365 days / Never) · primary *Create key*. The sprite is the route, so there is no sprite picker.

### 5. Account — `/account`, any signed-in user

Purpose: self-service credentials. Talks to the auth service directly from the browser; results show in a status line, not a page reload.

- Header row: **Account** · right side: muted email · small *API keys* button · small *Log out* button
- Card-form **Update password**: Current password · New password · Confirm new password · primary *Update password*
- Card-form **Update phone number**: Phone number · primary *Save phone number*
- Status line under the forms (grey for success, red for errors).

### 6. Error page — any browser-route failure (403, 404, 502…)

Inside the normal layout so the user isn't stranded: heading with a red status badge (e.g. **403** Forbidden), a red alert with a plain-language sentence ("Admin access is required for this page."), and a primary *Back home* button.

### 7. Planned: Console — `/console/<sprite>` (not built yet; design for it)

A permission-gated browser terminal (xterm.js) attached to a sprite. Expect: heading **<sprite> console** with an *admin* badge, a full-width dark terminal panel filling the remaining viewport height, and a thin toolbar (connection status dot, reconnect, clear). Reuses the shared layout and is linked per-row from the Sprites table.

### 8. Files — `/files/<sprite>`

A permission-gated file browser for a sprite's filesystem, reached the same way as the console. Header row: the trail *\<sprite\> › Files*, *admin* badge. A single card holds the whole component:

- **Toolbar** (`bg-base-200`): the current path as clickable breadcrumb segments, a tiny live/connecting/paused/offline status dot with label — the one manual control: clicking it refetches the listing and reconnects, a *Show hidden* checkbox, *New folder*, and a primary *Upload* button (opens the file picker; the whole card also accepts drag-and-drop).
- **Listing table**: Name (folder or file tile + name; folders open in place, files download), Size, Mode, Modified — the last three collapse under `md` so the page stays usable on a phone — plus a trailing per-row action menu (kebab button → dropdown): Download (files only), Rename, Copy to…, Permissions, and a red Delete, each confirmed or collected through one shared prompt dialog. A `..` row goes up a level; an empty folder shows the mascot and "This folder is empty."; a reload dims the existing rows rather than blanking them.
- **Uploads panel**: one row per in-flight or finished upload with a progress bar, a status word, and a dismiss button once it settles.
- The path is kept in `?path=` so a listing is shareable and back/forward works; the listing itself re-fetches automatically shortly after the gateway reports a filesystem change under the current directory, so multiple viewers (or a shell session) stay in sync without a manual reload.

## Things to keep

- Element IDs on the sign-in and account pages are wired to JavaScript and tests; visual redesign is fine, restructuring the DOM is not.
- Heading text "Sprites", "Update password", "Update phone number", "Log out" are asserted by tests.
- Destructive buttons are red (`btn-error`); the single primary action per page is purple.
