# Worked example: integrating Orbital Arena

**Orbital Arena** (`orbital-arena`) is a made-up team arena game. Teams meet in arenas and play
matches of several rounds, each either `capture` or `escort`. This walkthrough adds Peekaboo one
stage at a time, from the first server connection to operations. Replace the ids, names and
gameplay calls with your own.

Peekaboo is optional at runtime: with no URL or key configured every call is inert, gameplay is
unchanged, `start_match` still returns an id, and nothing blocks the game loop. Copy
`addons/peekaboo/` unchanged and keep game-specific logic in `peekaboo.json` and your adapter. See
[`examples/minimal-game/`](../../examples/minimal-game/) for a runnable project,
[api-gdscript.md](../reference/api-gdscript.md) for every method, and
[manifest.md](../reference/manifest.md) for manifest fields.

## 1. Connect one server

Create the game first, then provision a dedicated server key (`manifest add` fails until the game
row exists).

```sh
bin/peekaboo game add --id orbital-arena --name "Orbital Arena" --config peekaboo.toml
bin/peekaboo server add --game orbital-arena --id prod --kind dedicated --if-missing \
  --key-out keys/orbital-arena.prod.json --config peekaboo.toml
```

`--if-missing` lets you re-run the setup: if the server already exists with the same kind, the
command exits 0 without changing or printing its key. Use `server rotate-key` to replace a lost
key; see [cli.md](../reference/cli.md#peekaboo-server-rotate-key).

Start with a small manifest in the game project:

```json
{
  "manifest_version": 1,
  "game_id": "orbital-arena",
  "display_name": "Orbital Arena"
}
```

Validate and register it, then copy `addons/peekaboo/` to `res://addons/peekaboo` and install the
server once on the main thread, in or after `_ready()`:

```sh
bin/peekaboo doctor --project .
bin/peekaboo manifest add --game orbital-arena peekaboo.json --config peekaboo.toml
```

```gdscript
const LiveOps := preload("res://addons/peekaboo/live_ops.gd")

func _ready() -> void:
    var err := LiveOps.install_server({
        "url": "ws://127.0.0.1:8788/v1/server", "game_id": "orbital-arena",
        "server_id": "prod", "key_file": OS.get_environment("PEEKABOO_AUTH_KEY_FILE"),
        "manifest_path": "res://peekaboo.json",
        "app_version": ProjectSettings.get_setting("application/config/version"),
    })
    if err != OK:
        push_warning("Peekaboo not installed: %s" % error_string(err))
```

`install_server` never blocks. It attaches `/root/LiveOps`, which connects and reconnects in the
background; read `LiveOps.status()` when you need the current state. A server that connects with
a valid manifest also declares it, but publishing first means the dashboard is ready before the
first player joins.

**Check it:** `GET /api/v1/games/orbital-arena/servers` lists `prod` with health `ok` and
`declared: true` once the game is running.

## 2. Show arenas and players

Use this full manifest from here on. It declares both activities and their stats, the room and
player fields, the `set_next` command, and the client section used later.

```json
{
  "manifest_version": 1,
  "game_id": "orbital-arena",
  "display_name": "Orbital Arena",
  "capabilities": ["rooms", "players", "matches", "scores", "participation", "custom_events", "commands"],
  "player_identity": "seat",
  "labels": {"room": "Arena", "activity": "Activity"},
  "activities": [
    {
      "id": "capture", "label": "Capture", "rules_version": "capture-1", "score_direction": "higher",
      "stats": [
        {"key": "zones_captured", "label": "Zones captured", "type": "int"},
        {"key": "zone_seconds", "label": "Seconds in zone", "type": "float"}
      ]
    },
    {
      "id": "escort", "label": "Escort", "rules_version": "escort-1", "score_direction": "higher",
      "stats": [
        {"key": "metres_moved", "label": "Metres moved", "type": "float"},
        {"key": "assists", "label": "Assists", "type": "int"}
      ]
    }
  ],
  "round_flags": [{"key": "overtime", "label": "Overtime"}],
  "metrics": [{"key": "arenas.active", "label": "Active arenas", "unit": "count"}],
  "events": [
    {
      "name": "game.zone_captured", "version": 1,
      "props": {"zone": {"type": "enum", "values": ["north", "centre", "south"]}}
    }
  ],
  "room_fields": {
    "phase": {"type": "enum", "values": ["warmup", "playing", "results"]},
    "activity": {"type": "enum", "values": ["capture", "escort"]},
    "round": {"type": "int"},
    "connected": {"type": "int"}
  },
  "player_fields": {
    "team": {"type": "enum", "values": ["red", "blue"]},
    "connected": {"type": "bool"},
    "score": {"type": "int"}
  },
  "commands": [
    {
      "name": "set_next", "label": "Choose next activity", "scope": "room", "role": "operator",
      "danger": "low", "timeout_ms": 5000,
      "args": {"activity": {"type": "enum", "values": ["capture", "escort"]}}
    }
  ],
  "standard_commands": ["kick", "message", "close_room", "end_round", "drain", "maintenance"],
  "client": {
    "consent": {"analytics": "opt_in", "diagnostics": "opt_out"},
    "screens": ["menu", "arena", "results"],
    "funnel": ["opened", "joined_arena", "finished_match"],
    "events": []
  }
}
```

Run `bin/peekaboo doctor --project .` and then `bin/peekaboo manifest add --game orbital-arena
peekaboo.json --config peekaboo.toml` again to publish it. Every value sent must be declared.
`room_fields` accepts only its listed keys and enum values, and each player entry uses the key
`ref`, not `player_ref`. An undeclared or invalid field rejects the **whole** `set_room` call: the
old snapshot stays and `LiveOps.status().noops` gains a key such as
`rooms.undeclared_room_field`. Missing optional fields are fine. Limits are 24 room fields, 16
player fields and 256 players per room; ids match `[A-Za-z0-9_-]{1,64}`. With `seat` identity,
a `player_ref` belongs to one seat in one arena and is never joined across arenas or visits:
give each new visit a new opaque ref.

```gdscript
var room_id := "r_" + _hex(8)

func _on_seat_joined(seat) -> void:
    var player_ref := "pr_" + _hex(8)
    seat.peekaboo_ref = player_ref
    LiveOps.player_joined({"room_id": room_id}, player_ref)

func _publish_room() -> void:
    var players := []
    for seat in seats:
        players.append({
            "ref": seat.peekaboo_ref, "team": seat.team,  # "red" | "blue"
            "connected": seat.connected, "score": seat.score,
        })
    LiveOps.set_room(room_id, {
        "phase": phase, "activity": current_activity,  # warmup|playing|results; capture|escort
        "round": current_round, "connected": connected_count(), "players": players,
    })
```

Publish the snapshot when something visible changes; it replaces the previous one. When the
arena closes, call `LiveOps.clear_room(room_id)`.

**Check it:** `GET /api/v1/games/orbital-arena/live` shows the arena with its `room_id`, fields
and `players[]` entries while the game is running.

## 3. Report rounds and results

A match is one session in an arena; each round belongs to a match and names one activity. A
result entry carries only `player_ref`, optional `score`, optional `placement` (1 is first) and
`stats`. Leave `score` out when it means nothing for a player; the stats still count. Each call
accepts 1–64 results. `record_scores` requires declared activities, a matching `rules_version`
and declared stats with matching types. Reusing a `rules_version` with a changed definition is
rejected, so bump the version when scoring or a stat changes. This is a pattern in the game, not
an addon hook: one small function per activity returns that activity's stats, and one shared
function sends `finish_round`, `record_scores` and `player_round`.

```gdscript
func _capture_stats(seat) -> Dictionary:
    return {"zones_captured": int(seat.zones_captured), "zone_seconds": float(seat.zone_seconds)}

func _escort_stats(seat) -> Dictionary:
    return {"metres_moved": float(seat.metres_moved), "assists": int(seat.assists)}

func _report_round(ctx: Dictionary, activity: String, duration_ms: int,
        end_reason: String, seats: Array, flags: Array = []) -> void:
    LiveOps.finish_round(ctx, {
        "activity": activity, "duration_ms": duration_ms,
        "end_reason": end_reason, "flags": flags,  # completed | early | forfeit | server_ended
    })
    var results := []
    for seat in seats:
        var stats: Dictionary = _capture_stats(seat) if activity == "capture" else _escort_stats(seat)
        var entry: Dictionary = {"player_ref": seat.peekaboo_ref,
            "placement": int(seat.placement), "stats": stats}
        if seat.round_score != null:
            entry["score"] = int(seat.round_score)
        results.append(entry)
    LiveOps.record_scores(ctx, {
        "activity": activity, "rules_version": "%s-1" % activity, "results": results,
    })
    for seat in seats:
        LiveOps.player_round(ctx, seat.peekaboo_ref, {
            "activity": activity, "possible_ms": seat.possible_ms, "active_ms": seat.active_ms,
            "actions": seat.action_times_ms, "offline_ms": seat.offline_ms,
        })
```

Start and end a match around the rounds; match end reasons are `completed`, `abandoned` and
`server_ended`. Add `"overtime"` to `flags` when a round goes to overtime; every flag must be
declared in `round_flags`.

```gdscript
var match_id := LiveOps.start_match({"room_id": room_id}, {"planned_rounds": 3})
var ctx := {"room_id": room_id, "match_id": match_id, "round": 0}
LiveOps.start_round(ctx, {"activity": "capture", "planned_duration_ms": 90000})
# ... play the round, then call _report_round(ctx, "capture", 88400, "completed", seats, flags)
LiveOps.end_match(match_id, "completed", {"rounds_played": 3, "duration_ms": 270000})
```

**Check it:** `GET /api/v1/games/orbital-arena/matches?range=7d` shows matches with their round
counts and reasons, and `GET /api/v1/games/orbital-arena/scores?range=7d` shows a `capture` /
`capture-1` series and an `escort` / `escort-1` series with their stat summaries.

## 4. Measure participation

`player_round` is called once per player per round, including idle and offline players; a second
record for the same player and round overwrites the first. The addon decides the status in this
order: `no_chance` (no time when the player could act); `disconnected` (offline for more than half
of that time); `idle` (no actions); `partly_active` (the longest gap without an action is over
half of the online time); `active`. Send action timestamps in milliseconds from round start so the
classifier can see gaps; a plain count cannot show gaps. `possible_ms` and `active_ms` are stored
exactly as sent—the addon does
not calculate either, and `active_ms` does not affect the status. For a round where one action is
enough, pass `"allow_partly_active": false`.

```gdscript
for seat in seats:
    LiveOps.player_round(ctx, seat.peekaboo_ref, {
        "activity": activity, "possible_ms": seat.possible_ms, "active_ms": seat.active_ms,
        "actions": seat.action_times_ms,  # offsets in ms from round start
        "offline_ms": seat.offline_ms,
    })
```

**Check it:** `GET /api/v1/games/orbital-arena/participation?range=7d` shows counts and
percentages for `active`, `partly_active`, `idle`, `no_chance` and `disconnected`, with a
`by_activity` breakdown for `capture` and `escort`.

## 5. Handle leaving and reconnecting

Departure reasons are `left`, `dropped_returned`, `dropped_lost`, `removed` and `server_ended`.
The optional info dictionary accepts only `standing`, `away_ms` and `command_id`. Use `removed`
for a kick. A dropped connection is not a departure yet: publish the seat with
`connected: false` in the room snapshot. If the player returns, report `dropped_returned` with
`away_ms`; if they do not, report `dropped_lost`. The game chooses how long to wait.
Keep the same `player_ref` after a return and do **not** send `player_joined` again—it would add
a second join event. With `seat` identity, give each new visit a new `player_ref`. For example:

```gdscript
func _on_seat_left(seat, reason: String, info: Dictionary = {}) -> void:
    LiveOps.player_departed({"room_id": room_id}, seat.peekaboo_ref, reason, info)

_publish_room()  # dropped: the seat shows connected: false, no departure yet
_on_seat_left(seat, "dropped_returned", {"away_ms": away_ms})
_on_seat_left(seat, "left", {"standing": {"round": current_round, "score": seat.score}})
```

**Check it:** `GET /api/v1/games/orbital-arena/departures?range=30d` shows totals by reason and
standing, plus the newest departure rows with their `player_ref`, `room_id` and `standing`.

## 6. Act from the dashboard

Register a handler for every command declared in the manifest, including the standard commands
you list in `standard_commands` and the custom `set_next`. Handlers run on the main loop and must
return quickly; return `{"pending": true}` and call `LiveOps.complete_command(command_id, result)`
later for slow work. Use `command.get("target", {})` and `command.get("args", {})`, not
`command["target"]`.

```gdscript
func _register_handlers() -> void:
    # Call after install_server(...).
    for command_name in ["kick", "message", "close_room", "end_round", "drain", "maintenance"]:
        LiveOps.register_command(command_name, Callable(self, "_on_" + command_name))
    LiveOps.register_command("set_next", _on_set_next)

func _on_kick(command: Dictionary) -> Dictionary:
    var target: Dictionary = command.get("target", {})
    var player_ref := str(target.get("player_ref", ""))
    # Your game must also stop this player from rejoining automatically.
    if not _kick_and_block_rejoin(player_ref):
        return {"status": "rejected", "code": "not_found", "message": "player is not in an arena"}
    LiveOps.player_departed({"room_id": room_id}, player_ref, "removed",
        {"command_id": str(command.get("command_id", ""))})
    return {"status": "ok", "code": "kicked", "message": "player removed"}

func _on_set_next(command: Dictionary) -> Dictionary:
    var args: Dictionary = command.get("args", {})
    next_activity = str(args.get("activity", "capture"))
    return {"status": "ok", "code": "set", "data": {"activity": next_activity}}
```

A kick is only the command handling: neither stopping rejoin nor reporting the departure with
`removed` and `command_id` is automatic, so do both yourself. There is no ban action. Roles are
enforced by the service: `kick`, `message` and `end_round` need `moderator`; `close_room`,
`drain` and `maintenance` need `operator`, as does the declared `set_next`. Commands are resent
every 2 seconds until their deadline; the last 128 results are replayed, so a handler runs once
per command. A missed deadline shows as `unconfirmed`, which does not mean failed—the game may
have acted. See [commands.md](commands.md) for the handler contract and standard schemas.

**Check it:** `GET /api/v1/games/orbital-arena/commands?server=prod` lists the handler names and
available commands. Send a `set_next` or `kick` from the dashboard, then read
`GET /api/v1/audit?game_id=orbital-arena&limit=50` for the `command.request` and `command.result`
entries.

## 7. Add client telemetry

Client telemetry runs in the player's copy of the game, including single-player and player-hosted
sessions with no game server. `install_client` needs both `endpoint` and a manifest; there is no
environment fallback for `endpoint`. Diagnostics (crash and performance reporting) follow
`diagnostics` and default to `opt_out`; analytics follow `consent.analytics`, set to `opt_in` in
the manifest above. Free the consent panel on its `finished` signal.

```gdscript
const LiveOps := preload("res://addons/peekaboo/live_ops.gd")

func _ready() -> void:
    LiveOps.install_client({
        "manifest_path": "res://peekaboo.json",
        "endpoint": "https://game.example",
        "game_version": ProjectSettings.get_setting("application/config/version"),
    })
    if LiveOps.first_run_needed():
        var panel := preload("res://addons/peekaboo/ui/consent.gd").new()
        panel.finished.connect(func() -> void: panel.queue_free())
        add_child(panel)

func _on_match_started(room_id: String, match_id: String) -> void:
    LiveOps.set_match_context(room_id, match_id, 0)
    LiveOps.screen("arena")
    LiveOps.funnel("joined_arena")
    LiveOps.event("game.zone_captured", {"zone": "centre"})
```

The server sends its opaque room and match ids to its own clients, which call
`set_match_context(room_id, match_id, round)`; it applies to later records only. Offer toggles in
your settings UI with `LiveOps.set_diagnostics(bool)` and `LiveOps.set_analytics(bool)`, and erase
local data with `LiveOps.forget_this_device()`. Call `LiveOps.redact("secret")` for dynamic secrets
and `LiveOps.flush()` to send immediately. Set
`debug/settings/gdscript/always_track_call_stacks=true` in release builds for useful error stacks.

For Web builds, ship `addons/peekaboo/web/peekaboo-web.js` as a separate file next to the exported
page and call it from `JavaScriptBridge`, passing `enabled: false` when diagnostics are off:

```js
window.PeekabooWeb.configure({
  endpoint: "https://game.example", game_id: "orbital-arena", enabled: diagnosticsEnabled,
  install_id: installId, app_run_id: appRunId,
  context: {game_version: gameVersion, platform: "web", room_id: null, match_id: null, round: null},
});
```

If the page's origin differs from the endpoint's, list that exact origin under
`[games.orbital-arena] web_origins` in the service config. For exports, include
`addons/peekaboo/` and `peekaboo.json`; Godot does not export JSON files unless the export filter
lists them. Explore shows events only; gauge metrics are read through
`GET /api/v1/games/orbital-arena/timeseries?metric=arenas.active&range=1h`. The full consent,
queue and web rules are in [client-telemetry-and-privacy.md](client-telemetry-and-privacy.md).

**Check it:** `GET /api/v1/games/orbital-arena/errors` shows any reported crash groups and
`GET /api/v1/games/orbital-arena/engagement?range=7d` shows the declared funnel steps, departures
over time and active time.

## 8. Connect operations

Operations let the dashboard restart the game server, roll back or apply a pending release, set
a maintenance hold, run a probe and fetch recent logs. Register an adapter for each
`(game, server)` pair on the host, for example
`/etc/peekaboo/adapters.d/orbital-arena.prod.toml`:

```toml
[adapter]
game_id = "orbital-arena"
server_id = "prod"
probe = ["/usr/local/libexec/peekaboo/orbital-arena-probe"]
hold_file = "/var/lib/orbital-arena/deploy/arena.hold"
native_lock = "/var/lib/orbital-arena/deploy/arena.lock"
writable_paths = ["/var/lib/orbital-arena/deploy"]

[actions.restart]
argv = ["/usr/bin/systemctl", "restart", "orbital-arena-server"]
timeout = "45s"
needs_hold = true
needs_drained = true
allow_force = true

[actions.rollback]
argv = ["/usr/local/sbin/orbital-arena-deploy", "--rollback"]
requires_no_pending = true
needs_hold = true
needs_drained = true
```

The probe is any local executable that prints one JSON object on stdout, for example:

```json
{"unit": "active", "version": "1.4.0", "drained": false, "pending": null, "previous": "1.3.2", "detail": ""}
```

Commands run directly as argv arrays without a shell, and the helper has no IP network access.
Register and test the adapter; the format, probe fields, hold semantics and protocol are in
[helper.md](../reference/helper.md):

```sh
peekaboo-ctl adapter add ./orbital-arena.prod.toml
peekaboo-ctl adapter test orbital-arena prod
```

**Check it:** `GET /api/v1/games/orbital-arena/ops?server=prod` shows `helper_available: true`,
the adapter's capabilities, the current hold state and the last probe summary.

## 9. When something is missing

- **Start with `LiveOps.status().noops`.** It counts calls the addon dropped, such as
  `rooms.undeclared_room_field`, `scores.rules_version_mismatch` or `events.undeclared_event`.
  Also read `state`, `queued`, `dropped` and `last_error`. Calls before `state == "ready"` are
  counted as no-ops and not buffered, so install early and wait for ready when first events matter.
- **A missing screen usually means a missing capability or field.** A manifest rejected in the
  `declarations` state leaves the server without module screens; `doctor` and `manifest add`
  report the failing JSON pointer. An undeclared room field rejects the whole `set_room` call and
  keeps the old snapshot; a missing command handler leaves that command disabled with `no_handler`.
- **Results need the right context and version.** `finish_round`, `record_scores` and
  `player_round` need a match id and round context and an activity declared in the manifest.
  A changed stat or scoring rule needs a new `rules_version`; an old version is never rewritten.
- **Client data stops when consent is off.** `install_client` without `endpoint` or a manifest is
  inert. An undeclared screen, funnel step, event or prop is dropped. On Web, forgetting
  `peekaboo-web.js` shows runs as unclean exits on the next load; forgetting `enabled: false` when
  diagnostics are off breaks the player's opt-out. Explore shows events only; gauge metrics are
  read through `GET /api/v1/games/orbital-arena/timeseries?metric=arenas.active&range=1h`.
- **`unconfirmed` is not failure.** A command that passed its deadline or met a new server
  instance may still have acted. Check the game and the audit log rather than assuming it failed.
- **Live state is in memory.** Restarting the Peekaboo service clears live rooms and health until
  servers reconnect; stored matches, scores, participation and departures remain.
- **Keep game ids and records opaque.** Never send names, IPs, tokens, room codes or your own
  player ids; use opaque refs matching `[A-Za-z0-9_-]{1,64}`.

**Check it:** `GET /api/v1/nav` lists only the screens backed by each game's manifest
capabilities, and `GET /api/v1/games/orbital-arena/overview` shows the server healthy with the
current manifest hash after a change is published.
