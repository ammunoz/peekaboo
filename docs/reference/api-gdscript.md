# `LiveOps` GDScript API (addon `0.3.1`)

The addon lives in `addons/peekaboo/` and exposes one static facade, `class_name LiveOps`,
defined in `addons/peekaboo/live_ops.gd`. Install it by extracting the release zip into the game
project (creating `res://addons/peekaboo/`), or by copying `addons/peekaboo/` from a checkout.
`make example-sync` does the copy for the example project. See [addon.md](addon.md) for package
and registry details.

No autoload is required: `install_server()` / `install_client()` creates a single node named
`LiveOps` under `/root`. You may also preload the script by path to avoid depending on the global
class cache (useful in headless runs):

```gdscript
const LiveOps := preload("res://addons/peekaboo/live_ops.gd")
```

Headless runs that rely on `class_name LiveOps` elsewhere should run
`godot --headless --path <project> --import` once so the class is registered.

This page is the authoritative list of the facade's public static methods. Module rules and
manifest fields are in [reference/manifest.md](manifest.md) and
[concepts/integration-levels.md](../concepts/integration-levels.md).

---

## At a glance

```gdscript
# Install / lifecycle
static func install_server(options: Dictionary = {}) -> Error
static func install_client(options: Dictionary = {}) -> Error
static func node() -> Node
static func status() -> Dictionary
static func shutdown(timeout_ms: int = 500) -> void
static func flush() -> void

# Server helpers (also inert without an installed server node)
static func gauge(name: String, value: float) -> void
static func event(name: String, props: Dictionary = {}, context: Dictionary = {}) -> void
static func set_room(room_id: String, state: Dictionary) -> void
static func clear_room(room_id: String) -> void
static func player_joined(context: Dictionary, player_ref: String) -> void
static func player_departed(context: Dictionary, player_ref: String, reason: String, info: Dictionary = {}) -> void
static func start_match(context: Dictionary = {}, info: Dictionary = {}) -> String
static func end_match(match_id: String, reason: String = "completed", info: Dictionary = {}) -> void
static func start_round(context: Dictionary, info: Dictionary) -> void
static func finish_round(context: Dictionary, info: Dictionary) -> void
static func record_scores(context: Dictionary, result: Dictionary) -> void
static func player_round(context: Dictionary, player_ref: String, info: Dictionary) -> void
static func register_command(name: String, handler: Callable) -> Error
static func unregister_command(name: String) -> void
static func complete_command(command_id: String, result: Dictionary) -> void
static func redact(value: String) -> void

# Feedback helpers (client and server nodes; also inert without an installed node)
static func feedback_shown(form_id: String, context: Dictionary = {}) -> String
static func feedback(form_id: String, answers: Dictionary, context: Dictionary = {}) -> bool

# Client helpers (backed by the client node; also inert without an installed client node)
static func first_run_needed() -> bool
static func submit_first_run_consent(diagnostics: bool, analytics: bool) -> void
static func set_diagnostics(enabled: bool) -> void
static func set_analytics(enabled: bool) -> void
static func screen(name: String, extra: Dictionary = {}) -> void
static func funnel(step: String, extra: Dictionary = {}) -> void
static func connection_failed(stage: String, reason: String, elapsed_ms: int) -> void
static func disconnected(reason: String, initiated_by: String) -> void
static func load_time(stage: String, ms: int) -> void
static func breadcrumb(kind: String, name: String, data: Dictionary = {}) -> void
static func set_match_context(room_id: String, match_id: String, round_num: int) -> void
static func set_server_id(server_id: String) -> void
static func redact(value: String) -> void
static func forget_this_device() -> void
```

Public constants: `DEFAULT_URL = "ws://127.0.0.1:8788/v1/server"`, `ENV_URL = "PEEKABOO_URL"`,
`ENV_GAME_ID = "PEEKABOO_GAME_ID"`, `ENV_SERVER_ID = "PEEKABOO_SERVER_ID"`,
`ENV_AUTH_KEY_FILE = "PEEKABOO_AUTH_KEY_FILE"`.

`event()` is shared: on a client node it routes to `client_event()` (gameplay analytics); on a
server node it routes to the custom-event module. `redact()` works on both roles (with different
caps and scope; see below). All other helpers are role-specific and are a silent no-op when called
on the wrong role or with nothing installed.

---

## Install and lifecycle

### `install_server(options: Dictionary = {}) -> Error`

Creates a `/root/LiveOps` node in server role and starts the agent connection. Call it on the
main thread in or after `_ready()` (the node is attached immediately if the tree root is ready,
otherwise deferred with `add_child.call_deferred`). Calling it when any LiveOps node is already
installed (server **or** client) returns `ERR_ALREADY_IN_USE` after `push_warning`; the first
node remains the target of every call. The return value is otherwise `OK`, even when the options
are incomplete: an incomplete configuration leaves the addon **inert** (`status().configured ==
false`, no network, no disk) and prints a `push_warning` if a `game_id` was given but `server_id`
or the key was missing.

