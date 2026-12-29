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
No IP address, Referer, User-Agent or device hardware identifier is stored or
logged by Peekaboo. Reserved PII keys (`name`, `player_name`, `display_name`,
`username`, `code`, `lobby_code`, `room_code`, `ip`, `ip_address`, `address`,
`token`, `session_token`, `email`) are rejected anywhere in `data`.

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

Diagnostics are core: they are accepted even when the manifest has no `client`
section. Error capture uses Godot's `Logger` (`OS.add_logger`, 4.5+) with a
mutex-protected ring; callbacks never print. Unclean exits are inferred from a
missing clean-exit marker and are reported as `unclean_exit`, never as a crash.

### Analytics (default set by the manifest)

| Type | Data |
|---|---|
| `screen_view` | `screen` (required) and optional `previous`, each declared in `client.screens` |
| `funnel_step` | `step`, declared in `client.funnel` |
| `game.*` | declared in `events` or `client.events`, with declared prop names and types only |

Analytics records are only accepted when the game's current manifest contains
`client.consent.analytics` (`opt_in` or `opt_out`). Undeclared screens, steps,
events or props are rejected.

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

## Limits and queue behaviour

Client limits (contracts §4):

- Batch: ≤ 40 records and ≤ 32 KiB request body.
- Record: ≤ 16 KiB serialised; `message` ≤ 1 KiB; all other strings ≤ 256 B.
- Server time window: records may be up to 7 days old and at most 5 minutes
  in the future.
- Client queue: ≤ 200 records and ≤ 256 KiB, TTL 7 days.
  Persisted at `user://peekaboo/<game_id>/queue.json`. On overflow the client
  drops the oldest record by class priority: performance (`frame_rate`,
  `load_time`) first, then screen/funnel/custom analytics, then connection
  events, then other diagnostics; newest errors are kept. Deletion requests are
  stored separately in `delete.pending` and are never dropped by queue caps.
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

- deletes that install's `events`, `samples`, `error_events` and `runs` and
  recalculates client error-group counts approximately;
- when the game's manifest declares `"player_identity": "persistent"`, also
  deletes server rows whose `player_ref` equals that `install_id` (`events`
  payload/`player_ref`, `round_players`, `departures`, `players`).

A player can also withdraw analytics consent without deleting diagnostics, or
disable everything from the game's settings via `set_diagnostics(false)` and
`set_analytics(false)`.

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
   attempt. Each enabled class is queued only while that class is enabled.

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
