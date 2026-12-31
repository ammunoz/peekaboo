# Minimal Game (Peekaboo example)

A tiny Godot 4 headless "dedicated server" for a small co-op game, used as
both the quickstart project and the permanent conformance fixture for
Peekaboo.

What it does:

- Creates one room (`r_demo_<hex>`) and joins bot players `pr_bot1..N`.
- Plays a number of matches, each with several rounds of the declared `gather`
  activity: bots gather gems until time runs out; the score is gems gathered;
  `full_bag` is set when a bot gathers at least one bag's worth; a tie for the
  lead adds a short extra period and sets the `overtime` flag.
- Publishes room state (`phase`, `round`, `connected`, `players[]` with
  `seat`/`score`) at transitions and every ~2 seconds.
- Reports `match.started`/`match.ended`, `round.started`/`round.finished`,
  `scores.recorded`, `player.round` (status classified by the addon's generic
  participation classifier), `player.joined`/`player.departed`, and occasional
  `game.powerup` custom events.
- Just before each completed match ends, every connected bot records
  `feedback.shown` and `feedback.submitted` for the manifest's `post_match`
  form, including the room, match, last round and its `player_ref`.
- Registers handlers for the standard commands (`kick`, `message`,
  `close_room`, `end_round`, `drain`, `maintenance`) and the manifest's custom
  `set_next` command.
- Shuts down cleanly: departs players with `left`, clears the room, flushes
  telemetry and calls `LiveOps.shutdown()`.

No autoload is needed; `main.gd` preloads the addon and calls
`LiveOps.install_server()` itself. The addon must be present at
`res://addons/peekaboo`; sync it from the repo root with:

```sh
make example-sync
```

## Run without a service (inert demo)

No Peekaboo service is needed. Every `LiveOps` call is inert and the
simulation just runs its short demo and exits:

```sh
godot --headless --path examples/minimal-game -- --demo
```

`--demo` implies `--fast` and, unless `--rounds` is given, one match. A round
is shortened to 1.5 s in fast mode (15 s otherwise).

## Run against a local Peekaboo service

From the repo root, a complete local loop:

```sh
make build
# 1. Create a game, register the manifest and add a dedicated server key.
bin/peekaboo game add --id minimal-game --name "Minimal Game" --config scripts/dev.toml
bin/peekaboo manifest add --game minimal-game examples/minimal-game/peekaboo.json --config scripts/dev.toml
bin/peekaboo server add --game minimal-game --id dev --kind dedicated \
  --key-out /tmp/peekaboo-dev/minimal-game-key.json --config scripts/dev.toml
# 2. Start the service in dev mode (ports 8787 admin / 8788 agent / 8789 ingest).
bin/peekaboo serve --dev --dev-auth dev:owner --config scripts/dev.toml &
# 3. Run the example against the agent socket.
make example-sync
godot --headless --path examples/minimal-game --import
godot --headless --path examples/minimal-game -- \
  --liveops-url ws://127.0.0.1:8788/v1/server \
  --liveops-game-id minimal-game --liveops-server-id dev \
  --liveops-key-file /tmp/peekaboo-dev/minimal-game-key.json \
  --bots 4 --rounds 3 --fast
```

Options accepted after `--`:

| Option | Meaning | Default |
|---|---|---|
| `--demo` | Do not connect; run inert | off |
| `--fast` | 1.5 s rounds instead of 15 s | off |
| `--bots N` | Number of bot players | 4 |
| `--rounds N` | Number of matches | 2 (1 in demo) |
| `--rounds-per-match N` | Rounds in each match | 2 |
| `--liveops-url URL` | Agent WebSocket URL | addon default or env |
| `--liveops-game-id ID` | Game id | env `PEEKABOO_GAME_ID` |
| `--liveops-server-id ID` | Server id | env `PEEKABOO_SERVER_ID` |
| `--liveops-key-file PATH` | Auth key JSON file | env `PEEKABOO_AUTH_KEY_FILE` |
| `--serve` | Long-running server mode (see below) | off |
| `--port N` | WebSocket listener port in server mode; `0` disables it | 9080 |
| `--status-file PATH` | Release status JSON file (server mode) | none |
| `--drain-file PATH` | Drain signal file (server mode) | none |
| `--stop-file PATH` | Stop signal file (server mode) | none |
| `--match-seconds N` | Match length in seconds in server mode | 60 |
| `--build-id ID` | Build id reported in status JSON and logs | `minimal-conformance` |
| `--connect URL` | Run as the view-only client against this status WebSocket | off |
| `--exit-after N` | Client exits after N seconds (for scripts and tests) | off |

Without `--serve` the game behaves as before: it runs a fixed number of matches
and exits, which is what `make conformance` and `make demo` use.

Equivalently, set `PEEKABOO_URL`, `PEEKABOO_GAME_ID`, `PEEKABOO_SERVER_ID`
and `PEEKABOO_AUTH_KEY_FILE` in the environment.

Open the admin UI at `http://127.0.0.1:8787` with a dev identity (for example a
browser extension that sends `Tailscale-User-Login: dev`, or use the API with
`-H "Tailscale-User-Login: dev"`).

## Server mode (`--serve`)

