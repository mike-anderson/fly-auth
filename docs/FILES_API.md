# Sprites filesystem API — as used by the file explorer

Reference: https://docs.sprites.dev/api/dev-latest/filesystem/ and the
`superfly/sprites-go` SDK (`filesystem.go`). Every row below was verified
live against `fly-auth-test` (sprite-version `0.0.1-rc47`) on 2026-08-30;
"docs say" notes mark where the live API differs from the documentation.

Base URL `https://api.sprites.dev` (`SPRITES_API_URL`), header
`Authorization: Bearer $SPRITE_TOKEN` — the same org token the console
uses. A cold sprite wakes on any call (first call ~1–2 s). Paths travel as
query parameters or JSON fields, never as URL segments, and are absolute.
File modes are octal strings **without** a leading zero in responses
(`"644"`); requests accept either form (`"0600"` and `"600"`).

## Endpoints

| Op | Request | Response |
|---|---|---|
| list | `GET /v1/sprites/{n}/fs/list?path=` | `{"path","entries":[Entry…],"count"}` — dotfiles included, order as returned by the OS |
| stat | `GET …/fs/list?path=<file>` | same shape, `entries[0]` is the file (`count: 1`) |
| read | `GET …/fs/read?path=` | raw bytes, `Content-Type: application/octet-stream`, `Content-Length`, `Accept-Ranges: bytes` |
| write | `PUT …/fs/write?path=[&mode=0600]` body = raw bytes | `{"path","size","mode"}`; **parent directories are created even without a flag** (docs say `mkdir=true`, SDK sends `mkdirParents=true`; both are accepted and neither is required) |
| mkdir | none | list first (existing dir → done, file → EEXIST), else write a random `<dir>/.mkdir-<hex>` placeholder and delete it |
| delete | `DELETE …/fs/delete` JSON `{"path","recursive"}` | `{"deleted":[…]\|null,"count"}` — **a missing path or a non-empty directory without `recursive` returns 200 with `count: 0`**; treat `count == 0` as "nothing deleted" |
| rename | `POST …/fs/rename` JSON `{"source","dest"}` | `{"source","dest"}` |
| copy | `POST …/fs/copy` JSON `{"source","dest","recursive":true}` | `{"copied":[{"source","dest"}],"count","totalBytes"}` |
| chmod | `POST …/fs/chmod` JSON `{"path","mode","recursive"}` | `{"affected":[{"path","mode"}],"count"}` |
| chown | `POST …/fs/chown` JSON `{"path","uid","gid","recursive"}` | not used: `Entry` carries no owner, so there is nothing to show or edit |
| watch | `WSS …/fs/watch` | see below |

`Entry`:

```json
{"name":".bashrc","path":"/home/sprite/.bashrc","type":"file","size":3771,"mode":"644","modTime":"2026-02-13T12:16:08Z","isDir":false}
```

`type` is `"file"` or `"directory"`; symlinks are not distinguished. Every
mutating call also accepts `"workingDir"` (base for relative paths) and
`"asRoot"`; the gateway sends neither.

## Errors

Non-2xx responses carry `{"error": "...", "code"?: "EISDIR"|"EINVAL"|…, "path"?: "..."}`:

- `404` `{"error":"open /x: no such file or directory","path":"/x"}` — list/read of a missing path
- `400` `{"error":"cannot read directory","code":"EISDIR","path":"/tmp"}` — read of a directory
- `400` `{"error":"strconv.ParseUint: parsing \"zz\": invalid syntax","code":"EINVAL"}` — bad mode
- `404` `{"error":"sprite not found"}` — unknown sprite (no `path`)

## Watch

Upgrade `wss://api.sprites.dev/v1/sprites/{n}/fs/watch` with the bearer
header (query parameters are ignored), then send

```json
{"type":"subscribe","paths":["/home/sprite"],"recursive":true}
```

The server answers `{"type":"subscribed","paths":[…]}` and then streams

```json
{"type":"event","path":"/home/sprite/new.txt","event":"chmod","timestamp":"2026-08-30T01:18:54Z","size":1}
```

per change (`event` values seen: `chmod`; the documented struct also has
`isDir` and `message`). A frame that is not JSON closes the connection.
The gateway only uses events as "something under this directory changed":
it never interprets `event`.

## Not offered by the API

No archive download/upload, search or glob, checksums, symlink targets,
owner in listings, or documented size limits. Anything beyond the table
above would have to go through the exec API.
