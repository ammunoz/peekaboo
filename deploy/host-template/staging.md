# Game host template: staging and operations

This directory is a copy-and-edit starting point for one game server on a Docker host. The
full walkthrough is [docs/guides/host-a-game.md](../../docs/guides/host-a-game.md); this page is
the short checklist.

## Files

| File | Install to | Purpose |
|---|---|---|
| `docker-compose.yml` | `/opt/game-host/docker-compose.yml` | base `game` service plus optional `caddy` profile; example `command:` in the one-file setup |
| `docker-compose.game.example.yml` | `/opt/game-host/docker-compose.game.yml` (two-file setup only) | example game override: replaces the base `command:`, adds environment/mounts |
| `docker-compose.staging.yml` | `/opt/game-host/docker-compose.staging.yml` | Caddy override for the staging game site |
| `.env.example` | copy to `/opt/game-host/.env` | ids, digests, paths, ports, hostnames, limits |
| `Caddyfile` | `/opt/game-host/Caddyfile` | `GAME_HOST` game site (web files, WebSockets, `/telemetry`), optional telemetry site, Unix admin socket and imports |
| `caddy-global.caddy`, `caddy-game-site.caddy`, `caddy-extra.caddy` | `/opt/game-host/` | comment-only optional extensions for global options, the game site and extra top-level sites |
| `telemetry.caddy`, `telemetry-site.caddy` | `/opt/game-host/` | comment-only telemetry import when no telemetry hostname is set; optional telemetry-only site when `PEEKABOO_TELEMETRY_HOST` is set |
| `staging.caddy`, `staging-disabled.caddy` | `/opt/game-host/` | staging site when enabled; comment-only default import |
| `release.toml.example` | `/etc/peekaboo/releases.d/my-game.prod-1.toml` | release tool config for this game/server |
| `stop-entrypoint.sh` | `/opt/game-host/stop-entrypoint.sh` | turns `SIGTERM` into the stop file and waits for the game |
| `Dockerfile.game` | build context on the build machine | Debian 12 runtime (glibc 2.36, bash) for a Godot Linux Server export |
| `tmpfiles.d.example` | `/etc/tmpfiles.d/peekaboo-games.conf` (or `--run-dir`) | recreates `/run/my-game` at boot |
| `release-gate` | `/usr/local/sbin/peekaboo-release-gate` | SSH forced command for `deploy`, `stage`, `status`, `rollback` |
| `release-gate.sudoers` | `/etc/sudoers.d/peekaboo-release-gate` via `visudo` | exact `sudo` commands for the gate |
| `authorized_keys.example` | `~deploy/.ssh/authorized_keys` | `restrict,command=...` line for the CI key |

Do not copy `.env.example` over an existing `.env`, and never put the Docker socket in any
mount. The game image is pinned by digest; the release tool does not pull images.

## Setup

```sh
# 1. Host tools, game run folder and shared network (see docs/guides/docker-host.md).
# Add --operator alice to give an existing login read access to the run folders
# (mode 2750, group peekaboo-operators), and/or --egress-block to restrict the
# game to loopback and the shared Docker network subnets.
sudo deploy/install-docker-host.sh --run-dir /run/my-game --game-user 10002 --yes

# 2. Template directory and config.
sudo install -d -m 0755 /opt/game-host
sudo cp deploy/host-template/{docker-compose.yml,docker-compose.staging.yml,Caddyfile,caddy-global.caddy,caddy-game-site.caddy,caddy-extra.caddy,telemetry.caddy,telemetry-site.caddy,staging.caddy,staging-disabled.caddy,stop-entrypoint.sh} /opt/game-host/
# Two-file setup only: copy the example override under the name release.toml uses.
sudo cp deploy/host-template/docker-compose.game.example.yml /opt/game-host/docker-compose.game.yml
sudo install -m 0600 deploy/host-template/.env.example /opt/game-host/.env
sudoedit /opt/game-host/.env
sudo install -m 0644 deploy/host-template/release.toml.example \
  /etc/peekaboo/releases.d/my-game.prod-1.toml
```