With `--serve` the game runs a long-lived dedicated server: it plays matches
back to back, never quits on its own, and listens on a WebSocket port for
clients. The listener (`--port`, default 9080, `0` disables it) accepts
connections and pushes the current status snapshot as JSON text; client
packets are discarded and clients send nothing. The example does not define a
gameplay input protocol. The listener binds all interfaces (`*`), caps active
clients and drops connections that do not complete the WebSocket handshake
within a few seconds; use `--port 0` or a firewall when it should not be
reachable.

Server mode writes a status file that the Peekaboo release tool reads
(`docs/reference/releases.md` and `contracts/game-status.schema.json`), at
every state change and at least once per second (atomically: temp file then
rename):

```json
{"schema":1,"active_matches":1,"draining":false,"version":"1.0.0","build_id":"build-42","phase":"in_match","match_seconds":60.0,"match_id":"m_...","match_started_at_ms":1760000000000,"match_elapsed_ms":1000,"match_remaining_ms":59000,"updated_at_ms":1760000001000}
```

`phase` is `waiting`, `in_match`, `draining` or `stopping`. Extra keys beyond
`schema` and `active_matches` are optional for the release tool.

Signal files (the game does not create or delete them; the release tool or an
operator owns them):

- `--drain-file PATH`: while this file exists and is not older than 60 seconds,
  the game stops accepting new matches and finishes the current one in full:
  every round plays to its normal length, the match completes with normal
  telemetry, and no new match starts. While that last match finishes the status
  reports `draining: true` with `active_matches: 1`; afterwards it reports
  `draining: true` and `active_matches: 0` until the file is removed or becomes
  stale. This game's choice is to finish the current match; other games may
  pick another safe point. The release tool keeps the drain file present and
  refreshed during the match until it deploys. The `drain` command from the
  service ends the current round early instead.
- `--stop-file PATH`: when this file appears, the game departs its bots, clears
  the room, flushes telemetry, calls `LiveOps.shutdown()` and exits 0. This is
  the clean stop path for containers: Godot exits on `SIGTERM` without running
  script cleanup.

Example with a local Peekaboo service:

```sh
godot --headless --path examples/minimal-game -- \
  --serve --port 9080 \
  --liveops-url ws://127.0.0.1:8788/v1/server \
  --liveops-game-id minimal-game --liveops-server-id dev \
  --liveops-key-file /tmp/peekaboo-dev/minimal-game-key.json \
  --status-file /tmp/minimal-game/status.json \
  --drain-file /tmp/minimal-game/drain \
  --stop-file /tmp/minimal-game/stop \
  --match-seconds 60 --build-id build-42
```

Run the headless server-mode checks (fast, no service needed) with:

```sh
examples/minimal-game/tests/server-mode-test.sh
```

## View-only client and Web export

The Web export boots the same `main.tscn`/`main.gd`. On the Web the game runs
as a view-only client: it connects to the same origin's `/ws` (`wss` on an
https page), shows connection state, phase, time left and build id from the
status snapshots the server broadcasts, and never sends anything. If no
snapshot arrives within a few seconds on the first attempt, the page falls back
to the local demo. After a first snapshot it keeps reconnecting with backoff
(capped at 5 seconds). The server does not require client input.

On a desktop build, `--connect ws://host:port/ws` runs the same client against
an explicit URL and never falls back to the demo. `--exit-after N` makes the
client exit after N seconds. Client mode does not install the server LiveOps
and creates no bots. Run its headless checks with:

```sh
examples/minimal-game/tests/client-test.sh
```

## Export presets and release archive

`export_presets.cfg` provides two Godot 4.5+ presets:

- **Linux Server**: dedicated headless Linux server binary
  (`exports/server/minimal-game.x86_64` by default).
- **Web**: Web export (`exports/web/index.html` by default).

Both include `peekaboo.json` with the project. `release.sh` also copies
`addons/peekaboo/web/peekaboo-web.js` next to `index.html` for the addon's
Web support. Exported files go under `exports/`, which is ignored by Godot
and git.

`examples/minimal-game/release.sh` (run by `make example-release`) syncs the
addon, imports the project, exports both presets and packs a deterministic
release archive with `peekaboo-ctl release pack`:

```sh
make example-release
# or: examples/minimal-game/release.sh [--no-web]
# output: dist/example/minimal-game-example.tar (+ .sha256)
```

It needs Godot with export templates for its version installed (Editor >
Manage Export Templates) and `bin/peekaboo-ctl`; the script runs `make build`
when that binary is missing. If templates are missing, the script stops with a
clear error and does not write an archive. `--no-web` packs only the Linux
server export.

## Full local demo

The project's `--demo` flag only makes `LiveOps` calls inert and runs the simulation. For a full
local Peekaboo service with 30 days of seeded sample data, this project running against it with
bots, and a browser-ready dev login, run `make demo` from the repo root. It needs `godot` on `PATH`
for Live rooms and the running example; Ctrl-C stops and cleans up.

## Conformance

`make conformance` at the repo root starts the service with a temp database
and dev auth on private ports, syncs the addon, runs this project headless with
bots, sends a `message` command while it runs, and asserts on the admin API.
It is the permanent end-to-end fixture for the project.
