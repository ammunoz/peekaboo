# Peekaboo HTTP API (admin, `/api/v1`)

Hand-written reference for the web UI. All responses are JSON except the SSE stream and the
static UI. Times are Unix milliseconds; `source` is `raw`, `aggregate` or `mixed`.

## Authentication and requests

Every `/api/v1` request must arrive on the loopback admin listener with:

- Peer address loopback.
- `Tailscale-User-Login: <login>` (Tailscale Serve identity header).
- `Host` equal to the configured `tailscale_host` (in dev mode: any loopback host).
- No `Tailscale-Funnel-Request` header.

Missing identity → `401 {"error":"unauthorized"}`. Non-loopback peer, funnel header or bad Host →
`403 {"error":"forbidden"}`.

In dev mode only, `serve --dev-login <login>` makes a missing `Tailscale-User-Login` header fall
back to `<login>`. It is for local development only: the loopback peer, Funnel and `Host` checks
still apply, an explicit `Tailscale-User-Login` header always wins, and the fallback grants no role
by itself (`--dev-auth` still grants roles).

`GET /api/v1/me` returns the per-user CSRF token:

```json
{"login":"alice@example.com","grants":[{"game_id":"minimal-game","role":"operator"}],"csrf":"<token>"}
```

Mutations (`POST`, `PUT`, `DELETE`, `PATCH`) must send:

- `Origin: <scheme>://<tailscale_host>` (exact, where `<scheme>` is `https` by default or
  `http` when `tailscale_protocol = "http"`; in dev mode `http://<request Host>` or
  `https://<request Host>` is accepted).
- `X-Peekaboo-CSRF: <csrf token from /me>`.

There is no CORS support and no authentication on `GET /healthz` (`{"ok":true}`).

Error bodies are `{"error":"<code>"}` with codes such as `unauthorized`, `forbidden`,
`not_found`, `method_not_allowed`, `invalid_body`, `body_too_large` (413), `invalid_status`,
`invalid_range`, `invalid_limit`, `internal_error`. Unknown games and games the user has no grant
for both return `404` (existence is not revealed). A known game with an insufficient role returns
`403`. Denied attempts are written to the audit log. Mutation bodies are capped at 1 MiB.

## Roles and screens

Roles order: `viewer < moderator < operator < owner`. Grants come from the roles file
(`[[grant]] login, game, role`; `game = "*"` is only valid for `owner`). Dev mode grants use
`login:role` (owner on `*`) or `login:role@game`. Default deny.

Screens returned by `/nav` per game, in this order: `overview`, `crashes`, `explore` (always
present); then capability screens from the game's current manifest: `rooms` → `live`, `matches` →
`matches`, `scores` → `scores`, `participation` → `participation`, `players` → `players` and
`engagement`, `feedback` → `feedback`; then `audience`, `alerts` and `releases` (always present, core); then
`operations` for `operator`/`owner` when the game has a `dedicated` server with a registered adapter;
finally `audit` for `operator` and `owner` on that game. The UI renders screens from this list only.

## Endpoints

### GET /api/v1/nav

```json
{"games":[{
  "game_id":"minimal-game",
  "display_name":"Minimal Game",
  "servers":[{"server_id":"prod","kind":"dedicated","health":"ok","app_version":"1.0.0"}],
  "capabilities":["rooms","players","matches","scores","participation","custom_events","commands"],
  "screens":["overview","crashes","explore","audit"]
}]}
```

Only games the user has a grant for are listed. `capabilities` comes from the game's current
manifest (may be `[]`). `health` is one of `starting`, `ok`, `degraded`, `unresponsive`,
`link_down`, `down`, `unknown`.

When the game's current manifest has the `feedback` capability, each game item also has a `badges`
object with the number of unreviewed comments:
`"badges":{"feedback":14}` (responses with `has_comment = true` and `reviewed_at` unset). The key is
omitted when the capability is absent; if the count query fails the error is logged and `badges` is
omitted.

Health for a game with `containerized = true` under `[games.<id>]` in the config does not check a
PID through `/proc`: after a disconnect its servers report `link_down` for 30 s and then `down`
(a reconnect resets to `ok`). Other dedicated servers use PID liveness (`link_down` while the
process is alive, `down` when it is dead); `client` servers are `unknown` when disconnected.

### GET /api/v1/games/{g}/overview

Requires `viewer`.

```json
{
  "game_id":"minimal-game",
  "display_name":"Minimal Game",
  "source":"mixed",
  "manifest_hash":"sha256:...",
  "release":{"manifest_hash":"sha256:...","app_version":"1.0.0","build_id":"abc","run_id":"i_...","server_id":"prod","started_at":0},
  "servers":[{
    "server_id":"prod","kind":"dedicated","health":"ok","connected":true,
    "app_version":"1.0.0","build_id":"abc","addon_version":"0.3.1","addon_commit":"<40-hex>",
    "manifest_hash":"sha256:...","drift":false,
    "run_id":"i_...","last_seen_at":0,"last_heartbeat":0,"gauges":{"rooms.open":3}
  }],
  "counts":{"runs_24h":3,"errors_24h":2,"open_errors":1},
  "recent_errors":[ /* open error group objects, see errors, newest first, max 10 */ ],
  "host":{
    "ok":true,"load1":0.4,"load5":0.3,"load15":0.2,
    "mem_total_bytes":2684354560,"mem_available_bytes":1500000000,"mem_used_bytes":1184354560,
    "disk_total_bytes":10000000000,"disk_free_bytes":5000000000
  },
  "metrics":["rooms.open"],
  "series":{"range":"24h","bucket_ms":3600000,"points":[{"ts":0,"value":0}]}
}
```

`release` uses the most recent run (empty strings / 0 when none). `host` fields are zero and
`ok` is false if any `/proc` or `statfs` read fails. `metrics` lists gauge keys known from the
in-memory history and live hub. `series` is the hourly error-occurrence series for the last 24
hours (25 filled points).

### GET /api/v1/games/{g}/timeseries?metric=&server=&range=

Requires `viewer`. `metric` defaults to `errors`. `server` is optional (empty = all servers).
`range` supports `Nm`, `Nh`, `Nd` up to `24h`; default `1h`.

```json
{"game_id":"minimal-game","metric":"rooms.open","server":"","range":"1h","source":"raw","bucket_ms":0,
 "points":[{"ts":1700000000000,"value":3}]}
```

- `metric=errors`: error occurrence counts from `error_events`, always `source:"aggregate"`,
  zero-filled buckets. Bucket size: `1m` for ranges ≤ 1h, `5m` for ≤ 6h, `15m` otherwise.
- Gauge metric (any other name): values from the in-memory history. Ranges ≤ 1h return raw
  samples (`source:"raw"`, `bucket_ms:0`); larger ranges return hourly averages
  (`source:"aggregate"`, `bucket_ms:3600000`). Unknown metric → `points: []`.

### GET /api/v1/games/{g}/servers

Requires `viewer`.