Fill `.env`: `GAME_ID`, `SERVER_ID`, `GAME_RUNTIME_IMAGE` (pushed image digest; build with
`Dockerfile.game` or your own image with bash and glibc 2.34+), `GAME_BINARY`, key path, paths
and `GAME_HOST`. `PEEKABOO_TELEMETRY_HOST` is optional: leave it unset or empty to serve only
the game site's same-origin `/telemetry`, or set it to add a telemetry-only hostname. If you
used `--egress-block`, uncomment `GAME_CGROUP_PARENT=peekaboo-egress.slice` (the installer prints
the line) and recreate the game container. With `--operator`, the run folder is mode `2750` with
group `peekaboo-operators`; the operator never gets the key, helper socket or Peekaboo data, and
the game must write its status file group-readable (for example `0640`). Keep
`/etc/peekaboo/releases.d/my-game.prod-1.toml` root-owned and not group/world writable, and
make `root` match `GAME_RELEASES_ROOT`, the run/status/drain/stop paths match `.env`, and
`project`/`directory` match the Compose project and folder. If the release archive has no web
build, set `web = false` in the release config; the game site then returns 404 for static
paths while WebSockets and `/telemetry` still work.

## One Compose file or two

- **One-file setup:** keep `files = ["docker-compose.yml"]` in `release.toml` (the default) and
  edit the example `command:` in `/opt/game-host/docker-compose.yml`. Later template fixes to
  that file must be merged with your command edits by hand.
- **Two-file setup:** leave `/opt/game-host/docker-compose.yml` unchanged, edit
  `/opt/game-host/docker-compose.game.yml`, and set
  `files = ["docker-compose.yml", "docker-compose.game.yml"]` in `release.toml`. The override
  replaces the base `command:` completely (none of `--serve`, `--match-seconds` or
  `--build-id` remain), `environment` merges by key, `volumes` merge by target, and `entrypoint`
  is inherited. Keep the Godot `--` separator in the command. Later template fixes can be
  copied over the base file without merging command edits.

From `/opt/game-host`, verify the merged configuration with `docker compose --env-file .env
--env-file /var/lib/peekaboo-releases/my-game.prod-1/release.env -f docker-compose.yml -f
docker-compose.game.yml config` once a release has been staged; before the first release omit
the `release.env` `--env-file` (the template defaults `GAME_RELEASE_ID` to `none`). For every
manual `docker compose` command below, the one-file setup uses it as shown; in the two-file setup
add `-f docker-compose.yml -f docker-compose.game.yml`, and for staging add
`-f docker-compose.staging.yml` last, in the order base, game override, staging override.

Put the game's server key at `GAME_KEY_FILE` readable by `GAME_UID` (for example
`root:10002` mode `0640`), register the game/server/manifest in Peekaboo, and set
`containerized = true` for the game id as described in [docker.md](../../docs/guides/docker.md).
Then register dashboard controls and enable ticks:

```sh
tmp="$(mktemp)"
rm -f "$tmp"
sudo peekaboo-ctl release adapter --game my-game --server prod-1 | sudo tee "$tmp" >/dev/null
sudo peekaboo-ctl adapter add "$tmp"
sudo rm -f "$tmp"
sudo systemctl enable --now peekaboo-release-tick@my-game.prod-1.timer
sudo systemctl enable peekaboo-release-shutdown@my-game.prod-1.service
```

The timer applies releases and starts the game after boot; the shutdown unit stops it
cleanly at host shutdown and reboot (see "Clean stop, reboot and `/run`").

## Release gate for CI

Create a dedicated `deploy` user with no Docker group and no other sudo rights, then install:

```sh
sudo install -o root -g root -m 0755 deploy/host-template/release-gate \
  /usr/local/sbin/peekaboo-release-gate
sudo visudo -f /etc/sudoers.d/peekaboo-release-gate   # paste release-gate.sudoers, edit ids
```

Create `~deploy/.ssh` (owned by `deploy`, mode `0700`) and install
`authorized_keys.example` there as `~deploy/.ssh/authorized_keys` (owned by `deploy`, mode
`0600`). `authorized_keys.example` is a sample line: replace the placeholder key with the CI
key's public half. It uses `restrict,command="/usr/local/sbin/peekaboo-release-gate"`, so the key
cannot open a shell or forward ports. `release-gate.sudoers` has **exact** absolute commands
for one `(game, server)` pair and no wildcards or options; copy the three lines for each
game/server the key may release. `env_reset`, `!setenv` and `!use_pty` keep the environment
clean and binary stdin intact. `NOEXEC` is not used because the release tool runs Docker and
systemd commands.

