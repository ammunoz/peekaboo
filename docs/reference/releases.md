# Game releases (`peekaboo-ctl release`)

`peekaboo-ctl release` deploys a game's server and web files on the host: it stages an archive,
switches the Compose service to it when the game is drained, rolls back a bad release, and keeps
the release state under `/var/lib/peekaboo-releases`.

This is **deploying a game release**, not the dashboard's **Releases** screen. The dashboard
screen compares crash rates and telemetry between builds the game already reported; it does not
upload files or restart a game. `peekaboo-ctl release` runs on the host as root and needs
neither the Peekaboo service nor the dashboard.

`peekaboo-ctl release` and the systemd units below are installed on the host with the rest of
`peekaboo-ctl`; the dashboard's Operations buttons reach them through the helper and an adapter
described in [trigger](#trigger) and [adapter](#adapter).

## Configuration

One TOML file per game server at
`/etc/peekaboo/releases.d/<game>.<server>.toml`, owned by root and not writable by group or
others (the same trust rule as adapter files). Unknown keys are rejected. The file must name
the same `game_id` and `server_id` as its file name.

```toml
game_id = "my-game"
server_id = "prod-1"
root = "/var/lib/peekaboo-releases/my-game.prod-1"
lock_file = "/var/lib/peekaboo-releases/my-game.prod-1/lock"
hold_file = "/var/lib/peekaboo-releases/my-game.prod-1/hold"
keep = 3
web = true                       # archive must contain web/index.html

[limits]
archive_bytes = 536870912
file_bytes = 268435456
files = 256

[game]                           # use status_file OR probe
status_file = "/run/my-game/status.json"
status_max_age = "10s"
# probe = ["/usr/local/libexec/my-probe"]
drain_file = "/run/my-game/drain"    # optional
drain_timeout = "5s"
stop_file = "/run/my-game/stop"      # optional
stop_timeout = "5s"

[compose]
project = "game-host"
directory = "/opt/game-host"
files = ["docker-compose.yml"]
env_file = ".env"
service = "game"
health_timeout = "60s"
# health = ["/usr/local/libexec/my-health"]   # optional extra check
```

Defaults: `root` is `/var/lib/peekaboo-releases/<game>.<server>`; `lock_file` and `hold_file`
are `lock` and `hold` under `root`; `keep` is 3; `web` is true; limits are 512 MiB/256 MiB/256
files; `status_max_age` is 10s, drain and stop timeouts are 5s, health timeout is 60s (at least
5s); `compose.files` is `["docker-compose.yml"]`, `compose.env_file` is `.env`.

### Game status and signal files

A game writes its status file atomically (write a temporary file, then rename it) at least
every 2 seconds:

```json
{"schema":1,"active_matches":0,"draining":false,"version":"1.2.3","build_id":"build-42"}
```

Unknown extra keys are allowed; the full contract is
[`contracts/game-status.schema.json`](../../contracts/game-status.schema.json). The file must be
a regular file, not a symlink, and no older than `status_max_age`. A missing, stale or invalid
status file means the state is unknown and **not drained**, unless the container is confirmed
not running. Instead of a status file, `[game].probe` may name an argv that prints the probe JSON
format from [helper.md](helper.md#probe-json-contract).

When `drain_file` is set and a release is waiting, Peekaboo keeps the drain file present and
refreshes its modification time on every timer tick. The file means "a release is waiting". The
game decides what to do about it and when it is ready, then writes a fresh status with
`"draining":true` and `"active_matches":0`. Peekaboo sets no time limit; a game that never
reports ready keeps the release waiting. `drain_timeout` only limits how long one command waits
for the game to report ready before returning `waiting`/`drain_unconfirmed`; the next tick tries
again. `apply --force` and `restart --force` skip the drain wait.

The game chooses how to drain; these are common examples, not requirements:

| Kind of game | What it can do when the drain file appears |
|---|---|
| One match at a time | Finish the current match, start no new one, then report ready. |
| Many matches at once | Start no new matches, let the running ones end, then report ready. |
| Several matches per group | Let the group finish its series, then report ready. |
| Endless world | Warn players, save, then report ready with `active_matches` 0. |
| Must not turn players away | Keep accepting players until it is quiet, then report ready. |

Peekaboo removes the drain file after the old server stops and before the switch starts another
(also with `--force`, when the server was not running, and for restarts), when `discard` removes the
waiting release, when an apply or tick finds a hold, and when a failed switch clears the waiting
release; a newer waiting release keeps it, and a recheck abort or cancel keeps it while a release
is still pending. A game must ignore a drain file older than 60 seconds, so if the tick timer
stops the file goes stale after 60 s and the game carries on.

When `stop_file` is set, the release tool creates it and waits `stop_timeout` before stopping
the Compose service. The game should exit cleanly on that file; when the game ignores it or the
timeout expires, Compose stops the container normally.

The `/run/<game>` folder is emptied at boot; install a `tmpfiles.d` entry that creates it for the
game's user before Docker starts containers.

### Layout under `root`

`root` is root-owned mode 0755, all on one filesystem:

```text
lock  hold  state.json  release.env
incoming/                    0700, temporary uploads
releases/<id>/{release.json,server/,web/}
live/web -> ../releases/<id>/web
```

`<id>` is `<UTC yyyymmddThhmmssZ>-<first 12 hex of the archive SHA-256>`, generated by the tool.
`release.env` contains one line, `GAME_RELEASE_ID=<id>`. The game's Compose file mounts the
absolute path
`/var/lib/peekaboo-releases/<game>.<server>/releases/${GAME_RELEASE_ID}/server` with
`create_host_path: false`; the web server mounts the whole `root` read-only at the same path so
it follows the `live/web` link when it switches.

`state.json` records `current`, `previous`, `waiting`, an in-progress `transaction` and
`last_result`; it is the only record of truth.

## Commands

Every command that reads a release config accepts `--config-dir DIR` (default `/etc/peekaboo/releases.d`); `trigger` and `pack` do not load a config. All except `pack` accept `--json`
(accepted for symmetry; release commands print one line of JSON either way). They print one
line of JSON on stdout, including on failures, except for usage errors (exit 2, message on
stderr) and `pack`/`adapter` output described below.

```text
peekaboo-ctl release stage --game G --server S [--file FILE] [--sha256 HEX] [--apply]
peekaboo-ctl release apply --game G --server S [--force] [--override-hold]
peekaboo-ctl release rollback --game G --server S [--if-drained] [--override-hold]
peekaboo-ctl release restart --game G --server S [--force]
peekaboo-ctl release discard --game G --server S
peekaboo-ctl release hold set|clear --game G --server S
peekaboo-ctl release status --game G --server S
peekaboo-ctl release probe --game G --server S
peekaboo-ctl release adapter --game G --server S
peekaboo-ctl release trigger VERB --game G --server S
peekaboo-ctl release pack [--server DIR] [--web DIR] [--commit C] [--metadata M] [--out FILE]
peekaboo-ctl release run <game>.<server>.<verb>
peekaboo-ctl version [--json]
```

### `pack`

`release pack` builds the archive from a server directory and an optional web directory: a
deterministic tar (fixed times, sorted names, `release.json` first) with `server/` and optional
`web/` files. `--commit` is 7 to 64 hex characters or `unknown` (default `unknown`); `--metadata`
is opaque text up to 1024 bytes. `--out` writes the archive atomically to a file; without it
the archive is written to stdout as binary data, so no JSON or progress text is printed.
Pack needs no root and no release configuration. Errors go to stderr and exit 1.

`stage` reads an archive from stdin, or from `--file FILE` (`-` means stdin). `--sha256 HEX`
requires the archive SHA-256 to match. On success it validates the archive with the configured
limits and makes it the `waiting` release. `--apply` immediately tries to apply the staged
release and prints that result; the `release` field in the result is the staged release.

### Applying, rolling back, restarting, discarding

`apply` needs a waiting release. Unless `--force` is set and the container is running, it reads
the game status; not drained returns `waiting` with `game_running` or `unknown_state`. With
`drain_file` it creates or refreshes the drain file before reading status, so an active match or
unknown status returns `waiting` at once and leaves the file while the release waits; otherwise
it waits up to `drain_timeout` for `draining` with `active_matches == 0` and keeps the file on
give-up. A file that was already fresh (mtime within 60 s) is checked once instead of polled. A
cancelled apply or recheck abort keeps the file while the release is still pending. It then
records a transaction, switches `live/web`
and `release.env`, stops the old container (with the restart policy disabled first), starts the
new release and checks it is healthy (Compose `--wait`, no restart for 5 seconds, optional
`health` command). Success commits `current`/`previous` in one state write; failure restores the
old release or reports `failed_rolled_back`/`rollback_failed`.

A hold blocks `apply` with `waiting`/`held` even with `--force`; `--override-hold` ignores the
hold. `rollback` and `restart` are refused while held unless `--override-hold` (rollback only).
Setting a hold during a long apply waits up to 10 seconds for the lock.

`rollback` switches to `previous`; it refuses while a release is waiting, when there is no
previous release, or when the previous release's files no longer match `release.json`. It is
immediate by default because it gets off a bad release; `--if-drained` waits for the game like
`apply`. After a rollback `previous` is empty and a repeat returns `rolled_back` with
`"changed":false`.

`restart` stops and starts the current release using the same checks; `--force` skips the drain
wait. Without `--force`, like `rollback --if-drained`, it creates the drain file only once the
game reports drained and keeps it on give-up only while a release is waiting. `discard` removes
the waiting release and its drain file; it is allowed while held.

Every locked command first recovers an interrupted transaction from `state.json` (for example
after a power cut): it removes leftover stop files and any drain file, except that with no
interrupted transaction it keeps the drain file while a release is waiting and no hold is set;
recovering a transaction removes the drain file because it may start a server. It checks which
release the container is actually running, restores the old release's link, env and restart
policy or finishes a healthy new release. The tick timer below is the recovery path after a
reboot and brings `current` back if it is not running. **If you stop the game on purpose, stop
its tick timer too.**

### `status` and `probe`

`status` takes no lock and never calls Docker. It reports state, the hold flag and the game
status file, including `game` in the JSON. `running` is omitted because status does not inspect
the container.

`probe` prints the adapter probe JSON from [helper.md](helper.md#probe-json-contract) for the
configured status source and state: `version` and `drained` come from the game status,
`pending` is `true` when a release is waiting, `previous` is the previous release id, and
`detail` carries the last release result. `unit` is `active` when the game status is known and
`unknown` otherwise. It never calls Docker and uses the same config dir if passed `--config-dir`. With `[game] probe` configured, that probe itself can take up to 5 seconds; the helper gives the release probe 5 seconds, so prefer `status_file` when the helper calls it.

### `hold set|clear`

These use the same release lock and hold file format as the helper's hold contract (JSON with
actor, reason and time). `set` and `clear` are idempotent and return `idle` with `changed`
telling whether the file changed.

### Result JSON and exit codes

Every release result is one line of JSON, schema 1:

```json
{"schema":1,"result":"waiting","reason":"game_running","changed":false,"release":null,"current":null,"previous":null,"waiting":{"id":"20261230T120000Z-0123456789ab","commit":"abc1234","metadata":"","staged_at":"2026-12-30T12:00:00Z"},"message":"game is not drained"}
```

`release`, `current`, `previous` and `waiting` are `null` or an object with `id`, `commit`,
`metadata` and `staged_at`. `status` adds `game` (hold, status file, and running is unknown);
`run` adds `invocation_id`. The contract is
[`contracts/release-result.schema.json`](../../contracts/release-result.schema.json).

| Exit | `result` | Meaning |
|---|---|---|
| `0` | `staged`, `applied`, `rolled_back`, `restarted`, `discarded`, `idle`, `status`, `started` | Success (`started` only from `trigger`) |
| `1` | `error` | Configuration or internal error |
| `2` | — | Wrong usage; nothing printed to stdout |
| `3` | `refused` | `reason`: `release_waiting`, `no_previous`, `previous_incomplete`, `held` |
| `4` | `waiting` | `reason`: `game_running`, `unknown_state`, `drain_unconfirmed`, `held` |
| `5` | `failed_rolled_back` | New release failed and the old release was restored |
| `6` | `rollback_failed` | New release failed and restoring the old release also failed |
| `7` | `rejected` | Bad archive; nothing changed |
| `8` | `busy` | Release lock was not free in time |

## Systemd units

`deploy/systemd/` contains:

- `peekaboo-release@.service`: oneshot, root, instance `<game>.<server>.<verb>`. It runs
  `/usr/local/bin/peekaboo-ctl release run %i`. Verbs are `tick`, `apply`, `apply-force`,
  `rollback`, `restart`, `restart-force`, `discard`, `hold-set` and `hold-clear`.
  `SuccessExitStatus=4 8` treats `waiting` and `busy` as successful unit runs.
- `peekaboo-release-tick@.timer`: runs the `tick` verb 15 seconds after boot and every 15 seconds
  after that. The timer instance is `<game>.<server>`; it starts
  `peekaboo-release@<game>.<server>.tick.service`. `tick` recovers an interrupted transaction,
  brings the current release up if it is not running and applies a waiting release normally;
  when the lock is taken it exits quietly with `busy`.

Install the units in `/etc/systemd/system/`, then enable the timer per game server:

```sh
systemctl daemon-reload
systemctl enable --now peekaboo-release-tick@my-game.prod-1.timer
```

The service unit uses `ProtectSystem=strict` with `ReadWritePaths=/run
/var/lib/peekaboo-releases`, so it can use `/run/docker.sock` and write release files, state and
signal files there. It keeps `CAP_DAC_OVERRIDE` so root can create drain and stop files in a
game-owned `/run/<game>` folder. If a release config sets another `root`, `drain_file`,
`stop_file` or status folder, add that path with a drop-in (`systemctl edit
peekaboo-release@.service`). The release unit runs as root because it writes root-owned releases
and talks to Docker; it does not need network access beyond the local Docker socket.

### `run`

`release run <game>.<server>.<verb>` is what the systemd unit starts. It validates the game id,
server id and verb, runs the matching release operation, and writes the result JSON to
`/run/peekaboo-ctl/release/<game>.<server>.<verb>.json` (folder root-owned 0755, file 0644,
atomically replaced) with `invocation_id` from `$INVOCATION_ID`. It exits with the result's exit
code from the table above. Usage errors exit 2 and write no result file.

## Trigger

`release trigger VERB --game G --server S` is meant for the root helper used by the dashboard's
Operations buttons. It does not wait for a release in its own process:

1. It reads `invocation_id` from the existing result file (if any).
2. It runs `/usr/bin/systemctl start --no-block peekaboo-release@<game>.<server>.<verb>.service`.
   Both the systemctl path and the allowed verbs (`apply`, `apply-force`, `rollback`,
   `restart`, `restart-force`, `discard`, `hold-set`, `hold-clear`) are fixed.
3. It polls the result file for up to 25 seconds for a different `invocation_id`. If the unit
   writes one, `trigger` prints that stored result JSON and exits `0` for `waiting` or a success
   result, or the stored result's exit code for a real failure (for example `refused` 3,
   `rejected` 7).
4. If 25 seconds pass without a new invocation, it prints `{"schema":1,"result":"started"}` and
   exits `0`. `release probe` reports the final result in `detail` afterwards.
5. If `systemctl` cannot start the unit, it prints an `error` result and exits `1`.

`trigger` must run as root. The helper service `peekaboo-ctl@.service` already runs as root, so
no sudoers rule or polkit policy is needed; the helper runs `systemctl` directly. The helper
unit's hardening allows Unix sockets and has `/run/peekaboo-ctl` writable; it also needs read
access to `/run/peekaboo-ctl/release` (created root-owned 0755). If you add stricter hardening to
the helper service, keep the systemd D-Bus socket reachable and `/run/peekaboo-ctl` writable so
`systemctl start --no-block` and the result file keep working.

## Adapter

`release adapter --game G --server S` prints an adapter TOML that wires the dashboard's helper
actions to the release tool, so the release configuration is the single place to configure the
game server:

- `probe` runs `peekaboo-ctl release probe --game G --server S` (plus `--config-dir` when it is
  not the default).
- `hold_file` and `native_lock` are the release config's hold and lock files.
- `restart`, `apply_pending`, `rollback` and `discard_pending` run `peekaboo-ctl release trigger
  <verb> --game G --server S` with a 30 second timeout. The release tool itself waits for a
  drained game and handles holds, returning `waiting` (exit 0 from `trigger`) rather than letting
  the helper refuse the action up front. The helper's restart rate limit is unchanged.

Register the output like any other adapter:

```sh
peekaboo-ctl release adapter --game my-game --server prod-1 > my-game.prod-1.toml
peekaboo-ctl adapter add my-game.prod-1.toml
```

The generated file uses the current `peekaboo-ctl` executable path; install
`peekaboo-ctl` at `/usr/local/bin/peekaboo-ctl` (or run the command from the installed binary)
so the helper and timer can execute it.

## Host tools version

`peekaboo-ctl version` prints `peekaboo-ctl <version> (<commit>)`; with `--json` it prints
`{"version":"0.2.0","commit":"<hex or dev>"}`, built with `-X main.version` and `-X main.commit`
from the Makefile. Compare it with `peekaboo version --json` of the service; a mismatch is a
warning, never a release blocker. The Docker image updater records the comparison in
`status.json` and warns in its log; `release status` does not call Docker.

The release tarballs include the `deploy/` tree with the Docker-host installer, the
`update-host-tools.sh` script and the updater and release units. `make dist` fails if any of
those files is missing from the staged tree.

### Updating host tools

Host tools follow releases and have no `edge` build. Update a Docker host to a release with:

```sh
sudo deploy/update-host-tools.sh 0.2.0
```

After the first release update the same script is also installed as
`/usr/local/sbin/peekaboo-update-host-tools`. It downloads
`peekaboo-<version>-linux-<arch>.tar.gz` and `SHA256SUMS` from the GitHub release, verifies the
tarball's SHA-256 checksum (a mismatch exits `1` with nothing changed), and atomically replaces
`/usr/local/bin/peekaboo-ctl`, changed units and updater files. Units are reloaded with
`systemctl daemon-reload` only when changed. If `peekaboo-ctl` changed, it may restart
`peekaboo-ctl@main.service` and says so: an action in flight is interrupted and recovered by
the release tick timer. It never restarts a game or `peekaboo-update.service`, and never
touches `/etc/peekaboo`, `/etc/peekaboo-update.conf`, `/var/lib/peekaboo-releases` or holds.

If the host has no updater (`--no-updater`), the update leaves it that way and does not touch
its config; an existing `/etc/peekaboo-update.conf` is never overwritten. `--dry-run` verifies
the release and prints the changes without writing. `deploy/install-docker-host.sh
--from-release VERSION` runs this update as part of installing a Docker host. Full install and
uninstall steps are in [docker-host.md](../guides/docker-host.md).

The systemd units call `peekaboo-ctl release run` without `--config-dir` and therefore use
`/etc/peekaboo/releases.d`. For another config directory, add a drop-in or wrapper that passes
`--config-dir`. `probe` accepts `--config-dir` directly; `trigger` starts the unit and follows
the unit's config directory.

### Releases screen under Docker

The dashboard Operations screen runs `restart`, `apply_pending`, `rollback` and
`discard_pending` through the release adapter's `trigger` action. A `waiting` result is shown as
"Waiting: a game is running" (or the matching reason), not as success or failure; `started` is
shown as in progress and the screen refreshes until the probe's `detail` reports the final
result. Waiting, current and previous release references are rendered as a short commit and age
rather than raw JSON.

To use these buttons when Peekaboo itself runs under Compose, enable
`docker-compose.helper.yml` as described in [docker.md](../guides/docker.md#dashboard-controls-with-docker-host-tools).
The exact `.env` combinations are:

```sh
COMPOSE_FILE=docker-compose.yml:docker-compose.helper.yml
COMPOSE_FILE=docker-compose.yml:docker-compose.helper.yml:docker-compose.shared-network.yml
COMPOSE_FILE=docker-compose.yml:docker-compose.build.yml:docker-compose.helper.yml
```

The service runs as uid/gid `10001`, so install the host tools with the default
`deploy/install-docker-host.sh --helper-user 10001`: the helper must allow uid `10001`, the
`peekaboo-ctl.socket` group must be gid `10001`, and adapter files in
`/etc/peekaboo/adapters.d` must stay root-owned and not group/world writable. Game containers
and their run folders use `--game-user` (default `10002`). The override
mounts only `/run/peekaboo-ctl`, `/etc/peekaboo/adapters.d` and `/var/lib/peekaboo-update`
read-only; it never mounts the Docker socket. The service checks adapter files for syntax and
trust, while the helper still checks the host command binaries before running them. The release
configs and files under `/etc/peekaboo/releases.d` and `/var/lib/peekaboo-releases` stay on the
host for the helper; only hold state needed by the screen is read through the helper's
read-only `status` action.
