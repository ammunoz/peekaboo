# Peekaboo documentation

Peekaboo is a self-hosted LiveOps dashboard and telemetry service for **any Godot game**.
It runs on the same Linux VPS as the game server, as an unprivileged service (`peekaboo`) plus a
small root helper (`peekaboo-ctl`) for restart/rollback/hold actions. Admins reach the dashboard
through Tailscale Serve; game servers talk to the agent WebSocket over loopback; players' clients
send telemetry through Caddy to the public ingest listener.

It shows health, live rooms, player statistics (scores, participation, departures), crashes and
custom events, and lets an operator act on a running server (kick, message, close room, end round,
drain, maintenance, game-declared commands, restart/rollback through adapters). Bans are not
supported; kick is the only player-removal command.

## The three layers

| Layer | Lives in | What it is |
|---|---|---|
| **Core** | `peekaboo` service + `addons/peekaboo` | Heartbeat, build identity, gauges, errors, crashes, runs, alerts, audit, Explore, and the transport/auth/queueing that carries everything else. Always there when a server is connected. |
| **Optional modules** | `addons/peekaboo/modules/` + service projectors + UI screens | `rooms`, `players`, `matches`, `scores`, `participation`, `custom_events`, plus `commands`. A game enables only what it declares; the dashboard shows only those screens. `scores` does not require `matches`; `participation` requires `matches` and `players`. |
| **Per-game adapter** | **the game's own repository** | `peekaboo.json` (manifest: vocabulary, activities, fields, events, commands, client consent/screens/funnel) and a small adapter script that calls `LiveOps` from the game's code. No game id, term or rule appears in Peekaboo's core, web UI or addon. |

One Peekaboo install serves many games and server processes; every record is scoped by
`(game_id, server_id)`.

A note on the manifest: it is declarative, not code. See
[concepts/extension-model.md](concepts/extension-model.md) for what is and is not extensible.

## Choose your path

| You are… | Start here | Then |
|---|---|---|
| **Integrator** adding Peekaboo to a Godot game | [quickstart.md](quickstart.md) | [concepts/integration-levels.md](concepts/integration-levels.md), [reference/manifest.md](reference/manifest.md), [reference/api-gdscript.md](reference/api-gdscript.md) |
| **Operator** running the service on a VPS | [guides/deployment.md](guides/deployment.md) | [guides/upgrade.md](guides/upgrade.md), [guides/troubleshooting.md](guides/troubleshooting.md), [reference/api-http.md](reference/api-http.md), [reference/helper.md](reference/helper.md) |
| **Module author** changing or extending Peekaboo itself | [concepts/extension-model.md](concepts/extension-model.md) | [reference/protocol-notes.md](reference/protocol-notes.md), [reference/api-gdscript.md](reference/api-gdscript.md), `contracts/` |

## Document map

### Getting started
- [quickstart.md](quickstart.md) — under 15 minutes from a fresh checkout to live data in the dashboard and `make conformance`.
- [concepts/integration-levels.md](concepts/integration-levels.md) — Level 0 core only through Level 3 full stats + client telemetry: what to declare, which calls to make, which screens appear, effort, what is still unavailable.

### Concepts
- [concepts/extension-model.md](concepts/extension-model.md) — ownership between core, modules and the per-game layer; manifest lifecycle, `rules_version` immutability, capability negotiation, deliberate limits.
- [concepts/integration-levels.md](concepts/integration-levels.md)

### Reference
- [reference/cli.md](reference/cli.md) — `peekaboo version --json` and `peekaboo manifest check`: exit codes, stdin input and JSON output.
- [reference/manifest.md](reference/manifest.md) — `peekaboo.json` fields and validation rules.
- [reference/addon.md](reference/addon.md) — installing the Godot addon from a release zip or the registry, version and commit reporting, supported Godot versions, license and changelog.
- [reference/api-gdscript.md](reference/api-gdscript.md) — every public `LiveOps` method (server and client), install options, env vars, `status()` keys, signals, thread rules, inert behaviour, Godot version support, C# status.
- [reference/api-http.md](reference/api-http.md) — admin API (`/api/v1`), auth, roles, screens, module endpoints, commands, operations, errors, audit, SSE.
- [reference/helper.md](reference/helper.md) — root helper `peekaboo-ctl`, adapter add/remove and writable-path refresh, adapter TOML, probe JSON, hold contract, helper socket protocol.
- [reference/releases.md](reference/releases.md) — deploying a game release with `peekaboo-ctl release`: config, archives, commands, exit codes, systemd units, trigger and adapter.
- [reference/protocol-notes.md](reference/protocol-notes.md) — additive notes on the game-agent protocol and command delivery.
- [reference/alerts-releases.md](reference/alerts-releases.md) — alert rules and evaluator, alert webhook, release comparison, backup operations reference.

