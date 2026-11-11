---
name: gateway
description: Use the fly-auth gateway in front of this sprite ({{.Sprite}}). Book, list, and cancel scheduled wakes before letting the sprite pause when work must resume at a known time (a usage-limit reset, a nightly job); or let an app served from this sprite, such as an installed PWA, mint its own API key so it skips the login bounce.
---

# Gateway

## Wakes

This sprite pauses about 30 seconds after its last activity. The gateway in front
of it is always on, and at a booked time it sends `GET <path>` to this sprite's
URL, which wakes it. A warm pause resumes processes where they were; a cold one
restarts only Sprite services, so whatever should run on wake must be a service
or be started by the request to `<path>`.

Endpoint: `{{.URL}}`
Credentials: `{{.Dir}}/api-key.header`, an `X-API-Key` header for curl's
`-H @file`. Never print it, echo it, or pass it on a command line.

### Book a wake

One-shot, at most 30 days out:

```bash
curl -sS -H @{{.Dir}}/api-key.header -H 'Content-Type: application/json' \
  -d '{"at": "2026-11-02T14:05:00Z", "path": "/resume", "label": "after usage reset"}' \
  {{.URL}}
```

Recurring, standard 5-field cron, UTC unless prefixed with `CRON_TZ=<zone> `,
never more often than every 5 minutes:

```bash
curl -sS -H @{{.Dir}}/api-key.header -H 'Content-Type: application/json' \
  -d '{"cron": "CRON_TZ=America/Toronto 0 3 * * *", "path": "/nightly", "label": "nightly"}' \
  {{.URL}}
```

`path` defaults to `/`, must start with a single `/`, and may carry a query.
The answer is the wake as JSON, including its `id` and `next_fire_at`.

Instead of a path, a wake can run a command on the sprite, if the key's owner
has console access to it:

```bash
curl -sS -H @{{.Dir}}/api-key.header -H 'Content-Type: application/json' \
  -d '{"at": "2026-11-02T14:05:00Z", "command": "cd ~/app && ./resume.sh", "label": "resume job"}' \
  {{.URL}}
```

It runs in a login shell, in a new session with `GATEWAY_WAKE=<id>` set. Its
exit code becomes `last_status` if it finishes within 30 seconds; otherwise it
keeps running and is shown as running. A long job should hold a task or run as
a service, so the sprite does not pause under it.

### List and cancel

```bash
curl -sS -H @{{.Dir}}/api-key.header {{.URL}}
curl -sS -X DELETE -H @{{.Dir}}/api-key.header {{.URL}}/<id>
```

A fired one-shot stays listed for 7 days with `next_fire_at: null` and its
`last_status` (HTTP status or exit code) or `last_error` (no response after
~10 minutes of retries). A sprite holds at most 50 pending wakes.

### Pausing until a known time

1. Book the wake first, and check the answer has an `id`.
2. Only then release whatever keeps the sprite awake (a held task, an exec
   session producing output, an open connection).
3. On wake, the request to `path` arrives; resume from saved state.

Cancel wakes that are no longer needed, so the sprite is not woken for nothing.

## API keys for the app's own pages

A browser page served from this sprite, signed in through the gateway, can mint
a key for this sprite with its session cookie. An installed PWA does this once
and then sends `X-API-Key` on every request (pages, assets, API), usually from
its service worker, so it never bounces through login when the 8-hour session
lapses. Requests with a key are never redirected; a bad key gets a JSON 401.

```js
const res = await fetch("/.gateway/keys", {
  method: "POST",
  headers: { "Content-Type": "application/json" },
  body: JSON.stringify({ label: "Fitness PWA (iPhone)", expires_days: 365 }),
});
// 201 {"key": "sk_...", "id", "label", "expires_at"}; the key is shown once.
```

`{{.Keys}}` takes the session cookie only (a request carrying `X-API-Key` gets
403), from the sprite's own origin, with a JSON body. `expires_days` is 1-3650,
default 365. A user holds at most 10 live keys per sprite (409 past that), so
mint once and reuse the key; mint again only after a 401. Errors are JSON 401/403/400, never a redirect. Keys are listed and
revoked on the gateway's API keys page for this sprite.
