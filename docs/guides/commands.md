# Commands

Peekaboo can ask a running game server to do something: kick a player, show a message, close a room,
end a round, turn draining or maintenance on, or run a command the game declares itself. A command
is **offered only when** the server's manifest declares it **and** the addon reported a registered
handler for it. Peekaboo also requires server health `ok` before offering or sending a command.
Bans are not supported; `kick` is the only player-removal command.

## Registering handlers (game side)

Handlers are in-process callables registered through `LiveOps`. Register them at startup, before or
after the connection is ready; Peekaboo learns about them in `hello` (handlers registered before the
handshake) and receives a `handlers` message whenever they change after ready.

```gdscript
const LiveOps := preload("res://addons/peekaboo/live_ops.gd")

func _ready() -> void:
    LiveOps.install_server({
        "manifest_path": "res://peekaboo.json",
        "game_id": "example-game",
        "server_id": "prod",
        "key_file": "user://peekaboo-key.json",
    })
    LiveOps.register_command("kick", _on_kick)
    LiveOps.register_command("message", _on_message)
    LiveOps.register_command("close_room", _on_close_room)
    LiveOps.register_command("end_round", _on_end_round)
    LiveOps.register_command("drain", _on_drain)
    LiveOps.register_command("maintenance", _on_maintenance)
    LiveOps.register_command("set_next", _on_set_next)

func _on_kick(command: Dictionary) -> Dictionary:
    var target: Dictionary = command["target"]
    # Remove target["player_ref"] (and optional target["room_id"]) from the game.
    return {"status": "ok", "code": "kicked", "message": "player removed", "data": {"player_ref": target["player_ref"]}}

func _on_set_next(command: Dictionary) -> Dictionary:
    var activity: String = command["args"]["activity"]
    # Apply the change, or defer with {"pending": true} and call
    # LiveOps.complete_command(command["command_id"], result) later.
    return {"status": "ok", "code": "set", "data": {"activity": activity}}
```

Registering the same name with a different callable returns `ERR_ALREADY_EXISTS`; registering the
same callable again is a no-op. `LiveOps.unregister_command(name)` reports the change while ready.
Without configuration every call is inert. A second `install_server` call is a warned no-op; the
first installed node remains the target of `register_command`.

### Handler contract

The handler receives the `command` dictionary:

```json
{
  "command_id": "cmd_...",
  "name": "set_next",
  "target": {"room_id": "r_..."},
  "args": {"activity": "gather"},
  "issued_at_ms": 1700000000000,
  "deadline_ms": 1700000005000,
  "timeout_ms": 5000,
  "attempt": 1
}
```

`target` is `{}` for server commands, `{"room_id": ...}` for room commands and
`{"player_ref": ..., "room_id"?: ...}` for player commands. `message` accepts a server (`{}`), room
or player target.

The handler returns a Dictionary:

```json
{"status": "ok|error|rejected", "code": "short_code", "message": "human text", "data": {"any": "game detail"}}
```

- `ok` completes the command as `succeeded`; `error` becomes `failed`; `rejected` becomes `rejected`.
- `code` and `message` are optional strings shown to the admin. `data` is optional game-defined
  completion detail.
- Returning a non-Dictionary gives `status: "error"`, `code: "invalid_return"`.
- Returning `{"pending": true}` defers completion. Store what is needed and call
  `LiveOps.complete_command(command_id, result)` when done. If the deadline passes first, the addon
  reports `rejected` / `expired`.
- Handlers must not block the main loop. Kick off work and return `pending` if it may take time.

### Retries and result cache

Peekaboo resends the same `command` (same `command_id`, incremented `attempt`) every 2 seconds until
the command deadline. The addon keeps the last 128 terminal results by `command_id`:

- A retry for a completed command replays the cached terminal result without calling the handler.
- A retry for a pending command is ignored while it is still pending; `complete_command` sends the
  result once it finishes.
- A handler therefore runs **once** per `command_id`. The addon reports `no_handler` for an unknown
  name, `expired` for a pending command past its deadline, and `invalid_return` for a bad return
  value.

## Declaring commands (manifest)

Custom commands live in `peekaboo.json` (`commands`). Each declares `name`, optional `label`,
`scope` (`server`, `room`, `player`), minimum `role` (`moderator`, `operator`, `owner`), `danger`
(`low` default, `medium`, `high`), `timeout_ms` (1000–60000, default 10000) and typed `args`
(`bool`, `int`, `float`, `string` with `max_len`, `enum` with `values`; set `"optional": true` on an
argument to make it optional — arguments are required by default). Standard commands are enabled by
listing their names in `standard_commands` and registering a handler; they use the fixed schemas
below. A manifest must also list the `commands` capability.

## Standard commands

