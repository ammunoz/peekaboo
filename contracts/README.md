# Contracts

Authoritative wire contracts for Peekaboo: JSON Schemas and golden vectors that tests check
against. Prose explanations live in `docs/reference/` and `docs/guides/`.

## Files

| File | Purpose |
|---|---|
| `manifest.schema.json` | JSON Schema 2020-12 for `peekaboo.json` |
| `helper-request.schema.json` | JSON Schema 2020-12 for a `peekaboo-ctl` socket request |
| `golden/auth.json` | Mutual HMAC-SHA256 auth test vector |
| `golden/manifest-hash.json` | Canonical hash of `examples/minimal-game/peekaboo.json` |
| `golden/sample-batch.json` | Example game-agent `batch` envelope |
| `golden/ingest-batch.json` | Example `POST /telemetry` body |

## Manifest

`peekaboo.json` is closed, max 256 KiB. Hash = `"sha256:" + hex(sha256(canonical JSON))`, where
canonical JSON has sorted object keys and no insignificant whitespace. Parsed manifests receive
defaults: `player_identity = "seat"`, `score_direction = "higher"`, event `version = 1`,
command `danger = "low"`, `timeout_ms = 5000`, `client.consent.diagnostics = "opt_out"`.

## Game server WebSocket `peekaboo.v1`

Endpoint: `ws://127.0.0.1:8788/v1/server`, subprotocol `peekaboo.v1`, JSON text frames. Every
message uses the envelope `{"v":1,"type","game_id","server_id","id","ts","body"}`.

| Type | Direction | Body |
|---|---|---|
| `auth_init` | game → service | `key_id, client_nonce, protocol{min,max}` |
| `challenge` | service → game | `server_nonce, key_id, protocol` |
| `auth` | game → service | `proof` |
| `welcome` | service → game | `protocol, server_proof, heartbeat_ms, server_time_ms, limits` |
| `hello` | game → service | `build{app_version,build_id,engine}, addon{version}, instance{id,pid,started_at_ms}, capabilities{name:version}, handlers?[name]` |
| `hello_ok` | service → game | `capabilities` (intersection, lower version), `declarations_required` |
| `declarations` | game → service | the manifest (`manifest.schema.json`) |
| `declarations_ok` | service → game | `schema_hash, warnings[]` |
| `heartbeat` | both | `seq, mono_ms, queued, dropped` |
| `heartbeat_ok` | both | `echo_seq, server_time_ms` |
| `batch` | both | `batch_id, seq, events[], gauges{}, rooms[{room_id,state}], errors[], dropped{}, queued{}` |
| `batch_ack` | both | `batch_id, seq, accepted, counts, rejects[≤5]{path,code}` |
| `handlers` | game → service | `names[]` — registered command handler names (unknown fields ignored) |
| `command` | service → game | `command_id, name, target, args, issued_at_ms, deadline_ms, timeout_ms, attempt` |
| `command_result` | game → service | `command_id, status(ok|error|rejected), code, message, data?, finished_at_ms` |
| `goodbye` | game → service | `reason` |
| `error` | service → game | `code, message, fatal, ref` |

`hello.handlers` is optional for backwards compatibility: an addon that omits it reports no
command handlers, so no commands are offered until a `handlers` message arrives. See
`docs/reference/protocol-notes.md` for the handler-reporting and command retry notes.

Close codes: `4400` bad handshake, `4401` auth failed, `4408` auth timeout, `4001` superseded,
`1002`, `1009`.

Core event names accepted in `batch.events[]` (entry: `name, at_ms, room_id?, match_id?, round?,
player_ref?, props`): `player.joined`, `player.departed`, `match.started`, `match.ended`,
`round.started`, `round.finished`, `scores.recorded`, `player.round`.

## Client ingest `POST /telemetry`

Write-only, `Content-Type: application/json`, no key or cookies. Body:
`{"schema":1,"game_id","sent_at","records":[{record_id,type,time,game_id,server_id,context,data}]}`.
Limits: batch ≤ 40 records and ≤ 32 KiB, record ≤ 16 KiB, message ≤ 1 KiB, strings ≤ 256 B.

| Type | Class | `data` |
|---|---|---|
| `run_start`, `run_end` | diagnostics | `reason` |
| `error` | diagnostics | `kind, message, function, file, line, fingerprint, occurrences, stack[≤24], breadcrumbs[≤20]` |
| `unclean_exit` | diagnostics | `previous_app_run_id, last_screen, breadcrumbs` |
| `frame_rate` | diagnostics | `scene, window_s, frames, fps_p50, fps_p95, worst_frame_ms` |
| `load_time` | diagnostics | `stage, ms` |
| `connection_failed` | diagnostics | `stage, reason, elapsed_ms, attempt` |
| `disconnect` | diagnostics | `reason, initiated_by` |
| `device_info` | diagnostics | `device_type, os_family` |
| `screen_view`, `funnel_step` | analytics | declared names and props only |
| declared `game.*` | analytics | declared names and props only |

Deletion request: `{"schema":1,"op":"delete_install","game_id","install_id"}` → `202`, idempotent.

Responses: `202` accepted (duplicates too), `200 {accepted, rejected[{index,code}]}`, `400/405/415`
drop batch, `413` split once, `429` retry after `Retry-After`, `5xx` backoff.
