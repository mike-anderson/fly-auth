# Sprites exec/TTY wire protocol

Notes for a Go gateway that bridges a browser terminal (xterm.js over its own
WebSocket) to a Fly.io Sprite's exec/TTY WebSocket. Derived by reading the
`superfly/sprites-go` SDK source (tag: default branch, cloned shallow on
2026-08-28) — files `exec.go`, `websocket.go`, `session.go`, `client.go`,
`client_signals.go`, `sprite.go`, `control_pool.go`, `version.go`, `types.go`
— cross-checked against the installed `sprite` CLI's `--help` output and
`docs.sprites.dev`. No `wscmd`-named files exist in this SDK version; the
equivalent logic lives in `websocket.go`'s `wsCmd`/`wsAdapter`.

There are two ways the SDK talks to a sprite: a **direct** per-request
WebSocket (one dial per exec/attach), and a **control** connection (a pooled,
multiplexed WebSocket at `/v1/sprites/{name}/control` that carries JSON
"operation" envelopes for exec/proxy/etc., used only when the sprite
advertises support for it). A browser-terminal gateway almost certainly wants
the **direct** path — it's simpler and is what a single interactive
session needs. The control-connection machinery (`control_pool.go`) is
documented briefly at the end for awareness, not as something to reimplement.

## 1. Direct WebSocket URL construction

From `exec.go`, `buildWebSocketURL`:

```go
baseURL := c.sprite.client.baseURL   // default "https://api.sprites.dev"
// http(s) -> ws(s)
if baseURL[:4] == "http" {
    baseURL = "ws" + baseURL[4:]
}
u, _ := url.Parse(baseURL)
q := u.Query()

// New command (no session ID):
u.Path = fmt.Sprintf("/v1/sprites/%s/exec", c.sprite.name)
for i, arg := range c.Args {
    q.Add("cmd", arg)
    if i == 0 { q.Set("path", arg) }
}
for _, env := range c.Env { q.Add("env", env) }
if c.Dir != "" { q.Set("dir", c.Dir) }
if c.tty {
    q.Set("tty", "true")
    if c.ttySize != nil {
        q.Set("rows", fmt.Sprintf("%d", c.ttySize.Rows))
        q.Set("cols", fmt.Sprintf("%d", c.ttySize.Cols))
    }
}
if c.controlMode { q.Set("cc", "true") }
if c.outputOffset != nil { q.Set("output_offset", fmt.Sprintf("%d", *c.outputOffset)) }
q.Set("stdin", "true")  // or "false" if c.Stdin == nil

// Attach to an existing session (sessionID != ""):
if c.sprite.useLegacyExecEndpoint || !c.sprite.client.supportsPathAttach() {
    u.Path = fmt.Sprintf("/v1/sprites/%s/exec", c.sprite.name)
    q.Set("id", c.sessionID)              // legacy: query param
} else {
    u.Path = fmt.Sprintf("/v1/sprites/%s/exec/%s", c.sprite.name, c.sessionID) // new: path
}
// note: cmd/path/env/dir/tty args are NOT sent on attach — only stdin/cc/output_offset/rows/cols apply
```

Every query param the SDK ever sets, in one place:

| param | when | meaning |
|---|---|---|
| `cmd` | new exec only, repeated once per arg (`Args[0]` is the program) | argv |
| `path` | new exec only | `Args[0]` again (redundant with first `cmd`) |
| `env` | new exec only, repeated per `KEY=value` | environment |
| `dir` | if non-empty | working directory |
| `tty` | `"true"` if TTY requested | allocate a PTY |
| `rows`, `cols` | only if TTY and an initial size was set before `Start()` | initial PTY size |
| `cc` | `"true"` if this is a control-connection exec | tells server to expect the `control:`-prefixed JSON envelope protocol instead of raw args-in-URL (not relevant to a direct-WS gateway) |
| `output_offset` | if `SetOutputOffset()` was called | for non-TTY attach: number of stdout+stderr payload bytes already delivered, so the server can resume without re-sending everything |
| `stdin` | always set, `"true"`/`"false"` | tells server whether to expect a stdin stream |
| `id` | attach only, legacy endpoint | session ID to attach to |

## 2. Path-based vs legacy attach, and version detection

