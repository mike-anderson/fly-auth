# UI contract — SPRITES admin panel

Tailwind CSS 4 (standalone CLI) + the daisyUI 5.7.22 plugin, compiled ahead of
time. `internal/web/css/input.css` → `internal/web/static/app.css` (committed,
`go:embed`'ed, linked by `layout.html`). No CDN stylesheet.

## ⚠️ Read this first: the CSS is tree-shaken

`input.css` uses `@source "../templates"` and `@source "../static"`. **A class
only ships if it appears literally in a file under `internal/web/templates/`
(page-folder `.js` modules included) or
`internal/web/static/`.** Consequences:

- **Run `make css` after every template edit** (`make dev`/`make preview` do it
  for you via air). Skip it and your new classes simply do not exist.
- Never assemble a class name from parts (`class="bg-{{.Kind}}"`). Write each
  full name out, e.g. `{{if eq .Kind "success"}}bg-success-bg{{else}}bg-error-bg{{end}}`.
- Both branches of a Go `{{if}}` are scanned, so conditional classes are fine.
- Commit the regenerated `internal/web/static/app.css` with your template change.
  `make check` compares the freshly built stylesheet against the committed one,
  so a rebuild alone does not satisfy it — the result has to be committed.
- Scanning does not know prose from markup: a comment that uses a daisyUI
  component's name as an ordinary word compiles that whole component in. A
  single "step" in a JSDoc line added all of `steps` (~1.5 kB). If `make check`
  reports a stale stylesheet after an edit that touched no classes, diff the
  selectors — the culprit is usually a word in a comment.

## Overriding daisyUI itself

Tailwind v4 emits daisyUI's components (`.btn`, `.tab`, `.input`, …) into
nested `daisyui.*` sub-layers **inside `@layer utilities`**. Consequences:

- A rule in `@layer components` can never beat them, whatever its specificity.
- A top-level utility can — including everything `@utility` emits. That is the
  first choice for our own components.
- So can a rule placed directly in a user `@layer utilities { … }` block. The
  one at the bottom of `input.css` holds every house look for daisyUI's own
  classes (`.btn` radius, `.checkbox` radius, `.btn-outline`, `--input-color`,
  `.fieldset-legend`, `.table`, `.alert`, `.card-*`, `.divider`, `.link`).
  Every selector there is wrapped in `:where()` so it has zero specificity:
  a per-instance utility on the same element still wins. Nothing in
  `input.css` is unlayered.
- Prefer a component's own CSS variables (`--btn-shadow`, `--btn-color`,
  `--btn-border`, `--input-color`, `--radius-*`, `--size-*`) over redeclaring
  properties. Never reach for `!`.

Tailwind sorts multi-property utilities before single-property ones, so a
per-instance utility (`size-7.5`, `rounded-selector`, `overflow-visible`) still
overrides an `@utility` component that sets the same property.

## Theme

Two daisyUI themes, `light` (default) and `dark` (`prefersdark`); `app.js` sets
`data-theme` on `<html>`. Never hard-code a colour — always use a token utility.
daisyUI slots: `bg-base-100` (surface/cards) · `bg-base-200` (subtle fill) ·
`border-base-300` (hairlines) · `text-base-content` · `bg-primary` /
`text-primary` / `text-primary-content` · `bg-error` / `text-error-content`.

**Radii** come from the three theme slots — use `rounded-box` (1.5rem, cards,
tables, modals, the login panel), `rounded-field` (0.875rem, inner panels,
menus, pills) and `rounded-selector` (0.625rem, chips, code, small controls),
plus their directional forms (`rounded-t-box`, `rounded-bl-box`, …). `--depth`
is 0 (gloss off).

**Type scale** (`@theme` in input.css, px not rem): `text-2xs` 11.5 · `text-xs`
12.5 · `text-sm` 13.5 · `text-base` 14.5 · `text-lg` 16 · `text-xl` 19 ·
`text-2xl` 21 · `text-3xl` 24 · `text-4xl` 28. Never write `text-[Npx]`.

Extra mockup tokens, usable as `bg-*`, `text-*` and `border-*`: `canvas` (page
background, already on `<body>`) · `surface-2` `surface-3` (subtle fill, zebra
stripe) · `border-strong` (input / secondary-button border) · `muted` `faint`
(secondary, tertiary text) · `code-bg` · `primary-soft` `primary-soft-text`
(soft chip, avatar) · `primary-hover` (under a chunky button) ·
`success-bg` `success-text` · `warn-bg` `warn-border` `warn-text` (key banner) ·
`error-bg` `error-text` `error-border` (destructive outline, error pill) ·
`error-solid` `error-solid-hover` (filled destructive) · `terminal`
`terminal-content` (the console panel, dark in both themes). `shadow-float` is
the login card's lift.

