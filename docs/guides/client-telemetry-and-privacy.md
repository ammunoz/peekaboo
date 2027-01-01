# Client telemetry and privacy

Peekaboo's client SDK collects opt-out crash/performance diagnostics and
per-game opt-in/opt-out gameplay analytics from Godot games, including
single-player and player-hosted games that have no game server. It is part of
`addons/peekaboo` and sends compact JSON batches to the public ingest endpoint
`POST /telemetry`.

**Your game owns consent wording, prompts and store disclosures.** Peekaboo
only stores and displays what you send. Before shipping, have the game's own
privacy notice describe the categories below, how to withdraw consent, and how
players can reset their installation identifier. The optional consent panel in
`addons/peekaboo/ui/consent.gd` is a starting point you can restyle or replace.

## What is collected

Every record carries `record_id` (random 32 hex), `type`, `time` (Unix ms),
`game_id`, `server_id`, a `context` object (`game_version`, `platform`,
`app_run_id`, `install_id`, nullable `room_id`/`match_id`/`round`) and a
`data` object. `app_run_id` and `install_id` are random 32-hex identifiers.
No IP address, Referer, User-Agent or unique device ID is stored or logged by
Peekaboo. A game with diagnostics enabled may also send an optional
`device_snapshot` with hardware details (OS version, device model, CPU name and
core count, GPU name/vendor/type, graphics API and version, renderer, VSync
mode, an approximate RAM bucket, screen/window size, DPI, refresh rate and
scale). These details can make a device more recognisable even though they are
not a unique device ID, and no unique device ID or IP address is collected.
Games must update their own privacy notices and store disclosures to cover
these details if they send them. Reserved PII keys (`name`, `player_name`,
`display_name`, `username`, `code`, `lobby_code`, `room_code`, `ip`,
`ip_address`, `address`, `token`, `session_token`, `email`) are rejected anywhere
in `data`.

### Diagnostics (default `opt_out`, on until the player opts out)

| Type | Data |
|---|---|
| `run_start` | `{}` |
| `run_end` | `reason` |
| `error` | `kind, message, function, file, line, fingerprint, occurrences, stack[≤24], breadcrumbs[≤20]` |
| `unclean_exit` | `previous_app_run_id, last_screen, breadcrumbs` |
| `frame_rate` | `scene, window_s, frames, fps_p50, fps_p95, worst_frame_ms` |
| `load_time` | `stage, ms` |
| `connection_failed` | `stage, reason, elapsed_ms, attempt` |
| `disconnect` | `reason, initiated_by` |
| `device_info` | `device_type, os_family` (stored once per install) |
| `device_snapshot` | optional hardware details: `os_version, device_model, cpu_name, cpu_cores, ram_bucket, gpu_name, gpu_vendor, gpu_type, graphics_api, graphics_api_version, renderer, vsync, screen_w, screen_h, screen_dpi, screen_scale, refresh_hz, window_w, window_h` (latest stored per install) |

Diagnostics are core: they are accepted even when the manifest has no `client`
section. Error capture uses Godot's `Logger` (`OS.add_logger`, 4.5+) with a
mutex-protected ring; callbacks never print. Unclean exits are inferred from a
missing clean-exit marker and are reported as `unclean_exit`, never as a crash.

### Redaction and server error filters

`LiveOps.redact(value)` remembers literal strings to replace with `[redacted]`.
Longer values are replaced before shorter ones, so redacting `abc` after
`abcdef` cannot leave `def` behind. The client keeps up to 64 values and scrubs
breadcrumbs, error reports and telemetry before sending (including the
serialised body, so values containing JSON-escaped characters such as quotes,
backslashes or newlines are caught too). The server keeps up to 1024 values
(oldest dropped first) and scrubs captured server error messages, code,
function, file and stack lines, including errors already queued, in retry
batches or in flight. On a server, `redact()` covers **error reports only**; it
does not scrub events, room fields, gauges or commands. Stack lines are cut to
512 characters only after scrubbing, so a secret crossing that point is still
removed, and filter output strings use the existing wire limits.