- New attach form: `GET /v1/sprites/{sprite}/exec/{sessionID}` (no query id).
- Legacy attach form: `GET /v1/sprites/{sprite}/exec?id={sessionID}`.
- Decision (`client.supportsPathAttach()` → `version.go:supportsPathAttach`):
  captured server version comes from a `Sprite-Version` response header on
  **any** HTTP response, cached via a `versionCapturingTransport` wrapping
  the client's `http.Client`. Logic:
  - empty/unknown version → **false** (assume legacy, safest default)
  - channel `dev` (contains `-dev-` or ends `-dev`) → **true**, always
  - channel `rc` → true iff version ≥ `rc30` (`attachPathMinRC = 0.0.1-rc30`)
  - anything else (release) → **true**
- Before an attach, if no version has been captured yet, the SDK does a
  `HEAD /v1/sprites/{name}/exec` purely to harvest the `Sprite-Version`
  header (`FetchVersion`, `client.go`).
- Runtime fallback: if a path-based attach dial fails with an error whose
  string contains `"HTTP 404"`, the SDK sets `sprite.useLegacyExecEndpoint =
  true`, **forces TTY mode on** (`c.tty = true`), rebuilds the URL with the
  legacy `?id=` form, and retries once. This means: **if a gateway wants to
  attach to a non-TTY session and gets a 404 on the path form, retrying with
  the legacy query-param form apparently also requires switching to TTY** —
  that's what this SDK does, though it looks more like a defensive quirk
  than a documented server requirement. Recommendation: probe with the
  path-based form first (it's been supported since server rc30+), and keep
  the legacy `?id=` fallback path in your own code, mirroring this behavior,
  since we don't know which server version production sprites run.

## 3. Headers

Request headers set before dialing (`exec.go` `Start()`):

```go
req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))
applyClientSignalHeaders(req.Header, clientSignals)  // optional Fly-Client-* headers; off by default, skip for the gateway
```

Response header consumed after connect (`websocket.go`):

```go
caps := resp.Header.Get("X-Sprite-Capabilities")  // comma-separated capability names
// split on "," and TrimSpace each -> capabilities map[string]bool
```

The only capability name referenced anywhere in the SDK is `"signal"`
(gates whether `Cmd.Signal()` uses the WebSocket control message vs. falls
back to the HTTP kill endpoint — see §6). There is no enumerated list of all
possible capability strings in this SDK; treat `X-Sprite-Capabilities` as an
open set and just check for the ones you care about.

Also consumed opportunistically on **every** HTTP response (not just exec):
`Sprite-Version` header, cached client-wide for the `supportsPathAttach`
decision above.

## 4. Binary frame layout (non-TTY mode only)

```go
type StreamID byte
const (
    StreamStdin    StreamID = 0
    StreamStdout   StreamID = 1
    StreamStderr   StreamID = 2
    StreamExit     StreamID = 3
    StreamStdinEOF StreamID = 4
)
```

Every binary WebSocket frame in non-TTY mode is `[1 stream-id byte][payload
bytes...]`. Direction:

- Client → server: `StreamStdin` frames carry stdin bytes; a `StreamStdinEOF`
  frame with an **empty payload** signals EOF on stdin. If the command has no
  `Stdin` configured at all, the client sends `StreamStdinEOF` with an empty
  payload immediately after connecting (so the remote process doesn't block
  waiting for input it will never get).
- Server → client: `StreamStdout` and `StreamStderr` frames carry output.
  `StreamExit` carries the exit code as **one byte** in the payload
  (`payload[0]`, i.e. exit codes are only correctly representable 0-255);
  receiving `StreamExit` ends the read loop and closes the connection.

**In TTY mode, this stream-ID framing is not used at all.** Every binary
frame is raw PTY bytes, sent as-is via `adapter.Write`/`WriteRaw` — no
leading stream byte, no distinction between stdout/stderr (the PTY merges
them). Client stdin is also written raw (no `StreamStdin` prefix, no EOF
frame) — see `wsAdapter.Write` returning an error if you attempt `WriteStream`
in PTY mode (`if a.isPTY { return a.WriteRaw(data) }` — the stream ID is
silently dropped rather than prefixed).

## 5. JSON control/text messages

All are sent/received as WebSocket **text** frames (never binary). Observed
shapes, by type field:

```go
// Outbound, client -> server (both TTY and non-TTY, TTY-relevant fields only apply in TTY mode)
type ControlMessage struct {
    Type   string `json:"type"`              // "resize" | "signal"
    Cols   uint16 `json:"cols,omitempty"`
    Rows   uint16 `json:"rows,omitempty"`
    Signal string `json:"signal,omitempty"`  // e.g. "INT","TERM","HUP","KILL","QUIT","USR1","USR2"
}
// {"type":"resize","cols":80,"rows":24}
// {"type":"signal","signal":"INT"}
```

```go
// Inbound, server -> client — session_info (sent once, near connection start,
// at least for attach; also parsed opportunistically on normal exec)
{
  "type": "session_info",
  "tty": true,
  "session_id": "12345"
}
// or an error instead of session_info while waiting for it during attach:
{ "type": "error", "error": "..." }
```

```go
// Inbound, server -> client — exit (both TTY and non-TTY read loops handle this)
{
  "type": "exit",
  "session_id": "...",   // optional, both code paths read it if present
  "exit_code": 0
}
```

```go
// Inbound, server -> client — error (non-TTY read loop only handles this
// explicitly; in TTY mode an "error"-typed message is only special-cased
// during the pre-session_info wait, not in the main read loop)
{ "type": "error", "error": "..." }
```

```go
// Inbound, server -> client — port notifications (out-of-band, both modes,
// forwarded verbatim to TextMessageHandler; only type/port/address/pid are
// modeled by the SDK's PortNotificationMessage, so treat unknown fields as
// forward-compatible extras)
type PortNotificationMessage struct {
    Type    string `json:"type"`    // "port_opened" or "port_closed"
    Port    int    `json:"port"`
    Address string `json:"address"` // e.g. "127.0.0.1", "0.0.0.0"
    PID     int    `json:"pid"`
}
```

Any text frame the client doesn't recognize (doesn't parse as JSON, or has
an unrecognized/empty `type`) is passed through verbatim to the SDK
consumer's `TextMessageHandler` — a gateway should do the same (forward
unknown JSON text frames to the browser rather than dropping them) since the
protocol is clearly still growing (port notifications were evidently added
after the core session_info/exit/error set).