Fonts: `font-sans` = Manrope (default on `<body>`), `font-display` = Sora — put
`font-display` on every `<h1>/<h2>`. `var(--emboss)` is the theme-aware
drop-shadow duo.

## Components defined in input.css

All are `@utility`, so their CSS variables are the API.

- `tile` — embossed icon container, 36px/r13. Sizes `tile-xs` `tile-sm`
  `tile-lg` (each sets `--tile-size` `--tile-radius` `--tile-glyph-size`
  `--tile-icon-size`). Hues `hue-primary hue-pink hue-teal hue-error` set
  `--hue`; `hue-cycle` on a `<tbody>`/list cycles five hues over its children. Light/dark is entirely numeric theme tokens
  (`--tile-lift` `--tile-nudge` `--tile-outline` `--tile-fill`
  `--tile-glyph-mix`): light = filled hue with an embossed glyph, dark = hue
  outline. Content: an icon template or `<span class="glyph">S</span>`.
- `icon` (1.25rem) `icon-sm` `icon-xs` `mascot` — carried by the icon templates.
  Inside a tile the tile's `--tile-icon-size` wins.
- `btn-chunky` — the pressable lift on primary/filled-error buttons, via
  daisyUI's `--btn-shadow`.
- `btn-quiet` — a base-100 button with the input border (the login providers).
- `table-card` — the card chrome around a listing (`rounded-box`, hairline,
  surface, `shadow-sm`, `overflow-hidden`). Add `table-stack` to turn the rows
  into cards under `md`; give each `<td>` a `data-label`. Add
  `overflow-visible` where rows carry a `dropdown-content` menu (the files
  page). Dense listings skip `table-stack` and hide columns under `md` instead,
  so rows stay one line on a phone.
- `invader` — bobbing login mascot (`--r` rotates it).

## Icons

`partials/icons.html` is one `<symbol>` sheet (`{{template "icon" "sheet"}}`,
emitted once by the layout) so an icon name is plain data. Draw one with
`{{template "icon" "key"}}`, or `icon-sm` / `icon-xs` for the smaller sizes;
`{{template "icon-mascot"}}` is the wordmark invader. Names: `sprites key user
console edit external plus check warn chevron back copy lock phone mail x
monitor sun moon github google folder file files upload download more`.

## Recipes

```html
<!-- page head -->
<div class="flex flex-wrap items-start justify-between gap-4">
  <div>
    <h1 class="font-display text-2xl font-extrabold lg:text-4xl">Sprites</h1>
    <p class="mt-2 text-base text-muted">Sprites the gateway knows about.</p>
  </div>
  <a class="btn btn-primary btn-chunky" href="/dashboard/sprites/new">{{template "icon-sm" "plus"}}Add sprite</a>
</div>
<a class="flex w-fit items-center gap-1.5 text-sm font-bold text-muted" href="/dashboard">
  {{template "icon-xs" "back"}}Sprites</a>

<!-- table card (add `table-stack` to card into rows on mobile) -->
<div class="table-card table-stack">
  <table class="w-full border-collapse text-sm">
    <thead><tr class="bg-base-200">
      <th class="px-6 py-4 text-left text-2xs font-extrabold tracking-wider text-muted uppercase">Name</th>
      <th class="px-6 py-4"></th>
    </tr></thead>
    <tbody class="hue-cycle">
      <tr>
        <td class="px-6 py-4.5" data-label="Name">
          <span class="flex items-center gap-3 font-bold">
            <span class="tile tile-sm"><span class="glyph">S</span></span>
            <a class="text-primary hover:underline" href="…">sandbox</a>{{template "icon-xs" "external"}}
          </span></td>
        <td class="px-6 py-4.5 text-right whitespace-nowrap" data-label="">
          <span class="flex justify-end gap-2 max-md:justify-stretch [&>*]:max-md:flex-1">
            <a class="btn btn-sm" href="…">Edit</a>
            <button class="btn btn-sm btn-error">Delete</button></span></td>
      </tr>
    </tbody>
  </table>
</div>

<!-- card form -->
<form class="flex max-w-135 flex-col gap-4.5 rounded-box border border-base-300 bg-base-100 p-6.5" method="post">
  <h2 class="font-display flex items-center gap-3 text-lg font-extrabold">
    <span class="tile tile-lg hue-teal">{{template "icon" "lock"}}</span>Update password</h2>
  <fieldset class="fieldset">
    <legend class="fieldset-legend">Name</legend>
    <input class="input w-full" name="name">
    <span class="text-xs text-faint">Lowercase letters, digits, hyphens.</span>
  </fieldset>
  <select class="select w-full"><option>sandbox</option></select>
  <button class="btn btn-primary btn-chunky self-start">Save</button>
</form>
```

