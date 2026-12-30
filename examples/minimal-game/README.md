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

Equivalently, set `PEEKABOO_URL`, `PEEKABOO_GAME_ID`, `PEEKABOO_SERVER_ID`
and `PEEKABOO_AUTH_KEY_FILE` in the environment.

Open the admin UI at `http://127.0.0.1:8787` with a dev identity (for example a
browser extension that sends `Tailscale-User-Login: dev`, or use the API with
`-H "Tailscale-User-Login: dev"`).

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