Control connection framing note (not relevant to direct-WS, but so you don't
confuse it with the above): on a **control** connection, text frames that
start with the literal prefix `"control:"` followed by a JSON envelope
(`{"type":"op.start","op":"exec","args":{...}}`) are a completely separate
multiplexing protocol for that pooled connection type. On a direct
connection you will never see or need to send `control:`-prefixed frames.

## 6. Stdin EOF and exit code delivery

- **Non-TTY**: stdin EOF is an explicit `StreamStdinEOF` binary frame
  (empty payload). Exit code is delivered two ways depending on server
  version/mode — either a `StreamExit` **binary** frame (`payload[0]` =
  code) or a `{"type":"exit","exit_code":N}` **text** frame; the SDK's read
  loop watches for both in non-TTY mode. `wsCmd.ExitCode()` returns `-1`
  until one of those is observed (`receivedExit` flag), then the buffered
  code.
- **TTY**: there is no stdin-EOF signal at all — client stdin bytes are
  just written raw to the PTY for as long as the local reader goroutine
  keeps producing them; closing the browser's input side has no explicit
  wire representation. Exit code arrives only via the `{"type":"exit",
  "exit_code":N}` text frame.
- If the WebSocket read loop errors out or the connection closes before an
  exit message/frame is seen, `ExitCode()` stays `-1` and the SDK surfaces
  `errors.New("connection closed")` from `Cmd.Wait()` rather than a
  synthesized exit code — a gateway should treat "socket closed with no
  exit event" as a distinct failure state from "process exited," and not
  invent an exit code.

## 7. Signals: WebSocket vs. HTTP kill endpoint

`Cmd.Signal(name)` (`exec.go`):

```go
if c.wsCmd.HasCapability("signal") {
    return c.wsCmd.Signal(signal)   // {"type":"signal","signal":name} over the open WS
}
// else fall back to HTTP:
return c.sprite.client.signalSession(c.ctx, c.sprite.name, sessID, signal)
```

HTTP fallback (`client.go`, `signalSession`):

```
POST /v1/sprites/{sprite}/exec/{sessionID}/kill?signal={signal}&timeout=0s
Authorization: Bearer {token}
```

