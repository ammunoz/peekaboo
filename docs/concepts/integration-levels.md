# Integration levels

Peekaboo is layered so a game can adopt as little or as much as it needs. Each level is additive:
higher levels assume the lower ones, and a game that stops at Level 0 still gets server health,
error/crash grouping and the audit log.

Modules are **opt-in**. A screen or service-side projector exists only when the game's current
manifest declares the capability. Calls for a module the manifest does not declare are harmless:
the addon may send the data, but the service rejects events whose manifest capability is missing
(`undeclared_capability` in `batch_ack.rejects`), and the dashboard never shows the screen. Calls
made before the addon is `ready`, or for a capability the service did not negotiate, are counted
no-ops (`status().noops`) and send nothing.

The manifest lives in the game repository (see [reference/manifest.md](../reference/manifest.md));
the adapter that calls `LiveOps` lives there too. Nothing game-specific goes into Peekaboo.

---

## Level 0 — Core only (health, errors, gauges, audit)

**What you get**

- Server row in Overview: connection state, health (`starting`, `ok`, `degraded`, `unresponsive`,
  `link_down`, `down`, `unknown`), build identity (`app_version`, `build_id`, `engine`, addon
  version), manifest hash, run history, last-seen/heartbeat.
- Crashes & errors: unhandled GDScript errors and logged errors on Godot 4.5+ captured through
  `OS.add_logger`/`Logger` (with a mutex ring; callbacks never print), fingerprinted into error
  groups with samples. `capture_errors` defaults to `true`; pass `"capture_errors": false` to
  disable.
- Host gauges on Overview (load, memory, disk) and any `gauge()` values you send, plus the
  hourly error series.