The gate accepts only these commands, with valid ids and single spaces:

```text
deploy my-game prod-1     # archive on stdin; stage --apply, prints the result JSON
stage my-game prod-1      # binary archive on stdin; prints the release result JSON
status my-game prod-1
rollback my-game prod-1
```

Everything else exits `2` before `sudo` runs. The release command's stdout and exit code
(`0` success, `3` refused, `4` waiting, `5` failed and rolled back, `6` rollback failed, `7`
bad archive, `8` busy, `1` error) pass through unchanged.

The `stage` secret handling:

- CI holds only the private SSH key for this command; the gate user has no Docker access. The
  gate limits how a release gets in, not what is in the archive or where it came from. Existing
  hosts add the `deploy` sudoers line by hand.
- Pipe the archive directly; no upload path or filename is accepted from the client:
  `ssh deploy@host stage my-game prod-1 < ARCHIVE.tar`
- `stage` writes to the tool's own `incoming/` folder with the archive limits in
  `release.toml`; a rejected archive leaves the running and waiting releases untouched.
- The server key, release state and `.env` never leave the host. Keep `.env` root-only if it
  contains local paths; it contains no game server secret.

## Deploy, inspect, roll back

Deploy with the release tool, **not** `docker compose up`. The release tool writes
`release.env` (`GAME_RELEASE_ID`), switches `live/web`, uses the stop file and checks health.
With a waiting release the drain file stays in place while the game is not ready (for example
during a match); the game decides when it is drained and Peekaboo sets no time limit (see
[releases.md](../../docs/reference/releases.md)).

```sh
# Build an archive (example game; produces dist/example/minimal-game-example.tar):
./examples/minimal-game/release.sh

# From CI or an admin machine with the gate key:
ssh deploy@host status my-game prod-1
ssh deploy@host stage my-game prod-1 < dist/example/minimal-game-example.tar

# The tick timer applies the waiting release when the game drains. To inspect or act locally:
sudo peekaboo-ctl release status --game my-game --server prod-1
sudo peekaboo-ctl release apply --game my-game --server prod-1
ssh deploy@host rollback my-game prod-1
sudo peekaboo-ctl release rollback --game my-game --server prod-1 --if-drained
```

`stage` alone returns `staged`; the tick timer or `release apply` applies it. A waiting release
asks the game to drain and leaves the drain file in place until the game reports ready; then
it stops the game cleanly through the stop file, starts the new release, checks the
in-container healthcheck and rolls back on failure. `rollback` refuses while a release is
waiting or when there is no previous release; use `release discard` to drop a waiting release
or `release hold set|clear` to pause applies (holds block applies; they persist across reboot).
Use `sudo peekaboo-ctl release stop --game my-game --server prod-1` for a deliberate stop and
`sudo peekaboo-ctl release start --game my-game --server prod-1` to clear it: a stop persists
across reboot and the tick timer keeps the game down until `start`, a release staged while
stopped waits and is applied by `start`, and only `start` clears it (hold and stop are
independent). Older release tools ignore the stopped flag, so a downgrade does not honour it.

After the first release, pass `release.env` too so Compose resolves the current
`GAME_RELEASE_ID` for the game service (before the first release omit it; the template defaults
`GAME_RELEASE_ID` to `none`):

```sh
cd /opt/game-host
sudo docker compose --env-file .env \
  --env-file /var/lib/peekaboo-releases/my-game.prod-1/release.env logs -f game
sudo docker compose --env-file .env ps
sudo journalctl -u 'peekaboo-release@my-game.prod-1.*'
sudo peekaboo-ctl release probe --game my-game --server prod-1
```

In the two-file setup add `-f docker-compose.yml -f docker-compose.game.yml` to the Compose
commands here and below.

