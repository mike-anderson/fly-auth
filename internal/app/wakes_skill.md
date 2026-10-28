---
name: gateway-wakes
description: Book, list, and cancel scheduled wakes for this sprite ({{.Sprite}}) through the fly-auth gateway. Use before letting the sprite pause when work must resume at a known time (a usage-limit reset, a nightly job), or to see or cancel what is already booked.
---

# Gateway wakes

This sprite pauses about 30 seconds after its last activity. The gateway in front
of it is always on, and at a booked time it sends `GET <path>` to this sprite's
URL, which wakes it. A warm pause resumes processes where they were; a cold one
restarts only Sprite services, so whatever should run on wake must be a service
or be started by the request to `<path>`.

Endpoint: `{{.URL}}`
Credentials: `{{.Dir}}/api-key.header`, an `X-API-Key` header for curl's
`-H @file`. Never print it, echo it, or pass it on a command line.

## Book a wake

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

## List and cancel

```bash
curl -sS -H @{{.Dir}}/api-key.header {{.URL}}
curl -sS -X DELETE -H @{{.Dir}}/api-key.header {{.URL}}/<id>
```

A fired one-shot stays listed for 7 days with `next_fire_at: null` and its
`last_status` (HTTP status or exit code) or `last_error` (no response after
~10 minutes of retries). A sprite holds at most 50 pending wakes.

## Pausing until a known time

1. Book the wake first, and check the answer has an `id`.
2. Only then release whatever keeps the sprite awake (a held task, an exec
   session producing output, an open connection).
3. On wake, the request to `path` arrives; resume from saved state.

Cancel wakes that are no longer needed, so the sprite is not woken for nothing.