- Audit log for CLI/service actions and later admin actions (operator/owner). Alerts always
  appear in the dashboard; one optional server-wide webhook configured in `peekaboo.toml` can
  also POST alert transitions to your endpoint (see
  [reference/alerts-releases.md](../reference/alerts-releases.md#alert-webhook)).

**Declare** — the minimum valid manifest:

```json
{
  "manifest_version": 1,
  "game_id": "my-game",
  "display_name": "My Game"
}
```

Optional: `"metrics": [{"key": "players.online", "label": "Players online", "unit": "count"}]`
gives your gauges labels/units in the UI (gauges are accepted without declaration, but declaring
them is recommended).

**Addon calls** — install once, early (e.g. `_ready()` of the main scene or an autoload). No
autoload is required; `install_server()` creates a node at `/root/LiveOps`. Preload the script so
headless runs do not depend on the global class cache:

```gdscript
const LiveOps := preload("res://addons/peekaboo/live_ops.gd")

func _ready() -> void:
    var err := LiveOps.install_server({
        "manifest_path": "res://peekaboo.json",
        "game_id": "my-game",
        "server_id": "prod",
        "key_file": "user://peekaboo-key.json",
        # optional: "url": "ws://127.0.0.1:8788/v1/server",
        # "app_version": "1.2.3", "build_id": "ci-1234",
    })
    if err == OK:
        print("LiveOps state: ", LiveOps.status().get("state"))

func _process(_delta: float) -> void:
    LiveOps.gauge("players.online", float(get_tree().get_node_count()))
```

`game_id`, `server_id` and `key_file` (or a key supplied through the environment) make the client
configured; without all of them the addon stays inert and nothing touches the network. Environment
fallbacks: `PEEKABOO_URL`, `PEEKABOO_GAME_ID`, `PEEKABOO_SERVER_ID`, `PEEKABOO_AUTH_KEY_FILE`.
The default URL is `ws://127.0.0.1:8788/v1/server`. `app_version` defaults to the project's
`application/config/version`.

Key optional calls: `LiveOps.event(...)` only works for declared `game.*` events and needs
`custom_events` (see Level 1); `LiveOps.flush()` asks for an immediate batch send;
`LiveOps.shutdown(500)` sends `goodbye` and detaches the node.

**Dashboards** — Overview, Crashes & errors, Explore (empty unless events are declared),
Audit log (operator/owner). No Live, Matches, Scores, Participation, Players or Engagement.

**Effort** — copy `addons/peekaboo/` into the game, write the 3-field manifest, register the game
and server in Peekaboo (`game add`, `manifest add`, `server add --key-out`), call
`install_server()` once. About 15 minutes.

**Not available** — any room/player/match/score/participation screen, commands, client telemetry.

**Shutdown** — send a final `goodbye` and flush what you can:

```gdscript
func _exit_tree() -> void:
    LiveOps.flush()
    LiveOps.shutdown(500)
```

---

## Level 1 — Metrics and custom events

**What you get in addition**

- Named gauges with labels/units from `metrics`.
- Declared custom `game.*` events stored and queryable in Explore (count or unique players, split
  by release/platform/activity, day/hour buckets, declared property filters). The Explore
  grammar is closed and parameterised; arbitrary queries are not accepted.
- (Core events such as `player.joined`, `match.started`, `round.finished`, `scores.recorded`,
  `player.round` are also stored once the corresponding capability is declared, but they are
  normally emitted by the module helpers in Levels 2–3.)

**Declare** — add `custom_events` to `capabilities`, plus `metrics` and `events`:

```json
{
  "manifest_version": 1,
  "game_id": "my-game",
  "display_name": "My Game",
  "capabilities": ["custom_events"],
  "metrics": [
    {"key": "players.online", "label": "Players online", "unit": "count"},
    {"key": "queue.depth", "label": "Matchmaking queue", "unit": "count"}
  ],
  "events": [
    {
      "name": "game.round_modifier",
      "version": 1,
      "props": {
        "kind": {"type": "enum", "values": ["double", "slow", "chaos"]},
        "duration_ms": {"type": "int"}
      }
    }
  ]
}
```

Event names must start with `game.`; at most 16 props per event; prop keys are the reserved-PII
list plus declared names. Types are `bool`, `int`, `float`, `string` (requires `max_len`), `enum`
(requires `values`). No nested objects or arrays. Declaring a new meaning for an existing event
name requires bumping `version` (the name+version is what's stored; events are not migrated).

**Addon calls**

```gdscript
# A gauge is a point-in-time value; send it when it changes or periodically.
LiveOps.gauge("queue.depth", float(queue.size()))

# Only declared game.* events are accepted, with only declared props and matching types.
# context is optional and may carry room_id, match_id, round, player_ref (opaque ids).
LiveOps.event("game.round_modifier", {"kind": "chaos", "duration_ms": 12000}, {"room_id": room_id})
```

Validation is strict: undeclared event (`undeclared_event`), undeclared prop (`undeclared_prop`),
reserved key (`reserved_key`), wrong type (`invalid_prop`) or bad context are dropped by the
addon and counted in `status().noops`; the service additionally rejects anything whose manifest
lacks `custom_events`. Gauge names are ≤ 64 chars; values must be finite numbers; at most 64
gauges per batch and 128 declared metrics.

**Dashboards** — Overview (custom gauge series), Explore (your events), Crashes, Audit. Module
screens still absent.

**Effort** — small: declare events/metrics, sprinkle `gauge()`/`event()` calls at the points you
care about. Keep names stable and semantic; do not put names, codes, IPs, emails or tokens in
props or context (reserved keys are rejected anywhere in a payload).

**Not available** — rooms, players, matches, scores, participation, commands, client telemetry.

---

## Level 2 — Rooms, players, commands (live state and actions)

**What you get in addition**

- **Live rooms** screen: the latest snapshot per room from the in-memory hub, with fields and
  players validated against the manifest.
- **Players** and **Engagement**: joins/departures with reason and standing, player list/detail
  (`rounds`, `active_ms`, `possible_ms`, `score_summary` if scores exist), departures over time,
  activity, funnel. Departures appear under `/departures` and in the Players/Engagement views.
- **Commands**: standard commands you list in `standard_commands` and custom commands you declare,
  offered only when the server's health is `ok`, the command is declared in the manifest, and
  the addon reported a registered handler.

**Declare** — add `rooms`, `players`, `commands`; declare fields and commands:

```json
{
  "manifest_version": 1,
  "game_id": "my-game",
  "display_name": "My Game",
  "capabilities": ["rooms", "players", "commands"],
  "player_identity": "seat",
  "labels": {"room": "Room", "activity": "Activity"},
  "room_fields": {
    "phase": {"type": "enum", "values": ["waiting", "playing"]},
    "round": {"type": "int"},
    "connected": {"type": "int"}
  },
  "player_fields": {
    "seat": {"type": "string", "max_len": 4},
    "score": {"type": "int"}
  },
  "commands": [
    {
      "name": "set_next",
      "label": "Force next activity",
      "scope": "room",
      "role": "operator",
      "danger": "low",
      "timeout_ms": 5000,
      "args": {"activity": {"type": "enum", "values": ["gather"]}}
    }
  ],
  "standard_commands": ["kick", "message", "close_room", "end_round", "drain", "maintenance"]
}
```

Limits: 24 room fields, 16 player fields, 32 commands, 32 args per command. `room_id`,
`match_id`, `room_id` in target and `player_ref` are opaque ids matching `[A-Za-z0-9_-]{1,64}`;
a `player_ref` is never a name, IP, peer id or token. Standard commands have fixed schemas
(see [guides/commands.md](../guides/commands.md)).

**Addon calls**

```gdscript
# Rooms: state must contain only declared room_fields, plus an optional "players" array
# whose entries are {"ref": player_ref, ...declared player_fields}.
LiveOps.set_room(room_id, {
    "phase": "waiting",
    "round": 0,
    "connected": 2,
    "players": [
        {"ref": "pr_1001", "seat": "B1", "score": 0},
        {"ref": "pr_1002", "seat": "B2", "score": 3},
    ],
})
# Remove the room when it is gone:
LiveOps.clear_room(room_id)

# Players:
LiveOps.player_joined({"room_id": room_id}, player_ref)
LiveOps.player_departed({"room_id": room_id}, player_ref, "left", {
    "standing": {"round": 2, "score": 3, "placement": 1, "connected": true},
    # optional: "away_ms": 5000, "command_id": "cmd_..."
})

# Commands: handlers receive the command dictionary and return a Dictionary.
# Standard commands (kick, message, close_room, end_round, drain, maintenance) and custom ones.
func _register_handlers() -> void:
    LiveOps.register_command("kick", Callable(self, "_cmd_kick"))
    LiveOps.register_command("message", Callable(self, "_cmd_message"))
    LiveOps.register_command("set_next", Callable(self, "_cmd_set_next"))

func _cmd_kick(command: Dictionary) -> Dictionary:
    var target: Dictionary = command.get("target", {})
    var pref := str(target.get("player_ref", ""))
    # ... remove the player, emit player_departed(..., "removed", {"command_id": command["command_id"]}) ...
    return {"status": "ok", "code": "kicked", "message": "player removed", "data": {"player_ref": pref}}

func _cmd_message(command: Dictionary) -> Dictionary:
    return {"status": "ok", "code": "sent", "message": str(command.get("args", {}).get("text", ""))}

func _cmd_set_next(command: Dictionary) -> Dictionary:
    var activity := str(command.get("args", {}).get("activity", ""))
    return {"status": "ok", "code": "set", "data": {"activity": activity}}
```

Rules worth knowing:

- Departure reasons are an enum: `left`, `dropped_returned`, `dropped_lost`, `removed`,
  `server_ended`. Extra `info` keys are limited to `standing` (`round`, `score`, `placement`,
  `connected`), `away_ms` and `command_id`.
- `register_command` returns `ERR_UNAVAILABLE` if not installed, `ERR_INVALID_PARAMETER` for an
  empty name/invalid callable, `ERR_ALREADY_EXISTS` if a different callable is already registered
  under that name; registering the same callable again returns `OK`. `unregister_command(name)`
  removes it and reports the change while ready.
- A handler runs **once per `command_id`**: retries replay the cached terminal result (last 128
  results kept). Return `{"pending": true}` to defer and later call
  `LiveOps.complete_command(command_id, result)`. Never block the main loop; if the deadline
  passes first the addon reports `rejected`/`expired`.
- Return dict: `{"status": "ok"|"error"|"rejected", "code": "...", "message": "...", "data": {...}}`.
  `ok` → `succeeded`, `error` → `failed`, `rejected` → `rejected`; a non-Dictionary return gives
  `error`/`invalid_return`.
- Signals on `LiveOps.node()`: `command_received(command)`, `command_finished(result)`,
  `state_changed(state)`. `command_received` fires before dispatch; returning a result from the
  handler still completes it.
- Server health gates commands: if the server is not `ok`, the catalog lists commands with
  `available:false`, `reason:"server_not_ok"`. No handler reported → `no_handler`. Multiple/no
  servers and no `?server=` → `server_required`.

**Dashboards** — Overview, Crashes, Explore, Live rooms, Players, Engagement, Audit; commands
from the Live rooms and Players screens in the web UI (or the API).
With `players` declared, `/players`, `/players/{ref}`, `/departures` and `/engagement` are
available (they require capability `players`).

**Effort** — moderate: hook room snapshot publication (at transitions and periodically),
player join/departure points, and write one handler per command. The example game implements all
six standard handlers plus `set_next` in about 120 lines of GDScript
(`examples/minimal-game/main.gd`).

**Not available** — matches/rounds, scores, participation, client telemetry.

**seat vs persistent identity**

`player_identity` defaults to `"seat"`. With `seat`, `player_ref` lives only as long as the seat:
per-player figures are raw-only (90-day window) and are never joined across servers or visits.
Use `seat` when players are anonymous per lobby/session. With `"persistent"`, the game supplies a
stable ref (its own key or the client's `install_id`); daily per-player aggregates are kept and
`delete_install` removes server rows whose `player_ref` equals that `install_id`. The privacy
posture of `persistent` is the game's decision.

---

## Level 3 — Full stats (matches, scores, participation) + client telemetry

**What you get in addition**

- **Matches** screen: matches with start/end, reason, rounds, player count.
- **Scores** screen: per activity and `rules_version` (never merged), score distribution
  (`n`, `low_sample` when `n < 100`, `min`, `p01`, `p50`, `p99`, `max`), per-stat summaries
  (flag rates or number quantiles), optional per-player rows. Raw path is used for ranges within
  90 days (exact quantiles); longer ranges use aggregated histograms.
- **Participation** screen: counts/percentages for `active`, `partly_active`, `idle`,
  `no_chance`, `disconnected` (and `not_reported` in raw data), per activity, using the addon's
  generic classifier.
- **Engagement** funnel (using declared client funnel steps when present, otherwise the match
  funnel).
- **Client telemetry**: crash/performance diagnostics (opt-out by default) and gameplay analytics
  (opt-in or opt-out, decided by each game), with consent helpers, device deletion, and public
  ingest behind Caddy.

**Declare** — add `matches`, `scores`, `participation`, `activities`, `round_flags`, optional
`events`, and a `client` section for player clients:

```json
{
  "manifest_version": 1,
  "game_id": "my-game",
  "display_name": "My Game",
  "capabilities": ["rooms", "players", "matches", "scores", "participation", "custom_events", "commands"],
  "player_identity": "seat",
  "activities": [
    {
      "id": "gather",
      "label": "Gather",
      "rules_version": "gather-1",
      "score_direction": "higher",
      "stats": [{"key": "full_bag", "label": "Full bag", "type": "flag"}]
    }
  ],
  "round_flags": [{"key": "overtime", "label": "Overtime"}],
  "client": {
    "consent": {"analytics": "opt_out", "diagnostics": "opt_out"},
    "screens": ["menu", "lobby", "game"],
    "funnel": ["opened", "joined", "started", "finished"],
    "events": []
  }
}
```

- `participation` requires both `matches` and `players`; the manifest is rejected otherwise.
- `scores` does **not** require `matches`: a persistent-world game with no rounds/matches can
  declare `players` + `scores` and call `record_scores` with any context (for example a
  server-scoped context or `{}`). Scores without rounds are still quantiled per
  `(activity, rules_version)`; `release` filters fall back to the score event's release.
- One `(activity, rules_version)` has one immutable definition. Changing a stat, score direction
  or other activity definition incompatibly requires a new `rules_version`; reusing a version
  with a different definition is rejected by the service (`manifest add` and `declarations`).
- `client.consent.analytics` is required when `client` is present (`opt_in` or `opt_out`);
  `consent.diagnostics` defaults to `opt_out`.

**Server addon calls**

```gdscript
# Match lifecycle. start_match returns a generated match_id ("m_" + hex) or info.match_id if given.
# It returns an id even when the addon is not installed/inert.
var match_id := LiveOps.start_match({"room_id": room_id}, {"planned_rounds": 2})

# Round lifecycle (context must carry match_id and round; you may pass them in context or info).
var ctx := {"room_id": room_id, "match_id": match_id, "round": 0}
LiveOps.start_round(ctx, {"activity": "gather", "planned_duration_ms": 15000})

# ... play the round, collect per-player results ...

LiveOps.finish_round(ctx, {
    "activity": "gather",
    "duration_ms": 14800,
    "end_reason": "completed",           # completed | early | forfeit | server_ended
    "flags": ["overtime"],          # optional; must be declared in round_flags if any are declared
})

LiveOps.record_scores(ctx, {
    "activity": "gather",
    "rules_version": "gather-1",        # must match the manifest activity
    "results": [                         # 1..64 entries per call
        {"player_ref": "pr_1001", "score": 42, "placement": 1, "stats": {"full_bag": false}},
        {"player_ref": "pr_1002", "placement": 2}   # no valid score: contributes stats only
    ]
})

# Participation: one call per player per round. The generic classifier fills in "status"
# from opportunity_windows + actions + offline_intervals (or the shorthand below) unless you pass it.
for player in active_players:
    LiveOps.player_round(ctx, player.ref, {
        "activity": "gather",
        "possible_ms": 14800,
        "active_ms": player.active_ms,
        "actions": player.action_times,         # array of ms offsets, or an int count
        "allow_partly_active": true,            # false for single-decision rounds
        # alternative explicit inputs: "opportunity_windows": [[a,b],...],
        # "offline_intervals": [[a,b],...], "status": "active"
    })

LiveOps.end_match(match_id, "completed", {"rounds_played": 2, "duration_ms": 30000})
```

`end_match` reasons: `completed`, `abandoned`, `server_ended`. A `player_departed` event may carry
`standing` and `away_ms`; a kick handler should pass `command_id` in its departure info so the
audit trail links the kick to the departure.

The addon classifier order (see `addons/peekaboo/modules/participation.gd`):
offline time inside opportunity windows > half of opportunity → `disconnected`; no opportunity
→ `no_chance`; no actions → `idle`; longest actionless stretch > half of effective (non-offline)
opportunity, when `allow_partly_active` is true → `partly_active`; else `active`. You may compute
and pass `status` explicitly (must be one of the five statuses).

**Client addon calls** — install early in the game client (not the dedicated server):

```gdscript
const LiveOps := preload("res://addons/peekaboo/live_ops.gd")

func _ready() -> void:
    LiveOps.install_client({
        "manifest_path": "res://peekaboo.json",
        "endpoint": "https://telemetry.example.com",  # or http://127.0.0.1:8789 in dev
        "game_version": ProjectSettings.get_setting("application/config/version"),
    })
    LiveOps.screen("menu")
    if LiveOps.first_run_needed():
        add_child(preload("res://addons/peekaboo/ui/consent.gd").new())
    LiveOps.funnel("opened")

func _on_join_pressed() -> void:
    LiveOps.funnel("joined")
    LiveOps.screen("lobby")

func _on_match_started(room_id: String, match_id: String) -> void:
    LiveOps.set_match_context(room_id, match_id, 0)
    LiveOps.screen("game")
    LiveOps.funnel("started")

func _on_match_finished() -> void:
    LiveOps.funnel("finished")

func _on_connection_error(stage: String, reason: String, elapsed_ms: int) -> void:
    LiveOps.connection_failed(stage, reason, elapsed_ms)

func _on_disconnected(reason: String, initiated_by: String) -> void:
    LiveOps.disconnected(reason, initiated_by)

func _on_settings_changed(diag: bool, analytics: bool) -> void:
    LiveOps.set_diagnostics(diag)
    LiveOps.set_analytics(analytics)

func _on_forget_device() -> void:
    LiveOps.forget_this_device()
```

- `install_client` is configured only when `endpoint` is non-empty and a manifest with a
  `game_id` is loaded; otherwise it is inert and writes nothing.
- Client consent and storage live under `user://peekaboo/<game_id>/` (`consent.json`,
  `queue.json`, `install.json`, `session.json`, `delete.pending`), unless `storage_dir` is set.
- Diagnostics (`opt_out` default): `run_start`, `run_end`, `error` (Godot 4.5+ logger),
  `unclean_exit`, `frame_rate`, `load_time`, `connection_failed`, `disconnect`, `device_info`,
  `device_snapshot` (once per app run; needs the upgraded service).
  Analytics (only when the manifest has `client.consent.analytics`): `screen_view` (screen must be
  declared in `client.screens`), `funnel_step` (declared in `client.funnel`), and declared
  `game.*` events (top-level `events` or `client.events`, declared props only). Undeclared
  screens/steps/events return `false` and are dropped.
- The game owns consent wording, prompts and store disclosures. See
  [guides/client-telemetry-and-privacy.md](../guides/client-telemetry-and-privacy.md).
- For release crash stacks set `debug/settings/gdscript/always_track_call_stacks=true`. For Web
  builds, ship `addons/peekaboo/web/peekaboo-web.js` and configure CORS via
  `[games.<id>].web_origins` if the page origin differs from the ingest host.

**Dashboards** — everything: Overview, Crashes, Explore, Live, Matches, Scores, Participation,
Players, Engagement, Audit. With a dedicated server and a registered `peekaboo-ctl` adapter,
`/nav` also lists `operations`, which drives restart, rollback, apply/discard, holds, probes and
logs through `peekaboo-ctl`. Alerts and Releases screens are always listed.

**Effort** — the largest step: several lifecycle hooks on the server for matches/rounds/scores,
per-round participation inputs for each activity, and client consent/screen/funnel wiring plus a
privacy notice and store data-safety forms. You can ship server stats (A) before client
telemetry (C): they are independent. A practical order is Level 0 → 1 → 2 → server stats →
client telemetry → commands/operations polish.

**Not available** — custom reports, saved views, CSV export, free-form queries, arbitrary or
per-game webhooks, consoles, player-hosted live control, per-game ingest tokens, bans. Single-player
and player-hosted games get client telemetry only (no server-side live control).

---

## Choosing the minimum manifest

| Goal | Capabilities | Minimum extra declarations |
|---|---|---|
| Health + crashes only | `[]` | — |
| Gauges + custom events | `["custom_events"]` | `metrics`, `events` |
| Live rooms + players | `["rooms","players"]` | `room_fields`, `player_fields` |
| Any admin action | `["commands"]` (+ `rooms`/`players` for room/player-scoped commands) | `commands` and/or `standard_commands` |
| Scores without matches (persistent worlds) | `["players","scores"]` | `activities` |
| Matches + scores + participation | `["players","matches","scores","participation"]` | `activities`, `round_flags` |
| Client telemetry | (server caps as needed) | `client.consent`, `client.screens`, `client.funnel`, `events` |

The UI shows only the screens for declared capabilities, but `/nav` always includes `overview`,
`crashes`, `explore`, and `audit`/`operations` for privileged roles. A game with no manifest yet
shows only core screens and `capabilities: []`.