Caddy can start before the first release, without `release.env`. It mounts the whole release
root read-only at the same path so `live/web` (a symlink to the current release) resolves. The
release root and its `live` folder must exist (root:root 0755) before Caddy starts because the
bind mount has `create_host_path: false`; staging a release creates them, or create them
yourself if no release has been staged. Start Caddy with `.env` only. The game service still cannot
start until a release is staged: its bind mount `<GAME_RELEASES_ROOT>/releases/none/server` does
not exist with `create_host_path: false`, and the release tool refuses to start (`up`) without
`release.env`. The profile is enabled in `.env.example`; remove `caddy` from `COMPOSE_PROFILES`
to use the host Caddy or another proxy instead.

```sh
cd /opt/game-host
sudo docker compose --env-file .env --profile caddy up -d --no-deps caddy
```

In the two-file setup add `-f docker-compose.yml -f docker-compose.game.yml` to this command.

The `Caddyfile` imports the always-mounted extension files: `caddy-global.caddy` in the global
block, `caddy-game-site.caddy` inside the game site after the built-in handlers,
`caddy-extra.caddy` at the top level last, and either `telemetry.caddy` (comment-only, default)
or `telemetry-site.caddy` when `PEEKABOO_TELEMETRY_HOST` is set. They are comment-only until
edited. To reload after editing `.caddy` files without a restart or dropping connections, run
this as root. In the two-file setup add `-f docker-compose.yml -f docker-compose.game.yml`
before `--profile`; when serving staging add
`-f docker-compose.yml -f docker-compose.game.yml -f docker-compose.staging.yml`, in that order
(base, game override, staging override):

```sh
cd /opt/game-host
sudo docker compose --env-file .env \
  --profile caddy exec -T caddy caddy reload \
  --address unix//run/caddy/admin.sock --config /etc/caddy/Caddyfile
```

The admin API listens only on the container's `/run/caddy/admin.sock` tmpfs, never on TCP
port 2019. Changing `PEEKABOO_TELEMETRY_HOST`, or turning staging on or off, changes the
container environment or mounts: recreate Caddy with `up -d --no-deps caddy` instead of a
reload. Reload is enough when only a `.caddy` file's contents changed.