| Option | Type | Default / fallback | Meaning |
|---|---|---|---|
| `url` | String | `PEEKABOO_URL` env, else `ws://127.0.0.1:8788/v1/server` | Agent WebSocket URL (`ws://…/v1/server`). |
| `game_id` | String | `PEEKABOO_GAME_ID` env | Game id declared in the manifest. |
| `server_id` | String | `PEEKABOO_SERVER_ID` env | Server slot id created with `peekaboo server add`. |
| `key_file` | String | `PEEKABOO_AUTH_KEY_FILE` env | Path to the JSON key file (`{"key_id":"k_…","secret":"<base64url 32 bytes>"}`). Relative paths are resolved against `res://`. |
| `manifest_path` | String | none (empty) | Path to `peekaboo.json`. Relative paths resolve against `res://`. If omitted/empty or invalid, the addon sends a minimal core-only manifest for `game_id`; an invalid manifest logs `push_warning("Peekaboo: manifest rejected: …")`. |
| `app_version` | String | project `application/config/version`, else `"0.0.0"` | Build identity reported in `hello`. |
| `build_id` | String | `""` | Optional build identifier (commit, CI number). |
| `capture_errors` | bool | `true` | Install the Godot 4.5+ `Logger` error sink. |
| `error_filter` | Callable | unset (send all scrubbed errors) | Optional filter called on the main thread for each captured server error. It receives a copy of the scrubbed entry and must return a `Dictionary` with a non-empty String `message`; only known error keys with the right types are kept. Anything else (including a failed call returning `null` or `{}`) drops the error. If the option is present but not a valid Callable at install, or the Callable becomes invalid later (for example its object is freed), every error is dropped and one warning is logged. Never called from the Logger callback. |

`configured` is true only when `game_id`, `server_id`, a readable key with non-empty `key_id` and
a 32-byte secret are all present. The key file is read once at install; a missing file logs
`push_warning` and leaves the addon unconfigured. The node starts connecting on the next process
frame; connection/handshake happens in `_process` (`PROCESS_MODE_ALWAYS`), never blocking the
caller. Reconnects back off 1, 2, 4, 8, 15, 30 s (±20%).

### `install_client(options: Dictionary = {}) -> Error`

Creates `/root/LiveOps` in client role for player-side telemetry (including single-player and
player-hosted games, which have no game server). Same one-node rule and return values as
`install_server`.

| Option | Type | Default | Meaning |
|---|---|---|---|
| `endpoint` | String | `""` (no env fallback) | Base URL of the public ingest (for example `https://telemetry.example.com`, or `http://127.0.0.1:8789` locally). Requests go to `<endpoint>/telemetry`. Trailing slashes are stripped. |
| `manifest_path` | String | `""` | Path to the game's `peekaboo.json` (relative resolves against `res://`). Required for a configured client: the manifest supplies `game_id`, the `client` section (consent/screens/funnel/events). |
| `game_id` | String | `manifest.game_id` | Override game id for the ingest records. |
| `game_version` | String | project `application/config/version`, else `"0.0.0"` | Sent in every record's context. |
| `storage_dir` | String | `user://peekaboo/<game_id>` | Where `consent.json`, `queue.json`, `install.json`, `session.json`, `delete.pending` live. |
| `transport_hook` | Object | built-in HTTP transport | Test seam: an object with `deliver(url, body, callback)`. Not for production use. |
| `clock` | Callable | system clock | Test seam returning Unix ms. |
| `device_snapshot_hook` | Callable | built-in device collector | Test seam returning a raw hardware `Dictionary` (same keys as `device_snapshot`); empty/invalid values are still omitted. Not for production use. |

The client is `configured` when `endpoint` is non-empty, the manifest loaded, and `game_id` is
non-empty. When unconfigured the node stays inert (`state == "unconfigured"`), writes nothing and
sends nothing. When configured, `setup()` loads or creates a random 32-hex `install_id`, starts a
new `app_run_id`, detects an unclean previous exit from `session.json`, loads the queue and
consent file, installs the error sink if diagnostics are enabled, queues `run_start`, records
`device_info` once per install, queues `device_snapshot` once per app run, and sets
`state = "ready"`.

### `node() -> Node`

Returns the installed `/root/LiveOps` node, or `null` when nothing is installed. Use it to connect
signals (see below). Do not free it yourself; call `LiveOps.shutdown()`.

### `shutdown(timeout_ms: int = 500) -> void`

Server: if ready, sends `goodbye {reason:"shutdown"}`, polls the socket once, closes it, sets state
`closed`, uninstalls the error sink, and removes/frees the node. Client: marks a clean exit
(`run_end` with reason `shutdown`), uninstalls the error sink, sets state `closed`, and removes
the node. After `shutdown()`, every helper is inert again and `install_*` may be called again.
`timeout_ms` is accepted for API compatibility; the current implementation is non-blocking and
does not synchronously wait (the example waits ~0.8 s after `flush()` before calling `shutdown`).

### `flush() -> void`

Server: if configured and `ready`, drains the error sink and tries to send queued batches
immediately (bounded by the in-flight limit); no-op otherwise. Client: pumps the telemetry queue
immediately (`client_flush()`); no-op if unconfigured. Never blocks.

---

## Status and state

### `status() -> Dictionary`

Returns the installed node's live status; without a node it returns the unconfigured shape below.
Keys on the **server** node:

| Key | Type | Meaning |
|---|---|---|
| `role` | String | `"server"` |
| `configured` | bool | key/ids present |
| `state` | String | `unconfigured`, `disconnected`, `connecting`, `authenticating`, `hello`, `declarations`, `ready`, `backoff`, `closed` |
| `url` | String | configured agent URL |
| `endpoint` | String | `""` |
| `game_id`, `server_id` | String | configured ids |
| `addon_version` | String | `"0.3.1"` |
| `addon_commit` | String | addon build commit from `core/build_info.gd`; `"dev"` in a working copy or tree archive, hex in a release zip. Sent as optional `hello.addon.commit` |
| `schema_hash` | String | manifest hash received in `declarations_ok` (empty until ready) |
| `capabilities` | Dictionary | negotiated wire capabilities `{name: version}` from `hello_ok` (for example `{"core":1,"events":1,"rooms":1,"rooms":…}`) |
| `queued` | Dictionary | queued item counts per lane (events/errors/rooms/gauges) |
| `dropped` | Dictionary | dropped counts per lane/reason (snapshot) |
| `total_dropped` | int | total dropped |
| `noops` | Dictionary | counted no-ops by capability/reason (e.g. `"rooms"`, `"events.undeclared_event"`, `"players.invalid_reason"`) |
| `in_flight` | int | batches awaiting ack |
| `retry_batches` | int | batches waiting to be resent |
| `seq` | int | last batch sequence number |
| `last_error` | String | last service `error` message or connection failure reason |
| `last_close_code` | int | last WebSocket close code |
| `handlers` | Array | registered command handler names |
| `error_filter_dropped` | int | server errors dropped by `error_filter` (invalid result, invalid/freed Callable, or filter option not a valid Callable) |
| `error_filter_errors` | int | engine errors raised while `error_filter` ran; they are ignored by the sink and counted here instead of being captured and filtered again |
| `error_malformed` | int | entries dropped without `error_filter` because they were not a Dictionary or had no non-empty `message` |