- Method: `POST`. Path: `/v1/sprites/{sprite}/exec/{sessionID}/kill`.
  Query params: `signal` (e.g. `INT`, `TERM`, `KILL`, ...), `timeout`
  (the SDK always passes `0s`; presumably a grace period before escalating —
  not otherwise documented in this SDK).
- Response handling: `200 OK` = success; `410 Gone` = "session already
  exited," treated as success (not an error); anything else is an error
  with the response body included in the message.
- The session ID used for the HTTP fallback is either the one the caller
  attached with, or (for a freshly-started command) whatever `session_id`
  the server handed back in its `session_info` message.

## 8. TTY attach: scrollback replay vs. output_offset

- **TTY sessions**: `output_offset` is never set/used for TTY attach in this
  SDK — there's no code path that applies it when `c.tty` is true. The
  comment on `Cmd.SetOutputOffset` explicitly scopes it to "non-TTY
  attachment": *"the number of stdout and stderr payload bytes already
  delivered by a non-TTY attachment."* For TTY, the implication (and the
  comment in `waitForSessionInfo`: *"Binary messages during this phase are
  historical output that will be replayed; we need the session_info first to
  know how to parse them"*) is that the server replays PTY scrollback as
  ordinary binary frames immediately after connecting, before/around the
  `session_info` message, and the client just streams them to the terminal
  like any other output — there's no separate "replay" framing.
- **Non-TTY sessions**: `output_offset` is the resume mechanism — you pass
  the count of stdout+stderr bytes already delivered and the server presumably
  skips re-sending them.
- Given TTY replay isn't offset-controlled, a gateway reattaching a browser
  tab to a running TTY session should expect to receive the **full**
  scrollback again on each attach (bounded by whatever buffer the server
  keeps) rather than being able to request "everything since offset N."

## 9. Ping/pong and read-deadline / close handling

```go
const (
    wsPingInterval = 15 * time.Second // client sends a ping this often
    wsPongWait     = 45 * time.Second // read deadline reset on pong/ping/any message
    wsWriteWait    = 10 * time.Second // deadline for writing a ping frame
)
```

- The client's write loop (`wsAdapter.writeLoop`) sends a WS ping control
  frame every 15s; if writing the ping fails, it closes the connection
  immediately (treats a failed ping as a dead connection).
- The read side resets its read deadline to `now + 45s` on **every**
  successful `ReadMessage()` call, and also has both a `PongHandler` and a
  `PingHandler` installed that each reset the same deadline — i.e. the
  client tolerates either the server or itself driving the ping/pong
  cadence, and treats any traffic (not just pongs) as a liveness signal.
- Graceful close (`wsCmd.Close`): sends a `websocket.CloseMessage` with
  `CloseNormalClosure` and a 1s write deadline, then closes the underlying
  TCP connection.
- On an unexpected read error: if the close was a normal-closure close
  frame, the SDK treats that as exit code 0; any other read error (or a
  non-nil `ctx.Err()`) is treated as exit code 1 for bookkeeping purposes,
  but note `ExitCode()` only returns a real value if `receivedExit` was
  separately set by an explicit exit message/frame — this fallback code
  only feeds `exitChan`, which callers other than the primary `Wait()` path
  might observe.

## 10. Session list endpoint

```
GET /v1/sprites/{sprite}/exec
Authorization: Bearer {token}
```

SDK-modeled shape (`types.go` `Session`, consumed loosely as
`map[string]interface{}` in `session.go`, not a strict typed decode):

```go
type Session struct {
    ID             string
    Command        string
    Workdir        string
    Created        time.Time  // parsed from RFC3339 "created"
    BytesPerSecond float64
    IsActive       bool
    LastActivity   *time.Time // parsed from RFC3339 "last_activity", optional
    TTY            bool
}
```

**Actual observed response** (captured live, read-only, via `sprite api -s
fly-auth-test /exec -X GET` against a real sprite with zero active
sessions):

```json
{"count":0,"sessions":[]}
```

This confirms a top-level `{"sessions": [...]}` array (matching the SDK's
`SessionList`/loose-map parsing) plus a `count` field the SDK does not
model at all (harmless to ignore, or worth also reading for a quick session
count without counting the array). No live sessions were exercised, so the
per-session field shapes (`id`, `command`, `workdir`, `created`,
`bytes_per_second`, `is_active`, `last_activity`, `tty`) are confirmed only
by the SDK's parsing code, not by a live example — see Open Questions.