`install_server({..., "error_filter": callable})` optionally filters server
errors on the main thread after the first scrub. The callable receives a copy of
the scrubbed error dictionary and must return a dictionary with a non-empty
string `message`; unknown keys and wrong types are dropped, then the result is
scrubbed again, truncated and queued. Any other result (including `null` or a
typed function that fails and returns `{}`) drops the error. If the option is
present but not a valid Callable, or the callable becomes invalid later (for
example its object is freed), every error is dropped with one warning; errors
are never sent unfiltered. Engine errors raised while the filter runs are
ignored by the log sink and counted in `status().error_filter_errors`, while
`status().error_filter_dropped` counts dropped errors, so a failing filter
cannot capture its own error and loop.

### Analytics (default set by the manifest)

| Type | Data |
|---|---|
| `screen_view` | `screen` (required) and optional `previous`, each declared in `client.screens` |
| `funnel_step` | `step`, declared in `client.funnel` |
| `game.*` | declared in `events` or `client.events`, with declared prop names and types only |
| `feedback.shown` | `form, version, prompt_id, activity?` for a declared feedback form |

Analytics records are only accepted when the game's current manifest contains
`client.consent.analytics` (`opt_in` or `opt_out`). Undeclared screens, steps,
events or props are rejected.

### Player feedback

`feedback.submitted` (`form, version, answers{key: value}, activity?, prompt_id?`) is a separate
record class, `feedback`. Submitting is the consent: it is accepted and sent whatever the analytics
and diagnostics choices are, even when the manifest has no `client` section, and queued submissions
are kept when analytics or diagnostics consent is withdrawn. Forms are validated against the
registered form version (not only the current manifest), answers must match the declared question
types, and at least one answer is required (`null`/omitted means skipped). `feedback.shown` is an
analytics record and is consent-gated; unsent shown records are purged when analytics is withdrawn.
The form's `anonymous` flag changes what is sent (see below).

Before shipping, add a short plain-language line beside the game's **Submit** button, for example:
"Submitting sends this feedback, the form version, your game version, platform, activity and any
shown room/match/round context to the developer." Keep the wording consistent with the game's own
privacy notice, and say when the form is anonymous; the game owns the final wording and placement.

## Consent

`client.consent.analytics` is required when a manifest has a `client` section;
`client.consent.diagnostics` defaults to `opt_out`. A mode of `opt_out` means
enabled until the player says no; `opt_in` means disabled until the player says
yes. The effective choice is the stored player choice if one exists, otherwise
the manifest default. Choices are stored in
`user://peekaboo/<game_id>/consent.json`.

- "Crash and performance reporting: opt-out (on by default)" is satisfied by
  `diagnostics = "opt_out"`. Diagnostics queued at startup under `opt_out` may
  be sent immediately.
- Disabling a class with `LiveOps.set_diagnostics(false)` or
  `LiveOps.set_analytics(false)` purges queued records of that class.
- A game that wants a first-run prompt can call `LiveOps.first_run_needed()`
  and then `LiveOps.submit_first_run_consent(diagnostics, analytics)` from its
  own UI or the included `addons/peekaboo/ui/consent.gd` panel.
- Submitting feedback is its own consent: `feedback.submitted` is sent **whatever** the analytics
  and diagnostics choices are (and survives their withdrawal). Only `feedback.shown` is analytics
  and follows the analytics choice. Do not gate the Submit button or `LiveOps.feedback(...)` on the
  consent toggles.
- The addon creates its local `install.json` and `session.json` (and `consent.json`/`queue.json`) on
  the device before any consent choice, as it does today. Choosing an anonymous form changes what is
  sent; it does not change or remove those local files. Use `LiveOps.forget_this_device()` or clear
  the game's `user://peekaboo/<game_id>/` directory if the game wants to remove local state.

### Anonymous forms

A form with `"anonymous": true` is marked by the game; there is no separate opt-in at submission
time.

- On a client, for both `feedback.submitted` and `feedback.shown`, the addon replaces `install_id`
  and `app_run_id` with fresh random 32-hex values for that record only and sends `room_id`,
  `match_id` and `round` as `null`. Other records keep the real ids/context.
- On the service (both HTTP ingest and agent WebSocket), anonymous rows have run, install, player,
  room and match ids blanked, round cleared, and occurrence/received timestamps floored to the hour.
  They keep the server id, activity, release, platform and that hour, plus the form version and
  answers (and an internal prompt id that is not exposed by the API).