Keys on the **client** node:

| Key | Type | Meaning |
|---|---|---|
| `role` | String | `"client"` |
| `configured` | bool | endpoint + manifest + game id present |
| `state` | String | `unconfigured`, `ready`, `closed` |
| `url` | String | `""` |
| `endpoint` | String | configured ingest endpoint |
| `game_id`, `server_id` | String | game id; server id default `"client"` (changed by `set_server_id`) |
| `addon_version` | String | `"0.3.1"` |
| `addon_commit` | String | addon build commit from `core/build_info.gd` (`"dev"` outside a release zip) |
| `schema_hash` | String | `""` |
| `capabilities` | Dictionary | `{}` |
| `queued` | Dictionary | `{"diagnostics": n, "analytics": n, "feedback": n, "total": n}` |
| `dropped` | Dictionary | dropped counts by reason |
| `total_dropped` | int | total dropped |
| `in_flight` | int | 1 while a request is being sent, else 0 |
| `last_error` | String | last transport error |
| `noops` | Dictionary | `{}` |
| `install_id` | String | random 32-hex install id (resettable by `forget_this_device`) |
| `app_run_id` | String | random 32-hex id for this launch |
| `consent` | Dictionary | effective choices `{"diagnostics": bool, "analytics": bool}` |
| `next_send_ms` | int | earliest next send attempt (backoff/Retry-After) |

The node also exposes the same dictionaries through its `status()` method, and the server node
exposes fields `role`, `state`, `configured` readable via `node().get("role")` etc. (used internally
to route helpers).

### Signals on `node()` (server node)

```gdscript
LiveOps.node().state_changed.connect(func(state: String): ...)
LiveOps.node().command_received.connect(func(command: Dictionary): ...)
LiveOps.node().command_finished.connect(func(result: Dictionary): ...)
```

- `state_changed(state: String)` — emitted on handshake transitions (`disconnected` →
  `connecting` → `authenticating` → `hello` → `declarations` → `ready`), on `backoff`, and on
  `closed`. Connect after `install_server()` (the node exists synchronously; attach itself may be
  deferred to the root, which does not affect signals).
- `command_received(command: Dictionary)` — emitted on the main thread just before a command is
  dispatched to its registered handler. The dictionary is the `command` body (`command_id, name,
  target, args, issued_at_ms, deadline_ms, timeout_ms, attempt`). Observational; the registered
  handler still produces the result. Disconnecting/connecting does not replace handlers.
- `command_finished(result: Dictionary)` — emitted when a terminal result is produced, whether
  from a handler return, a cached replay, an invalid return (`code:"invalid_return"`), a missing
  handler (`rejected`/`no_handler`), or expiry (`rejected`/`expired`). The body has
  `command_id, status, code, message, finished_at_ms` and optional `data`.

The client node has only `state_changed(state: String)` (emitted on `ready` and `closed`).

---

## Threading and main-loop rules

- **Call the facade from the main thread.** Public calls only validate and copy data into bounded
  queues; all socket I/O, JSON serialisation and transport pumping happen in the node's `_process`
  (server node is `PROCESS_MODE_ALWAYS`; client node pumps `_process(delta)`). There is no mutex
  around public queues, so calling them from worker threads is not supported.
- Public calls never block gameplay: validation failures and capability misses return immediately
  (server helpers return `void` on the facade; the underlying module functions return `bool`).
- Command **handlers run on the main thread** inside `_process` when a `command` frame arrives; a
  frame delivered on another thread is parked and dispatched from `_process`. A handler must not
  block: finish immediately or return `{"pending": true}` and call `complete_command()` later.
- Error capture (`OS.add_logger`/`Logger`, Godot 4.5+) callbacks may run on **any** thread; the
  addon's log sink only appends to a bounded mutex-protected ring and never prints. Scrubbing,
  redaction and the `error_filter` run on the **main thread** when the sink is drained, never in
  the Logger callback. While the filter runs, the sink ignores errors from that thread and counts
  them in `status().error_filter_errors`, so a failing filter cannot capture its own error and
  loop. You do not call the sink directly.
- `install_*` may be called from `_ready()`: if the tree root is not ready yet the node is added
  with `call_deferred`. If `install_*` is called before any `SceneTree` exists, the node is created
  but processing stays disabled.

---

## Inert and no-op behaviour

Nothing here throws or crashes when Peekaboo is not configured; every call has a defined no-op.

