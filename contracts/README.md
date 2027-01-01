# Contracts

Authoritative wire contracts for Peekaboo: JSON Schemas and golden vectors that tests check
against. Prose explanations live in `docs/reference/` and `docs/guides/`.

## Files

| File | Purpose |
|---|---|
| `manifest.schema.json` | JSON Schema 2020-12 for `peekaboo.json` |
| `helper-request.schema.json` | JSON Schema 2020-12 for a `peekaboo-ctl` socket request |
| `game-status.schema.json` | JSON Schema 2020-12 for a game's `status_file` |
| `server-status.schema.json` | JSON Schema 2020-12 for `peekaboo server status --json` |
| `release-archive.schema.json` | JSON Schema 2020-12 for `release.json` in a release archive |
| `alert-webhook.schema.json` | JSON Schema 2020-12 for the alert webhook POST body |
| `release-result.schema.json` | JSON Schema 2020-12 for one-line `peekaboo-ctl release` results |
| `golden/auth.json` | Mutual HMAC-SHA256 auth test vector |
| `golden/manifest-hash.json` | Canonical hash of `examples/minimal-game/peekaboo.json` |
| `golden/sample-batch.json` | Example game-agent `batch` envelope |
| `golden/ingest-batch.json` | Example `POST /telemetry` body |

## Manifest

`peekaboo.json` is closed, max 256 KiB. Hash = `"sha256:" + hex(sha256(canonical JSON))`, where
canonical JSON has sorted object keys and no insignificant whitespace. Parsed manifests receive
defaults: `player_identity = "seat"`, `score_direction = "higher"`, event `version = 1`,
command `danger = "low"`, `timeout_ms = 5000`, `client.consent.diagnostics = "opt_out"`.

The optional `feedback` section (max 16 versioned forms) and the `feedback` capability are paired:
a `feedback` section requires the capability (even if the array is empty), and the capability requires
a non-empty `feedback` array. An absent section means no feedback forms; no default `feedback` array
is added and no feedback field receives a default. Each form is closed (`id`, `version`, `label?`,
`headline?`, `anonymous?`, `questions` with 1–16 closed questions); `id` and question `key` match
`^[a-z][a-z0-9_]{0,31}$` and keys are unique and not reserved; `version` is 1–1,000,000 and
`(id, version)` is unique. Types are `bool`, `int`, `float`, `string` (`max_len` 1–1000 characters,
form sum ≤ 2000), and `enum` (`values` 2–12 unique non-empty strings ≤ 64 bytes); `int` and `float`
require integer `min` and `max` with `min < max` and absolute value ≤ 1e9. `headline` must name an
`int` or `float` question in the same form. A form definition never changes for a given
`(game_id, id, version)` — any edit needs a new version; registered versions are never removed and
results are never merged across versions. Full rules and limits are in
`docs/reference/manifest.md#feedback`.

## Game server WebSocket `peekaboo.v1`

Endpoint: `ws://127.0.0.1:8788/v1/server`, subprotocol `peekaboo.v1`, JSON text frames. Every
message uses the envelope `{"v":1,"type","game_id","server_id","id","ts","body"}`.

| Type | Direction | Body |
|---|---|---|
| `auth_init` | game → service | `key_id, client_nonce, protocol{min,max}` |
| `challenge` | service → game | `server_nonce, key_id, protocol` |
| `auth` | game → service | `proof` |
| `welcome` | service → game | `protocol, server_proof, heartbeat_ms, server_time_ms, limits` |
| `hello` | game → service | `build{app_version,build_id,engine}, addon{version,commit?}, instance{id,pid,started_at_ms}, capabilities{name:version}, handlers?[name]` |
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
command handlers, so no commands are offered until a `handlers` message arrives.

`hello.addon.commit` is optional and additive: 1–64 hex characters or `dev`. Older services ignore
the unknown field; newer services record it as `addon_commit` in the live server snapshot (empty
when omitted) and reject any other value with fatal `invalid_hello`. See
`docs/reference/protocol-notes.md` for the handler-reporting, addon-commit and command retry notes.

Close codes: `4400` bad handshake, `4401` auth failed, `4408` auth timeout, `4001` superseded,
`1002`, `1009`.

Core event names accepted in `batch.events[]` (entry: `name, at_ms, room_id?, match_id?, round?,
player_ref?, props`): `player.joined`, `player.departed`, `match.started`, `match.ended`,
`round.started`, `round.finished`, `scores.recorded`, `player.round`.

Feedback events also use `batch.events[]` (the events lane) and are accepted only when the `events`
and `feedback` wire capabilities are negotiated and the manifest declares the `feedback` capability.
They are not core event names and do not appear in Explore or the `events` table.

| Event | `props` (closed) |
|---|---|
| `feedback.submitted` | `form`, `version`, `answers{key: value}`, `submission_id`, `activity?`, `prompt_id?` |
| `feedback.shown` | `form`, `version`, `submission_id`, `prompt_id`, `activity?` |

