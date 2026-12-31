# Quickstart (under 15 minutes)

Get the Peekaboo service running locally, run the example game against it, see data on every
dashboard screen, then run the end-to-end conformance check and `doctor`.

Everything here uses loopback addresses and dev mode only. For a production VPS see
[guides/deployment.md](guides/deployment.md); for a Docker Compose deployment see
[guides/docker.md](guides/docker.md).

## 0. Prerequisites

| Tool | Version | Needed for |
|---|---|---|
| Godot | **4.5+** (tested; 4.2 best-effort, Godot 3 unsupported) | running the example game and the addon tests |
| Go | **1.27** (see `go.mod`) | building `peekaboo` and `peekaboo-ctl` from source |
| Node.js | **24** | rebuilding the embedded web UI during `make build` (only if `web/dist` must be rebuilt; `make build` always runs the web build) |
| `curl`, `jq` | any recent | API checks and `make conformance` |
| `make`, a POSIX shell | — | the commands below |

`make build` runs `npm ci`/`npm run build` in `web/` and then builds `bin/peekaboo` and
`bin/peekaboo-ctl`. If Go is not on `PATH`, the Makefile also looks in `$HOME/.local/go/bin`.

## 1. Build

```sh
make build
```

This produces `bin/peekaboo` and `bin/peekaboo-ctl`. Check:

```sh
bin/peekaboo help
```

Expected subcommands: `serve`, `game add`, `server add`, `manifest add`, `list-servers`,
`doctor`, `backup`, `restore` and `version`. Backups and restores are covered in
[guides/backups.md](guides/backups.md) and [guides/upgrade.md](guides/upgrade.md).

### Try the demo

For a quick look around without registering anything or installing a browser extension:

```sh
make demo
```

`make demo` starts a temporary local service on ports `8797` (admin), `8798` (agent) and `8799`
(ingest), with a fresh database seeded with ~30 days of sample data. Requests use the dev login
`demo` automatically (no `Tailscale-User-Login` header extension needed), so open
`http://127.0.0.1:8797/` in a browser. If `godot` is on `PATH`, the example game also runs and
restarts so Live rooms stay populated; without Godot, Live rooms will be empty. Press Ctrl-C to
stop and clean up all processes and the temporary directory. This uses `serve --dev-login`, which
is for local development only.

## 2. Register the example game

The example's manifest is `examples/minimal-game/peekaboo.json` (game id `minimal-game`).
Register the game, its manifest and one dedicated server key. The dev config is
`scripts/dev.toml` and points the database at `/tmp/peekaboo-dev/peekaboo-dev.db`.

```sh
bin/peekaboo game add --id minimal-game --name "Minimal Game" --config scripts/dev.toml
bin/peekaboo manifest add --game minimal-game examples/minimal-game/peekaboo.json --config scripts/dev.toml
bin/peekaboo server add --game minimal-game --id dev --kind dedicated \
  --key-out /tmp/peekaboo-dev/minimal-game-key.json --config scripts/dev.toml
```

Notes:

- `game add` takes `--id`, `--name` and optional `--config` / `--db`; it creates or renames.
- `manifest add` takes `--game`, a positional `FILE`, and optional `--config` / `--db`. It
  validates the manifest, refuses an incompatible change to an already-registered
  `(activity, rules_version)`, stores the manifest immutably by hash, makes it current, and marks
  other servers of the game as drifted.
