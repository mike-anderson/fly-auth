# Console feasibility spike — findings

Date: 2026-08-28. Sprite: `fly-auth-test` (org `mike-anderson-515`, URL `https://fly-auth-test-blgdk.sprites.app`, `url_settings.auth = sprite`). Protocol reference: `CONSOLE_PROTOCOL.md`.

## Part A — platform behaviour, verified with the official `sprite` CLI (rc31)

| # | Scenario | Result | Evidence |
|---|---|---|---|
| A1 | Open a TTY `bash` session | PASS | `sprite exec -tty bash` under a local pty; prompt `sprite@fly-auth-test:~$`, `echo` marker echoed |
| A2 | Session survives the client dying | **PASS for TTY, FAIL for non-TTY** | TTY session `180` still listed (`tty:true`) after the client was `SIGKILL`ed. A non-TTY `sleep 900` session (`178`) disappeared within 5 s of its client dying |
| A3 | List sessions | PASS | `GET /v1/sprites/fly-auth-test/exec` → `{"count":N,"sessions":[{id,created,command,workdir,tty,bytes_per_second,is_active,last_activity}]}` |
| A4 | Reattach by id | PASS | `sprite sessions attach 180`; typed command echoed by the remote shell. **No scrollback replay** on attach — only terminal query sequences (`OSC 11`, `CSI 6n`, title) |
| A5 | Kill via API | PASS | `POST /v1/sprites/fly-auth-test/exec/{id}/kill?signal=TERM&timeout=10s` → HTTP 200; session gone on next list |
| A6 | Survive an idle pause | **PASS (warm)** | Idle window is ~30 s. Sprite reported `status:"warm"` (`last_warming_at` 19:59:57Z) with `180` detached since 19:58:36Z; attach woke it (`status` back to running) and the session accepted input. Docs say a *cold* pause restarts processes, so sessions will not survive that; the list endpoint is authoritative |

Sessions are keyed by small integer ids (`178`, `180`, `186`) and the id space is per sprite.

## Part B — Go client (`cmd/ttyspike`, `github.com/coder/websocket`), verified live

Needs a **scoped Sprites org token** (`org-slug/org-id/token-id/value`) in `SPRITE_TOKEN`. That one token authenticates both `api.sprites.dev` and the `*.sprites.app` upstreams — verified 200 from each. A raw Fly `FlyV1` macaroon is *not* interchangeable: `api.sprites.dev` returns 401 for one in every header form, which is what briefly made this look like it needed a second credential. One can be minted from a macaroon with `POST /v1/organizations/<org>/tokens` (`Authorization: FlyV1 <macaroon>`, HTTP 201, body `{"token":"…"}`), though `sprite org auth` issues one too.

| # | Scenario | Result | Evidence |
|---|---|---|---|
| 1 | New TTY session | PASS | `wss://api.sprites.dev/v1/sprites/fly-auth-test/exec?cmd=bash&path=bash&tty=true&stdin=true&rows=24&cols=80`; first text frame `{"type":"session_info","session_id":"192","command":"bash","created":1787948345,"cols":0,"rows":0,"is_owner":true,"tty":true}` after 1.6 s; marker echoed. Binary frames are raw PTY bytes (first bytes `sprite@`), no stream-id prefix |
| 2 | Resize | PASS | text `{"type":"resize","cols":120,"rows":40}` → `stty size` = `40 120` |
| 3 | Detach | PASS | normal client close; list shows `192` with `tty:true`, `is_active:false` |
| 4 | Reattach | PASS | path form `…/exec/192` (2.7 s incl. wake); session_info now reports `cols:120,rows:40`; **131 bytes of scrollback replayed** as ordinary binary frames before new input; new echo works |
| 5 | Exit | PASS | text `{"type":"exit","exit_code":0}` then close; session gone from list. No binary stream-3 frame |
| 6 | Kill via API | PASS | `POST …/exec/199/kill?signal=TERM&timeout=10s` → 200 with NDJSON progress (`signal` → `timeout` → `killed` → `complete` exit_code 137). Interactive bash ignores TERM, so it took the full 10 s: use `timeout=2s` |
| 7 | Bad token | PASS | 401 `{"error":"authentication failed"}` |
| 7 | Nonexistent session | PASS (with a trap) | path form → clean 400 handshake. Legacy `?id=nonexistent-123` form → **101 then silence** (8.6 s until our timeout). Never fall back to `?id=` |
| 8 | Warm-pause survival | PASS | session `205` detached at 20:20:01Z; sprite `warm` at 20:20:38Z; 90 s later list still showed it (`is_active:false`) and path-form attach took 633 ms, `echo SPIKE_AWAKE` answered. Cold-pause result: see below |

## Design consequences

1. **Console sessions must be TTY** (`tty=true`) — non-TTY sessions die with their client.
2. **TTY framing is raw bytes**: no stream-id prefix in either direction; control is JSON text (`resize`, `signal` client→server; `session_info`, `exit`, `error` server→client). The browser bridge relays binary frames verbatim.
3. **Scrollback replays on path-form attach** (the CLI's attach did not show it, the API does). The page can simply clear and let the replay repaint; no local buffer juggling needed.
4. **Gateway keeps no session state.** `GET …/exec` on page load is the list; dead sessions (cold pause, exit, kill) simply stop appearing. Sprite wake on attach can take 100 ms–2 s, so the UI shows "waking sprite…" until `session_info` arrives.
5. **Idle:** an open websocket holds the sprite awake, so the gateway must detach idle browsers (default 30 min without keystrokes) to let both the sprite and the gateway machine pause.
6. **Attach uses the path form only**; the legacy `?id=` form hangs on unknown ids.
7. **One credential**: `SPRITE_TOKEN` covers both `api.sprites.dev` and `*.sprites.app`, provided it is a Sprites org token rather than a Fly macaroon.
8. `SPRITE_ORG_ID` is the short URL suffix (`blgdk`), so the sprite name = upstream host with `-<SPRITE_ORG_ID>.sprites.app` stripped; fall back to the app name.