| Situation | What happens |
|---|---|
| No node installed | Server helpers return immediately. `start_match` still returns an id: `info.match_id` if it is a valid opaque id, else a fresh random `"m_" + hex(8)`. `register_command` returns `ERR_UNAVAILABLE`. `status()` returns `{role:"", configured:false, state:"unconfigured", addon_version:"0.3.1", addon_commit:"dev", game_id:"", server_id:"", schema_hash:"", capabilities:{}, queued:{}, dropped:{total:0}, total_dropped:0, in_flight:0, last_error:"", noops:{}, url:"", endpoint:"", handlers:[], error_filter_dropped:0, error_filter_errors:0, error_malformed:0}` (a release zip reports its commit hash instead of `"dev"`). `first_run_needed()` returns `false`. Client helpers return/do nothing. `node()` returns `null`. |
| Node installed but not `configured` | Server: state `unconfigured`; module calls see no negotiated capabilities and are counted no-ops in `status().noops` (e.g. `"rooms"`, `"gauges"`); nothing is queued or sent. `register_command` still stores handlers locally and returns `OK`/`ERR_ALREADY_EXISTS` as usual; they are reported at the next `hello`. Client: setup returns before creating consent/queue; all helpers are no-ops (`first_run_needed()` is `false`). |
| Configured, not yet `ready` (connecting/backoff) | Server module calls are counted no-ops because `has_capability()` requires state `ready`; data is **not** buffered from before readiness except what was explicitly queued after ready. Call `install_server()` early and wait for `status().state == "ready"` before sending if you need the first events. Commands may be registered at any time. |
| Service did not negotiate a capability | The wire capabilities the addon offers are `core, gauges, events, commands, error_capture, rooms, players, matches, scores, participation, feedback` (version 1). The service answers with the intersection; a call for a non-negotiated capability is a counted no-op (`status().noops[cap]++`). |
| Manifest lacks the capability | The addon may negotiate the wire capability and send, but the service rejects the affected events/rooms with `undeclared_capability` (or ignores rooms without `rooms`); counts appear in the next `batch_ack.rejects` (`seen` indirectly via server responses, not in addon `noops`). Declare the capability to use the module. |
| Invalid arguments / undeclared field / reserved key | Addon drops the call and increments `noops["<module>.<reason>"]` (for example `rooms.undeclared_room_field`, `scores.rules_version_mismatch`, `participation.undeclared_activity`, `events.undeclared_event`). Nothing is queued. |
| Client helpers with consent off / undeclared analytics | `screen()` for an undeclared screen returns without queueing; `funnel()` likewise; analytics calls are dropped while analytics consent is not effective. `error`/diagnostics are dropped while diagnostics consent is off; disabling a class purges its queued records. |
| Client unconfigured | `install_client` validation failures / missing endpoint keep all helpers inert. |

Queue bounds (server, per contracts): core events 256, custom events 512, errors 128, rooms 512,
gauges 128; oldest items drop and drops are counted by lane/reason in `dropped` and
`total_dropped`. Batch limits: 128 events, 32 errors, 32 rooms, 64 gauges, 64 KiB frame, 32 KiB
batch. No disk spool for servers.

---

## Server helpers

Context dictionaries accept optional `room_id`, `match_id`, `round` (int ≥ 0), `player_ref`; ids
must be opaque `[A-Za-z0-9_-]{1,64}` (never a name, IP, peer/transport id or token). Reserved keys
rejected anywhere in payloads: `name`, `player_name`, `display_name`, `username`, `code`,
`lobby_code`, `room_code`, `ip`, `ip_address`, `address`, `token`, `session_token`, `email`
(case-insensitive).

### `gauge(name: String, value: float) -> void`

Queue the latest value of a named gauge. `name` must be 1–64 characters; `value` finite. The
service stores samples and exposes the latest value on Overview and in `/timeseries`; declare the
key in manifest `metrics` for a label/unit. Requires negotiated `gauges` (no manifest capability
needed). Replaces the previous queued value for that name before sending; at most 64 per batch.

### `event(name: String, props: Dictionary = {}, context: Dictionary = {}) -> void`

Server: send a declared custom event. `name` must start with `game.`, be declared in manifest
`events`, and `capabilities` must include `custom_events`; every prop must be declared with a
matching type. On a client node it calls the client analytics path (`client_event`) instead.

### `set_room(room_id: String, state: Dictionary) -> void`

Publish the latest snapshot of a room (replaces the previous state; coalesced per room id).
Requires negotiated `rooms`; server-side storage requires manifest `rooms`. Every key in `state`
must be declared in `room_fields`, except `"players"` which is an array of up to 256 objects
`{"ref": player_ref, ...declared player_fields}`. Missing declared fields are allowed; unknown
fields (`undeclared_room_field`), reserved keys, invalid ids/field values are dropped with a
counted no-op. Opaque `room_id`. The service exposes the room in `/live` and Overview gauges are
not derived automatically.

### `clear_room(room_id: String) -> void`

Remove a room from live state (`state:null` change). Requires negotiated `rooms` + manifest
`rooms` for it to appear in `/live`. Opaque id.

### `player_joined(context: Dictionary, player_ref: String) -> void`

Emit core event `player.joined` with `player_ref` and context. Requires `players` capability
(negotiated; and in manifest for the service to accept it). Opaque `player_ref`.

### `player_departed(context: Dictionary, player_ref: String, reason: String, info: Dictionary = {}) -> void`

Emit `player.departed`. `reason` must be one of `left`, `dropped_returned`, `dropped_lost`,
`removed`, `server_ended`. `info` accepts only: `standing` (Dictionary with optional `round` int
≥ 0, `score` finite number, `placement` int ≥ 1, `connected` bool), `away_ms` (int ≥ 0),
`command_id` (opaque id). Events are projected into the players/departures/engagement views.
Requires `players`.

### `start_match(context: Dictionary = {}, info: Dictionary = {}) -> String`

Emit `match.started` and return the match id. Id is `info.match_id` if it is a valid opaque id,
otherwise generated `"m_" + random hex(8)`. Works without a service (returns an id) so game flow
does not need to branch. `context` may include `room_id`; `info.planned_rounds` optional int ≥ 0.
Requires negotiated `matches` (and manifest `matches` for storage).