## 11. CLI notes and discrepancies vs. the SDK

From `sprite --help` / subcommand `--help` on the installed CLI:

- `sprite exec -tty` maps directly to the SDK's `tty=true` query param.
  Notably: `-tty` auto-forwards `TERM`, `COLORTERM`, `LANG`, `LC_ALL` from
  the local environment — a gateway terminal will want to set at least
  `TERM` explicitly in the `env` query params it sends, since a browser has
  no such environment to inherit from.
- `sprite exec -http-post`: *"Use HTTP/1.1 POST /exec instead of WebSockets
  (non-TTY only)"*. **This is a CLI-only feature with no corresponding code
  in the `sprites-go` SDK** — grepping the cloned SDK for any HTTP POST to
  `/exec` or an `http-post`-style option turns up nothing. Either the CLI
  implements this itself outside the SDK, or it's calling a lower-level
  helper not present in this repo. Treat this as a documented server
  capability (`POST /v1/sprites/{sprite}/exec` for non-interactive,
  non-streaming exec) that a gateway *could* use for one-shot commands, but
  its exact request/response shape is **unverified** here — do not assume it
  matches the WebSocket binary-frame protocol.
- `sprite exec -file value` (`source:dest` upload before exec) and
  `-dir`/`-env` map to Sprites SDK-level features not covered by
  exec.go's WebSocket path directly (file upload is presumably a separate
  filesystem API call before the exec starts, not part of this protocol).
- `sprite sessions attach <id>` / `sprite attach <id|name>` correspond to
  `Client.AttachSession`/`AttachSessionWithOrg`. The CLI's "smart match by
  ID or command name" (`sprite attach bash` attaches to the oldest session
  running `bash`) is a CLI-side convenience built on top of `ListSessions`,
  not a server feature.
- `sprite console` always allocates a TTY and pretty much wraps `sprite exec
  -tty <shell>` with shell auto-detection; *"Sessions can be detached and
  reattached using sprite exec -id"* — however no `-id` flag appears in
  `sprite exec --help`'s actual option list in this build (only `-dir`,
  `-env`, `-file`, `-http-post`, `-org`/`-o`, `-sprite`/`-s`, `-tty`); the
  documented way to reattach in this CLI build is `sprite sessions attach
  <id>` / `sprite attach <id>` instead. **Discrepancy**: the `console`
  help text references a flag that doesn't exist in `exec --help`'s output.
- `sprite sessions kill <id> --signal INT --timeout 5s` — confirms the kill
  endpoint takes a real timeout value in practice (the SDK always sends
  `timeout=0s`, but the server API clearly accepts other durations).
- `sprite api` is a thin authenticated-curl wrapper: without `-s`, paths are
  relative to `/v1/`; with `-s <sprite>`, relative to
  `/v1/sprites/<sprite>/`. Confirms the `/v1/sprites/{name}/...` path
  convention used throughout this doc.

## 12. Sprite idle/auto-suspend and what it means for a held-open exec/TTY socket

Sources: [docs.sprites.dev — Keeping a Sprite Running](https://docs.sprites.dev/keeping-sprites-running/),
[docs.sprites.dev — Sprites Overview](https://docs.sprites.dev/) (fly.io/docs/sprites/* returned 404s at
research time; sprites moved to its own `docs.sprites.dev` site).

- A Sprite has three states: **running** (billed), **warm**, **cold**
  (warm/cold both unbilled). Idle detection: *"Sprites become `warm`
  immediately when idle, and may eventually go `cold`."* Warm pause: compute
  stops, VM suspends, ~100-500ms wake time. Cold: in-memory state is
  dropped entirely, ~1-2s wake time.
- **Critically for a gateway holding an exec/TTY WebSocket open**: *"Open
  TCP connections drop on the pause, even on warm."* This directly means
  your gateway's WebSocket to the sprite (and therefore the browser's
  terminal session) will be severed as soon as the sprite decides it's
  idle — regardless of warm vs. cold. This was not spelled out in the SDK
  source (which has no special-case retry/backoff logic for this — a
  dropped connection just surfaces as a normal read error / `ErrNotStarted`
  style failure).