```json
{"game_id":"minimal-game","source":"mixed","servers":[{
  "server_id":"prod","kind":"dedicated","health":"ok","connected":true,"declared":true,
  "capabilities":["core","gauges"],"manifest_capabilities":["rooms","players"],
  "manifest_hash":"sha256:...","current_manifest_hash":"sha256:...","drift":false,
  "run_id":"i_...","app_version":"1.0.0","build_id":"abc",
  "addon_version":"0.3.1","addon_commit":"<40-hex>",
  "last_seen_at":0,"last_heartbeat":0,"gauges":{"rooms.open":3}
}]}
```

`capabilities` is the sorted list of negotiated protocol capabilities; `drift` is true when
the server's manifest hash differs from current or the stored drift flag is set. `addon_version`
and `addon_commit` come from `hello.addon`; they are empty when an older addon omits them or the
server has not sent `hello` yet.

## Module endpoints

All module endpoints require role `viewer` and the game's declared capability. A game without the
capability (or a game with no manifest) returns `404 {"error":"not_found"}`, same as an unknown game
or no grant. `server` is always optional (empty = all servers). `range` accepts `Nm`, `Nh`, `Nd`,
`Nw` (max 366d) or `all`; defaults are noted per endpoint. Responses always include `source`:
`raw`, `aggregate`, or `mixed`. Dates are UTC; `day` boundaries are UTC days.

Identity comes from the manifest `player_identity` (`seat` default, or `persistent`) and is
returned as `identity` where relevant. For `seat`, per-player figures are raw-only and never
aggregated across servers; long ranges with `per_player`/`player` are clamped to the raw 90-day
window. For `persistent`, per-player aggregate rows (`agg_hist` rows with `player_ref != ''`) are
used when the range exceeds raw retention.

### GET /api/v1/games/{g}/live?server=

Requires capability `rooms`. Live rooms and server health from the in-memory hub.

```json
{"game_id":"minimal-game","source":"raw","servers":[{
  "server_id":"prod","health":"ok","connected":true,
  "rooms":[{"room_id":"r_1","state":{"phase":"waiting"}}]
}]}
```

`rooms` is sorted by `room_id`; state is the latest room snapshot. Empty when no rooms exist.

### GET /api/v1/games/{g}/matches?server=&range=

Requires `matches`. `range` default `7d`. Raw `matches` rows, newest first, max 200.

```json
{"game_id":"g","source":"raw","matches":[{
  "server_id":"prod","match_id":"m_1","room_id":"r_1",
  "started_at":1700000000000,"ended_at":1700000100000,"reason":"completed",
  "rounds":3,"players":4
}]}
```

`ended_at` is `null` while the match has not ended.

### GET /api/v1/games/{g}/scores?activity=&rules_version=&server=&release=&range=&player=&per_player=&metric=

Requires `scores`. Aliases: `rules` for `rules_version`; `players=1` for `per_player=1`.
`range` default `30d`. A series is always one `(activity, rules_version)` pair — rules versions are
never merged. `source` is `raw` for ranges within 90 days (exact quantiles from `round_players`) and
`aggregate` otherwise (histogram quantiles from `agg_hist`).

```json
{"game_id":"g","source":"raw","identity":"seat","series":[{
  "activity":"gather","rules_version":"gather-1","score_direction":"higher",
  "n":120,"low_sample":false,
  "score":{"n":120,"min":0,"p01":1,"p50":42,"p99":180,"max":200},
  "stats":[{"key":"full_bag","metric":"stat:full_bag","type":"flag",
            "n":130,"sum":12,"rate":0.0923,"min":0,"p01":0,"p50":0,"p99":1,"max":1}],
  "players":[{"player_ref":"p1","n":4,"p01":10,"p50":20,"p99":90,"min":10,"max":90,
              "score":{"n":4,"min":10,"p01":10,"p50":20,"p99":90,"max":90}}]
}]}
```

- `n` / `low_sample` use the score count; `low_sample` is true when `n < 100`.
- `score` is `null` when no player in the series has a score; stats are still counted from rows
  without a score. A row with score absent contributes only to stats.
- `stats[].type` is `flag` (0/1; `rate = sum/n = sum of true/n`) or `number`. Quantiles are
  `p01`, `p50` (median), `p99`, `min`, `max`; `sum` is present where applicable.
- `players` appears when `per_player=1`/`players=1` or `player=<ref>` is set. `player=<ref>` filters
  the series to that player. Each player item has its score quantiles and optional `stats`.
- `metric=score` returns only score summaries; `metric=stat:<key>` (or `<key>`) returns only that
  stat and sets `score` to `null`.
- `release` filters on the round release (`app_version+build_id`) or, for roundless scores, the
  score event's release.
- `rules_version` never mixes across series; unknown activity/rules produce `series: []`.

### GET /api/v1/games/{g}/participation?activity=&rules_version=&server=&release=&range=

Requires `participation`. `range` default `30d`. Raw `round_players.status` counts (or
`agg_count` family `participation` for long ranges). Rows with no reported status are counted as
`not_reported` separately in the raw path.

```json
{"game_id":"g","source":"raw","total":10,
 "counts":{"active":6,"partly_active":1,"idle":1,"no_chance":0,"disconnected":1,"not_reported":1},
 "percentages":{"active":60,"partly_active":10,"idle":10,"no_chance":0,"disconnected":10,"not_reported":10},
 "by_activity":[{"activity":"gather","rules_version":"gather-1","n":10,
   "counts":{"active":6,"partly_active":1,"idle":1,"no_chance":0,"disconnected":1,"not_reported":1},
   "percentages":{"active":60,"partly_active":10,"idle":10,"no_chance":0,"disconnected":10,"not_reported":10}}]}
```

Percentages are 0–100 rounded to 2 decimals. Aggregate path sets `not_reported` to 0.

### GET /api/v1/games/{g}/departures?server=&reason=&range=

Requires `players`. `range` default `30d`. Raw `departures` (or `agg_count` family `departure`, whose
`k2` stores the band) with reason totals, standing placement bands, and the 50 newest rows (raw only;
`recent` is empty in the aggregate path).

```json
{"game_id":"g","source":"raw","total":5,
 "by_reason":[{"reason":"left","count":3},{"reason":"dropped_lost","count":2}],
 "by_standing":[{"band":"1","count":1},{"band":"2-3","count":2},{"band":"4+","count":0},{"band":"none","count":2}],
 "recent":[{"server_id":"prod","player_ref":"p1","room_id":"r_1","match_id":"m_1","round":1,
   "at":1700000000000,"reason":"left","standing":{"placement":1},
   "away_ms":null,"release":"1.0.0+abc"}]}
```

Bands: placement 1 → `1`, 2–3 → `2-3`, 4+ → `4+`, missing → `none`.

### GET /api/v1/games/{g}/players?server=&range=

Requires `players`. `range` default `30d`, filtered on `players.last_seen`. One row per
`(server_id, player_ref)`; never joined across servers for `seat` identity.

```json
{"game_id":"g","identity":"seat","source":"raw","range":"30d","players":[{
  "player_ref":"p1","server_id":"prod","first_seen":1700000000000,"last_seen":1700000100000,
  "rounds":3,"active_ms":12000,"possible_ms":15000,
  "score_summary":{"n":3,"min":10,"p01":10,"p50":20,"p99":90,"max":90}}]}
```

