# Troubleshooting

A symptom → check playbook. Commands assume the repo root for local dev and the installed paths
for production (`/opt/peekaboo/bin/peekaboo`, `/etc/peekaboo/peekaboo.toml`,
`/var/lib/peekaboo/peekaboo.db`). See [deployment.md](deployment.md) for the native production
layout, [docker.md](docker.md) for Docker Compose, and
[reference/api-http.md](../reference/api-http.md) for exact endpoint shapes.

Where to look first:

| What | Local dev | Production |
|---|---|---|
| Service logs (JSON to stderr) | the terminal running `peekaboo serve` | `journalctl -u peekaboo.service -n 100 --no-pager` |
| Helper audit/actions | terminal running `peekaboo-ctl serve` | `journalctl -u 'peekaboo-ctl@main.service' -n 100 --no-pager` |
| Game side | Godot stdout/stderr (`push_warning("Peekaboo: …")`, your own prints), `LiveOps.status()` | game server's own unit journal |
| Caddy | run Caddy in the foreground | `journalctl -u caddy -n 100 --no-pager` |
| Database | `/tmp/peekaboo-dev/peekaboo-dev.db` (`scripts/dev.toml`) | `/var/lib/peekaboo/peekaboo.db` |
| Admin API health | `curl -sS http://127.0.0.1:8787/healthz` | same on the VPS loopback |
| Server list | `bin/peekaboo list-servers --config scripts/dev.toml` | `sudo -u peekaboo /opt/peekaboo/bin/peekaboo list-servers --config /etc/peekaboo/peekaboo.toml` |

---

## 1. "The server never appears in Overview / `/servers`"

A server appears only after an authenticated agent connection has sent `hello` and declared its
manifest. Check in this order:

1. **Was the server provisioned?** `bin/peekaboo list-servers --config …` (or
   `list-servers --game G`). No row → run `peekaboo server add --game G --id S --kind dedicated
   --key-out FILE`. `server add` needs the game row (`game add`) and a valid server id (no
   whitespace, ≤ 64 chars). A setup script can add `--if-missing`: an existing server of the same
   kind exits 0 without printing or changing its key. If the key file was lost, run
   `peekaboo server rotate-key --game G --id S --key-out FILE`, deploy the file and restart the
   game (see [cli.md](../reference/cli.md#peekaboo-server-rotate-key)).
2. **Is the addon actually configured?** Call `LiveOps.status()` in the game and log it. If
   `configured` is false the addon is inert. Requirements: `game_id`, `server_id`, a readable key
   file with non-empty `key_id` and a 32-byte base64url `secret`. A missing or malformed key logs
   `Peekaboo: auth key: …` via `push_warning`; a `game_id` without `server_id`/key logs
   `Peekaboo: incomplete config …; staying inert`. Options passed to `install_server()` win over
   env vars: `PEEKABOO_URL`, `PEEKABOO_GAME_ID`, `PEEKABOO_SERVER_ID`,
   `PEEKABOO_AUTH_KEY_FILE`. The default URL is `ws://127.0.0.1:8788/v1/server`.
3. **Do the ids match the provisioned server?** The service keys the connection on
   `(game_id, server_id)` from the auth transcript. A key for `(minimal-game, dev)` used with
   `server_id=prod` fails auth (close `4401`). `last_error` in `status()` shows the failure;
   `last_close_code` is `4400` (bad handshake), `4401` (auth failed), `4408` (auth timeout),
   `4001` (superseded by a newer connection with the same ids), `1002`/`1009` (protocol/oversize).
4. **Can the game reach the listener?** The agent listener is `127.0.0.1:8788` on the VPS; game
   servers on the same VPS use loopback. Check `ss -ltnp | grep -E '8787|8788|8789'` and the
   service log line `listening … listener=agent`. A wrong port, a container/network namespace
   that does not share loopback, or a firewall rule breaks the WebSocket before auth. Game servers
   are expected on the same VPS as Peekaboo; do not expose 8788 publicly.
5. **Is the addon stuck in a handshake state?** `status().state` goes `connecting` →
   `authenticating` → `hello` → `declarations` → `ready` (or `backoff` with reconnect 1–30 s). If
   it sits in `hello`/`declarations`, see §2 (manifest rejected). If it stays `disconnected` /
   `backoff`, treat it as a connectivity or TLS/URL problem (use `ws://` to loopback, not `http://`).
6. **Is the server healthy?** Once declared, `/api/v1/games/{g}/overview` shows it with health
   `starting` before declarations, then `ok` while heartbeats (about every 1 s) arrive. Health is
   derived from heartbeat age: `ok` ≤ 3 s, `degraded` ≤ 7 s, `unresponsive` > 7 s. When the socket
   closes, a server whose process is still alive (PID known from `hello`) is `link_down`; a dead
   process is `down`; `client`-kind and never-seen servers are `unknown`. A game with
   `containerized = true` under `[games.<id>]` has no usable PID from `/proc`: after a disconnect
   its servers are `link_down` for 30 s and then `down` (a reconnect resets to `ok`). That 30 s
   rule covers Docker-hosted game servers, so a network fault longer than 30 s also looks like a
   crash. The Hub is in-memory: restarting the Peekaboo service forgets live rooms/health until
   servers reconnect (stored runs/events/errors remain). Known gap: after a Peekaboo restart, a
   server that never reconnects stays `unknown`, so `server_down` never fires for it and an open
   alert resolves.
7. **Is it served by a different database/config?** The CLI `--config` must point at the same
   TOML (or `--db` at the same file) the running service used. `scripts/dev.toml` uses
   `/tmp/peekaboo-dev/peekaboo-dev.db`; production uses `/var/lib/peekaboo/peekaboo.db`.

`peekaboo doctor --project <game-dir> --key <key-file> --service-url http://127.0.0.1:8787`
checks manifest validity (`PB001`/`PB002`), the key file format (`PB003`) and `/healthz` (`PB004`).
It does **not** check that the key matches a provisioned server or that handlers are registered;
use `/api/v1/games/{g}/servers` and `/commands` for that.

## 2. "Manifest rejected"

The manifest is validated whole; the first error is returned with a JSON pointer to the offending
field.

- **From the service** (agent connection): you get an `error` message with
  `code:"invalid_declaration"`, `fatal:false`, `ref:"/…"`, e.g. `ref:"/activities/0/stats/0/type"`.
  The addon logs `Peekaboo service error: invalid_declaration: …` via `push_warning`, stores
  `status().last_error = "invalid_declaration: …"`, and stays in state `declarations` (no
  `declarations_ok`, no data accepted). Fix the manifest, redeploy/restart the server; the addon
  reconnects and re-declares.
- **From the CLI**: `peekaboo manifest add --game G FILE` prints `peekaboo manifest add: <message>`
  and exits 1; nothing is stored/current. `--game` must equal the manifest's `game_id`.
- **From doctor**: `PB002` has `pointer` (with `--json`) and includes the pointer in the message.

Common pointers and fixes:

| Pointer / message | Cause | Fix |
|---|---|---|
| `/game_id` "does not match connection game_id" or `does not match --game` | Manifest `game_id` differs from the server row / CLI flag. | Use the same id; `game_id` must match `^[a-z][a-z0-9-]{1,31}$`. |
| `/manifest_version` "unsupported version (must be 1)" | Missing or non-1 version. | Set `"manifest_version": 1`. |
| `unknown field` at `/something` | Closed schema: typos or unsupported fields. | Remove the field; `reports` is allowed only as an array (ignored). |
| `/capabilities` "participation requires matches and players" | Declared `participation` alone. | Add `matches` and `players`. |
| `/activities` "rules_version … already registered with a different definition" | Reused `(activity, rules_version)` with a changed definition. | Bump `rules_version` (e.g. `gather-2`) and update the addon's `record_scores` call. |
| `/events/N/name` "custom event names must start with game." | Event name is not namespaced. | Rename to `game.<something>`. |
| `reserved key "…"` | A reserved PII key used as a field/prop/stat/key name. | Rename; reserved keys are `name`, `player_name`, `display_name`, `username`, `code`, `lobby_code`, `room_code`, `ip`, `ip_address`, `address`, `token`, `session_token`, `email`. |
| `/room_fields/...` or `/player_fields/...` `string fields require max_len`, `enum fields require values`, `not allowed for type` | Field type rules. | Add `max_len` for strings, non-empty `values` for enums; no `max_len`/`values` on other types; limit 24 room fields, 16 player fields, 16 event props, 128 metrics, 32 commands. |
| `/commands/N/...` role/scope/danger/timeout errors | Invalid command declaration. | `scope` server\|room\|player; `role` moderator\|operator\|owner; `danger` low\|medium\|high; `timeout_ms` 1000–60000; args are field definitions (required unless `"optional": true`). |
| `/client/consent/analytics` missing | A `client` section requires `client.consent.analytics`. | Add `"opt_in"` or `"opt_out"`. |
| `/capabilities` `"feedback" capability required for feedback forms` or `/feedback` `feedback capability requires feedback forms` | `feedback` section/capability half-declared (even an empty array needs the capability). | Declare both: `"capabilities": [..., "feedback"]` and a non-empty `feedback` array. |
| `/feedback/...` form/question errors (`version`, `min`, `max`, `max_len`, `headline`, reserved key) | Feedback form declaration is invalid. | Fix per [reference/manifest.md](../reference/manifest.md#feedback); `(id, version)` must be unique, `min`/`max` JSON integers with `min < max`, string `max_len` 1–1000 (form sum ≤ 2000), `headline` names an int/float question. A changed definition needs a new `version` and is rejected as `invalid_declaration` with ref `/feedback`. |
| `manifest game_id "…" does not match connection game_id "…"` | Same as first row, from the service. | Same. |
| "manifest: activity … rules_version …" from CLI | Same as rules row. | Same. |
| file > 256 KiB / invalid JSON | Size or syntax. | Trim; validate JSON. |

Other manifest pitfalls that are not validation errors:

- **Manifest valid but a module's data is rejected at runtime** (`batch_ack.rejects` with
  `undeclared_capability` / `unknown_event` / `undeclared_activity`): the capability or event is
  not declared in the manifest the server sent. The addon's `noops` also counts local drops such
  as `events.undeclared_event`, `scores.rules_version_mismatch`, `rooms.undeclared_room_field`.
- **Addon has no manifest**: with `manifest_path` empty or invalid, the addon sends a minimal
  core-only manifest (`game_id`, `display_name`); no module screen appears and module events are
  rejected. Check `status().schema_hash` is non-empty after `ready` and that the server's
  `manifest_hash` in `/servers` equals the hash printed by `manifest add`.
- **Server row lacks the game**: over the socket a valid manifest auto-creates the game row, but
  `server add` requires the game to exist first. Create the game with `game add`. Re-running
  `server add` for an existing server fails unless you pass `--if-missing` (or use `rotate-key`
  to replace the key).

## 3. "Commands are greyed out / unavailable / not listed"

The command catalog at `GET /api/v1/games/{g}/commands?server=S` (and the UI) computes
`available` from four conditions. Check each:

1. **Capability `commands` in the manifest.** Without it the endpoint returns `404 not_found`
   (indistinguishable from unknown game/no grant). Add `"commands"` to `capabilities`.
2. **The command is declared.** For standard commands, list the name in `standard_commands`
   (`kick`, `message`, `close_room`, `end_round`, `drain`, `maintenance`). For custom commands, add
   an entry in `commands` with name, scope, role, args. Undeclared names simply do not appear;
   sending them returns `400 invalid_command`.
3. **A handler is registered** for that exact name. The addon reports handler names in `hello`
   (before the handshake) and in a `handlers` message whenever `register_command` /
   `unregister_command` succeed while ready. `handlers` in the response shows what the service
   knows. Missing → `available:false`, `reason:"no_handler"`; sending → `400 command_unavailable`.
   - Register handlers **after** `install_server()` succeeded (before install, `register_command`
     returns `ERR_UNAVAILABLE`).
   - A second `install_server()` returns `ERR_ALREADY_IN_USE` and leaves the first node as target.
   - `register_command` with a different callable under an existing name returns
     `ERR_ALREADY_EXISTS`; same callable is a no-op `OK`.
   - Registration while disconnected is fine; names are sent in the next `hello`. If the handler
     list changes between `hello` and `declarations_ok`, the addon sends `handlers` right after
     becoming ready.
   - Older addons that omit `hello.handlers` are treated as having no handlers.
4. **Server health is `ok`.** Otherwise `available:false`, `reason:"server_not_ok"`; sending →
   `409 server_not_ok`. Health is `starting` until declarations, `ok` while heartbeats arrive,
   `degraded`/`unresponsive` after missed heartbeats, `link_down`/`down` when disconnected.
5. **A server is selected.** With multiple servers (or zero), `?server=`/`server_id` is required;
   without it entries are `available:false`, `reason:"server_required"`. With exactly one server
   it is selected automatically.

Then role and argument validation on POST:

- `403 forbidden`: effective role on the game is below the command's role. `viewer` can never run
  a command; `kick`, `message`, `end_round` need `moderator`; `close_room`, `drain`,
  `maintenance` need `operator`; custom commands use their declared `role`. Check `/api/v1/me`
  grants and `roles.toml`; grants are read at service start, so restart after editing roles.
- `400 invalid_arg` / `missing_arg` / `unknown_arg` / `unknown_target` / `unknown_room` /
  `unknown_player` / `invalid_target`: arguments are validated strictly against the declared
  schema (no unknown keys; strings in characters; enums exact; ints must be integers; target must
  exist — room in hub, player in a hub room or known in `players`). `unknown_server` includes a
  server of another game.
- `429 too_many_pending`: 16 non-terminal commands already exist for that `(game, server)`; wait
  for results/unconfirmed or use the same `idempotency_key`.
- `400 invalid_body`: unknown top-level field (including ban-like fields); `token` is accepted and
  ignored. `reason` is optional in the body; `> 200?` see API doc (invalid_reason).

Results: `state` moves `pending` → `sent` → `succeeded`/`failed`/`rejected` or `unconfirmed`
(code `deadline_exceeded` or `new_instance`). `unconfirmed` is **not** failure: the game may have
acted; a late result can still replace it. If a handler returns `{"pending": true}` remember to
call `LiveOps.complete_command(command_id, result)` or the command becomes `rejected/expired` at
the deadline. A handler that raises/returns non-Dictionary yields `failed`/`invalid_return`.

Server, room and player commands are available from the Live and Players screens in the web UI
(actions you cannot use are hidden or disabled with a reason), or from the HTTP API. See
[quickstart.md](../quickstart.md#commands-web-ui-and-api) for the `curl` flow.

## 4. "No scores / Scores screen empty"

Check, in order:

1. **Manifest capability `scores`** (not only `matches`). Without it `/scores` returns
   `404 not_found`; the `scores` screen is not in `/nav`. `scores` requires `activities` to
   describe each activity (`id`, `rules_version`, `score_direction`, `stats`). The addon does not
   require `matches`: persistent-world games can call `record_scores({}, {...})` with no rounds.
2. **`rules_version` matches the manifest exactly.** `record_scores` drops with local no-op
   `scores.rules_version_mismatch` if the activity is declared with a different version; an
   undeclared activity id when `activities` is non-empty drops with `scores.undeclared_activity`.
   A valid event with a version not in the manifest won't match the declared series.
3. **Was `record_scores` called at all?** It must be called with
   `{"activity": "...", "rules_version": "...", "results": [...]}` and 1–64 result entries each
   with an opaque `player_ref`. Check `status().noops` for `scores.*` and `status().queued`.
   Server-side rejections appear in `batch_ack.rejects` (the addon exposes counts via the hub and
   `/servers`; there is no reject log in the UI — the service log records errors, not every
   reject).
4. **Stats without scores**: a result may omit `score` (player had no valid score). It still
   contributes to stats and participation, but `score` is `null` if no result in the series has a
   score; `n` counts only rows with a score. If you expected a score, make sure the field is
   present and finite.
5. **Range and source**: `range` defaults to `30d`. Ranges up to `raw_days` (default 90 days) use
   raw `round_players` (exact quantiles, `source:"raw"`); longer ranges use `agg_hist` histogram
   quantiles (`source:"aggregate"`). Aggregation runs on a worker tick (every 60 s) and on-demand
   for recent data; right after the game exits a bucket may not be written yet — wait a few
   seconds and retry. Use `range=7d` while testing. `low_sample` is true when `n < 100` (the
   screen still shows the series, flagged as a small sample).
6. **Filters**: `activity`, `rules_version`/`rules`, `server`, `release`, `range`, `player`,
   `per_player`/`players=1`, `metric`. `metric=score` hides stats; `metric=stat:<key>` hides
   score. Unknown activity/version yields `series: []`. `players` (per-player rows) is present only
   with `per_player=1`/`players=1` or `player=<ref>`; for `seat` identity per-player figures are
   raw-only and long ranges are clamped to raw retention.
7. **Wrong `game_id`/DB**: querying the dev database while the service runs on another config, or
   another game id. Compare `/nav` capabilities and `/servers` `manifest_capabilities` with the
   manifest file.

Related: Participation empty → needs `participation` (and `matches` + `players`), a
`player_round()` call per player per round with `activity`, `match_id`, `round` in context. The
addon does not infer participation from scores. Matches empty → needs `matches` plus
`start_match`/`end_match` (or `start_round`/`finish_round` with match context); rows persist after
the game exits.

## 5. "A report/page is empty" (Overview, Crashes, Explore, Players, Engagement, Live)

| Page | First checks |
|---|---|
| **Overview** | Server connected/declared (§1). `release` is the most recent run (empty before any `hello`). `metrics` lists gauges from history/hub; declare metrics and call `LiveOps.gauge`. `series` is the hourly error-occurrence series for 24 h, zero-filled — flat zero is normal with no errors. `host` zero/`ok:false` if `/proc` or `statfs` read failed. |
| **Crashes** | Error capture requires Godot 4.5+ (`OS.add_logger`/`Logger`) and `capture_errors` not false. Server errors are logger/logged errors, not arbitrary warnings. Client errors need `install_client` with diagnostics consent effective. In release builds set `debug/settings/gdscript/always_track_call_stacks=true` or stacks are missing. |
| **Explore** | Only declared events are accepted: `custom_events` capability, `events` in manifest, and `event()` called with declared props; or core events from module helpers. POST requires CSRF + same-origin `Origin` (dev accepts `http://127.0.0.1:8787` when Host matches). Filters must name declared props; unknown prop/event/op → 400 `invalid_request`. Empty buckets are normal if no matching events in `range` (default `7d`). Only the current manifest's events are queryable. |
| **Live rooms** | Requires `rooms` capability + manifest and `set_room` calls with only declared `room_fields` and player fields. Rooms are in-memory in the Hub: restarting the service clears them, and there are none while the game is stopped. Invalid snapshots are dropped at the addon (`noops["rooms.undeclared_room_field"]` etc.) — check `status().noops`. |
| **Players** | Requires `players` capability. Rows come from `player_joined`/`player_departed` and projected events; `score_summary` needs scores. `range` defaults to `30d` and filters on `last_seen`. For `seat` identity rows are per server and never joined across servers. Unknown detail ref (no player/rounds/departures) → 404. |
| **Engagement** | Requires `players` capability. Funnel uses `client.funnel` steps from `funnel_step` events when any exist; otherwise the core match funnel (`match.started`, `player.joined`, `round.started`, `round.finished`, `match.ended`). With no matches/rounds, only departures/activity from `player_departed`/`player.round` show. `range` defaults to `7d`. Long ranges (> 90 d) switch to aggregate (`source:"mixed"`). |
| **Matches** | Requires `matches`; raw rows only, newest first, max 200. `ended_at` is null while not ended. `range` filters start time (default `7d`). |
| **Audit** | Requires `operator`/`owner` on the game (or wildcard owner for the global listing). It records CLI `manifest.add`, admin actions, command requests/results, ops actions, denied requests. It does not record game telemetry. |
| **All Games** (no game selected) | Lists games with a grant for the user. A game with no grant is invisible; `/api/v1/nav` only returns granted games. |

## 6. Dashboard returns 401/403 (or "unauthorized" in the UI)

The admin listener enforces, on every `/api/v1` request (except `/healthz`):

1. **Loopback peer** — non-loopback peer → `403 forbidden`. In production nftables also blocks
   non-root local processes from reaching `127.0.0.1:8787`; Tailscale Serve (uid 0) is the only
   intended client. A reverse proxy that changes the peer address or does not run as root will
   fail. The guard is loaded by `peekaboo-firewall.service`; if the service will not start,
   check `systemctl status peekaboo-firewall.service` and
   `journalctl -u peekaboo-firewall.service` (fix with
   `sudo systemctl restart peekaboo-firewall.service`; `start` is a no-op while active). Never
   enable `nftables.service` to persist the guard.
2. **No `Tailscale-Funnel-Request` header** → any value → `403 forbidden`. Never enable Funnel.
3. **`Tailscale-User-Login: <login>` present** → missing/empty → `401 unauthorized`.
   - In production, Tailscale Serve adds this only for **user-owned devices**. Tagged devices
     have no user identity; a browser on a tagged machine (or a tagged CI host) gets 401. Use a
     user-owned laptop/phone. The VPS node itself may be tagged.
   - In dev, nothing injects the header: pass it yourself with curl, or use a browser
     extension/proxy that adds it. `make dev` alone has no grants either — start with
     `--dev-auth dev:owner` or `[dev] grants`.
4. **`Host` allowed** — production requires `Host` equal to `tailscale_host` (exact host:port,
   no scheme/path). Wrong or missing → `403 forbidden`. In dev, any loopback host is allowed.
   If you change `tailscale_host` or Tailscale Serve's port, update `peekaboo.toml` and restart.
5. **Mutations need CSRF + Origin** — POST/PUT/PATCH/DELETE without `Origin` equal to the
   expected origin (production `<scheme>://<tailscale_host>`, where `<scheme>` is `https` by
   default or `http` when `tailscale_protocol = "http"`; dev `http://<request Host>` or
   `https://<request Host>`) → `403 forbidden` (reason `origin`); missing/mismatched
   `X-Peekaboo-CSRF` (compare with `csrf` from `GET /api/v1/me`) → `403 forbidden` (reason
   `token`). Cookies are not accepted as authentication; the `pb_session` cookie set by `/me`
   is not an auth mechanism. Fetch a fresh token from `/me` per login.
6. **Game visibility/roles** — unknown game or no grant on that game both return `404 not_found`
   (existence is not revealed). A known granted game with an insufficient role returns
   `403 forbidden` (e.g. `viewer` trying to run a command or view `audit`; `moderator` trying
   `close_room`/`drain`/`maintenance` or operations). `/api/v1/audit` without `game_id` needs a
   wildcard `owner` grant (`game:"*"`), which is only valid for `owner`.
7. **Dev grants syntax** — `--dev-auth login:role` grants owner on `*`; `--dev-auth
   login:role@game` grants a role on one game. `--dev-auth` and `[dev].grants` require dev mode;
   specifying them without `--dev`/`dev = true` exits with an error. For local development,
   `--dev-login <login>` (with `--dev-auth` for the role) supplies the login for header-less
   loopback requests; it is refused without dev mode. Roles from `roles.toml` are
   loaded once at startup — restart after editing. Default is deny.

Useful checks:

```sh
H='vps.example.ts.net:8443'   # or 127.0.0.1:8787 in dev
curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8787/healthz                 # 200
curl -sS -o /dev/null -w '%{http_code}\n' -H "Host: $H" http://127.0.0.1:8787/api/v1/me # 401 without login
curl -sS -o /dev/null -w '%{http_code}\n' -H "Host: $H" -H 'Tailscale-User-Login: dev' \
  http://127.0.0.1:8787/api/v1/me                                                       # 200 if granted (else 404/403 later)
curl -sS -o /dev/null -w '%{http_code}\n' -H "Host: $H" -H 'Tailscale-User-Login: dev' \
  -H 'Tailscale-Funnel-Request: 1' http://127.0.0.1:8787/api/v1/me                      # 403
```

Denied attempts are written to the audit log with action `auth.authenticate`, `csrf.origin` or
`csrf.token` (actor may be empty) when the DB is reachable; `journalctl -u peekaboo.service` and
`/api/v1/audit` show them. If `tailscaled` is not uid 0, Serve traffic will not pass the nftables
guard or the loopback check — fix that before trusting identity headers (see deployment §3).

## 7. "Helper unavailable" / Operations actions fail

Operations need a dedicated server **and** a root-owned adapter TOML, and the `peekaboo` service
must reach the `peekaboo-ctl` socket.

- `GET /api/v1/games/{g}/ops` returns `200` with `helper_available:false` when the socket is
  unreachable; action and preview requests return `503 helper_unavailable` and no job is created.
- Check the socket: default `/run/peekaboo-ctl/control.sock`, override with
  `peekaboo serve --helper-socket PATH` (empty string disables the helper entirely). Check
  `systemctl status peekaboo-ctl.socket` and `journalctl -u 'peekaboo-ctl@main.service'`.
- Socket activation: `peekaboo-ctl serve` uses fd 3 when `LISTEN_FDS=1` matches `LISTEN_PID`;
  otherwise it listens on `--socket PATH`, removing a stale socket and applying mode `0660`.
  The directory `/run/peekaboo-ctl` is `root:peekaboo`.
- Peer uid: the helper checks `SO_PEERCRED` and only accepts the configured client uid (the
  `peekaboo` user, or `--allow-uid` repeats for tests/dev). Any other uid → `{"ok":false,
  "error":"forbidden"}` in the helper log.
- `409 adapter_not_registered`: no `<adapters-dir>/<game>.<server>.toml` (default adapters dir
  `/etc/peekaboo/adapters.d`). Register with `sudo peekaboo-ctl adapter add FILE`; the file name
  must be `<game_id>.<server_id>.toml` and the contents must match.
- `409 adapter_untrusted`: the adapter file exists but failed the trust check. The message names
  the path, owner uid and mode: it must be a regular file (not a symlink), owned by root (or by
  the effective uid when not running as root), and not group/other writable. Fix ownership or
  mode and retry; the helper answers `adapter_untrusted` for the same reason.
- `409 adapter_invalid`: the adapter file exists and is trusted but failed validation or TOML
  parsing; the message includes the reason. The helper answers `adapter_invalid` for the same
  reason. `peekaboo-ctl adapter test GAME SERVER` validates the file and runs only its probe.
- `409 not_dedicated`: the server row was created with `--kind client`. Only dedicated servers
  are eligible for ops (client rows have no liveness/ops).
- Adapter validation failures: must be a regular file (not symlink), owned by root (or by the
  effective uid when not running as root), not group/other writable, at most 256 KiB; `argv`
  non-empty with an absolute existing non-world-writable executable as `argv[0]`; no shell;
  absolute paths without `..`; `hold_file` and `native_lock` together or neither; durations like
  `45s`, `2m`. `peekaboo-ctl adapter test GAME SERVER` runs only the probe and prints parsed
  probe JSON.
- Action failures: `409 preconditions_failed` with `blockers` (`unsupported`,
  `hold_unsupported`, `hold_not_set`, `probe_required`, `pending`, `not_drained`,
  `force_not_allowed`, `probe_failed`) — read the blocker: e.g. `hold_not_set` means set the hold
  first; `probe_required` means the adapter has no probe but the action needs pending/drained
  checks (fails closed); `not_drained` means the game has not reported drained via the probe.
  `504 helper_timeout` / `200 ok:false` with `error: timeout|exec_failed|probe_failed|hold_failed`
  means the helper ran and failed; the job is recorded failed.
- `429 rate_limited`: more than 3 `restart` actions in 5 minutes per `(game, server)` (in memory;
  the limit also exists in the service for restarts). `429 too_many_pending` does not apply here.
- High-risk actions require `confirm_phrase` exactly equal to the upper-case action name
  (`RESTART`, `ROLLBACK`, `APPLY_PENDING`, `DISCARD_PENDING`, `HOLD_CLEAR` for `force:true`);
  mutating actions require a non-empty `reason` ≤ 200 chars.
- The helper runs with `ProtectSystem=strict`, `ProtectHome=yes`, a fixed env and locked working
  directory; `peekaboo-ctl adapter add` and `adapter remove` refresh the unit drop-in so
  `writable_paths`/`hold_file`/`native_lock` are granted without re-running the installer. If the
  refresh warns that the helper was busy, run `systemctl restart peekaboo-ctl@main.service` when
  no action is running. Docker-hosted servers work via fixed `docker` argv; adapter files are
  root-equivalent configuration.
- In the browser UI, `/nav` lists `operations` only for operator/owner on a game with a dedicated
  server that has an adapter file, even when that file fails to load so the screen can show the
  `adapter_untrusted` / `adapter_invalid` reason. Without an adapter file the screen is hidden.
  When only the helper socket is unavailable the Operations screen shows "Helper unavailable" and
  its actions are disabled.

## 8. Client telemetry returns 4xx/5xx (or records are missing)

The public ingest endpoint is `POST <ingest>/telemetry` (production: Caddy `POST /telemetry` on
`127.0.0.1:8789`). Responses:

| Status | Body | Meaning / fix |
|---|---|---|
| 202 | `{"accepted":N}` | all records accepted (duplicates count accepted). |
| 200 | `{"accepted":N,"rejected":[{"index":i,"code":"…"}]}` | batch accepted partially; per-record codes: `too_large`, `invalid`, `bad_type`, `bad_record_id`, `bad_time`, `game_mismatch`, `bad_server_id`, `bad_app_run_id`, `bad_install_id`, `unknown_type`, `missing_field`, `reserved_key`, and for feedback `undeclared_form`, `undeclared_question`, `out_of_range`, `string_too_long`, `no_answers`, `bad_prompt_id`, `feedback_limited` (see §11). Fix the record; the client drops accepted/rejected batches and keeps going. Undeclared screens/funnel/events/events props are rejected (`game_mismatch`/`unknown_type`-style record errors or dropped client-side before queueing: `screen()` on an undeclared screen simply returns without queueing — check `client.screens`, `client.funnel`, `events`, `client.events`). |
| 400 | `invalid_json`, `invalid_body`, `invalid_request`, `unsupported_schema`, `invalid_game_id`, `unknown_game`, `too_many_records` | Malformed body, unknown top-level field, wrong schema version, unknown game (register + manifest first), > 40 records or > 32 KiB. Caddy caps body at 32768 too. |
| 405 | `method_not_allowed` | Only `POST`/`OPTIONS` (Caddy also returns 405 for others). |
| 413 | `too_large` | Whole body > 32768 bytes. The client splits the batch once; a still-oversize record is dropped and counted. If you call ingest manually, respect ≤ 40 records / ≤ 32 KiB. |
| 415 | `unsupported_media_type` | Missing/incorrect `Content-Type: application/json`. |
| 429 | `rate_limited` with `Retry-After` | Per-IP and per-`install_id` token buckets (in memory). Client keeps the batch and waits `Retry-After`. |
| 503 | `busy` | Ingest concurrency cap busy; client keeps and retries with backoff (2 s → 15 min ±20%). |
| 400 | `too_large` record | Oversize single record: client trims breadcrumbs then stack frames, then drops and counts. |

Cross-origin Web builds: same-origin needs nothing. A Web build hosted on another origin must
list that exact origin in `[games.<game_id>] web_origins = ["https://game.example"]` in the
service config (restart required) **and** the browser must be allowed by CORS. `OPTIONS
/telemetry` answers `204` with `Access-Control-Allow-Origin` only for a listed exact origin;
otherwise no CORS headers (browser reports a CORS error; direct request gets 403 for preflight).
`Access-Control-Allow-Headers: Content-Type`, `Allow-Methods: POST`, `Vary: Origin`. No wildcard.
No IP/User-Agent is stored by Peekaboo; Caddy skips access logging on the telemetry site and only
sets `X-Peekaboo-Client-IP` for the in-memory rate limiter.

Client queue behaviour worth knowing when data is missing:

- Nothing is sent while consent for that class is off; disabling a class purges its queued
  records. Analytics requires `client.consent.analytics` in the manifest *and* effective consent
  (stored choice, else manifest default; `opt_out` = on until refused, `opt_in` = off until
  accepted). Diagnostics defaults to `opt_out`.
- Queue lives at `user://peekaboo/<game_id>/queue.json`, ≤ 200 records and ≤ 256 KiB, TTL 7
  days. Overflow drops oldest by priority: performance (`frame_rate`, `load_time`) → screen/
  funnel/custom analytics → connection events → other diagnostics; newest errors are kept.
  Deletion requests (`delete.pending`) are never dropped by caps.
- Records older than 7 days, or more than 5 minutes in the future, are rejected by the server
  time window (`bad_time`); a device with a badly wrong clock will lose data or be rejected.
- `install_client` configured requires a non-empty `endpoint` and a loaded manifest with
  `game_id`; otherwise `state == "unconfigured"` and nothing is queued or written. `endpoint`
  has no env fallback — pass it explicitly.
- A `use-after-forget`: `forget_this_device()` clears queue/breadcrumbs, rotates `install_id`,
  and sends delete with its own retry. If deletion was accepted earlier, the next batch's
  `install_id` is new so old data is not re-associated.
- Client records for an unprovisioned `server_id` are stored under `server_id="client"` and an
  auto-created `client` server row; naming a provisioned server with `set_server_id()` keeps the
  real id. `client`-kind servers never get liveness alerts.
- Web clean-exit/unclean-exit needs `addons/peekaboo/web/peekaboo-web.js` shipped as a separate
  script (CSP forbids inline) and `window.PeekabooWeb.configure({...})`; pass `enabled:false` (or
  `PeekabooWebConfig`) when the player turned diagnostics off. Without the script, Web runs show
  up as unclean exits on next load.
- `POST /telemetry` for deletion is `{"schema":1,"op":"delete_install","game_id","install_id"}` →
  202 idempotent.

## 9. "Old addon" / unsupported protocol / upgrade mismatches

- **Unsupported protocol**: the WebSocket handshake must request subprotocol `peekaboo.v1`. A
  wrong/missing subprotocol is closed with `unsupported_protocol` (handshake failure, close 4400).
  The auth transcript string is `peekaboo-auth-v1`; mismatched HMAC proof → close 4401.
- **Old addon**: older addons remain compatible where fields are additive: they may omit
  `hello.handlers` (treated as no handlers → no commands offered), omit optional manifest fields,
  or not know newer capabilities (the service intersects capabilities; unknown capabilities are
  ignored). Older manifests that reuse an activity `rules_version` with a changed definition are
  rejected at `declarations` — see §2.
- **Old service with new addon**: the addon offers all wire capabilities it supports; the service
  answers with the intersection. Capabilities the old service does not offer become counted
  no-ops on the addon (`status().noops`), not errors. New optional messages (e.g. `handlers`) are
  ignored by old services ("unknown non-fatal types are ignored"), so commands may not be offered
  until the service is upgraded.
- **`database is newer` / startup failure after downgrade**: migrations have no down migrations
  and an older binary refuses a newer `user_version`. Restore the pre-upgrade snapshot or run the
  newer binary. See [upgrade.md](upgrade.md).
- **Service restarts drop live state**: the Hub is in-memory; rooms/health vanish until servers
  reconnect (the addon reconnects with backoff 1–30 s). Stored data is unaffected.
  Known gap: after a Peekaboo restart, a server that never reconnects stays `unknown`, so
  `server_down` never fires for it and an open alert resolves. Check the game server's own logs
  and reconnect it; do not rely on `server_down` for a server that disappeared during a restart.
- **A host systemd game's crash detection breaks inside Docker**: if `/proc` is mounted with
  `hidepid=2`, a Dockerized Peekaboo cannot see host PIDs. See
  [docker.md](docker.md#11-troubleshooting).

## 10. Logs, diagnostics and quick checks

```sh
# Service logs (JSON lines to stderr) and listeners
journalctl -u peekaboo.service -n 100 --no-pager
ss -ltnp | grep -E '8787|8788|8789'

# Helper and Caddy
journalctl -u 'peekaboo-ctl@main.service' -n 100 --no-pager
journalctl -u caddy -n 100 --no-pager

# Health, servers, catalog
curl -sS http://127.0.0.1:8787/healthz
sudo -u peekaboo /opt/peekaboo/bin/peekaboo list-servers --config /etc/peekaboo/peekaboo.toml

# Doctor on a game project
bin/peekaboo doctor --project path/to/game --key key.json --service-url http://127.0.0.1:8787

# Game-side (in GDScript)
print(LiveOps.status())   # configured, state, last_error, noops, queued, dropped, capabilities, handlers

# nftables guard / Tailscale
sudo nft list table inet peekaboo
systemctl status peekaboo-firewall.service
tailscale serve status
```

What the service logs: startup config/listeners, manifest `manifest.changed` and `manifest.add`
in the audit table, errors from listeners/aggregation/store, denied admin auth/CSRF in audit.
Per-event batch rejects are returned in `batch_ack.rejects` and not logged individually. The
helper writes `peekaboo-audit {json}` lines to stderr for every action and refusal. Peekaboo never
logs client IPs; comment/answer text is never logged or audited; do not enable Caddy access logs on
the telemetry site (the installed fragment sets `log_skip`).

## 11. Player feedback problems

- **`undeclared_form`**: the form id/version is not in the registered form registry for that game.
  Register/ship the manifest with the `feedback` capability and form (`peekaboo manifest add` or the
  server's `declarations`) before shipping the game build; check `GET
  /api/v1/games/{g}/feedback/forms`. Old client builds validate against the registry, so keep the
  old version registered (removing it from the manifest does not unregister it); a version that was
  never registered is rejected. The form must have been added with a `version`; edits require a new
  version.
- **Form version conflict**: the manifest reuses an existing `(form id, version)` with a different
  definition (any change, including label/wording). Over the agent WebSocket this returns
  `invalid_declaration` with ref `/feedback`; `peekaboo manifest add` prints an error and exits 1.
  Nothing is partially registered. Bump `version` and update the game's `feedback()` calls (the
  addon picks the highest version in the manifest); results for different versions are never merged.
- **Missing response rate**: the summary shows a dash for the prompt rate when `kpis.prompts` is 0
  ("The game doesn't report when it shows this form"). The game must call `LiveOps.feedback_shown()`
  before showing the form. `prompts_answered` counts responses whose `prompt_id` matches a shown
  prompt, so pass the returned id to `LiveOps.feedback(..., {"prompt_id": id, ...})`. On a client
  `feedback_shown` is analytics-gated and returns `""` when analytics consent is off or the manifest
  lacks `client.consent.analytics` (submissions still arrive); on a server it needs the negotiated
  `feedback` capability, a ready connection, and the form declared in the manifest. `feedback.shown`
  is not stored when the `events` wire capability is not negotiated.
- **`feedback_limited`**: a `feedback.submitted` HTTP-ingest record was rejected by the per-install
  limiter (burst 20, 1 token per minute; a retried record also consumes a token). It is per record in
  the `200 {accepted, rejected[{index, code}]}` body and the client drops the batch (counting a
  drop). Wait before resending. This limiter only bounds honest clients: anonymous forms use a fresh
  record id/install id, so the per-IP limit is the real bound. Check `status().dropped` for
  `rejected` counts and the server's ingest logs.