`submission_id` is **required** on both events: 32 lowercase hex characters, made once by the addon
when the event is built and kept unchanged when the event is requeued or resent. The stored record id
is `"srv:" + submission_id` (never the batch's synthetic event id), so retries are idempotent and
nothing in the id links feedback to a batch or player event. `prompt_id` is 32 lowercase hex; required
on `feedback.shown` and optional on `feedback.submitted`. `answers` keys are the form's question keys;
a `null` value means skipped, and at least one answer must remain. Reject codes: `undeclared_form`,
`undeclared_question`, `bad_type`, `out_of_range`, `string_too_long`, `no_answers`, `bad_prompt_id`,
`bad_submission_id`, plus existing event codes (`undeclared_prop`, `invalid_prop`, `unknown_event`,
`undeclared_capability`, time-window codes). Feedback stored with a deleted
response's record id is not restored.

## Admin audience API

Endpoints: `GET /api/v1/games/{g}/audience/installs` and
`GET /api/v1/games/{g}/audience/performance`. Both require viewer on the game and have no
capability gate. `range` is `7d|30d|90d` for installs and `7d|30d` for performance (default
`30d`); optional `platform` and `release` filters; performance adds
`group_by=platform|release|gpu|os_version` (default `platform`; `gpu` and `os_version` use the
install's latest `client_devices` snapshot, with missing values grouped as `"unknown"`). Invalid
values return `400` with `invalid_range` or `unsupported_group_by`.

Installs response (`range` above, `platform`/`release` omitted):

```json
{"range":"30d","since_ms":1700000000000,
 "kpis":{"total_installs":0,"new":0,"new_prior":null,"active_today":0,"new_today":0,
         "active_30d":0,"returning_30d_pct":null},
 "daily":[{"day":"2026-12-01","new":0,"returning":0}],
 "by_platform":[{"key":"windows","installs":0}],
 "by_release":[{"key":"1.4.0","installs":0}],
 "platforms":["windows"],"releases":["1.4.0"]}
```

Performance response:

```json
{"range":"30d","group_by":"platform",
 "kpis":{"installs_reporting":0,"median_fps":null,"slow_end_fps":null,"pct_under_30":null},
 "groups":[{"key":"windows","installs":0,"median_fps":null,"slow_end_fps":null,
            "runs":0,"crashes":0,"crash_rate_pct":null}],
 "platforms":[],"releases":[]}
```

Definitions (UTC calendar-day windows, per-install medians, `"other"` release bucket and `null`
rules) are in `docs/reference/api-http.md#audience-installs-and-performance`.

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
| `device_snapshot` | diagnostics | optional: `os_version, device_model, cpu_name, gpu_name, gpu_vendor, graphics_api_version` (strings ≤256 B), `ram_bucket`, `gpu_type`, `graphics_api`, `renderer`, `vsync` (enums), `cpu_cores` (1-1024), `screen_w, screen_h, window_w, window_h` (1-65536), `screen_dpi, refresh_hz` (1-10000), `screen_scale` (>0, ≤10); stored in `client_devices` |
| `screen_view`, `funnel_step` | analytics | declared names and props only |
| declared `game.*` | analytics | declared names and props only |
| `feedback.submitted` | feedback | `form, version, answers{key: value}, activity?, prompt_id?` |
| `feedback.shown` | analytics | `form, version, prompt_id, activity?` |

`feedback.submitted` needs **no consent and no `client` section**: submitting is the consent, so this
record is accepted even when analytics/diagnostics consent is off or no manifest is loaded, as long as
the form version is registered. It is rate limited per `install_id` (burst 20, refill 1/min) and excess
rejects with `feedback_limited`. `feedback.shown` is an analytics record and stays consent-gated by
`client.consent.analytics`. Feedback records have a closed `data` object: `submission_id` and
`player_ref` are unknown fields here (the record id is already a random 32-hex `record_id`), and
`activity` is optional. Form definitions are looked up in the registered form registry, not the current
manifest, so older registered versions keep working. `feedback.submitted` string answers are the
exception to the 256 B string limit: each answer string is bounded by its question's `max_len`
(characters, up to 1000; form sum ≤ 2000) and the whole record still has the 16 KiB `MaxRecordBytes`
limit. Reject codes for feedback records add `undeclared_form`, `undeclared_question`, `bad_type`,
`out_of_range`, `string_too_long`, `no_answers`, `bad_prompt_id`, `feedback_limited` to the existing
codes (`unknown_field`, `missing_field`, `bad_type`, `too_large`, etc.).

Deletion request: `{"schema":1,"op":"delete_install","game_id","install_id"}` → `202`, idempotent.
Deletion removes that install's feedback responses/prompts and leaves deletion tombstones so a queued
retry cannot restore them; anonymous feedback rows carry no install id and are not found by it.

Responses: `202` accepted (duplicates too), `200 {accepted, rejected[{index,code}]}`, `400/405/415`
drop batch, `413` split once, `429` retry after `Retry-After`, `5xx` backoff. Per-record feedback
rejections use the codes above; accepted records are idempotent on `(game_id, record_id)`, and a
retry after deletion adds nothing.