`score_summary` is `null` when the player has no recorded score.

### GET /api/v1/games/{g}/players/{ref}?server=&range=

Requires `players`. `range` default `30d`. Unknown ref (no player/rounds/departures) → 404.

```json
{"game_id":"g","identity":"seat","player_ref":"p1","source":"raw","range":"30d",
 "players":[{"server_id":"prod","first_seen":0,"last_seen":0}],
 "rounds":[{"server_id":"prod","match_id":"m_1","round":1,"activity":"gather",
   "rules_version":"gather-1","release":"1.0.0+abc","score":10,"placement":1,
   "status":"active","possible_ms":5000,"active_ms":4000,"actions":12,
   "stats":{"full_bag":true},"recorded_at":0}],
 "participation":[{"activity":"gather","rules_version":"gather-1","status":"active","count":1}],
 "departures":[{"server_id":"prod","room_id":"r_1","match_id":"m_1","round":1,"at":0,
   "reason":"left","standing":{"placement":1},"away_ms":null,"release":"1.0.0+abc"}],
 "scores":[{"server_id":"prod","match_id":"m_1","round":1,"activity":"gather",
   "rules_version":"gather-1","release":"1.0.0+abc","score":10,"placement":1,
   "stats":{"full_bag":true},"recorded_at":0}]}
```

Lists are newest first, max 50 rounds/scores and 50 departures.

### GET /api/v1/games/{g}/engagement?range=&server=

Requires `players`. `range` default `7d`. Funnel, departures over time, and active time over time.
The funnel uses declared `client.funnel` steps over `funnel_step` events when present; otherwise the
core match funnel from events: `match.started`, `player.joined`, `round.started`, `round.finished`,
`match.ended`. `bucket_ms` is 3600000 for ranges ≤ 2 days, otherwise 86400000.

```json
{"game_id":"g","source":"raw","range":"7d","bucket_ms":3600000,
 "funnel":[{"step":"match.started","count":2},{"step":"player.joined","count":6},
           {"step":"round.started","count":4},{"step":"round.finished","count":4},
           {"step":"match.ended","count":2}],
 "departures":[{"ts":1700000000000,"count":3}],
 "activity":[{"ts":1700000000000,"active_ms":12000}]}
```

Long ranges (> 90 days) use `agg_count` families `departure`/`active` for the time series and set
`source:"mixed"`.

### POST /api/v1/games/{g}/explore

Requires `viewer`; CSRF/Origin required (POST). Closed grammar, parameterised SQL only.

```json
{"event":"game.powerup","measure":"count","split_by":"release",
 "filters":[{"prop":"kind","op":"eq","value":"speed"}],"range":"7d","bucket":"day"}
```

- `event`: a core event (`player.joined`, `player.departed`, `match.started`, `match.ended`,
  `round.started`, `round.finished`, `scores.recorded`, `player.round`) or a `game.*` event declared
  in the game's current manifest.
- `measure`: `count` (default) or `unique_players` (`count(DISTINCT player_ref)`).
- `split_by`: `none` (default), `release`, `platform`, `activity`.
- `bucket`: `hour` or `day` (default `day`); `range` default `7d`, accepts `Nm|Nh|Nd|Nw|all` up to
  366d.
- `filters[]`: `prop`, `op` (`eq` or `in`), `value` (scalar for `eq`, non-empty array of ≤100
  scalars for `in`). For `game.*` events `prop` must be declared in that event's manifest `props`.
  For core events `prop` is one of the event columns (`player_ref`, `room_id`, `match_id`, `round`,
  `activity`, `release`, `platform`, `server_id`, `run_id`) or the core props (`reason`,
  `away_ms`, `planned_rounds`, `rounds_played`, `duration_ms`, `planned_duration_ms`, `end_reason`,
  `flags`, `activity`, `rules_version`, `status`, `possible_ms`, `active_ms`, `actions`).
- Any unknown field, event, prop, op, measure, split_by, bucket or invalid range/value → 400.
  Validation errors are `{"error":"invalid_request","message":"<clear reason>"}`; malformed JSON is
  `{"error":"invalid_body"}`.
- Limit: 1000 rows, ordered by `ts`, then group.

```json
{"game_id":"g","source":"raw","event":"game.powerup","measure":"count","split_by":"release",
 "bucket":"day","bucket_ms":86400000,
 "buckets":[{"ts":1700000000000,"group":"1.0.0","value":3},{"ts":1700086400000,"value":1}]}
```

`group` is present only when `split_by != "none"` (empty string is a valid group). `ts` is the
bucket start in Unix ms. Events are scoped to the path game; other games' events are unreachable.

### Feedback

All feedback endpoints require the game's declared `feedback` capability and role `viewer` for reads.
`POST .../review` and `DELETE` require role `moderator`; both check the game role and the module
capability and audit denials. Unknown games, games without a grant, and games whose current manifest
lacks `feedback` return `404 not_found`; data stays stored if the capability is removed. Every change
is game-scoped (`id` from another game returns 404), writes exactly one audit row (`feedback.review` or
`feedback.delete`, target is the response id, params `form`, `version` and for review `reviewed` only;
never comment text), and publishes an SSE event of type `feedback` with no `data`. Form definitions
come from the registered form registry, never only from the current manifest; stored versions remain
readable while the capability is declared.

Shared query filters for `/summary` and `/responses`:

- `form` and `version` are required; an unknown form/version (or missing/non-positive version) returns
  `404 not_found`.
- `range` defaults to `30d` and accepts whole `Nd`, `Nw`, or `all` (up to 366 days); `Nm`/`Nh` and
  other values return `400 invalid_range`.
- `server`, `activity`, `release`, `platform` filter exact values.
- `answer=<key>:<bucket index>` is repeatable; the key must be a declared non-string question and the
  index a valid bucket from `feedback.Buckets` (bool: 0 No, 1 Yes; enum: declared order; int/float:
  bucket ranges). A bad key/index returns `400 invalid_filter`.

#### GET /api/v1/games/{g}/feedback/forms

Returns registered forms and versions grouped by form id, with response counts. `current` is true for
the highest version of that id in the game's current manifest (false for versions no longer declared).
`definition` is the stored form JSON object; `first_seen_at` is when it was registered.

```json
{"game_id":"minimal-game","forms":[{
  "id":"post_match","label":"Post-match","versions":[{
    "version":2,"current":true,
    "definition":{"id":"post_match","version":2,"questions":[...]},
    "responses":440,"first_seen_at":1700000000000
  }]
}]}
```

#### GET /api/v1/games/{g}/feedback/summary?form=&version=&range=&server=&activity=&release=&platform=&answer=

Returns aggregates for one registered form version and range. The current period and the equal period
before it are read separately, each newest-first capped at 50,000 responses; `truncated` and
`truncated_previous` report a cap hit, and when either is set the headline `delta` is null. Reading is
done in one read-only transaction. Response shape:

```json
{"game_id":"g","source":"raw","form":"post_match","version":2,"range":"30d",
 "truncated":false,"truncated_previous":false,
 "kpis":{"responses":440,"responses_unfiltered":440,"prompts":1408,"prompts_answered":431,
         "headline":{"key":"fun","mean":3.7,"n":432,"min":1,"max":5,"delta":0.1},
         "comments":90,"to_review":14},
 "trend":{"step_days":3,"points":[{"from":1700000000000,"to":1700259200000,"n":41,"mean":3.5}]},
 "breakdown":{"activity":[{"key":"haul","label":"Haul","n":99,"mean":3.4}],"release":[],"platform":[]},
 "questions":[{"key":"fun","type":"int","label":"How fun was that match?","answered":432,"skipped":8,
               "mean":3.7,"buckets":[{"i":0,"label":"1","n":3}]}],
 "facets":{"activity":[],"release":[],"platform":[]},
 "releases":[{"release":"1.4.2","first_seen":1700000000000}]}
```

- `headline` is null when the form has no `headline`; `trend` and `breakdown` are then null too.
  `trend.step_days` is 1 up to 14 days, 3 up to 45, else 7; points include empty buckets with
  `mean: null`. For a headline to show `delta`, both periods need at least 30 answers.
- `kpis.headline` has `mean`, `n`, `min`, `max`, `delta` (difference from the previous period's
  mean; `range=all` has no previous period, so delta is null).
- `prompts` and `prompts_answered` use the context filters (not answer filters); a completed response
  counts as answering a prompt when it has the same `prompt_id`. `prompts: 0` means the game does not
  report prompts; the rate `prompts_answered / prompts` never exceeds 100%.
- `questions` entries include `mean` for `int`, `median`/`p10`/`p90` for `float`, `yes_pct` for
  `bool`, and `buckets` for non-string types; each question's distribution uses every answer filter
  except its own. `answered`/`skipped` count within the period.
- `facets` list distinct non-empty `activity`/`release`/`platform` values for the form and range,
  applying answer filters but ignoring the activity, release and platform filters.