- **Anonymous responses cannot be found by "Forget this device"** because the stored row has no
  install id or player link. Anonymous means Peekaboo stores no link to the player; it is **not a
  guarantee** against someone who has access to the database and server logs (for example via
  timing, free-text comments, or operational logs).

## Limits and queue behaviour

Client limits (contracts §4):

- Batch: ≤ 40 records and ≤ 32 KiB request body.
- Record: ≤ 16 KiB serialised; `message` ≤ 1 KiB; all other strings ≤ 256 B.
  **Exception:** `feedback.submitted` string answers are bounded by their question's `max_len`
  (characters, up to 1000 per answer and 2000 summed over a form's string questions), not 256 B;
  the 16 KiB record limit still applies. Redactions that make text longer are truncated back to
  `max_len`. Excess feedback submissions per install are rate limited by the server
  (`feedback_limited`, burst 20, 1/min).
- Server time window: records may be up to 7 days old and at most 5 minutes
  in the future.
- Client queue: ≤ 200 records and ≤ 256 KiB, TTL 7 days. Unsent feedback is kept on the device for
  up to 7 days like other records (and is pruned once older than that).
  Persisted at `user://peekaboo/<game_id>/queue.json`. On overflow the client
  drops the oldest record by class priority: performance (`frame_rate`,
  `load_time`) first, then screen/funnel/custom analytics and `feedback.shown`, then connection
  events, then other diagnostics, then `feedback.submitted` last; newest errors are kept.
  Deletion requests are stored separately in `delete.pending` and are never dropped by queue caps.
- Oversize records: the client drops oldest breadcrumbs first, then deepest
  stack frames (keeping the top), then drops the record and counts it. The
  server enforces the same size limits and rejects oversize records with
  `too_large` (an oversize whole body is `413`).

Client transport status handling:

| Status | Client action |
|---|---|
| 202 | accepted (duplicates too); remove batch |
| 200 `{accepted, rejected[{index, code}]}` | remove batch |
| 400, 405, 415 | drop batch |
| 413 | split the batch once; a still-oversize single record is dropped |
| 429 | keep; wait `Retry-After` seconds |
| 5xx, timeout, offline | keep; backoff 2 s → 15 min with ±20% jitter |

Server-side validation is strict per record: a batch gets `200` with
`accepted` and `rejected[{index, code}]` when some records are rejected, or
`202` when all are accepted (duplicates count as accepted). Malformed JSON,
unknown top-level fields, an unsupported schema, or an unknown game returns
`400`. Dedupe is on `(game_id, record_id)`; retries are safe.

## Deletion: forget this device

`LiveOps.forget_this_device()` clears the local queue, writes the old
`install_id` to `delete.pending`, generates a new random `install_id`, and sends
`{"schema":1,"op":"delete_install","game_id","install_id"}` with its own retry
and backoff. The server returns `202` (idempotent) and:

- deletes that install's `events`, `samples`, `error_events`, `runs`, `install_days`,
  `installs` and `client_devices` rows and recalculates client error-group counts approximately;
- deletes that install's feedback responses and prompts (leaving deletion tombstones so a queued
  retry cannot restore them). **Anonymous feedback rows carry no install id and cannot be found by
  "Forget this device"**;
- when the game's manifest declares `"player_identity": "persistent"`, also
  deletes server rows whose `player_ref` equals that `install_id` (`events`
  payload/`player_ref`, `round_players`, `departures`, `players`, and feedback rows linked to that
  player);
- clears the local queue (including unsent feedback) and breadcrumbs.
- Deleted comments/messages are removed from the live database, but **deleted comments remain in
  existing database backups until those backups are rotated out** by `[backup].keep_daily`.

A player can also withdraw analytics consent without deleting diagnostics, or
disable everything from the game's settings via `set_diagnostics(false)` and
`set_analytics(false)`. Withdrawing analytics purges queued `feedback.shown` records but does not
purge queued `feedback.submitted` submissions, and future submissions are still sent because
submitting is consent.

## Server storage and privacy

The public ingest listener is `127.0.0.1:8789` behind Caddy's `POST /telemetry`
reverse proxy. In-memory token buckets (per client IP and per `install_id`,
bounded LRU) and a global concurrency cap protect the service. The
`X-Peekaboo-Client-IP` header is only trusted from a loopback peer. IPs are
never written to the database or application logs.

How records are stored:

- `run_start` creates/keeps a `runs` row (`kind = client`, `run_id =
  app_run_id`); `run_end` closes it clean (`stopped`, `clean = 1`);
  `unclean_exit` closes the previous run as `crashed` (`clean = 0`) and is also
  recorded as a client error group/occurrence.
- `error` and `unclean_exit` go through the server-side fingerprint
  (`internal/crash`, scope `client`) into `error_groups` and `error_events`
  with release/platform from the context and `room_id`/`match_id`/`round` in
  the detail JSON. `error_events.record_id` dedupes retries.
- `screen_view` and `funnel_step` become `events` named `client.screen_view`
  and `client.funnel_step`; declared `game.*` events keep their name and
  manifest version. The payload carries `props` (the `data` object) and
  `install_id`.
- `frame_rate` becomes `samples` metrics `client.frame_rate.p50`,
  `client.frame_rate.p95` and `client.frame_rate.worst_frame_ms`; `load_time`
  becomes `client.load_time.<stage>`. Samples dedupe on
  `(game_id, record_id, metric)`.
- `device_info` is stored once per install as the event `client.device_info`.
- `device_snapshot` is stored in `client_devices`, one row per `(game_id, install_id)` with
  `record_id`, `reported_at` and the `data` JSON as `payload`; it does not write an `events`
  row. A snapshot with the same or a newer record time replaces the stored row, and an older
  snapshot is ignored. Missing `gpu_name` or `os_version` is grouped as `"unknown"`.
- `feedback.submitted` and `feedback.shown` go to the dedicated feedback tables (`feedback_forms`
  registry, `feedback_responses`, `feedback_answers`, `feedback_prompts`, `feedback_deleted`), not
  the `events` table. Comment text is stored only in `feedback_answers` — never in `events`,
  `audit_log`, server logs, reject paths or SSE payloads. Submissions are validated against the
  registered form version, not only the current manifest; activity comes from the round when known,
  then a declared client claim, else empty. Client `player_ref` is never trusted: it is linked only
  for `persistent` games when `install_id` is a known player. Feedback is idempotent on
  `(game_id, record_id)`; deleted rows are tombstoned so retries cannot restore them.
- Diagnostics-class records (`run_start`, `run_end`, `error`, `unclean_exit`, `frame_rate`,
  `load_time`, `connection_failed`, `disconnect`, `device_info`, `device_snapshot`) also update
  two install-activity tables: `installs` holds one row per `(game_id, install_id)` with
  first/last seen time and the latest platform and game release, and `install_days` holds one
  row per install per UTC day with that day's first/last activity time and latest
  platform/release. Analytics and feedback records never count an install.
- Install rows and `client_devices` snapshots are kept until "Forget this device". An optional
  `[retention].install_inactive_days` setting (default 0, keep forever) removes installs with no
  diagnostics activity for that many days, their `install_days` rows and their
  `client_devices` row. Day rows older than `max(raw_days, 120)` days are pruned. Rows deleted
  from the live database remain in existing database backups until those backups are rotated
  out by `[backup].keep_daily`.
  Upgrading backfills these tables only from raw data that has not been purged, so an install seen
  only before the upgrade's retention window counts as new the next time it reports. As with runs
  and events, a queued diagnostics record retried after "Forget this device" can recreate an
  install row.
- Feedback is kept for `[retention].feedback_days` (default 365 days, minimum 1), independently of
  `raw_days`; after that, responses, prompts and their comments (including unreviewed comments) are
  removed. Registered form definitions stay as registry history.
- Anonymous forms send no player link: run/install/player/room/match ids and round are blanked and
  timestamps floored to the hour; the server id, activity, release, platform and hour are kept.
  Because the row has no install id, it is not removed by "Forget this device".
- If a record names a server of the game that is already provisioned, that
  `server_id` is kept; otherwise it is stored under `server_id = "client"` with
  an auto-created `servers` row of kind `client` (existing rows and keys are
  never overwritten).

## Quick walkthrough: add client telemetry to a game

1. Add a `client` section to `peekaboo.json` and register the manifest:

   ```json
   "client": {
     "consent": {"analytics": "opt_out", "diagnostics": "opt_out"},
     "screens": ["menu", "lobby", "game"],
     "funnel": ["opened", "joined", "started", "finished"],
     "events": []
   }
   ```

   `analytics` is required inside `client.consent`; `diagnostics` defaults to
   `opt_out`.

