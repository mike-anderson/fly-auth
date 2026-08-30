# UI contract — SPRITES admin panel

Tailwind CSS 4 (standalone CLI) + the daisyUI 5.7.22 plugin, compiled ahead of
time. `internal/web/css/input.css` → `internal/web/static/app.css` (committed,
`go:embed`'ed, linked by `layout.html`). No CDN stylesheet.

## ⚠️ Read this first: the CSS is tree-shaken

`input.css` uses `@source "../templates"` and `@source "../static"`. **A class
only ships if it appears literally in a file under `internal/web/templates/` or
`internal/web/static/`.** Consequences:

- **Run `make css` after every template edit** (`make dev`/`make preview` do it
  for you via air). Skip it and your new classes simply do not exist.
- Never assemble a class name from parts (`class="bg-{{.Kind}}"`). Write each
  full name out, e.g. `{{if eq .Kind "success"}}bg-success-bg{{else}}bg-error-bg{{end}}`.
- Both branches of a Go `{{if}}` are scanned, so conditional classes are fine.
- Commit the regenerated `internal/web/static/app.css` with your template change.

## Overriding daisyUI itself

Tailwind v4 emits plugin components (daisyUI's `.btn`, `.tab`, `.input`, …) in
the **utilities** layer, so a rule inside `@layer components` can never beat
them, whatever its specificity (and neither can `@apply` there). The few fixed
mockup decisions that must win — button radius, soft outline borders,
`.btn-chunky`, the login `.tab.active` state — live in the *unlayered* block at
the bottom of `input.css`. Add to that block sparingly: unlayered rules also
block per-instance utilities on the same properties. Never reach for `!`.

## Theme

Two daisyUI themes, `light` (default) and `dark` (`prefersdark`); `app.js` sets
`data-theme` on `<html>`. Never hard-code a colour — always use a token utility.
daisyUI slots: `bg-base-100` (surface/cards) · `bg-base-200` (subtle fill) ·
`border-base-300` (hairlines) · `text-base-content` · `bg-primary` /
`text-primary` / `text-primary-content` · `bg-error` / `text-error-content`.
Radii: box 1.5rem, field .875rem, selector .625rem; `--depth: 0` (gloss off).

Extra mockup tokens, usable as `bg-*`, `text-*` and `border-*`: `canvas` (page
background, already on `<body>`) · `surface-2` `surface-3` (subtle fill, zebra
stripe) · `border-strong` (input / secondary-button border) · `muted` `faint`
(secondary, tertiary text) · `code-bg` · `primary-soft` `primary-soft-text`
(soft chip, avatar) · `primary-hover` (under a chunky button) ·
`success-bg` `success-text` · `warn-bg` `warn-border` `warn-text` (key banner) ·
`error-bg` `error-text` `error-border` (destructive outline, error pill) ·
`error-solid` `error-solid-hover` (filled destructive).

Fonts: `font-sans` = Manrope (default on `<body>`), `font-display` = Sora — put
`font-display` on every `<h1>/<h2>`. `var(--emboss)` is the theme-aware
drop-shadow duo.

## Components defined in input.css

- `.tile` — embossed icon container, 36px/r13. Sizes `.tile-xs` `.tile-sm`
  `.tile-lg`. Hues `.hue-primary .hue-pink .hue-teal .hue-error`, plus
  `.hue-1 … .hue-5` to cycle per row (the `tile-hue` partial picks one from an
  int index). Light = filled hue with an embossed glyph, dark = hue outline.
  Content: an icon template or `<span class="glyph">S</span>`.
- `.icon` (1.25rem) `.icon-sm` `.icon-xs` `.mascot` — carried by the icon templates.
- `.btn-chunky` — the pressable shadow on primary/filled-error buttons.
- `.th-label` — table column heading typography; padding stays a per-table
  utility (`px-6 py-4` on card tables, `pb-3 pl-4` inline) so the class never
  has to fight one.
- `.stack-table` — table rows become cards under `md`; add `data-label` per `<td>`.
  Its `md` block is unlayered in `input.css`, since it has to undo the card
  utilities the recipe below puts on the same elements.
  Dense listings (the files page) skip it and hide the Size/Mode/Modified
  columns under `md` instead, so rows stay one line on a phone.
- `.invader` — bobbing login mascot (`--r` rotates it). `.form-status.error` and
  `.tabs .tab.active` back the states the static JS toggles.

## Icon templates

`{{template "icon-X"}}` for X in `mascot sprites key user console edit external
plus check warn chevron back copy lock phone mail x monitor sun moon
github google folder file files upload download more`.

## Recipes

```html
<!-- page head -->
<div class="flex flex-wrap items-start justify-between gap-4">
  <div>
    <h1 class="font-display text-[21px] font-extrabold lg:text-[28px]">Sprites</h1>
    <p class="mt-2 text-[14.5px] text-muted">Sprites the gateway knows about.</p>
  </div>
  <a class="btn btn-primary btn-chunky" href="/dashboard/sprites/new">{{template "icon-plus"}}Add sprite</a>
</div>
<a class="flex w-fit items-center gap-1.5 text-[13px] font-bold text-muted" href="/dashboard">
  {{template "icon-back"}}Sprites</a>

<!-- table card (add `stack-table` to card into rows on mobile) -->
<div class="stack-table overflow-hidden rounded-[26px] border border-base-300 bg-base-100 shadow-sm">
  <table class="w-full border-collapse text-[13px]">
    <thead><tr class="bg-base-200">
      <th class="th-label px-6 py-4">Name</th>
      <th class="px-6 py-4"></th>
    </tr></thead>
    <tbody>
      <tr class="border-t border-base-300 even:bg-surface-3">
        <td class="px-6 py-[18px]" data-label="Name">
          <span class="flex items-center gap-3 font-bold">
            <span class="tile tile-sm hue-1"><span class="glyph">S</span></span>
            <a class="text-primary hover:underline" href="…">sandbox</a>{{template "icon-external"}}
          </span></td>
        <td class="px-6 py-[18px] text-right whitespace-nowrap" data-label="">
          <span class="flex justify-end gap-2 max-md:justify-stretch [&>*]:max-md:flex-1">
            <a class="btn btn-sm" href="…">Edit</a>
            <button class="btn btn-sm btn-error">Delete</button></span></td>
      </tr>
    </tbody>
  </table>
</div>

<!-- card form -->
<form class="flex max-w-[540px] flex-col gap-[18px] rounded-3xl border border-base-300 bg-base-100 p-[26px]" method="post">
  <h2 class="font-display flex items-center gap-3 text-base font-extrabold">
    <span class="tile tile-lg hue-teal">{{template "icon-lock"}}</span>Update password</h2>
  <fieldset class="fieldset gap-[7px]">
    <legend class="fieldset-legend text-[12.5px] font-bold text-muted">Name</legend>
    <input class="input w-full border-border-strong" name="name">
    <span class="text-xs text-faint">Lowercase letters, digits, hyphens.</span>
  </fieldset>
  <select class="select w-full border-border-strong"><option>sandbox</option></select>
  <button class="btn btn-primary btn-chunky self-start">Save</button>
</form>
```

`select` draws its own chevron (CSS gradients, no `data:` URI) — no wrapper.
Read-only inputs: `read-only:bg-base-200 read-only:text-muted read-only:cursor-not-allowed`.

```html
<!-- alert pill (success | error | warn) -->
<div role="alert" class="flex w-fit items-center gap-2.5 rounded-2xl bg-success-bg px-[18px] py-3 text-[13.5px] font-bold text-success-text">
  {{template "icon-check"}}<span>Sprite saved.</span></div>

<!-- one-time key banner -->
<div class="flex flex-col gap-3.5 rounded-[22px] border border-warn-border bg-warn-bg p-6">
  <div class="flex items-center gap-2.5 text-[14.5px] font-extrabold text-warn-text">
    {{template "icon-warn"}}Copy this key now — it will not be shown again.</div>
  <div class="flex items-center gap-3 rounded-2xl border border-warn-border bg-base-100 px-[18px] py-3.5">
    <span class="flex-1 font-mono text-[13.5px] break-all">…</span>
    <button class="btn btn-sm">{{template "icon-copy"}}Copy</button></div></div>

<!-- empty state -->
<div class="flex flex-col items-center gap-3 rounded-[18px] border-2 border-dashed border-border-strong p-9 text-center text-[13.5px] text-muted">
  <span class="text-faint">{{template "icon-mascot"}}</span>No sprites registered yet.</div>

<!-- chip row -->
<div class="flex items-center gap-3 rounded-[14px] bg-surface-2 px-4 py-3 text-sm font-semibold">
  <span class="min-w-0 flex-1 break-all">team@example.com</span>
  <span class="badge badge-soft rounded-[8px] text-[11px] font-extrabold">You</span>
  <button class="tile tile-xs hue-error" aria-label="Remove">{{template "icon-x"}}</button></div>

<!-- inline code -->
<code class="rounded-[7px] bg-code-bg px-2 py-0.5 font-mono text-[12.5px]">X-API-Key</code>
```


Themed daisyUI classes worth reaching for: `btn-primary btn-outline btn-error
btn-soft btn-sm btn-block btn-square btn-ghost`, `badge badge-soft badge-error`,
`alert alert-soft`, `input select textarea checkbox fieldset fieldset-legend`, `table`,
`menu dropdown dropdown-open dropdown-end`, `modal modal-box modal-action`, `swap swap-rotate`,
`tabs tabs-box tab`, `join`, `divider`.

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

## Do not rename

Element ids `content`, `confirm`, `confirm-message`,
`confirm-cancel`, `confirm-ok`, and the ids on the auth/account pages.
`auth.html` is standalone (no layout) but loads this same `app.css`.
