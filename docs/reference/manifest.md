# `peekaboo.json` reference

`peekaboo.json` lives in the game repository. It declares what the game reports and which optional
Peekaboo modules the dashboard should show. The authoritative machine-readable definition is
`contracts/manifest.schema.json`; this page is a hand-written summary.

- Closed object: unknown fields are rejected. Maximum size **256 KiB**.
- Invalid manifests are rejected whole, with a JSON pointer to the offending field.
- Stored immutably under `sha256` of the canonical JSON (sorted keys, no insignificant whitespace).
- Changing an activity's stats or `rules_version` incompatibly requires a new `rules_version`.
  The same `(activity, rules_version)` with a different definition is rejected.
- Reserved keys are rejected anywhere they would name data: `name`, `player_name`, `display_name`,
  `username`, `code`, `lobby_code`, `room_code`, `ip`, `ip_address`, `address`, `token`,
  `session_token`, `email`.

## Top-level fields

| Field | Type | Required | Notes |
|---|---|---|---|
| `manifest_version` | int | yes | Must be `1`. |
| `game_id` | string | yes | `^[a-z][a-z0-9-]{1,31}$`. |
| `display_name` | string | yes | Non-empty. |
| `capabilities` | string[] | no | Unique values from `rooms`, `players`, `matches`, `scores`, `participation`, `custom_events`, `commands`. `participation` requires both `matches` and `players`; `scores` has no dependency on `matches`. |
| `player_identity` | enum | no | `seat` (default) or `persistent`. |
| `labels` | string→string | no | UI vocabulary, e.g. `{"room": "Lobby", "activity": "Activity"}`. |
| `activities` | Activity[] | no | Activity declarations; ids unique. |
| `round_flags` | RoundFlag[] | no | `{key, label?}`; keys unique. |
| `metrics` | Metric[] | no | Max 128. `{key, label, unit?}`; keys unique. |
| `events` | Event[] | no | Custom `game.*` events; names unique. |
| `room_fields` | object | no | Max 24 fields; validated as fields. |
| `player_fields` | object | no | Max 16 fields; validated as fields. |
| `commands` | Command[] | no | Max 32 game-declared commands; names unique. |
| `standard_commands` | string[] | no | Unique subset of `kick`, `message`, `close_room`, `end_round`, `drain`, `maintenance`. |
| `client` | Client | no | Presence requires `client.consent.analytics`. |
| `reports` | array | no | Reserved; validated as an array and ignored in v1. |

## Field definitions

Used by `room_fields`, `player_fields`, event `props` and command `args`.

| `type` | Extra members | Notes |
|---|---|---|
| `bool` | — | |
| `int` | — | |
| `float` | — | |
| `string` | `max_len` (int > 0, required) | |
| `enum` | `values` (non-empty string[], required) | Values unique. |

Every field definition may carry an optional `label` and `optional` boolean (for command arguments;
an `optional: true` argument may be omitted). No nested objects or arrays.

## Activity

| Field | Type | Notes |
|---|---|---|
| `id` | string | Required, non-empty, unique. |
| `label` | string | Optional. |
| `rules_version` | string | Required, non-empty. |
| `score_direction` | `higher` \| `lower` | Default `higher`. |
| `stats` | Stat[] | `{key, label?, type, max_len?, values?}`; unique keys. `type` is `flag` or `number` (aliases of the field types `bool`/`float`) or one of `bool, int, float, string, enum` with the same `max_len`/`values` rules. |

## Event

| Field | Type | Notes |
|---|---|---|
| `name` | string | Required; must start with `game.`. |
| `version` | int ≥ 1 | Default `1`. |
| `props` | map | Max 16 field definitions; reserved keys rejected. |

## Command

| Field | Type | Notes |
|---|---|---|
| `name` | string | Required, non-empty, unique. |
| `label` | string | Optional. |
| `scope` | `server` \| `room` \| `player` | Required. |
| `role` | `moderator` \| `operator` \| `owner` | Required; minimum role to run the command. |
| `danger` | `low` \| `medium` \| `high` | Default `low`. |
| `timeout_ms` | int 1000–60000 | Default `10000`. |
| `args` | map | Field definitions; reserved keys rejected. Arguments are required unless `optional: true` is set on the field. |

## Client

| Field | Type | Notes |
|---|---|---|
| `consent.analytics` | `opt_in` \| `opt_out` | Required when `client` is present. |
| `consent.diagnostics` | `opt_in` \| `opt_out` | Default `opt_out`. |
| `screens` | string[] | Unique non-empty names. |
| `funnel` | string[] | Unique non-empty step names. |
| `events` | Event[] | Same rules as top-level events. |

## Example

See `examples/minimal-game/peekaboo.json` for a complete manifest.