### `end_match(match_id: String, reason: String = "completed", info: Dictionary = {}) -> void`

Emit `match.ended` for `match_id`. `reason`: `completed`, `abandoned`, `server_ended`.
`info.rounds_played` and `info.duration_ms` optional ints ≥ 0. Requires `matches`.

### `start_round(context: Dictionary, info: Dictionary) -> void`

Emit `round.started`. `context.match_id` and `context.round` (int ≥ 0) are required (or the same
keys in `info`). `info.activity` (string) is required and must be declared in manifest
`activities` when the manifest declares any activities; `info.planned_duration_ms` optional int ≥
0. Requires `matches`.

### `finish_round(context: Dictionary, info: Dictionary) -> void`

Emit `round.finished`. Requires `match_id` + `round` (context or info) and:
`info.activity` (declared), `info.duration_ms` (int ≥ 0), `info.end_reason` (`completed`, `early`,
`forfeit`, `server_ended`), optional `info.flags` (array of strings; if `round_flags` is declared,
each flag must be declared there). Requires `matches`.

### `record_scores(context: Dictionary, result: Dictionary) -> void`

Emit `scores.recorded`. Requires negotiated + manifest `scores`. It does **not** require `matches`
or rounds: `context` may be `{}` or carry `room_id`/`match_id`/`round` if you have them.

`result`:
- `activity` (String, non-empty): if manifest `activities` is non-empty, must be declared.
- `rules_version` (String, non-empty): must equal the declared activity's `rules_version` when
  the activity is declared (`rules_version_mismatch` otherwise).
- `results` (Array, 1–64 entries): each `{"player_ref": opaque, "score"?: finite number,
  "placement"?: int ≥ 1, "stats"?: {declared stat key: value matching its type}}`. Allowed keys
  only: `player_ref`, `score`, `placement`, `stats`. A result without `score` contributes only to
  stats (and participation/players where relevant); `score` figures exclude it. Stats must be
  declared on that activity (`undeclared_stat`, `invalid_stat`). Reserved keys rejected.

The Scores screen groups by `(activity, rules_version)` and never merges rules versions.

### `player_round(context: Dictionary, player_ref: String, info: Dictionary) -> void`

Emit `player.round` for participation. Requires `participation` (manifest also requires `matches`
and `players`), `match_id` + `round` in context (or info), opaque `player_ref`.

`info`:
- `activity` (String, non-empty; declared when manifest has activities).
- `status` (optional String): one of `active`, `partly_active`, `idle`, `no_chance`,
  `disconnected`. If omitted, classified by the generic classifier from:
  - `opportunity_windows` (`[[start_ms,end_ms],…]`) or `possible_ms` (int ≥ 0, treated as
    `[[0,possible_ms]]`);
  - `actions` (Array of ms offsets, or an int count via `action_count`/`actions` int);
  - `offline_intervals` (`[[start_ms,end_ms],…]`) or `offline_ms` (int ≥ 0 from first window);
  - `allow_partly_active` (bool, default `true`; set `false` for single-action rounds).
- `possible_ms` (int ≥ 0), `active_ms` (int ≥ 0), `actions` (int count or Array; stored as the
  count). Default 0 if omitted but you should always supply them.

Classifier order: offline time intersected with opportunity > half of total opportunity →
`disconnected`; no opportunity → `no_chance`; no actions inside windows and not offline → `idle`;
with `allow_partly_active`, longest actionless playable stretch > half of effective
(non-offline) opportunity → `partly_active`; else `active`. Actions outside opportunity windows
or inside offline intervals are ignored.

An `actions` count cannot show gaps. A positive count is treated as one action at the start of
the first opportunity window, so it can only give `partly_active`, or `active` when
`allow_partly_active` is false (after `no_chance`, `disconnected` and `idle` are ruled out).
Send action timestamps to get a real result.

### Feedback helpers

```gdscript
static func feedback_shown(form_id: String, context: Dictionary = {}) -> String
static func feedback(form_id: String, answers: Dictionary, context: Dictionary = {}) -> bool
```

Both work on a client node and a server node and pick the highest `version` of `form_id` declared in
the loaded manifest. Calls are inert when no node is installed, or (client) when the client is not
configured, or (server) before the connection is ready, when the service did not negotiate `feedback`,
or when the manifest lacks the form/capability: they return `""` / `false`, and server-side refusals
are counted no-ops (`status().noops["feedback"]` or `"feedback.<reason>"`, for example
`feedback.undeclared_form`, `feedback.invalid_prompt_id`, `feedback.invalid_context`).

- `context` accepts `activity` (declared in manifest `activities` when the manifest has activities) and
  `prompt_id` (32 lowercase hex) on both roles. The server role also accepts `room_id`, `match_id`,
  `round` and `player_ref`. On a client, room/match/round come from `set_match_context(...)` and are
  ignored from `context`.
- `feedback_shown(form_id, context)` records that the form was shown. It generates a random 32-hex
  `prompt_id` when `context.prompt_id` is absent, and returns that id when the record was queued, or
  `""` otherwise. On a client this is an `analytics` record and is silently dropped unless
  `client.consent.analytics` is present and analytics consent is effective; on the server it needs the
  negotiated `feedback` capability and no consent applies.