| Name | Scope | Minimum role | Danger | Args | Target |
|---|---|---|---|---|---|
| `kick` | player | moderator | high | `reason?` string ≤120 | `player_ref` + optional `room_id` |
| `message` | server, room, player | moderator | low | `text` string ≤200 | `{}`, `{room_id}` or `{player_ref, room_id?}` |
| `close_room` | room | operator | high | `reason?` string ≤120 | `room_id` |
| `end_round` | room | moderator | medium | `{}` | `room_id` |
| `drain` | server | operator | medium | `enabled` bool | `{}` |
| `maintenance` | server | operator | high | `enabled` bool, `message?` ≤200, `ends_at_ms?` int | `{}` |

Unknown arguments (including any ban-like field) are rejected. Peekaboo does not implement bans.

## Roles, previews and confirmation

The service enforces roles on every request: the effective role on the game must be at least the
command's declared minimum, and `viewer` can never run a command (`kick`, `message` and `end_round`
need `moderator`; `close_room`, `drain`, `maintenance` need `operator` unless a custom command names
a higher role). Denials return `403` and are audited.

Previews and confirmation are UI-side. Before sending, the UI should show the target, the
arguments and the expected effect. Commands with `danger: "high"` require a typed confirmation
(the operator types the command/target name or a reason) before the POST is made; `medium` shows a
confirmation dialog; `low` can use a simple confirm. The service still needs a non-empty `reason`
in the request body only for the audit trail when the UI collects one; it never relies on the UI
alone for authorisation or argument validation.

## HTTP API

See `docs/reference/api-http.md` for shapes.

- `GET /api/v1/games/{g}/commands?server=` — declarations for the selected server with
  `available`/`reason`, recent rows, and reported `handlers`. If `server` is omitted and the game
  has exactly one server it is selected automatically; otherwise entries are `available:false` with
  `reason:"server_required"`.
- `GET /api/v1/games/{g}/commands/{id}` — one stored command.
- `POST /api/v1/games/{g}/commands` — `{server_id?, name, target, args?, reason?,
  idempotency_key?, token?}`. `server_id` is required unless the game has exactly one server.
  Validation covers server ownership, health `ok`, role, declared command, registered handler,
  strict argument types/lengths/enums, and target existence (room in the hub, player in a room or
  known in `players`). Unknown body fields are rejected (`400 invalid_body`). Errors use
  `{"error":"<code>","message":"..."}`.

Availability reasons: `no_handler` (no registered handler for the name), `server_not_ok` (health
is not `ok`), `server_required` (no single server was selected). Only `available:true` commands can
be sent.

## States, retries and `unconfirmed`

Stored states are `pending` → `sent` → `succeeded`, `failed` or `rejected`, plus `unconfirmed`.

- The service records the row as `pending`, attempts delivery immediately, and marks `sent` once a
  `command` frame was written to the connection. It resends every 2 seconds with the same
  `command_id` and incremented `attempt` until the deadline.
- The first terminal result from the game wins: `ok` → `succeeded`, `error` → `failed`,
  `rejected` → `rejected`. Unknown `command_id`s and results from another server are ignored.
- On deadline expiry, or when the server reconnects with a new `instance_id` before the result
  arrives, the state becomes **`unconfirmed`** (never `failed`) with result code
  `deadline_exceeded` or `new_instance`. `unconfirmed` is shown as "may or may not have happened";
  a late result may still replace it.
- At most 16 non-terminal commands per `(game, server)` are allowed; the next request returns
  `429 too_many_pending`.
- `idempotency_key` is unique per `(game_id, server_id)`; repeating a POST with the same key returns
  the existing command (`idempotent:true`) without delivering it again. The unique index is added by
  migration `0004_commands_idempotency.sql`.

Storage uses the baseline `commands` table columns directly: `target` and `args` are JSON strings,
`result` holds the terminal result JSON, and `state` holds the command state. No baseline column
was changed.

## Audit and live updates

- Successful and failed requests write `command.request` audit rows (actor, effective role, target
  command id, name/target/args/reason); denied/refused requests write `denied` or `error`.
- Results and `unconfirmed` transitions write `command.result` rows with the final state/code.
- State changes publish a hub event of type `command` on the SSE stream
  (`GET /api/v1/stream?game_id=&topics=command`); the event data is the command row view.

## Testing locally

```sh
make test-go          # Go: validation table, role matrix, idempotency, delivery/resend/
                      # timeout/new-instance unconfirmed, result handling, audit, admin HTTP
make test-godot       # Godot: command addon cache, pending, expiry, invalid return,
                      # handler reporting at hello and after ready
make test             # both (plus web typecheck/build)
```

Go tests in `internal/commands` drive the manager with a fake transport and fake clock; admin tests
in `internal/admin/commands_test.go` exercise the HTTP validation table and role matrix. The addon
tests in `tests/godot/tests/test_commands*.gd` simulate the handshake with a send hook to check
handler reporting.