- `releases` list `app_version`s whose earliest run `started_at` falls inside the range (omitting a
  release within one day of the game's oldest run, since purging makes that date meaningless).

#### GET /api/v1/games/{g}/feedback/responses?form=&version=&range=&comments=&to_review=&q=&limit=&cursor=&server=&activity=&release=&platform=&answer=

Returns one page of responses ordered by `occurred_at DESC, id DESC`. `limit` defaults to 20 and is
clamped to 100 (`invalid_limit` if < 1 or not an integer); `cursor` is the opaque `next_cursor` from
the previous page (`invalid_filter` if malformed). `comments=1` keeps only responses with a comment;
`to_review=1` keeps unreviewed comments; `q` searches declared string answers (max 100 characters,
literal `%`/`_`/`\`, `invalid_filter` if longer). The same shared filters (`form`, `version`,
`range`, server/context/answer) apply. Response shape:

```json
{"game_id":"g","responses":[{
  "id":42,"occurred_at":1700000000000,"form":"post_match","version":2,"source":"server",
  "answers":{"fun":4,"comment":"Nice"},"has_comment":true,
  "reviewed_at":null,"reviewed_by":"","activity":"gather","release":"1.0.0","platform":"linux",
  "room_id":"r_1","match_id":"m_1","round":2,"player_ref":"p1","anonymous":false
 }],"next_cursor":"MTcwMDAwMDAwMDAwMDox","total":440}
```

`anonymous` reflects the form's `anonymous` flag (not a column). `install_id`, `run_id` and `prompt_id`
are never returned. `total` is a separate count with the same filters and no cursor.

#### GET /api/v1/games/{g}/feedback/responses/{id}

Requires `viewer`. Returns `{"game_id":"g","source":"raw","response":<response view>}` with the same
fields as a list row plus full `answers`. Unknown, non-positive or other-game ids return `404
not_found`. The response is still returned if its form definition is missing.

#### POST /api/v1/games/{g}/feedback/responses/{id}/review

Requires `moderator` and CSRF/Origin. Body `{"reviewed":true|false}` (closed object; missing or
non-boolean `reviewed` returns `400 invalid_body`). Sets or clears `reviewed_at`/`reviewed_by` and
returns `{"ok":true}`. Audited as `feedback.review` (params `form`, `version`, `reviewed`). Publishes
SSE `feedback`.

#### DELETE /api/v1/games/{g}/feedback/responses/{id}

Requires `moderator` and CSRF/Origin. Deletes the response, its answers (cascade), and any prompts with
the same `prompt_id` in the same game; writes deletion tombstones for the response and those prompts so a
retry cannot restore them; audit and delete commit together as `feedback.delete`. Returns `{"ok":true}`.
Unknown or other-game ids return `404 not_found`. Publishes SSE `feedback`. Comment text is gone from the
database, but earlier database backups keep it until those backups are rotated.

### Commands

Requires the game's declared capability `commands` and at least `viewer`. Commands are only
offered and accepted when the selected server's health is `ok`, the command is declared by that
server's manifest, and the addon reported a registered handler for it. `server_id` in the body (or
`server` on GET) may be omitted only when the game has exactly one server.

#### GET /api/v1/games/{g}/commands?server=

Returns the catalog for the selected server plus recent stored commands (newest first, max 50;
all servers when no single server is selected) and the server's reported handler names.

```json
{
  "game_id": "minimal-game",
  "server_id": "prod",
  "source": "mixed",
  "handlers": ["close_room", "drain", "end_round", "kick", "maintenance", "message", "set_next"],
  "commands": [{
    "name": "kick", "label": "Kick player", "description": "Remove a player from their room.",
    "scope": "player", "role": "moderator", "danger": "high", "timeout_ms": 10000,
    "args": {"reason": {"type": "string", "max_len": 120, "optional": true}},
    "source": "standard", "available": true
  }, {
    "name": "message", "label": "Send message", "scope": "server",
    "scopes": ["server", "room", "player"], "role": "moderator", "danger": "low",
    "timeout_ms": 10000, "args": {"text": {"type": "string", "max_len": 200}},
    "source": "standard", "available": true
  }],
  "recent": [ /* command views, see below */ ]
}
```

- `source` is `standard` for built-in standard commands listed in `manifest.standard_commands`
  and `custom` for manifest-declared commands.
- `available` is true only when the command is declared, a handler is registered and the server
  health is `ok`. When false, `reason` is one of `no_handler`, `server_not_ok` or `server_required`
  (multiple/no servers and no `server` query parameter). Unavailable commands are listed disabled.
- `args` uses the manifest field shape plus `optional: true` for optional arguments. Standard
  schemas: `kick {reason?≤120}`, `message {text≤200}`, `close_room {reason?≤120}`, `end_round {}`,
  `drain {enabled:bool}`, `maintenance {enabled:bool, message?≤200, ends_at_ms?:int}`.

Command view:

```json
{
  "command_id": "cmd_...", "game_id": "minimal-game", "server_id": "prod",
  "name": "kick", "target": {"player_ref": "p1"}, "args": {"reason": "bye"},
  "requested_by": "alice@example.com", "requested_at": 1700000000000,
  "state": "sent", "result": {}, "completed_at": null, "idempotency_key": "k1"
}
```

`state` is `pending`, `sent`, `succeeded`, `failed`, `rejected` or `unconfirmed`. `result` is `{}`
until a result or `unconfirmed` transition and then contains `status`, `code`, `message`,
`finished_at_ms` and optional `data`. `state` changes publish an SSE event of type `command` with
the command view as `data`.

#### GET /api/v1/games/{g}/commands/{id}

Requires `viewer`. Returns `{"game_id":"...","source":"raw","command":<command view>}`; unknown or
other-game ids return `404 not_found`.

#### POST /api/v1/games/{g}/commands

Requires `viewer` as a base grant, but every command enforces its own minimum role: `viewer` is
never allowed; `kick`, `message` and `end_round` need `moderator`; `close_room`, `drain`,
`maintenance` and commands declared with a higher role need `operator` (or `owner`). The effective
role includes the wildcard owner grant.

Body (unknown fields rejected, including ban-like fields; `token` is accepted and ignored):

```json
{"server_id":"prod","name":"kick","target":{"player_ref":"p1","room_id":"r_1"},
 "args":{"reason":"bye"},"reason":"player asked","idempotency_key":"k1"}
```

- `target` is required: `{}` for server scope; `{"room_id":...}` for room scope (room must exist in
  the hub for that server); `{"player_ref":..., "room_id"?}` for player scope (player must be in a
  hub room or known in `players`; `room_id` must exist).
- Arguments are strictly validated against the command schema: unknown keys, missing required
  arguments, wrong types, strings over `max_len` (characters), invalid enum values and non-integer
  ints are rejected.
- `idempotency_key` (optional, `[A-Za-z0-9_.:-]{1,128}`) is unique per `(game_id, server_id)`;
  repeating the request returns the existing command with `"idempotent":true` and delivers nothing
  again.
- Success: `200 {"ok":true,"idempotent":false,"command":<command view>}`.
- Errors use `{"error":"<code>","message":"..."}`:

| Status | Codes | When |
|---|---|---|
| 400 | `invalid_body`, `invalid_command`, `server_required`, `unknown_server`, `command_unavailable`, `invalid_target`, `unknown_room`, `unknown_player`, `unknown_arg`, `missing_arg`, `invalid_arg`, `invalid_idempotency_key`, `invalid_reason` | Validation failure; `unknown_server` includes a server belonging to another game; `command_unavailable` includes undeclared commands and missing handlers. |
| 403 | `forbidden` | Effective role below the command's minimum role, or `viewer`. |
| 404 | `not_found` | Unknown game, no grant, or manifest lacks capability `commands`. |
| 409 | `server_not_ok` | Server health is not `ok`. |
| 429 | `too_many_pending` | 16 non-terminal commands already pending for that `(game, server)`. |

Audit: successful or failed requests write `command.request` (result `ok`, `denied` or `error`,
target is the command id when created) with name, target, args, reason and idempotency key; results
and `unconfirmed` transitions write `command.result` with the final state/code. SSE topic `command`
carries command state changes.

### Operations

Operations endpoints require role `operator` (or `owner`) on the game. A server is eligible only
when it is `dedicated` and has an adapter TOML registered in the service's adapters directory
(`<adapters-dir>/<game>.<server>.toml`). Adapter files and helper protocol are documented in
`docs/reference/helper.md`. Unknown games and grants return `404`; insufficient roles return `403`;
denials are audited.

All action bodies reject unknown fields with `400 invalid_body`; clients can never send `argv`,
paths, units or environment variables.

#### GET /api/v1/games/{g}/ops?server=

`server` is optional when the game has one dedicated server with an adapter; otherwise the first
such server is used. Response:

```json
{
  "game_id":"minimal-game",
  "server_id":"prod",
  "helper_available":true,
  "capabilities":{"restart":true,"apply_pending":false,"rollback":true,
                  "discard_pending":false,"logs":true,"probe":true,"hold":true},
  "hold":false,
  "hold_unknown":false,
  "last_probe":{"at":1700000000000,"unit":"active","version":"1.2.3","drained":true,
                "pending":null,"previous":"1.2.2","detail":""},
  "recent_jobs":[ /* job objects, newest first, max 20 */ ]
}
```

- `capabilities` comes only from the adapter config; missing actions are `false`.
- `hold` is the current hold-file state (`true`/`false`), or `null` when the adapter does not
  configure `hold_file` + `native_lock` or the hold state cannot be read. It is read through
  the helper's read-only `status` action when available, falling back to a local check for an
  older helper that answers `unknown_action`. `hold_unknown:true` (with optional
  `hold_error`) means the hold folder is not visible, so the state is unknown rather than off.
  When a hold file is readable, `hold_actor`, `hold_reason` and `hold_at` (Unix ms) are also
  returned.
- `last_probe` is the cached probe summary (also refreshed by this GET via the helper when
  available), or `null`.
- `helper_available` is `false` when the helper socket cannot be reached. This GET still returns
  `200` so the UI can show recent jobs and capabilities; action/preview requests return `503`.
- Other errors: `409 adapter_not_registered`, `409 adapter_untrusted`, `409 adapter_invalid`,
  `409 not_dedicated`, `404 not_found`.

#### POST /api/v1/games/{g}/ops/preview

Side-effect-free preview; it runs only the adapter's probe via the helper (never a mutating
action). Body:

```json
{"server_id":"prod","action":"rollback","force":false,"reason":"optional"}
```

`action` is one of `restart`, `apply_pending`, `rollback`, `discard_pending`, `logs`, `probe`,
`hold_set`, `hold_clear`. Response (`200` even when blocked):

```json
{
  "game_id":"minimal-game","server_id":"prod","action":"rollback","force":false,
  "allowed":false,
  "blockers":["hold_not_set"],
  "probe":{"unit":"active","version":"1.2.3","drained":true,"pending":null,"previous":"","detail":""},
  "will":{"action":"rollback","mutating":true,"force":false,"needs_hold":true,
          "needs_drained":true,"requires_no_pending":true,"requires_probe":true,"timeout_ms":30000},
  "requires_confirmation":"typed",
  "confirm_phrase":"ROLLBACK"
}
```

- Blocker codes: `unsupported`, `hold_unsupported`, `hold_not_set`, `hold_unknown`,
  `probe_required`, `pending`, `not_drained`, `force_not_allowed`, `probe_failed`.
- `requires_confirmation` is `"typed"` with `confirm_phrase` (upper-case action name) for
  `restart`, `rollback`, `apply_pending`, `discard_pending`, and `hold_clear` with `force:true`;
  otherwise `"none"` with `confirm_phrase:""`. `will` never contains argv or paths.
- Errors: `400 invalid_action`, `400 invalid_server`, `400 invalid_body`, `404 not_found`,
  `409 adapter_not_registered`, `409 adapter_untrusted`, `409 adapter_invalid`,
  `409 not_dedicated`, `503 helper_unavailable`.

#### POST /api/v1/games/{g}/ops

Body:

```json
{"server_id":"prod","action":"rollback","force":false,"reason":"apply hotfix",
 "confirm_phrase":"ROLLBACK","idempotency_key":"optional-key"}
```

- Mutating actions (`restart`, `apply_pending`, `rollback`, `discard_pending`, `hold_set`,
  `hold_clear`) require a non-empty `reason` of at most 200 characters (`400 reason_required` /
  `400 invalid_reason`). `logs` and `probe` do not require a reason.
- High-risk actions (`restart`, `rollback`, `apply_pending`, `discard_pending`, and `hold_clear`
  with `force:true`) require `confirm_phrase` exactly equal to the upper-case action name
  (`400 confirmation_required`).
- `idempotency_key` (optional, ≤128 chars) is unique per `(game_id, server_id)`: repeating the
  request returns the existing job with `"idempotent":true` and does not call the helper again.
- Unknown action → `400 invalid_action`.
- The server must be `dedicated` with a registered adapter (`409 not_dedicated` /
  `409 adapter_not_registered`; an existing adapter file that fails the trust check is
  `409 adapter_untrusted`, and one that fails validation is `409 adapter_invalid`, both with the
  reason in `message` but never the file contents); an action not configured by the adapter →
  `409 preconditions_failed` with blockers such as `["unsupported"]`.
- Each request creates an `ops_jobs` row (`pending` → `running` → `succeeded`/`failed`), invokes
  the helper synchronously with a bounded timeout, stores the result and audits the request and
  outcome. SSE topic `ops` is published on state changes.

Success response:

```json
{"ok":true,"idempotent":false,"job":{
  "job_id":"job_...","game_id":"minimal-game","server_id":"prod","action":"rollback",
  "force":false,"reason":"apply hotfix","requested_by":"alice@example.com",
  "state":"succeeded","result":{"ok":true,"result":{"exit_code":0,"duration_ms":42}},
  "requested_at":1700000000000,"completed_at":1700000000042
},"result":{ /* same as job.result */ }}
```

Error responses:

| Status | Body / codes | When |
|---|---|---|
| 400 | `invalid_body`, `invalid_action`, `invalid_server`, `reason_required`, `invalid_reason`, `confirmation_required`, `invalid_idempotency_key` | Validation failure. |
| 403 | `forbidden` | Role below `operator`. |
| 404 | `not_found` | Unknown game/server or no grant. |
| 409 | `adapter_not_registered`, `adapter_untrusted`, `adapter_invalid`, `not_dedicated` | No adapter file exists, or it failed the trust or validation check (message gives the reason). |
| 409 | `{"error":"preconditions_failed","blockers":[...],"message":"...","job_id":"...","job":{...}}` | Helper preconditions failed (pending release, not drained, hold not set, probe required, force not allowed…) or action unavailable. The failed job is recorded. |
| 429 | `{"error":"rate_limited",...,"job_id":"..."}` | More than 3 restarts in 5 minutes for this game/server. |
| 503 | `{"error":"helper_unavailable",...}` | Helper socket missing/unreachable. No job is created. |
| 504 | `{"error":"helper_timeout",...}` | Helper did not respond within action timeout + 5s; the job is marked failed. |

If the helper ran the action and it failed (non-zero exit, probe failure, or action timeout), the
response is `200 {"ok":false,"error":"timeout|exec_failed|probe_failed|hold_failed","message":"...",
"job":{...}}` with `job.state:"failed"`; the outcome is never reported as success.

#### GET /api/v1/games/{g}/ops/jobs/{id}

Requires `operator`. Returns the job object directly (same shape as above, including
`result`, `error` when failed, `idempotency_key` when set). Unknown or other-game ids → `404
not_found`.

Audit actions: `ops.action` (denials before a job exists), `ops.request` (`ok`, target job id,
params include action/force/reason/idempotency_key), `ops.outcome` (`ok`, `denied` or `error`),
and `ops.preview` for preview denials. Request/outcome writes happen in addition to the helper's
own `peekaboo-audit` stderr line.

### Update status

`GET /api/v1/update-status` requires any authenticated user and returns the safe subset of the
Docker image updater's `status.json` (see [docker.md](../guides/docker.md#automatic-updates)).
Nothing game-specific is needed. Response shapes:

```json
{"status":"missing","backup_hook":{"status":"missing","stale":false}}
{"status":"ok","result":"updated","digest":"ghcr.io/ammunoz/peekaboo@sha256:...",
 "previous_digest":"ghcr.io/ammunoz/peekaboo@sha256:...","finished_at":"2026-12-30T03:00:00Z",
 "tailscale":"unchanged","host_tools":{"version":"0.3.1","commit":"4f0c2a1b3d5e","matches":true},
 "backup_hook":{"status":"ok","result":"delivered","archive":"peekaboo-2026-12-30.db.zst",
  "last_success_at":"2026-12-30T12:00:00Z","finished_at":"2026-12-30T12:00:00Z",
  "stale":false}}
{"status":"invalid","error":"status file is a symlink","backup_hook":{"status":"missing","stale":false}}
```

- `missing` is normal: no updater is installed (or its folder is not mounted).
- `result` is validated against `updated`, `unchanged`, `pinned`, `rolled_back`,
  `rollback_failed`, `offline` or `error`. `host_tools.matches` is `true`, `false` or `null`.
- `invalid` with a safe `error` reason is returned for a corrupt, non-regular, symlinked or
  oversized status file (cap 64 KiB, opened without following symlinks). The response never
  includes the updater channel, failed digest, file path or other local data.

The nested `backup_hook` object reports the off-site backup hook's
`/var/lib/peekaboo-update/backup-hook.json` and is independent of the updater status:

- `status` is `missing` when the file does not exist (the hook is opt-in, so missing means not
  installed), `ok` when parsed, or `invalid` with a safe `error` reason for an unreadable,
  corrupt, symlinked, non-regular or oversized file (cap 64 KiB, opened without following
  symlinks).
- When `ok`, `result` is one of `delivered`, `unchanged`, `failed` or `error`; unknown values
  make the file invalid. `archive`, `last_success_at`, `finished_at` and `message` are present
  only when non-empty. `message` is limited to 512 bytes and `archive` to 255, with printable
  characters only; a control character makes the file invalid. Extra fields in the file are
  ignored and never returned.
- `stale` is computed server-side: for `ok` it is `true` when `last_success_at` is empty or
  older than 36 hours, and `false` otherwise; for `missing` and `invalid` it is `false`.

### Errors

Error group object:

```json
{"group_id":"eg_...","server_id":"prod","scope":"server","fingerprint":"...","title":"...",
 "status":"open","first_seen":0,"last_seen":0,"count":2,"sample":{}}
```

- `GET /api/v1/games/{g}/errors?status=&server=&range=` (viewer)
  Query: `status` = `open|resolved|ignored` or empty for all; `server` optional; `range`
  (`Nm|Nh|Nd` or `all`, default `all`) filters on `last_seen`.
  Response: `{"game_id":"g","source":"raw","errors":[<group>...]}` (newest first).
- `GET /api/v1/games/{g}/errors/{id}` (viewer)
  Response: `{"game_id":"g","source":"raw","error":<group>,"samples":[{`
  `"id":1,"group_id":"eg_...","server_id":"prod","run_id":"i_...","at":0,"received_at":0,`
  `"release":"","platform":"","player_ref":"","install_id":"","detail":{}}...]}` (newest first, max 50).
  Unknown group → 404.
- `POST /api/v1/games/{g}/errors/{id}/status` (moderator+)
  Body: `{"status":"open|resolved|ignored"}` (unknown fields rejected with 400).
  Response: `{"ok":true,"error":<updated group>}`. Audited as `error.status`.

### Alerts and alert rules

Alerts are always available (no capability gate). Servers get default rules seeded when created or
first seen: a `dedicated` server gets `server_down`, `server_hung`, `crash_loop`, `slow_frames`,
`memory`, `error_spike`, `ingest_silent`; a `client` server gets only `error_spike` and `crash_loop`
(crash-rate based) — liveness kinds never apply to clients. For games with `containerized = true`,
`server_down` can only breach after the 30 s `link_down` window, because health becomes `down` 30 s
after disconnect. The evaluator runs every 10 s with the
state machine `pending` → `firing` after `for_s` → `acknowledged` (by a moderator) and resolves on
clear after `hold_s` hysteresis. Transitions are recorded in `alert_transitions` and published as
SSE topic `alert`.

Alert object:

```json
{"alert_id":"al_...","game_id":"minimal-game","server_id":"prod","kind":"crash_loop",
 "severity":"critical","state":"firing","message":"3 unclean exits in 600s",
 "value":3,"context":{"unclean":3,"window_s":600},
 "opened_at":1700000000000,"fired_at":1700000020000,
 "acknowledged_at":null,"acknowledged_by":"","resolved_at":null}
```

- `GET /api/v1/games/{g}/alerts?state=&server=` (viewer)
  `state` is one of `pending|firing|acknowledged|resolved` or empty (all); `server` optional.
  Response: `{"game_id":"g","source":"raw","alerts":[<alert>...]}` newest first.
- `POST /api/v1/games/{g}/alerts/{id}/ack` (moderator+)
  Acknowledges a pending/firing alert; sets `acknowledged_by`/`acknowledged_at` (idempotent when
  already acknowledged; `409 {"error":"alert_resolved"}` when resolved). Audited as `alert.ack`.
  Response: `{"ok":true,"alert":<alert>}`.
- `POST /api/v1/games/{g}/alerts/{id}/resolve` (moderator+)
  Resolves an open alert manually (idempotent). Audited as `alert.resolve`.
  Response: `{"ok":true,"alert":<alert>}`.
- `GET /api/v1/games/{g}/alert-rules?server=` (viewer)
  Response: `{"game_id":"g","source":"raw","rules":[{"game_id":"g","server_id":"prod",
  "kind":"crash_loop","enabled":true,"params":{"window_s":600,"min_unclean":3},
  "for_s":0,"hold_s":300}]}`.
- `PUT /api/v1/games/{g}/alert-rules/{rule_id}?server=` (operator+; `rule_id` is a kind)
  Body (unknown fields rejected): `{"enabled":true,"params":{...},"for_s":30,"hold_s":120}`.
  `for_s`/`hold_s` are seconds, 0–604800. `params` is merged over the rule's current params and
  validated per kind: `crash_loop` dedicated `{window_s,min_unclean}`, client
  `{window_s,min_runs,crash_rate}` (0–1], `slow_frames` `{p95_frame_ms,window_s}`, `memory`
  `{percent,metric?}`, `error_spike` `{window_s,threshold}`, `ingest_silent` `{silence_s}`;
  `server_down`/`server_hung` take `{}`. Without `?server=`, the game must have exactly one server
  (`400 {"error":"invalid_server"}` otherwise). Validation failures → `400 invalid_params`,
  `invalid_for_s`, `invalid_hold_s` or `invalid_body`. Audited as `alert_rule.update`.
  Response: `{"ok":true,"rule":<rule>}`.

### Releases and release comparison

Always available (no capability gate), read-only and game-scoped. A release key is
`app_version+build_id` from runs (or just `app_version` when `build_id` is empty); registered
manifest versions are listed too with `"type":"manifest"`.

#### GET /api/v1/games/{g}/releases?server=&range=

`range` default `30d`, accepts `Nm|Nh|Nd|Nw|all` (max 366d). Raw for ranges within the raw
retention window (default 90 days; `[retention] raw_days`); aggregate (`agg_count`/`agg_hist`)
beyond that (`source` is `raw` or `aggregate`). `range=all` uses raw while the game's earliest run
is inside that window, and aggregates once it is older.

```json
{"game_id":"g","source":"raw","range":"30d","server":"","releases":[{
  "release":"1.0.0+b2","app_version":"1.0.0","build_id":"b2","manifest_hash":"","type":"release",
  "server_runs":1,"client_runs":2,"clean_runs":1,"unclean_runs":2,"crash_rate":50,
  "error_events":2,"error_groups":1,"mean_session_ms":1333.33,"active_players":2,
  "first_seen":1700000000000,"last_seen":1700000100000
}]}
```

`crash_rate` is the percentage of unclean client runs when client runs exist, otherwise of all
runs. `mean_session_ms` averages `ended_at - started_at` over ended runs. `active_players` counts
distinct `player_ref` seen in events/round_players for the release when available (0 otherwise).
Manifest entries have `type:"manifest"`, `release` equal to the manifest hash, `manifest_hash` set,
and zero run/error metrics.

#### GET /api/v1/games/{g}/releases/compare?release=&baseline=&server=&range=

Both `release` and `baseline` are required (`400 {"error":"invalid_request"}` otherwise).
`range` default `30d`. Core metrics (runs/crashes/errors) are always present. Optional sections
appear only when the game's manifest declares the matching capability:

- `scores` (capability `scores`): per `(activity, rules_version)` `n`, `p01`, `p50`, `p99`,
  `min`, `max`, `score_direction` (raw `round_players` or `agg_hist`; low sample when `n < 100`).
- `participation` (capability `participation`): status `counts` and `percentages` overall and by
  activity.
- `engagement` (capability `players`): funnel steps with `count` and `conversion` percentage
  (declared `client.funnel` over `client.funnel_step` when present, else the core match funnel).

```json
{"game_id":"g","source":"raw","range":"30d","server":"","release":"1.0.0+b2","baseline":"1.0.0+b1",
 "releases":{
   "1.0.0+b2":{"release":"1.0.0+b2","type":"release","server_runs":1,"client_runs":2,
     "crash_rate":50,"error_events":2,"error_groups":1,
     "scores":[{"activity":"gather","rules_version":"gather-1","score_direction":"higher",
       "n":2,"p01":11,"p50":15,"p99":19,"min":10,"max":20,"low_sample":true}],
     "participation":{"total":1,"counts":{"active":1,"not_reported":0},"percentages":{"active":100}},
     "engagement":[{"step":"match.started","count":1,"conversion":100}]},
   "1.0.0+b1":{ /* same shape */ }
 },
 "comparison":{
   "core":{"release":{ /* summary */ },"baseline":{ /* summary */ }},
   "crashes":{"release":{"server_runs":1,"client_runs":2,"clean_runs":1,"unclean_runs":2,"crash_rate":50},
              "baseline":{"server_runs":1,"client_runs":0,"clean_runs":1,"unclean_runs":0,"crash_rate":0}},
   "errors":{"release":{"error_events":2,"error_groups":1},"baseline":{"error_events":1,"error_groups":1}},
   "scores":[{"activity":"gather","rules_version":"gather-1",
              "release":{"n":2,"p01":11,"p50":15,"p99":19,"score_direction":"higher"},
              "baseline":{"n":1,"p01":5,"p50":5,"p99":5,"score_direction":"higher"}}],
   "participation":{"release":{ /* participation */ },"baseline":{ /* participation */ }},
   "engagement":[{"step":"match.started","release":{"count":1,"conversion":100},
                  "baseline":{"count":1,"conversion":100}}]
 }}
```

### Audience (installs and performance)

Always available (no capability gate), read-only and game-scoped; denied requests are audited as
`audience.installs` and `audience.performance`. Both accept optional `platform` and `release`
filters and no `server` filter. `range` is `7d`, `30d` or `90d` for installs (default `30d`) and
`7d` or `30d` for performance (default `30d`); any other value returns
`400 {"error":"invalid_range"}`. "N days" means the UTC calendar days from today-(N-1) through
today, starting at 00:00Z of the first day. Counts cover installs, not people.

#### GET /api/v1/games/{g}/audience/installs?range=&platform=&release=

```json
{"range":"30d","since_ms":1700000000000,
 "kpis":{"total_installs":0,"new":0,"new_prior":null,"active_today":0,"new_today":0,
         "active_30d":0,"returning_30d_pct":null},
 "daily":[{"day":"2026-12-01","new":0,"returning":0}],
 "by_platform":[{"key":"windows","installs":0}],
 "by_release":[{"key":"1.4.0","installs":0}],
 "platforms":["windows"],"releases":["1.4.0"]}
```

- `total_installs` counts `installs` rows; `since_ms` is the earliest `first_seen_at` or
  `null`. With a filter, these two and `new_prior` use the latest `platform`/`release` columns
  on `installs`; everything else uses `install_days`.
- Active installs are distinct installs with an `install_days` row in the window. `new` counts
  those whose `first_seen_at >= start`; returning is active − new.
- `new_prior` counts installs first seen in the preceding N-day window (`null` when `since_ms`
  is after that window's start, so history is incomplete).
- `active_today`/`new_today` use the same rules for today only.
- `active_30d`/`returning_30d_pct` always cover 30 days, whatever `range` is;
  `returning_30d_pct` is `null` when `active_30d` is 0.
- `daily` has exactly N zero-filled days, oldest first. On each day, `new` installs have
  `DayOf(first_seen_at) == day`; the rest are `returning`.
- `by_platform`/`by_release` count distinct active installs in the window per value, sorted
  descending. Releases keep the top 5 and sum the rest under `"other"`. An install that changed
  release in the window counts under each release.
- `platforms`/`releases` are the distinct values in the window ignoring filters, for dropdowns.

#### GET /api/v1/games/{g}/audience/performance?range=&platform=&release=&group_by=

`group_by` is `platform` (default), `release`, `gpu` or `os_version`; anything else returns
`400 {"error":"unsupported_group_by","message":"group_by must be platform, release, gpu or os_version"}`.

```json
{"range":"30d","group_by":"platform",
 "kpis":{"installs_reporting":0,"median_fps":null,"slow_end_fps":null,"pct_under_30":null},
 "groups":[{"key":"windows","installs":0,"median_fps":null,"slow_end_fps":null,
            "runs":0,"crashes":0,"crash_rate_pct":null}],
 "platforms":[],"releases":[]}
```

- Frame-rate samples are `samples` rows for `client.frame_rate.p50` and `.p95` (both FPS; p95
  is the slow end) with `value > 0` and `ts` in the window, joined to client `runs` for
  `install_id`, `platform` and `app_version` (release). Each install's p50/p95 is first reduced
  to the median of its samples; group values are the median of those per-install medians
  (`round2`).
- `installs_reporting` is the number of distinct installs with frame-rate samples. `median_fps`
  and `slow_end_fps` use per-install p50 and p95 medians. `pct_under_30` is the share of
  installs with a p95 median whose per-install p95 median is under 30 (`null` when there are none).
- `groups[].installs` counts installs with frame-rate samples in that group, sorted descending.
  Client `runs` started in the window give `runs`, `crashes` (`end_reason = 'crashed'`) and
  `crash_rate_pct` (`null` when `runs` is 0).
- With `group_by=gpu` or `group_by=os_version`, both the frame-rate and crash-rate queries
  left-join `client_devices` on the install and group on `json_extract(payload, '$.gpu_name')` or
  `json_extract(payload, '$.os_version')` from the install's latest hardware snapshot; a missing
  or empty value is grouped as `"unknown"`.
- `platforms`/`releases` come from client runs started in the window ignoring filters.

### GET /api/v1/audit?game_id=&limit=

With `game_id`: requires `operator` or `owner` on that game. Without `game_id`: requires a
wildcard `owner` grant (returns rows for all games plus global rows). `limit` default 100, max 500.

```json
{"source":"raw","entries":[{
  "id":1,"at":1700000000000,"actor":"alice@example.com","role":"moderator",
  "action":"error.status","game_id":"minimal-game","server_id":"","target":"eg_...",
  "params":{"status":"resolved"},"result":"ok","remote":"127.0.0.1","request_id":"rq_..."
}]}
```

`result` is `ok`, `denied` or `error`. Request metadata (`remote`, `request_id`) is returned at
the top level of each entry and stripped from `params`.

### GET /api/v1/stream?game_id=&topics= (SSE)

Requires `viewer` when `game_id` is given (404 for unknown/unauthorised games); without
`game_id`, streams events for every game the user can read (403 if the user has no grants).
`topics` is an optional comma-separated list of hub event types (`connected`, `hello`,
`declarations`, `handlers`, `heartbeat`, `batch`, `gauges`, `rooms`, `goodbye`, `disconnect`,
`command`, `ops`, `alert`, `feedback`). A `feedback` event (`type:"feedback"`, `game_id`,
`server_id`, `at`, no `data`) is published when new feedback/prompt rows are stored or a response is
reviewed or deleted; it carries no comment or answer text.

Response headers: `Content-Type: text/event-stream`, no caching. On connect the server sends
`: connected`, then events:

```
event: gauges
data: {"type":"gauges","game_id":"minimal-game","server_id":"prod","at":1700000000000,"data":{"rooms.open":3}}
```

Event `data` is the hub `Event` JSON (`type`, `game_id`, `server_id`, `at`, optional `data`).
Comment heartbeats `: heartbeat` are sent every 20 seconds. The browser `EventSource` sends no
custom headers, so fetch the stream with `fetch()` and read the body, including the
`X-Peekaboo-CSRF`/identity setup through Tailscale Serve as for any other request.

## Static UI

All other non-`/api`, non-`/v1` paths serve the embedded `web/dist` build with SPA fallback to
`index.html`. Every static response sets:

- `Content-Security-Policy: default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; frame-ancestors 'none'`
- `X-Content-Type-Options: nosniff`
- `Referrer-Policy: no-referrer`

No CORS headers are sent anywhere.