Checking HTTPS locally by IP needs one of three things because the site addresses are the
`.env` hostnames (`{$GAME_HOST}`, `{$PEEKABOO_TELEMETRY_HOST}`, `{$STAGING_GAME_HOST}`): keep the
hostname and use `curl --resolve game.example.com:443:127.0.0.1 https://game.example.com/`;
put `default_sni {$GAME_HOST}` (or the matching host variable) in `caddy-global.caddy`; or put
the IP in the site address, for example `GAME_HOST=<ip>` or an IP site in `caddy-extra.caddy`.
See [host-a-game.md](../../docs/guides/host-a-game.md#local-https-checks-by-ip).

Staging is off by default (`Caddyfile` imports the comment-only `staging-disabled.caddy`).
To serve a staging game on the same Caddy, set up `/opt/game-host-staging` with its own
`.env` (`COMPOSE_PROFILES=` empty, own project name, `SERVER_ID`, `GAME_PUBLISH_PORT`,
`GAME_RELEASES_ROOT`, `GAME_RUN_DIR`, `GAME_KEY_FILE`, `release.toml`, tick timer and shutdown
unit) and
deploy it as a separate Compose project. Then set `STAGING_GAME_HOST`,
`STAGING_GAME_RELEASES_ROOT` and `STAGING_GAME_PUBLISH_PORT` in `/opt/game-host/.env`, create
`<staging root>/live` if needed, and start Caddy with
`-f docker-compose.yml -f docker-compose.staging.yml` (two-file setup:
`-f docker-compose.yml -f docker-compose.game.yml -f docker-compose.staging.yml`). To turn
staging off, start Caddy with the base files only (`docker-compose.yml`, plus
`-f docker-compose.game.yml` in the two-file setup) and `--force-recreate`. After editing
`staging.caddy` or any other `.caddy` file while its files are mounted, reload Caddy with the
root-only command above (include the staging `-f` flags, game override before staging) instead
of restarting it. Full steps are in
[host-a-game.md](../../docs/guides/host-a-game.md).

## Updates

- **Host tools and Peekaboo service:** keep them on the same release version. Update host
  tools with `sudo peekaboo-update-host-tools 0.3.1` (checks SHA-256; never restarts a game).
  Update the Peekaboo stack with its updater as in [docker.md](../../docs/guides/docker.md);
  live servers follow `latest`, never `edge`. A mismatch is a warning, not a blocker.
  The v0.3.1 host tools add `peekaboo-release-shutdown@.service` (and the matching
  `peekaboo-ctl` boot/shutdown verbs), which the updater installs together; enable it per game
  server with `systemctl enable peekaboo-release-shutdown@<game>.<server>.service`. Existing
  hosts must also re-copy changed template files as described below.
- **Game runtime image:** images are pinned by digest in `.env`. Build and push the new runtime
  image, pull it on the host (`sudo docker pull <image>@sha256:...`), update
  `GAME_RUNTIME_IMAGE` in `.env`, then run
  `sudo peekaboo-ctl release restart --game my-game --server prod-1` (the release tool does
  `--pull never`). The same release files are reused; the container is recreated with the new
  image after the drain check. Rerun the release config check if paths changed.
- **Caddy image:** pin the new digest in `CADDY_IMAGE`, pull it, then recreate Caddy with
  the command above (add `-f docker-compose.yml -f docker-compose.game.yml` in the two-file
  setup, and `-f docker-compose.staging.yml` when staging is on, in that order).
- **Caddy extension files:** before recreating Caddy, copy the new `.caddy` files from
  `deploy/host-template/` to `/opt/game-host/` (see the guide's file list); the Compose mounts
  require them to exist even when they are still comment-only. In the two-file setup, updated
  base `docker-compose.yml` and `docker-compose.staging.yml` files can be copied over the
  template copies without merging command edits; your `docker-compose.game.yml` holds the game
  settings.
- **Docker daemon:** enable `live-restore` and log limits in `/etc/docker/daemon.json`
  (`{"live-restore": true, "log-driver": "json-file", "log-opts": {"max-size": "10m", "max-file": "3"}}`),
  then restart Docker. Live restore keeps containers running across Docker patch updates and
  daemon reloads only; larger upgrades and host reboots stop games, so plan a maintenance window
  or drain/hold first. The compose template also sets per-container log limits.

## Clean stop, reboot and `/run`

`stop-entrypoint.sh` is the container entrypoint. On `SIGTERM`/`SIGINT` (for example from
`docker stop`) it writes `$GAME_STOP_FILE`, waits up to `GAME_STOP_TIMEOUT` seconds for the game
to exit, then stops it and passes on the game's exit code. When `GAME_STOP_FILE` is set, the game
ignores `SIGTERM`/`SIGINT` itself so only the stop file stops it; the timeout and a second
signal to the entrypoint then go straight to `SIGKILL`. When `GAME_STOP_FILE` is empty, the
game is not protected and the entrypoint forwards `SIGTERM` after the timeout and on a second
signal. It deletes a stale stop file when a new container starts, so a stop left from the
previous run cannot stop the next one. Keep `GAME_STOP_GRACE_PERIOD` at least
`GAME_STOP_TIMEOUT` plus the up-to-5-second post-SIGTERM wait for the unprotected case (default
15s). `/run/my-game` is created at boot by `tmpfiles.d` for `GAME_UID:GAME_GID` (use
`--run-dir /run/my-game` with the host installer, or `tmpfiles.d.example`) before Docker starts
containers.

With `live-restore`, Docker leaves containers running at host shutdown, so systemd's own
signals can kill the game late and record a crash. Enable the per-server shutdown unit beside
the tick timer to stop the container cleanly before `shutdown.target`:

```sh
sudo systemctl enable --now peekaboo-release-tick@my-game.prod-1.timer
sudo systemctl enable --now peekaboo-release-shutdown@my-game.prod-1.service
```

At shutdown `peekaboo-release-shutdown@<game>.<server>.service` runs
`peekaboo-ctl release run <game>.<server>.shutdown` only while
`systemctl is-system-running` reports `stopping`. It writes
`/run/peekaboo-release/<game>.<server>.shutdown` before taking the release lock (the lock is
best-effort at shutdown), stops the Compose service with a 20-second timeout so the entrypoint
can stop the game through `$GAME_STOP_FILE`, and waits 1 second for the goodbye. It stops before
Docker and, when Peekaboo runs as the native `peekaboo.service`, before that service so the
goodbye can still be recorded as a clean stop. While the
shutdown flag exists, release commands such as `tick`, `apply` and `start` never start a
container; an apply interrupted mid-switch or health check leaves its transaction for recovery
instead of marking the release failed. At boot `boot` removes the flag without running
recovery, and Docker does not automatically restart a container stopped this way, so the tick
timer is still required to start the game again after boot. The shutdown flag is not the
deliberate-stop flag from `release stop`; it never sets that flag and does not persist after
boot.

The release tool owns the drain and stop protocol too; a waiting release leaves the drain
file in place until the game reports ready and the game decides when that is
([releases.md](../../docs/reference/releases.md)). It recovers interrupted transactions at
the next tick. For a deliberate stop use `sudo peekaboo-ctl release stop --game my-game
--server prod-1`; the flag persists across reboots and ticks until `release start` clears it
(hold is independent, and only `start` clears a stop).

## Backups and recovery

Back up `/etc/peekaboo/releases.d`, `/etc/peekaboo/adapters.d`, `/opt/game-host/.env` and the
key files with your normal host configuration backup; they contain secrets and private paths.
Peekaboo's own database backup and restore is documented in [backups.md](../../docs/guides/backups.md)
and the Docker volume variant in [docker.md](../../docs/guides/docker.md). `/var/lib/peekaboo-releases`
can be recreated from the game's release archives, but keeping its `state.json` helps diagnose a
failed apply; the Caddy certificate data lives in the `caddy_data` volume.

After a reboot, check that `/run/my-game` exists with the game uid, the game container is
healthy, the tick timer recovered any interrupted apply and started the game again, the
shutdown flag was removed at boot, and the game reconnected to Peekaboo. The game runs and
reconnects without Peekaboo; if Peekaboo is unavailable the game keeps serving.

## Removal

```sh
sudo systemctl disable --now peekaboo-release-tick@my-game.prod-1.timer
sudo systemctl disable --now peekaboo-release-shutdown@my-game.prod-1.service
cd /opt/game-host
sudo docker compose --env-file .env down
sudo rm -rf /opt/game-host
sudo rm -f /etc/peekaboo/releases.d/my-game.prod-1.toml \
  /etc/peekaboo/adapters.d/my-game.prod-1.toml /etc/peekaboo/keys/my-game.prod-1.json
```

In the two-file setup add `-f docker-compose.yml -f docker-compose.game.yml` to the `down`
command (and `-f docker-compose.staging.yml` last if Caddy was started with staging).

Remove the `d /run/my-game ...` line from `/etc/tmpfiles.d/peekaboo-games.conf` (delete the
file if it is empty; re-running the installer without `--run-dir` leaves existing entries in
place unless `--game-user` is given explicitly), remove the `authorized_keys` line and the matching sudoers lines (edit with `visudo`),
and optionally
remove `/var/lib/peekaboo-releases/my-game.prod-1`. To remove the host tools and shared
network, follow the uninstall section of [docker-host.md](../../docs/guides/docker-host.md); it
keeps releases, configs and the network unless the matching `--purge-*` / `--remove-network`
flags are given.

## Open items to confirm in trial

- **Caddy in a container as default:** still open. The template ships a `caddy` service behind
  the `caddy` profile and `.env.example` enables it; clear `COMPOSE_PROFILES` and use the host
  Caddy or another proxy if preferred, with the same game site and `/telemetry` routes. The
  game host, telemetry host and game port are configurable through `.env`.
- **VM checks:** verify `docker stop` and repeated host reboots during a match record
  `stopped`/`clean=1` (the shutdown unit and stop entrypoint) and the game returns (the timer),
  the `/run` folder is recreated at boot, a release deploy during a match waits for drain, a
  rollback works, the game survives Peekaboo being stopped, removal leaves no timers, and a
  Caddy reload from the import files keeps an open WebSocket connected. Also confirm the
  template starts with no `PEEKABOO_TELEMETRY_HOST` set. For the optional installer features,
  verify on a clean Docker host that the socket starts with a created `peekaboo-helper` group,
  that `--operator` can read a `0640` status file but not the key or socket after a reboot and
  installer re-run, and that `--egress-block` blocks internet while keeping Peekaboo and the
  loopback port reachable before and after a reboot.