- `server add` takes `--game`, `--id`, `--kind dedicated|client`, and optional `--if-missing` /
  `--key-out`. The key file is JSON `{"key_id":"k_…","secret":"…"}` written with mode `0600`;
  the same values are printed once to stdout. For the example, pass it with
  `--liveops-key-file`. Add `--if-missing` in a script you may re-run: an existing server of the
  same kind exits 0 without changing or printing its key. If the key file is lost, use
  `peekaboo server rotate-key --game minimal-game --id dev --key-out PATH` (see
  [reference/cli.md](reference/cli.md#peekaboo-server-rotate-key)).

You can also register after the service is running; the CLI opens the same SQLite database.
Either order works. Registering first is simplest.

## 3. Start the service in dev mode

`make dev` runs exactly:

```sh
./bin/peekaboo serve --dev --config scripts/dev.toml
```

`scripts/dev.toml` sets `dev = true`, loopback listeners on `8787` (admin), `8788` (agent) and
`8789` (ingest), the database path and retention. **It contains no role grants**, and roles
default to deny, so with plain `make dev` every `/api/v1` request is `401 unauthorized` until you
add a grant.

Give yourself a dev grant. `--dev-auth login:role` grants `owner` on `*`; `login:role@game`
grants a role on one game. Use either:

```sh
# Terminal A: build (already done) and run with a dev grant.
./bin/peekaboo serve --dev --dev-auth dev:owner --config scripts/dev.toml
```

or, if you prefer `make dev`, put grants in a local copy of the config (the scalar `dev = true`
and a `[dev]` table cannot both appear in one TOML document, so replace the scalar):

```toml
[dev]
grants = ["dev:owner"]
```

and run `make dev` against that file. Never copy `scripts/dev.toml` or dev grants to production.

In dev mode the admin listener must be loopback, the `Host` check accepts any loopback host, and
`Origin: http://<request Host>` or `https://<request Host>` is accepted for mutations. `GET
/healthz` is unauthenticated:

```sh
curl -fsS http://127.0.0.1:8787/healthz
# {"ok":true}
```

### How dashboard identity works in dev

Every `/api/v1` request must carry `Tailscale-User-Login: <login>` from a loopback peer. In
production Tailscale Serve injects that header. In dev there is **no login page and no cookie
login**: a normal browser does not send the header, so the embedded UI will show an
unauthorised state unless something adds `Tailscale-User-Login: dev` to its requests.

Practical options in dev:

1. **Browser**: use a browser extension or proxy that adds `Tailscale-User-Login: dev` (and, for
   mutations, sends same-origin `Origin`) to requests for `http://127.0.0.1:8787`, then open
   `http://127.0.0.1:8787`. The app reads `/api/v1/me` and uses the CSRF token it returns.
2. **curl**: pass the header yourself (below). This verifies the API and therefore everything the
   screens display.
3. **Dev login**: pass `serve --dev-login dev` alongside `--dev-auth dev:owner` to use `dev` for
   header-less loopback requests. This is a local development convenience; `--dev-auth` still
   supplies the role. See [reference/api-http.md](reference/api-http.md).

Do not expose the dev listener beyond loopback, and never enable Tailscale Funnel in production.

## 4. Run the example game

For your own game project, download `peekaboo-addon-<version>.zip` from the
[latest release](https://github.com/ammunoz/peekaboo/releases/latest) and extract it into the
project root next to `project.godot`; it creates `addons/peekaboo/` (or run
`scripts/fetch-addon.sh --channel latest --out /path/to/project`). Copying `addons/peekaboo/` from
a checkout is the contributor route; that is what `make example-sync` does for the example project
below. See [reference/addon.md](reference/addon.md).

Sync the addon into the example project and import it once so Godot registers `class_name LiveOps`:

```sh
make example-sync
godot --headless --path examples/minimal-game --import
```

Start the game against the agent socket (leave it running; it exits after the matches):

```sh
godot --headless --path examples/minimal-game -- \
  --liveops-url ws://127.0.0.1:8788/v1/server \
  --liveops-game-id minimal-game \
  --liveops-server-id dev \
  --liveops-key-file /tmp/peekaboo-dev/minimal-game-key.json \
  --bots 4 --rounds 3 --fast
```

`--fast` makes each round 1.5 s (15 s otherwise); `--bots` and `--rounds`/`--rounds-per-match`
control the simulation. Equivalently set `PEEKABOO_URL`, `PEEKABOO_GAME_ID`,
`PEEKABOO_SERVER_ID` and `PEEKABOO_AUTH_KEY_FILE`. Without a key/url or with `--demo`, every
`LiveOps` call is inert and the simulation just runs and exits.

While it runs the example creates one room (`r_demo_<hex>`), joins bot players
(`pr_bot1..N`), plays matches of the `gather` activity, reports scores, participation, custom
`game.powerup` events, publishes room state every ~2 s, registers the standard commands plus the
custom `set_next`, and on exit departs players, clears the room, flushes and shuts down.

## 5. Verify each screen (API and UI)

With the service running on `127.0.0.1:8787` and the example running (start it again if it
already exited: some endpoints are raw/aggregate and the scores/participation/matches data remains
after exit), use a shell helper:

```sh
B=http://127.0.0.1:8787
AUTH=(-H "Tailscale-User-Login: dev")
api() { curl -fsS "${AUTH[@]}" "$B/api/v1$1"; }
```

| Screen in UI | `/nav` id | Endpoint to check | What you should see |
|---|---|---|---|
| Overview | `overview` | `api /games/minimal-game/overview` | Server `dev` with `health:"ok"` (while running), release/build info, counts, host stats, `rooms.open` gauge once reported. Health values: `starting`, `ok`, `degraded`, `unresponsive`, `link_down`, `down`, `unknown`. |
| Crashes & errors | `crashes` | `api "/games/minimal-game/errors"` | Empty or existing error groups; the example has no server crash. Example `game.powerup` events are not errors. |
| Explore | `explore` | `POST /api/v1/games/minimal-game/explore` (see below) | Buckets for `game.powerup` (declared in the manifest). |
| Live rooms | `live` | `api /games/minimal-game/live` | While the example runs: `servers[].rooms[]` with `r_demo_…`, fields `phase`, `round`, `connected`, `players[]`. |
| Matches | `matches` | `api "/games/minimal-game/matches?range=7d"` | One row per match with `rounds` and `players`, `reason` (`completed`). |
| Scores | `scores` | `api "/games/minimal-game/scores?range=7d"` | A `gather` / `gather-1` series with `n >= 4`, `score` quantiles (`p01`, `p50`, `p99`, `min`, `max`) and the `full_bag` flag stat. |
| Participation | `participation` | `api "/games/minimal-game/participation?range=7d"` | `total >= 4` with counts/percentages for `active`, `partly_active`, `idle`, `no_chance`, `disconnected`, `not_reported`. |
| Players | `players` | `api "/games/minimal-game/players?range=7d"` | One row per `(server, player_ref)` with `rounds`, `active_ms`, `possible_ms`, `score_summary`; `departures` lives under `/departures`. |
| Engagement | `engagement` | `api "/games/minimal-game/engagement?range=7d"` | Funnel (match/round steps), departures over time, active time. |
| Audit log | `audit` | `api "/audit?game_id=minimal-game&limit=50"` | Entries include `manifest.add` (from the CLI) and later command/error actions. Requires `operator`/`owner` on the game. |

Concrete checks (run while the example is alive where noted):

```sh
api /me
api /nav

# Overview: wait until the server shows health ok while the example is running
api /games/minimal-game/overview

# Live rooms (only non-empty while the example runs)
api /games/minimal-game/live

# Scores / participation / matches remain queryable after the example exits
api "/games/minimal-game/scores?range=7d"
api "/games/minimal-game/participation?range=7d"
api "/games/minimal-game/matches?range=7d"
api "/games/minimal-game/players?range=7d"
api "/games/minimal-game/engagement?range=7d"
api "/games/minimal-game/errors"
api "/audit?game_id=minimal-game&limit=50"
```

What `/nav` should list for `minimal-game` with the dev owner grant: `overview`, `crashes`,
`explore`, `live`, `matches`, `scores`, `participation`, `players`, `engagement` and `audit`
(`operations` appears only for a dedicated server with a registered adapter, which the example
does not have). The UI renders only screens returned by `/nav`.

Explore is a `POST` and needs CSRF and same-origin checks. Fetch the token from `/me`:

```sh
CSRF="$(api /me | jq -r .csrf)"
curl -fsS -X POST "$B/api/v1/games/minimal-game/explore" \
  -H "Tailscale-User-Login: dev" \
  -H "Origin: http://127.0.0.1:8787" \
  -H "X-Peekaboo-CSRF: $CSRF" \
  -H "Content-Type: application/json" \
  --data '{"event":"game.powerup","measure":"count","split_by":"release","range":"7d","bucket":"day"}'
```

### Commands (web UI and API)

The example registers handlers for `kick`, `message`, `close_room`, `end_round`, `drain`,
`maintenance` and `set_next`; the manifest declares all six standard commands and `set_next`.
Commands are offered only when the server health is `ok`, the manifest declares the command and
the addon reports a handler. While the example runs:

```sh
api "/games/minimal-game/commands?server=dev"
```

Send a message command:

```sh
curl -fsS -X POST "$B/api/v1/games/minimal-game/commands" \
  -H "Tailscale-User-Login: dev" \
  -H "Origin: http://127.0.0.1:8787" \
  -H "X-Peekaboo-CSRF: $CSRF" \
  -H "Content-Type: application/json" \
  --data '{"server_id":"dev","name":"message","target":{},"args":{"text":"hello"},"idempotency_key":"quickstart-msg-1"}'
```

The response is `200 {"ok":true,"idempotent":false,"command":{...}}`; poll
`api /games/minimal-game/commands/<command_id>` until `state` is `succeeded` with
`result.code == "sent"`. `unconfirmed` means the server may or may not have acted. Full rules:
[guides/commands.md](guides/commands.md) and [reference/api-http.md](reference/api-http.md#commands).

## 6. Run the end-to-end conformance check

`make conformance` builds the binaries, starts `bin/peekaboo serve --dev --dev-auth conformance:owner`
on private ports `18787/18788/18789` with a temporary database and config, registers
`minimal-game`, syncs the addon, imports the example, runs it headless with 4 bots and 2 matches
in fast mode, sends a `message` command while it runs, and asserts on the admin HTTP API (server
health `ok`, live rooms present, scores with `n >= 4`, participation, matches, no crash group,
audit entries, command succeeded).

```sh
make conformance
```

Expected tail:

```text
conformance: N passed, 0 failed
conformance: PASS
```

It needs `godot`, `curl`, `jq` and Go. On failure it prints the tails of the example and service
logs from the temporary directory.

## 7. Run doctor on the example project

```sh
bin/peekaboo doctor --project examples/minimal-game \
  --key /tmp/peekaboo-dev/minimal-game-key.json \
  --service-url http://127.0.0.1:8787
```

`doctor` checks:

| Finding | Severity | Meaning |
|---|---|---|
| `PB001` | error | `peekaboo.json` is missing or unreadable. |
| `PB002` | error | Manifest invalid; the message includes the JSON pointer (also in `pointer` with `--json`). |
| `PB003` | error | `--key` file unreadable or not a valid key (`key_id` + 32-byte base64url secret). |
| `PB004` | error | `--service-url` `/healthz` unreachable or non-2xx. |
| `PB010` | warning | `reports` is non-empty; it is reserved and ignored in v1. |

Exit codes: `0` clean, `1` findings, `2` tool error (bad arguments, missing project directory).
`--json` prints `{"ok":bool,"project":"...","findings":[...]}`. Without `--key` /
`--service-url` only manifest checks run. Note doctor does **not** currently check service
handlers or key-to-service matching; verify a running server via `/api/v1/games/{g}/servers`
and `/commands`.

## 8. Next steps by integration level

Pick the smallest level that gives you what you need; each level is described in full in
[concepts/integration-levels.md](concepts/integration-levels.md).

- **Level 0 — core only** (health, errors/crashes, host/gauges, audit): extract the release zip
  into your game (or copy `addons/peekaboo/` from a checkout) alongside `peekaboo.json` with just
  the required fields,
  call `LiveOps.install_server({"manifest_path": "res://peekaboo.json", ...})` in `_ready()`,
  and optionally `LiveOps.gauge("rooms.open", n)`. Diagnostics error capture is automatic on
  Godot 4.5+.
- **Level 1 — metrics + events**: declare `metrics` and `events` in the manifest and call
  `LiveOps.gauge()` / `LiveOps.event("game.something", {...}, {...})`; Explore and the Overview
  gauges become useful. Add `custom_events` to `capabilities`.
- **Level 2 — rooms, players, commands**: add `rooms`/`players`/`commands`, declare
  `room_fields` / `player_fields` / `standard_commands` / custom `commands`, call
  `LiveOps.set_room`, `LiveOps.clear_room`, `LiveOps.player_joined`,
  `LiveOps.player_departed`, and `LiveOps.register_command(name, handler)`. Live and Players
  screens appear; commands become available when health is `ok`.
- **Level 3 — full stats + client telemetry**: add `matches`, `scores`, `participation` (and
  `activities`, `round_flags`), call `start_match`/`end_match`/`start_round`/`finish_round`/
  `record_scores`/`player_round`; for clients add a `client` section and call
  `LiveOps.install_client(...)` in the game client with screens, funnel steps, consent helpers
  and diagnostics. Scores, Participation, Matches, Engagement and Crashes screens fill in. See
  [reference/api-gdscript.md](reference/api-gdscript.md) and
  [guides/client-telemetry-and-privacy.md](guides/client-telemetry-and-privacy.md).

For a full integration walkthrough see
[guides/worked-example.md](guides/worked-example.md). For putting this on a VPS see
[guides/deployment.md](guides/deployment.md). If something does not work:
[guides/troubleshooting.md](guides/troubleshooting.md).