2. Copy `addons/peekaboo/` into the game and install the client early (for
   example in an autoload or main scene):

   ```gdscript
   const LiveOps = preload("res://addons/peekaboo/live_ops.gd")

   func _ready() -> void:
       LiveOps.install_client({
           "manifest_path": "res://peekaboo.json",
           "endpoint": "https://game.example",  # or http://127.0.0.1:8789 in dev
           "game_version": ProjectSettings.get_setting("application/config/version"),
       })
   ```

   No autoload is required: the node is created at `/root/LiveOps`. A second
   install is a warned no-op. Without an endpoint and manifest every call is
   inert and touches no network or disk.

3. Record gameplay and diagnostics:

   ```gdscript
   LiveOps.screen("lobby")
   LiveOps.funnel("joined")
   LiveOps.load_time("boot", 420)
   LiveOps.breadcrumb("ui", "click", {"id": "play"})
   LiveOps.set_match_context("r_abc", "m_def", 0)
   LiveOps.connection_failed("connect", "timeout", 5000)
   LiveOps.disconnected("server_closed", "server")
   LiveOps.event("game.powerup", {"kind": "speed"})
   ```

4. Add settings toggles (and optionally a first-run consent panel):

   ```gdscript
   if LiveOps.first_run_needed():
       var panel = preload("res://addons/peekaboo/ui/consent.gd").new()
       add_child(panel)
   # Later, from your settings UI:
   LiveOps.set_diagnostics(settings.diagnostics)
   LiveOps.set_analytics(settings.analytics)
   LiveOps.forget_this_device()
   ```

5. Call `LiveOps.redact("my-secret-token")` for any dynamic secret you might
   include in a message, and `LiveOps.flush()` when you want an immediate send
   attempt. Each enabled class is queued only while that class is enabled. On a
   server, `redact()` covers error reports only, not events or room fields; use
   an `error_filter` in `install_server()` if you need to transform or drop
   server errors before they are queued.

6. For diagnostics in release builds, enable call-stack capture:
   `debug/settings/gdscript/always_track_call_stacks=true`.

7. Before releasing, update the game's privacy notice and store data-safety
   forms for the categories you enabled.

## Web builds and CORS

Same-origin web builds need no extra headers. A web build hosted on another
origin must list that exact origin in the service config:

```toml
[games.my-game]
web_origins = ["https://game.example"]
```

The ingest listener then answers `OPTIONS /telemetry` with `204` and sets
`Access-Control-Allow-Origin` only for that exact origin (plus
`Vary: Origin`, `Access-Control-Allow-Headers: Content-Type`,
`Access-Control-Allow-Methods: POST`). No CORS headers are sent for other
origins.

For clean-exit detection on Web, ship `addons/peekaboo/web/peekaboo-web.js` as
a separate script (CSP `default-src 'self'` forbids inline scripts) and call
`window.PeekabooWeb.configure({endpoint, game_id, install_id, app_run_id,
context})` from `JavaScriptBridge`. On `visibilitychange` (hidden) it writes a
localStorage heartbeat and sends `run_end(background)` with
`navigator.sendBeacon`; on `pagehide` it sends `run_end(pagehide)`. A stale
heartbeat on next load can be treated as an unclean exit by the game.

## Ingest endpoint summary

`POST /telemetry` requires `Content-Type: application/json`, maximum body
32768 bytes, and returns:

| Status | Meaning |
|---|---|
| 202 | all records accepted (duplicates included) |
| 200 | `{accepted, rejected:[{index, code}]}`; some records rejected |
| 400 | malformed JSON, unknown top-level field, unsupported schema, unknown game, >40 records |
| 405 | method other than POST/OPTIONS |
| 413 | request body exceeds 32768 bytes |
| 415 | Content-Type is not `application/json` |
| 429 | rate limited; honour `Retry-After` |
| 503 | ingest concurrency cap busy; retry shortly |

Deletion is `{"schema":1,"op":"delete_install","game_id","install_id"}` →
`202` idempotent.


### Web beacon opt-out

Pass `enabled: false` in `window.PeekabooWeb.configure({...})` (and set it before load in `window.PeekabooWebConfig`) when the player has diagnostics turned off; the helper then sends no `run_end` beacon and writes no heartbeat. The game owns this decision for the Web path.
