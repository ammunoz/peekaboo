# Alerts, release comparison and backup operations

Reference for the alert evaluator, alert rules, releases and release comparison. HTTP shapes are in
[api-http.md](api-http.md); backup commands and drills are in
[../guides/backups.md](../guides/backups.md).

## Alert rules

Rules live in `alert_rules` keyed by `(game_id, server_id, kind)`. Every server receives defaults
when it is created (`server add`, client ingest auto-creating the `client` server) and `serve`
backfills any server that has no rules on startup. Existing rules (including operator edits) are
never overwritten.

| Kind | Applies to | Default params | Default for_s / hold_s | Breach condition |
|---|---|---|---|---|
| `server_down` | dedicated | `{}` | 0 / 30 | health is `down` |
| `server_hung` | dedicated | `{}` | 15 / 30 | health is `unresponsive` |
| `crash_loop` | dedicated | `{"window_s":600,"min_unclean":3}` | 0 / 300 | ≥ `min_unclean` unclean server exits (`clean=0`, ended) in the window |
| `crash_loop` | client | `{"window_s":3600,"min_runs":10,"crash_rate":0.2}` | 0 / 300 | at least `min_runs` client runs and crash rate ≥ `crash_rate` |
| `slow_frames` | all | `{"p95_frame_ms":50,"window_s":60}` | 0 / 60 | a `p95_frame_ms`/`frame_ms.p95`/`client.frame_rate.p95` sample above threshold in the window (silent when the metric is absent) |
| `memory` | all | `{"percent":90}` | 0 / 60 | gauge `mem.used_pct` (or `memory.used_pct`, `memory.percent`, `mem_percent`, or `params.metric`) above threshold |
| `error_spike` | all | `{"window_s":300,"threshold":10}` | 0 / 300 | more than `threshold` error events in the window |
| `ingest_silent` | dedicated | `{"silence_s":300}` | 0 / 60 | health is `ok` and no ingest (events/batches/errors/samples) for more than `silence_s` |

Client servers only ever get `error_spike` and `crash_loop`. Liveness kinds are not seeded for
clients and the evaluator refuses to fire them for a `client` server even if a row exists.

`server_down` is driven by server health. For a game with `containerized = true` under
`[games.<id>]` in the Peekaboo config, the game server's PID cannot be checked through `/proc`:
after a disconnect its servers report `link_down` for 30 s and then `down`, so `server_down` cannot
breach until 30 s after the disconnect (plus `for_s` and the 10 s evaluator tick). A reconnect
resets health to `ok`; a network fault longer than 30 s looks like a crash. For planned restarts,
consider `for_s: 30` on `server_down`.

Rules are editable through the admin API by `operator` or `owner` (audited as
`alert_rule.update`); params are validated per kind. `for_s` and `hold_s` are seconds in
`0..604800`.

## Evaluator state machine

`serve` runs the evaluator every 10 s (the clock and interval are injectable for tests). For each
enabled rule it derives a breach boolean, a numeric value and a context object.

```
none --breach--> pending --(breach for for_s)--> firing --ack--> acknowledged
                    |                             |                  |
                    +---clear for hold_s----------+------------------+--> resolved
```

- First breach opens a `pending` alert with `opened_at` and records a transition `"" → pending`.
  With `for_s = 0` the same tick moves it to `firing`.
- `firing` begins once the breach has lasted `for_s`; `fired_at` is set.
- A moderator may acknowledge a pending or firing alert (`acknowledged_by`, `acknowledged_at`). It
  stays acknowledged while the breach persists.
- Recovery starts hysteresis: `clear_since` is recorded and the alert resolves only after `hold_s`
  with no breach. A new breach during the hold clears `clear_since`.
- A partial unique index guarantees at most one non-resolved alert per `(game, server, kind)`.
- Every transition is written to `alert_transitions` and published to the hub as SSE event type
  `alert` (filterable with `topics=alert`). Disabling a rule resolves any open alert for it.

## Alert webhook

Alerts appear in the dashboard, and one optional server-wide webhook can also POST a small JSON
body to an HTTP endpoint when an alert changes state. It is configured only in `peekaboo.toml`
(there is no dashboard UI to edit it), so there is at most one webhook for the whole service; a
game cannot register its own. The target can be your own endpoint or a notification service such
as an ntfy topic URL.

```toml
[alerts]
# Set one of these, not both. Neither set (or an empty value) disables it.
webhook_url = "https://hooks.example.com/peekaboo-alerts"
# webhook_url_file = "/etc/peekaboo/alert-webhook-url"
```

- `webhook_url` is the URL directly. `webhook_url_file` is a file whose contents are trimmed and
  used as the URL; setting both is a configuration error and fails at startup/config load.
- The URL must use `https` unless `dev = true` (in dev mode `http` and `https` are accepted).
- The URL is a secret: it is never logged, never returned in errors, and never shown in the
  dashboard. Use a file with restrictive permissions if you do not want it in `peekaboo.toml`.
  HTTP errors (which would otherwise embed the URL) are scrubbed before they are logged or
  returned.
- The webhook sends `POST` with `Content-Type: application/json` and body (schema
  `contracts/alert-webhook.schema.json`):

```json
{"schema":1,"game_id":"my-game","server_id":"prod","kind":"server_down","severity":"critical","state":"firing","at":1700000000000}
```

  `state` is the alert state (`pending`, `firing`, `acknowledged`, `resolved`); `at` is Unix time
  in milliseconds. The body never includes player data, the alert message, metric values or error
  text. Any 2xx response is success; non-2xx and network errors are failures.
- Delivery uses a bounded queue of 64 notifications. If the queue is full the oldest pending
  notification is dropped and counted, so a slow or broken endpoint never delays ingest, the
  evaluator or the hub. One background goroutine sends each notification with a 10 s timeout and
  at most 3 retries with exponential backoff (honouring service shutdown).
- Send one test message with the same body shape (`kind` and `state` are `"test"`, empty game and
  server):

```text
peekaboo alerts test-webhook [--config PATH] [--json]
```

  Exit `0` on a 2xx response, `1` otherwise. With `--json`, success prints
  `{"sent":true,"status":200}`; failures print an error without the URL.

## Releases

A release is the pair `(app_version, build_id)` from `runs`, rendered as `app_version+build_id`
(or just `app_version` when there is no build id). Projected rounds/departures/scores store the
same key so metrics can be attributed per release. Registered manifest versions are also listed
in the releases response as `type: "manifest"` entries (keyed by manifest hash).

`GET /api/v1/games/{g}/releases` reports per release:

- `server_runs`, `client_runs`, `clean_runs`, `unclean_runs`, `crash_rate` (percent; client runs
  when present, otherwise all runs);
- `error_events` and distinct `error_groups` (error events whose `release` matches the release or
  its `app_version`);
- `mean_session_ms` over ended runs;
- `active_players` (distinct `player_ref` seen in events or round players for that release when
  available);
- `first_seen`, `last_seen`.

Ranges within 90 days read raw tables; longer ranges read `agg_count`/`agg_hist` (which carry
release on rounds, participation, departures, active time and score histograms).

`GET /api/v1/games/{g}/releases/compare?release=&baseline=` returns side-by-side metrics:

- core crashes/errors are always included;
- `scores` appears when the manifest declares `scores`: per-activity `n`, `p01`, `p50`, `p99`
  (never mixing `rules_version`);
- `participation` appears with `participation`: status counts and percentages;
- `engagement` appears with `players`: funnel step counts and conversion percentages.

Everything is read-only and game-scoped; unknown games, other games' releases and missing grants
return `404`.
