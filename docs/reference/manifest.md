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
| `capabilities` | string[] | no | Unique values from `rooms`, `players`, `matches`, `scores`, `participation`, `custom_events`, `commands`, `feedback`. `participation` requires both `matches` and `players`; `feedback` requires a non-empty `feedback` array and a `feedback` section requires the capability; `scores` has no dependency on `matches`. |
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
| `feedback` | FeedbackForm[] | no | Max 16 forms. Present only with the `feedback` capability; the capability requires a non-empty array. |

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

## Feedback

Player feedback forms are versioned declarations. `capabilities` must include `feedback` and `feedback`
must be a non-empty array; either half without the other is rejected (a present empty `feedback` array
still requires the capability). There is no default: an absent `feedback` section means no forms, and
no code adds an empty `feedback` array to a manifest. The manifest parser does not fill defaults for any
feedback field (`anonymous` omitted is false; optional fields are simply absent).

| Form field | Type | Notes |
|---|---|---|
| `id` | string | Required; `^[a-z][a-z0-9_]{0,31}$`. |
| `version` | int | Required; 1 to 1,000,000. `(id, version)` must be unique; several versions of one `id` are allowed. |
| `label` | string | Optional; non-empty, at most 200 characters. |
| `headline` | string | Optional, non-empty; must name an `int` or `float` question in the same form. |
| `anonymous` | bool | Optional; default `false`. |
| `questions` | Question[] | Required, ordered, 1 to 16 entries. |

| Question field | Type | Notes |
|---|---|---|
| `key` | string | Required; `^[a-z][a-z0-9_]{0,31}$`, not a reserved key (see top), unique in the form. |
| `type` | `bool` \| `int` \| `float` \| `string` \| `enum` | Required. |
| `label` | string | Optional; non-empty, at most 200 characters. |
| `min`, `max` | int | Required for `int` and `float`; both must be JSON integers even for `float`, `min < max`, and absolute value at most 1,000,000,000. |
| `max_len` | int | Required for `string`; 1 to 1000 **characters** (code points). The sum of `max_len` over all questions in a form is at most 2000. |
| `values` | string[] | Required for `enum`; 2 to 12 unique non-empty strings, each at most 64 bytes. |

Other combinations are rejected (for example `min` on a `bool`, `max_len` on an `int`, or `values` on a
`string`). Integer-only bounds keep the Go and GDScript canonical hashes identical. All questions are
skippable, but a submission must contain at least one non-skipped answer; a `null` answer means skipped.
Answer types are `bool` (JSON boolean), `int` (whole JSON number, accepting `4.0`), `float` (finite JSON
number), `enum` (exact declared string), and `string` (valid UTF-8; control characters except newline and
tab are removed and surrounding whitespace is trimmed; empty means skipped; length is counted in
characters). `string` answers are comments.

### Immutability and versions

A registered form definition never changes for a given `(game_id, form id, version)`, including wording
or labels: any edit needs a new `version`. Registering the same `(game, id, version)` with a different
definition is rejected — over the agent WebSocket as `invalid_declaration` with ref `/feedback`, and
from `peekaboo manifest add` as an error. A submission naming a version that was never registered is
rejected as `undeclared_form` (or dropped client-side by the addon). Forms are only ever added:
removing a form or capability from the manifest does not unregister it, so old game builds keep
working. Submissions are validated against the registered form registry, never only against the
current manifest, and results for different versions are never merged in the dashboard.

```json
{
  "capabilities": ["feedback"],
  "feedback": [{
    "id": "post_match",
    "version": 2,
    "label": "Post-match",
    "headline": "fun",
    "anonymous": false,
    "questions": [
      {"key": "fun", "type": "int", "min": 1, "max": 5, "label": "How fun was that match?"},
      {"key": "length", "type": "enum", "values": ["Too short", "About right", "Too long"], "label": "How was the match length?"},
      {"key": "again", "type": "bool", "label": "Would you play again?"},
      {"key": "fair", "type": "float", "min": 0, "max": 10, "label": "How fair did it feel?"},
      {"key": "comment", "type": "string", "max_len": 1000, "label": "Anything else?"}
    ]
  }]
}
```

## Example

See `examples/minimal-game/peekaboo.json` for a complete manifest.