### Guides
- [guides/commands.md](guides/commands.md) — registering command handlers, standard commands, roles, retries, `unconfirmed`.
- [guides/client-telemetry-and-privacy.md](guides/client-telemetry-and-privacy.md) — client diagnostics and analytics, consent modes, queue limits, forget-this-device, CORS/Web.
- [guides/deployment.md](guides/deployment.md) — native VPS install (systemd, Tailscale Serve, nftables, Caddy), roles, adapters, clean game-server stops, backups, resource budget.
- [guides/docker.md](guides/docker.md) — Docker Compose deployment for Peekaboo and/or game servers: settings, game registration, telemetry, backups, upgrades, security and troubleshooting.
- [guides/docker-host.md](guides/docker-host.md) — Docker-host tools without the native service: unattended installer, shared Docker network, game `/run` folders, updater and host-tools updates.
- [guides/host-a-game.md](guides/host-a-game.md) — host one game server in Docker from `deploy/host-template/`: runtime image pinned by digest, telemetry Caddy, clean stops and reboots, SSH release gate for CI, releases, updates, backups and removal.
- [guides/backups.md](guides/backups.md) — `peekaboo backup`, `backup verify`, `restore`, the daily systemd timer, what is and is not backed up, off-box copies and the restore drill.
- [guides/troubleshooting.md](guides/troubleshooting.md) — symptom → check playbook for the service, the addon, the dashboard and telemetry.
- [guides/upgrade.md](guides/upgrade.md) — compatibility windows, upgrade order, snapshots, rolling manifest changes, rollback limits.
- [guides/worked-example.md](guides/worked-example.md) — a step-by-step integration of a team arena game, from first connection to operations.

## Scope: what is in v1 and what is deferred

**In v1:** the core service and addon; optional modules `rooms`, `players`, `matches`, `scores`,
`participation`, `custom_events`; commands (standard + game-declared); the root helper and
operations adapters; client telemetry (diagnostics opt-out, analytics opt-in or opt-out decided by
each game); the dashboard screens built for these (Overview, Crashes, Explore, Live, Matches,
Scores, Participation, Players, Engagement, Operations, Alerts, Releases, Audit, All Games);
deployment artifacts.

**Deferred from v1** (say so plainly):

- **Custom declarative reports** — the manifest accepts a `reports` array but validates it only as
  an array and ignores it (doctor warns `PB010`).
- **Saved views** — not implemented.
- **CSV export** — not implemented.
- **Free-form query builder** — not implemented; Explore is a closed, parameterised grammar.
- **Notification integrations beyond one webhook** — the optional server-wide alert webhook
  (config only, see [reference/alerts-releases.md](reference/alerts-releases.md)) can target your
  own endpoint or an ntfy URL; there are no per-game notification settings or dashboard editors.
- **Consoles** — no console management.
- **Player-hosted live control** — client telemetry only for single-player/player-hosted games.
- **Per-game ingest tokens** — ingest identifies games by `game_id`; no per-game tokens.
- **Bans** — not supported anywhere; `kick` only.

- **C# wrapper** — not shipped. Call the `/root/LiveOps` node dynamically from C# if needed
  (see [reference/api-gdscript.md](reference/api-gdscript.md#c-net-status)).

Included and documented on their own pages: `peekaboo backup`, `backup verify` and
`peekaboo restore` ([guides/backups.md](guides/backups.md)), alert rules, the optional alert
webhook and release comparison ([reference/alerts-releases.md](reference/alerts-releases.md)), and
the web Operations, Alerts, Releases and command controls. `peekaboo help` lists `serve`,
`game add`, `server add`, `manifest add`, `manifest check`, `list-servers`, `doctor`, `backup`,
`restore`, `alerts test-webhook`.

## Project layout (for orientation)

```text
cmd/peekaboo/        serve, game add, server add, manifest add|check, list-servers, doctor, backup, restore, alerts test-webhook
cmd/peekaboo-ctl/    root helper: serve, release, adapter add|remove|test, hold set|clear|status, version
internal/            config, store, manifest, agentws, ingest, project, aggregate, crash,
                     alerts, admin, audit, ops, commands, backup, hub, model
addons/peekaboo/     live_ops.gd (class_name LiveOps), core/, modules/, client/, ui/, web/
contracts/           JSON Schemas + golden transcripts
tests/godot/         headless GDScript tests (no third-party framework)
examples/minimal-game/  runnable example and conformance fixture
deploy/              systemd units, Caddy snippet, nftables, installer, config examples
docs/                this documentation
```

## Conventions in these docs

- Commands assume the repository root unless a path is shown.
- `bin/peekaboo` is the service/operator CLI; `bin/peekaboo-ctl` is the root helper.
- Dev loopback ports: admin `127.0.0.1:8787`, agent `ws://127.0.0.1:8788/v1/server`, ingest
  `127.0.0.1:8789`. Production uses the same loopback addresses behind Tailscale Serve and Caddy.
- Godot support: **tested on 4.5+**; 4.2 is best-effort and untested; Godot 3 is unsupported.
- Protocol `peekaboo.v1`, manifest version `1`, addon version `0.3.1` (see [guides/upgrade.md](guides/upgrade.md) and [addons/peekaboo/CHANGELOG.md](../addons/peekaboo/CHANGELOG.md)).