- `feedback(form_id, answers, context)` validates `answers` with the same rules as the service
  (`undeclared_question`, `bad_type`, `out_of_range`, `string_too_long`, `no_answers`; skipping a
  question omits it or sends `null`; a string answer is cleaned and trimmed, an empty one is skipped,
  and at least one answer must remain). It returns `true` when the `feedback.submitted` record was
  queued. On a client this is class `feedback` and **needs no consent**: it is queued even when
  analytics and diagnostics are off, is not purged when consent is withdrawn, and is dropped last by
  queue overflow (after diagnostics and analytics). On the server, each `feedback.submitted` and
  `feedback.shown` entry gets a random 32-hex `submission_id` in its props, made once when the entry
  is built and kept across requeue/resend.
- Anonymous forms (`"anonymous": true`): on a client each submitted/shown record is built with fresh
  random `install_id` and `app_run_id` values and null `room_id`/`match_id`/`round`, leaving other
  records unaffected; the server blanks those ids and floors timestamps to the hour. See
  [guides/client-telemetry-and-privacy.md](../guides/client-telemetry-and-privacy.md#player-feedback).
- Unsent feedback stays in the client queue for up to 7 days like other records; server-side feedback
  lives in the pending event queue until acked. Comment text is never logged or audited.

Example using `prompt_id` to pair the prompt with its response:

```gdscript
var prompt_id := LiveOps.feedback_shown("post_match", {"activity": "gather"})
# Show the form. On a client prompt_id is "" when analytics consent is off;
# feedback() still submits because submitting is its own consent.
var context := {"activity": "gather"}
if not prompt_id.is_empty():
    context["prompt_id"] = prompt_id
var ok := LiveOps.feedback("post_match", {
    "fun": 4,
    "comment": "Too long between rounds",
}, context)
print("feedback queued: ", ok)
```

### Command helpers

```gdscript
static func register_command(name: String, handler: Callable) -> Error
static func unregister_command(name: String) -> void
static func complete_command(command_id: String, result: Dictionary) -> void
```

- `register_command(name, handler)`: register a handler callable. `name` non-empty and `handler`
  valid, else `ERR_INVALID_PARAMETER`. Not installed → `ERR_UNAVAILABLE`. Same name with a
  different callable → `ERR_ALREADY_EXISTS`; same name with the same callable → `OK` (no-op).
  On success the handler list is reported in `hello` (if registered before the handshake) or in a
  `handlers` message when ready. Names are sorted/de-duplicated/capped at 128 by the service.
- `unregister_command(name)`: remove a handler; reports the updated list while ready.
- `complete_command(command_id, result)`: finish a command whose handler returned
  `{"pending": true}`. `result` uses the same return dict shape below. Unknown or already-completed
  ids are ignored. The resulting `command_result` frame is sent immediately and emitted on
  `command_finished`.

**Handler contract.** The handler receives a `Dictionary`:

```json
{
  "command_id": "cmd_…",
  "name": "set_next",
  "target": {"room_id": "r_…"},
  "args": {"activity": "gather"},
  "issued_at_ms": 1700000000000,
  "deadline_ms": 1700000005000,
  "timeout_ms": 5000,
  "attempt": 1
}
```

`target` is `{}` (server scope), `{"room_id": …}` (room scope), or
`{"player_ref": …, "room_id"?: …}` (player scope). `message` may target server, room or player.
The handler returns a `Dictionary`:

```json
{"status": "ok|error|rejected", "code": "short_code", "message": "human text", "data": {"game": "detail"}}
```

or `{"pending": true}` to defer. Semantics:

- `status` defaults to `ok`; invalid values become `error` with code `invalid_status`.
- `ok` → service state `succeeded`; `error` → `failed`; `rejected` → `rejected`.
- `code` and `message` are optional strings; `data` any JSON value (shown on the command view).
  Non-Dictionary return → `error`, `code:"invalid_return"`.
- A handler runs once per `command_id`: results (last 128) are cached; retries replay the cached
  result without calling the handler; a retry while pending is ignored.
- Missing handler → `rejected`/`no_handler`; a handler still pending past `deadline_ms` →
  `rejected`/`expired` (emitted by the addon's tick and sent as a result); a command that arrives
  after its deadline → `rejected`/`expired`.
- Commands only arrive when the server is connected and healthy from the service's point of
  view; the service handles retries (every 2 s, same `command_id`, incremented `attempt`), and
  marks `unconfirmed` on deadline or new `instance_id`.

### Error redaction and filtering (server)

- `redact(value: String)` — remember up to 1024 literal strings for the server node (oldest dropped
  first; longer values are replaced before shorter ones). Every captured server error has its
  message, code, function, file and stack lines scrubbed when accepted, and `redact()` also scrubs
  errors already waiting in the queue, retry batches and in-flight batches. Stack lines are
  truncated to 512 characters only after scrubbing, so a secret crossing that boundary is still
  caught. Server errors are limited to 1024 bytes of message and 256 bytes of other string fields
  (stack lines 512 characters, at most 24 frames). `redact()` on a server covers **error reports
  only**; it does not scrub events, room state, gauges or command payloads. No-op for empty values.
- `error_filter` (install option) runs after the first scrub and before truncation. Its returned
  entry is reduced to the known error keys with valid types, scrubbed again, truncated and queued.

Standard command argument schemas (validated by the service before sending): `kick` — scope
player, moderator, args `{reason? string ≤120}`, target `player_ref` + optional `room_id`;
`message` — server/room/player, moderator, args `{text string ≤200}`; `close_room` — room,
operator, args `{reason? ≤120}`; `end_round` — room, moderator, args `{}`; `drain` — server,
operator, args `{enabled bool}`; `maintenance` — server, operator, args `{enabled bool,
message? ≤200, ends_at_ms? int}`. `drain` and `maintenance` are game commands handled by your
code, not helper actions.

---

## Client helpers

All client helpers operate on the installed client node and are no-ops if no client node is
installed/configured. The static facade returns `void`; the node methods return `bool` where
noted, but the facade discards it.

### Consent

- `first_run_needed() -> bool` — `true` when a configured client has no stored diagnostics choice,
  or the manifest offers analytics and there is no stored analytics choice. Always `false` when
  unconfigured or consent is unavailable.
- `submit_first_run_consent(diagnostics: bool, analytics: bool)` — stores both choices (analytics
  forced false when the manifest has no `client.consent.analytics`), applies them (installs or
  uninstalls error capture, queues `run_start`/`device_info`/`device_snapshot` if diagnostics became enabled, purges
  disabled classes) and persists the queue.
- `set_diagnostics(enabled: bool)` — store and apply the diagnostics choice. Disabling resets the
  once-per-run snapshot flag, uninstalls the error sink and purges queued diagnostics; enabling
  installs the sink and queues `run_start` (if not already ended), `device_info` and
  `device_snapshot`.
- `set_analytics(enabled: bool)` — store and apply the analytics choice. Disabling purges queued
  analytics. Without `client.consent.analytics` in the manifest analytics is unavailable and all
  analytics calls are dropped.
- Defaults: stored choice wins; otherwise `diagnostics` = manifest `diagnostics` (default
  `opt_out`), `analytics` = manifest `analytics` (`opt_in` or `opt_out`). `opt_out` means enabled
  until the player says no. Choices persist in `<storage>/consent.json`.

### Analytics

- `feedback_shown` is analytics-gated (requires `client.consent.analytics` and effective analytics);
  `feedback` is class `feedback` and is sent regardless of the analytics and diagnostics choices.
  See the feedback helpers above.
- `screen(name: String, extra: Dictionary = {})` — queue a `screen_view`. `name` must be listed in
  `client.screens`; `extra` may contain only `"previous"` with a value also listed in
  `client.screens`. Requires effective analytics consent and a configured client; otherwise the
  call is dropped silently (node method returns `false`). Updates last-screen for the session.
- `funnel(step: String, extra: Dictionary = {})` — queue a `funnel_step`. `step` must be listed in
  `client.funnel`; `extra` must be empty (any key drops the call). Requires analytics consent.
- `event(name, props, context)` (client role) → `client_event(name, props)` — queue a declared
  `game.*` event for analytics. `name` must start with `game.` and be declared in top-level
  `events` or `client.events`; every prop must be declared in that event with a valid value; no
  context parameter is used (client records carry the client context set by
  `set_match_context`/`set_server_id`). Requires analytics consent.

### Diagnostics

- `connection_failed(stage: String, reason: String, elapsed_ms: int)` — queue
  `connection_failed {stage, reason, elapsed_ms, attempt: 1}`. Diagnostics class.
- `disconnected(reason: String, initiated_by: String)` — queue `disconnect {reason,
  initiated_by}`. Diagnostics class.
- `load_time(stage: String, ms: int)` — queue `load_time {stage, ms}`. Diagnostics class.
- `device_snapshot` (automatic, not a helper) — queued once per app run while diagnostics is
  enabled; the flag is in memory only, so a later app run sends it again. Fields: `os_version`,
  `device_model`, `cpu_name`, `cpu_cores`, `ram_bucket` (`<4GB`, `4-8GB`, `8-16GB`, `16-32GB`,
  `32GB+`, with slack for reserved memory), `gpu_name`, `gpu_vendor`, `gpu_type` (`integrated`,
  `discrete`, `virtual`, `cpu`, `other`), `graphics_api_version`, `graphics_api` (`vulkan`,
  `d3d12`, `metal`, `opengl3`, `other`), `renderer` (`forward_plus`, `mobile`,
  `gl_compatibility`), `screen_w`, `screen_h`, `screen_dpi`, `screen_scale`, `refresh_hz`,
  `window_w`, `window_h` and `vsync` (`disabled`, `enabled`, `adaptive`, `mailbox`). Empty,
  `GenericDevice`, zero and negative values are omitted. It uses `OS`/`RenderingServer`/
  `DisplayServer` queries (never `OS.get_unique_id` or `OS.get_video_adapter_driver_info`);
  rendering driver/method calls go through `has_method`/`call` with a project-setting fallback for
  `renderer`, so unavailable values are simply omitted. Web and mobile report only what those
  platforms expose (for example `OS.get_version` is empty on Web).
- `breadcrumb(kind: String, name: String, data: Dictionary = {})` — append to the in-memory
  breadcrumb ring (max 20), scrubbed with `redact()` values and reserved-key filtering; persisted
  in `session.json` and attached to error/unclean-exit reports. Not sent as its own record.
- `set_match_context(room_id: String, match_id: String, round_num: int)` — set the nullable
  `room_id`/`match_id`/`round` fields attached to subsequent client records. No-op if
  unconfigured.
- `set_server_id(server_id: String)` — name a provisioned server for subsequent client records
  (default `"client"`, stored under the auto-created `client` server unless the named server is
  already provisioned for the game). Empty string is ignored. No-op if unconfigured.
- `redact(value: String)` — remember up to 64 literal strings (oldest dropped first; longer values
  are replaced before shorter ones); occurrences are scrubbed from breadcrumb text, error
  messages/stacks and session data before queueing, and from the serialised telemetry body at send
  time (including JSON-escaped forms). On a client, redaction covers telemetry records it scrubs,
  not every field elsewhere in the game; on a server, `redact()` covers error reports only, not
  events or room fields. No-op if unconfigured or empty.
- `forget_this_device()` — clear the local queue and breadcrumbs, save the old `install_id` in
  `delete.pending`, generate a new random `install_id`, reset the session and immediately pump a
  `{"schema":1,"op":"delete_install","game_id","install_id"}` deletion request. Deletion requests
  have their own retry/backoff and are never dropped by queue caps. The server deletes that
  install's events/samples/error_events/runs and its feedback responses/prompts, and, for
  `player_identity:"persistent"`, server rows whose `player_ref` equals that install id (including
  feedback rows). Anonymous feedback rows carry no install id, so they cannot be found by this call.
  The once-per-run snapshot flag is reset without sending immediately; a later app run or a fresh
  diagnostics enable sends a snapshot for the new install. No-op if unconfigured.
- `flush()` — immediate send attempt (also called on clean-exit markers).
- Clean exit is recorded automatically on `NOTIFICATION_WM_CLOSE_REQUEST`, application pause
  (mobile background) and `NOTIFICATION_EXIT_TREE` (if not already ended), queueing `run_end` and
  marking `session.json` clean; a missing marker on next start yields `unclean_exit`, never a
  crash. On Web see `addons/peekaboo/web/peekaboo-web.js` and
  [guides/client-telemetry-and-privacy.md](../guides/client-telemetry-and-privacy.md#web-builds-and-cors).

Optional UI: `addons/peekaboo/ui/consent.gd` is a code-built `Control` panel with exported text
and colour properties and a `finished` signal; it calls the consent helpers. It is a starting
point — the game owns wording, prompts and store disclosures, and may replace it.

---

## Other addon helpers (preload by path)

These are not on the `LiveOps` facade but are public and stable to preload:

- `res://addons/peekaboo/modules/participation.gd` — `static func classify(info: Dictionary,
  allow_partly_active: bool = true) -> String` returns one of the five statuses from
  `opportunity_windows`/`possible_ms`, `actions`, `offline_intervals`/`offline_ms`. Same inputs as
  `player_round`.
- `res://addons/peekaboo/modules/rooms.gd` — `static func generate_room_id() -> String` returns
  `"r_" + random hex` (16 hex chars).
- `res://addons/peekaboo/core/auth.gd` — key helpers (`parse_key_json`, `load_key_file`,
  `constant_time_eq`) used by the addon; not normally called by games.
- `res://addons/peekaboo/core/schema.gd` — manifest loading/validation/negotiation mirror of the
  service rules (`load_file`, `negotiate`, field validation); useful for tests.

Module functions require negotiated capability and `ready` state as described above. If you call
the module helpers directly, they return `bool` (`true` queued, `false` dropped/no-op) and accept
the node as the first argument; use `LiveOps.*` unless you need that boolean.

---

## Godot version support

- **Godot 4.5+**: fully tested (headless tests and the example run on 4.5+). Error capture uses
  `OS.add_logger` + `Logger` (4.5+); check stack capture in release builds with
  `debug/settings/gdscript/always_track_call_stacks=true`.
- **Godot 4.2**: best-effort and untested in this repo; syntax sticks to 4.2-compatible constructs
  where it costs nothing, but `OS.add_logger`/`Logger` do not exist there, so the automatic error
  logger is not installed (lifecycle/performance/client telemetry and explicit events still work
  as far as the engine allows). `device_snapshot` guards rendering-driver methods with
  `has_method`/`call`, so unavailable values are omitted rather than failing. Treat 4.2 as
  unsupported for production crash capture.
- **Godot 3.x**: unsupported (GDScript 2 syntax, typed signals and `WebSocketPeer` usage require
  Godot 4).

`plugin.cfg` version is `0.3.1`; the addon reports `addon_version` and `addon_commit` in `status()`
and sends both in `hello.addon` (`hello.addon.commit` is optional and additive; older services
ignore it). The commit is stamped into `core/build_info.gd` by `git archive`; outside a release
zip it reads as `dev`.

---

## C# (`.NET`) status

The optional typed C# wrapper (`addons/peekaboo/dotnet/LiveOps.cs`) is **not shipped** in this
repository (`addons/peekaboo/` has `core/`, `modules/`, `client/`, `ui/`, `web/` only). A typed
wrapper remains planned; do not write code expecting `Peekaboo.LiveOps` to exist.

What works today from C# in a Godot 4 .NET build: the addon itself is GDScript and can be loaded
and driven dynamically.

- Install from a small GDScript autoload/scene script (recommended), or load the facade script
  and call its static methods dynamically:
  `var script = GD.Load<GDScript>("res://addons/peekaboo/live_ops.gd"); script.Call("install_server", new Godot.Collections.Dictionary { ... });`
  (static GDScript methods are callable through the script object; verify on your Godot
  version).
- Once installed, the node is at `/root/LiveOps`. Call helpers and read status through the
  dynamic API, matching the GDScript signatures and dictionary shapes on this page:

```csharp
using Godot;
using Godot.Collections;

var live = GetNode("/root/LiveOps");
var status = (Dictionary)live.Call("status");
GD.Print(status["state"]);

live.Call("gauge", "players.online", 12.0f);
live.Call("set_room", "r_abc", new Dictionary {
    { "phase", "waiting" }, { "round", 0 }, { "connected", 2 }
});

// Signals: connect to the GDScript signals by name.
live.Connect("command_finished", Callable.From((Dictionary result) => {
    GD.Print(result["command_id"], " -> ", result["status"]);
}));
```

- Commands registered via `live.Call("register_command", "message", callable)` take a
  `Callable` wrapping a C# method that accepts and returns a `Dictionary` (
  `Callable.From<Dictionary, Dictionary>(OnMessage)`).
- Dictionary keys and types match the GDScript API exactly; use strings for ids, ints for
  millisecond fields and floats for gauge values.

Remember the untyped/dynamic path is not covered by this repo's Godot tests (no .NET Godot build
is available here); treat it as untested and verify signals and `Call` behaviour in your target
Godot version. All other rules on this page (main thread, inert behaviour, consent, command
contract) apply unchanged.