`fieldset-legend`, `input`, `select` and `textarea` already carry the house
look — do not repeat `text-xs font-bold text-muted`, `border-border-strong`,
a height or a fieldset `gap`. `select` draws its own chevron (CSS gradients, no
`data:` URI) — no wrapper. Read-only inputs:
`read-only:bg-base-200 read-only:text-muted read-only:cursor-not-allowed`.

```html
<!-- alert pill (success | error | warn) -->
<div role="alert" class="flex w-fit items-center gap-2.5 rounded-field bg-success-bg px-4.5 py-3 text-sm font-bold text-success-text">
  {{template "icon-sm" "check"}}<span>Sprite saved.</span></div>

<!-- one-time key banner -->
<div class="flex flex-col gap-3.5 rounded-box border border-warn-border bg-warn-bg p-6">
  <div class="flex items-center gap-2.5 text-base font-extrabold text-warn-text">
    {{template "icon-sm" "warn"}}Copy this key now — it will not be shown again.</div>
  <div class="flex items-center gap-3 rounded-field border border-warn-border bg-base-100 px-4.5 py-3.5">
    <span class="flex-1 font-mono text-sm break-all">…</span>
    <button class="btn btn-sm">{{template "icon-xs" "copy"}}Copy</button></div></div>

<!-- empty state -->
<div class="flex flex-col items-center gap-3 rounded-field border-2 border-dashed border-border-strong p-9 text-center text-sm text-muted">
  <span class="text-faint">{{template "icon-mascot"}}</span>No sprites registered yet.</div>

<!-- chip row -->
<div class="flex items-center gap-3 rounded-field bg-surface-2 px-4 py-3 text-sm font-semibold">
  <span class="min-w-0 flex-1 break-all">team@example.com</span>
  <span class="badge badge-soft rounded-selector text-2xs font-extrabold">You</span>
  <button class="tile tile-xs hue-error" aria-label="Remove">{{template "icon-xs" "x"}}</button></div>

<!-- inline code -->
<code class="rounded-selector bg-code-bg px-2 py-0.5 font-mono text-xs">X-API-Key</code>

<!-- modal: daisyUI's modal-box already has the radius, padding, surface and shadow -->
<dialog class="modal"><div class="modal-box flex w-85 max-w-[calc(100vw-2rem)] flex-col gap-4.5 border border-base-300">…</div></dialog>
```


Themed daisyUI classes worth reaching for: `btn-primary btn-outline btn-error
btn-soft btn-sm btn-lg btn-block btn-square btn-ghost`, `badge badge-soft badge-error`,
`alert alert-soft`, `input select textarea checkbox fieldset fieldset-legend`, `table`,
`menu dropdown dropdown-open dropdown-end`, `modal modal-box modal-action`, `swap swap-rotate`,
`tabs tabs-box tab tab-active`, `join`, `divider`, `status`, `card card-body`.

## Shared partials

`{{template "combobox" (dict "id" ... "model" ... "placeholder" ... "options" ...)}}`
(`partials/combobox.html`) draws a suggestion combobox: a daisyUI dropdown for the
popup, the WAI-ARIA combobox roles, arrow/Enter/Escape keys, and click-to-pick.
Behaviour is `Alpine.data("combobox")` in `static/app.js`, which is why its
option classes are spelled out there — `static/` is a Tailwind `@source`, so a
class only assembled at runtime would be tree-shaken.

It owns no form field. `value` is exposed with `x-modelable`, so the host binds
`x-model` to its own property and listens for `combobox-submit` (dispatched on
Enter, on a picked option, and once more if the form is submitted with text
still in the box). `id` must be unique on the page: it names the input, its
listbox, and each option for `aria-activedescendant`.

## Page folders

A page over ~330 lines becomes `pages/<name>/` (README "Pages, page folders,
and modules"). Inside it, name every template `<name>-<thing>` and every
module's namespace `<name><Subject>` (`filesApi`, `consoleTerminal`): the
templates share one set per page, and the modules share the classic-script
global scope with `app.js`. Put the shared prefix of a class family in the
element's `class=""` and bind only the varying suffix, so the literal strings
Tailwind scans stay in the markup.

## Do not rename

Element ids `content`, `confirm`, `confirm-message`,
`confirm-cancel`, `confirm-ok`, and the ids on the auth/account pages.
`auth/layout.html` is the standalone shell for the auth pages (no site
chrome) but loads this same `app.css`.