- What resets the idle timer (i.e. prevents the pause in the first place),
  per docs: an in-flight HTTP/API request, **output to a session or exec'd
  process's stdout** (with the caveat that *"redirecting to a file or
  detaching tmux doesn't count"*), an open TCP connection, or an active
  Task (see below). This implies an actively-typed-into or actively-producing-output
  terminal session should itself keep the sprite awake — but the moment
  output/input goes quiet, the idle clock resumes even with the WebSocket
  still open, and per the point above the connection is severed once the
  pause happens regardless of "session still logically open" status.
- To hold a sprite awake deliberately (e.g. for a long silent shell, or to
  keep a gateway connection stable across idle periods), the docs describe
  a **Tasks API** at the sprite's local management socket
  (`/.sprite/api.sock`), not the public `/v1/sprites/...` HTTP surface: a
  task is created with an expiry (max 1 hour), and the caller must refresh
  it faster than expiry (`heartbeat`, docs recommend "5-minute expiry
  refreshed every minute") or delete it when done. This is a mechanism
  presumably invoked *from inside the sprite*, not something an external
  gateway calls directly over the public API — **unverified**: nothing in
  `sprites-go` exposes a Tasks client, so it's unclear whether/how an
  external Go gateway process could register a task on behalf of a session
  it's proxying, short of also running code inside the sprite.
- Wake: *"The Sprite wakes on the next request—`warm` Sprites resume
  quickly, `cold` Sprites take a bit longer."* An incoming request to the
  sprite's URL (or, presumably, a new `/v1/sprites/{name}/exec` dial) wakes
  it automatically; the SDK's dial code has no special "waking" handling —
  it likely just blocks for the wake latency inside the normal WebSocket
  handshake/dial call, though this is inferred, not directly confirmed by
  a source that measured it.
- Separately, filesystem state (files, packages, git repos, DBs) persists
  across pause/wake; RAM and in-memory process state do not survive a
  pause — so a resumed exec session (if the server even offers to resume
  one across a pause, which is unclear — see Open Questions) would not
  simply pick back up mid-computation.

## Open questions / unverified

- **What actually happens server-side to a running exec session across a
  warm/cold pause.** Docs say TCP connections drop and RAM doesn't persist,
  but don't say whether the *session* (as returned by `GET
  /v1/sprites/{name}/exec` and reattachable by ID) still exists and is
  reattachable after a wake, or whether the underlying process is simply
  killed when the sprite pauses. A gateway needs to know whether "reconnect
  and attach to the same session ID" is a valid recovery strategy after an
  idle-triggered disconnect, or whether it must always start a fresh
  session post-wake.
- **`-http-post` non-TTY exec mode** (`sprite exec -http-post`): confirmed
  to exist in the CLI's help text, but its request/response format was not
  found anywhere in the `sprites-go` SDK source. Unverified: request method
  is presumably `POST /v1/sprites/{name}/exec` — is stdin supported at all,
  is stdout/stderr multiplexed or combined, is it fully buffered
  (non-streaming) or chunked?
- **`sprite console`'s reference to `sprite exec -id`** for detach/reattach
  doesn't match the flags actually listed by `sprite exec --help` in this
  build — possibly stale help text, possibly a flag hidden from `--help`.
  Not confirmed either way.
- **Exact set of possible `X-Sprite-Capabilities` values.** Only `"signal"`
  is referenced by the SDK; no enumeration of the full capability set was
  found in this repo.
- **The `timeout=` param on the kill endpoint** — SDK always sends `0s`; the
  CLI's `--timeout 5s` example implies real semantics (grace period before
  a harder kill?) but the exact behavior for non-zero values isn't
  documented in anything read here.
- **Whether a live, non-empty session list response matches the SDK's typed
  `Session` field names exactly** (`command`, `workdir`, `created`,
  `bytes_per_second`, `is_active`, `last_activity`, `tty`) — only the
  empty-list shape (`{"count":0,"sessions":[]}`) was captured live; running
  a real command and re-listing was avoided per this task's read-only
  constraints (would have required exec'ing something under sprite
  `fly-auth-test`/`igor`, which risked violating the "don't touch anything
  named `igor`" and general no-side-effects instructions).
- **Tasks API usage from outside the sprite.** The keepalive mechanism
  described in the idle/suspend docs (`/.sprite/api.sock`) appears to be an
  in-sprite local API, not reachable from an external Go gateway process —
  unconfirmed whether there's any public equivalent for a gateway to hold a
  sprite awake on behalf of a browser session without running code inside
  the sprite itself.
