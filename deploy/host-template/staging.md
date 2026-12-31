# Game host template: staging and operations

This directory is a copy-and-edit starting point for one game server on a Docker host. The
full walkthrough is [docs/guides/host-a-game.md](../../docs/guides/host-a-game.md); this page is
the short checklist.

## Files

| File | Install to | Purpose |
|---|---|---|
| `docker-compose.yml` | `/opt/game-host/docker-compose.yml` | `game` service plus optional `caddy` profile |
| `docker-compose.staging.yml` | `/opt/game-host/docker-compose.staging.yml` | Caddy override for the staging game site |
| `.env.example` | copy to `/opt/game-host/.env` | ids, digests, paths, ports, hostnames, limits |
| `Caddyfile` | `/opt/game-host/Caddyfile` | telemetry site and `GAME_HOST` game site (web files, WebSockets, `/telemetry`) |
| `staging.caddy`, `staging-disabled.caddy` | `/opt/game-host/` | staging site when enabled; comment-only default import |
| `release.toml.example` | `/etc/peekaboo/releases.d/my-game.prod-1.toml` | release tool config for this game/server |
| `stop-entrypoint.sh` | `/opt/game-host/stop-entrypoint.sh` | turns `SIGTERM` into the stop file and waits for the game |
| `Dockerfile.game` | build context on the build machine | Debian 12 runtime (glibc 2.36, bash) for a Godot Linux Server export |
| `tmpfiles.d.example` | `/etc/tmpfiles.d/peekaboo-games.conf` (or `--run-dir`) | recreates `/run/my-game` at boot |
| `release-gate` | `/usr/local/sbin/peekaboo-release-gate` | SSH forced command for `stage`, `status`, `rollback` |
| `release-gate.sudoers` | `/etc/sudoers.d/peekaboo-release-gate` via `visudo` | exact `sudo` commands for the gate |
| `authorized_keys.example` | `~deploy/.ssh/authorized_keys` | `restrict,command=...` line for the CI key |

Do not copy `.env.example` over an existing `.env`, and never put the Docker socket in any
mount. The game image is pinned by digest; the release tool does not pull images.

## Setup

```sh
# 1. Host tools, game run folder and shared network (see docs/guides/docker-host.md).
sudo deploy/install-docker-host.sh --run-dir /run/my-game --game-user 10002 --yes

# 2. Template directory and config.
sudo install -d -m 0755 /opt/game-host
sudo cp deploy/host-template/{docker-compose.yml,docker-compose.staging.yml,Caddyfile,staging.caddy,staging-disabled.caddy,stop-entrypoint.sh} /opt/game-host/
sudo install -m 0600 deploy/host-template/.env.example /opt/game-host/.env
sudoedit /opt/game-host/.env
sudo install -m 0644 deploy/host-template/release.toml.example \
  /etc/peekaboo/releases.d/my-game.prod-1.toml
```

Fill `.env`: `GAME_ID`, `SERVER_ID`, `GAME_RUNTIME_IMAGE` (pushed image digest; build with
`Dockerfile.game` or your own image with bash and glibc 2.34+), `GAME_BINARY`, key path, paths,
`GAME_HOST` and `PEEKABOO_TELEMETRY_HOST`. Keep
`/etc/peekaboo/releases.d/my-game.prod-1.toml` root-owned and not group/world writable, and
make `root` match `GAME_RELEASES_ROOT`, the run/status/drain/stop paths match `.env`, and
`project`/`directory` match the Compose project and folder. If the release archive has no web
build, set `web = false` in the release config; the game site then returns 404 for static
paths while WebSockets and `/telemetry` still work.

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
```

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
stage my-game prod-1      # binary archive on stdin; prints the release result JSON
status my-game prod-1
rollback my-game prod-1
```

Everything else exits `2` before `sudo` runs. The release command's stdout and exit code
(`0` success, `3` refused, `4` waiting, `5` failed and rolled back, `6` rollback failed, `7`
bad archive, `8` busy, `1` error) pass through unchanged.

The `stage` secret handling:

- CI holds only the private SSH key for this command; the gate user has no Docker access.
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

Logs and status need `release.env` for Compose interpolation:

```sh
cd /opt/game-host
sudo docker compose --env-file .env \
  --env-file /var/lib/peekaboo-releases/my-game.prod-1/release.env logs -f game
sudo docker compose --env-file .env \
  --env-file /var/lib/peekaboo-releases/my-game.prod-1/release.env ps
sudo journalctl -u 'peekaboo-release@my-game.prod-1.*'
sudo peekaboo-ctl release probe --game my-game --server prod-1
```

Caddy mounts the whole release root read-only at the same path so `live/web` (a symlink to
the current release) resolves. The folder `<GAME_RELEASES_ROOT>/live` must exist (root:root
0755) before Caddy starts; staging a release creates it, or create it yourself if no release
has been staged. Start Caddy after the first release has created `release.env` (before that,
pass `GAME_RELEASE_ID=dev` for interpolation). The profile is enabled in `.env.example`;
remove `caddy` from `COMPOSE_PROFILES` to use the host Caddy or another proxy instead.

```sh
cd /opt/game-host
sudo docker compose --env-file .env \
  --env-file /var/lib/peekaboo-releases/my-game.prod-1/release.env \
  --profile caddy up -d --no-deps caddy
```

Staging is off by default (`Caddyfile` imports the comment-only `staging-disabled.caddy`).
To serve a staging game on the same Caddy, set up `/opt/game-host-staging` with its own
`.env` (`COMPOSE_PROFILES=` empty, own project name, `SERVER_ID`, `GAME_PUBLISH_PORT`,
`GAME_RELEASES_ROOT`, `GAME_RUN_DIR`, `GAME_KEY_FILE`, `release.toml` and tick timer) and
deploy it as a separate Compose project. Then set `STAGING_GAME_HOST`,
`STAGING_GAME_RELEASES_ROOT` and `STAGING_GAME_PUBLISH_PORT` in `/opt/game-host/.env`, create
`<staging root>/live` if needed, and start Caddy with
`-f docker-compose.yml -f docker-compose.staging.yml`. To turn staging off, start Caddy with
`docker-compose.yml` only and `--force-recreate`. Full steps are in
[host-a-game.md](../../docs/guides/host-a-game.md).

## Updates

- **Host tools and Peekaboo service:** keep them on the same release version. Update host
  tools with `sudo peekaboo-update-host-tools 0.2.0` (checks SHA-256; never restarts a game).
  Update the Peekaboo stack with its updater as in [docker.md](../../docs/guides/docker.md);
  live servers follow `latest`, never `edge`. A mismatch is a warning, not a blocker.
- **Game runtime image:** images are pinned by digest in `.env`. Build and push the new runtime
  image, pull it on the host (`sudo docker pull <image>@sha256:...`), update
  `GAME_RUNTIME_IMAGE` in `.env`, then run
  `sudo peekaboo-ctl release restart --game my-game --server prod-1` (the release tool does
  `--pull never`). The same release files are reused; the container is recreated with the new
  image after the drain check. Rerun the release config check if paths changed.
- **Caddy image:** pin the new digest in `CADDY_IMAGE`, pull it, then recreate Caddy with
  the command above (add `-f docker-compose.staging.yml` when staging is on).
- **Docker daemon:** enable `live-restore` and log limits in `/etc/docker/daemon.json`
  (`{"live-restore": true, "log-driver": "json-file", "log-opts": {"max-size": "10m", "max-file": "3"}}`),
  then restart Docker. Live restore keeps containers running across Docker patch updates and
  daemon reloads only; larger upgrades and host reboots stop games, so plan a maintenance window
  or drain/hold first. The compose template also sets per-container log limits.

## Clean stop, reboot and `/run`

`stop-entrypoint.sh` is the container entrypoint. On `SIGTERM`/`SIGINT` (including
`docker stop`, Docker daemon shutdown and a host reboot) it writes `$GAME_STOP_FILE`, waits up to
`GAME_STOP_TIMEOUT` seconds for the game to exit, then sends `SIGTERM` and passes on the game's
exit code. It deletes a stale stop file when a new container starts, so a stop left from the
previous run cannot stop the next one. Keep `GAME_STOP_GRACE_PERIOD` at least
`GAME_STOP_TIMEOUT` plus the up-to-5-second post-SIGTERM wait (default 15s). `/run/my-game` is
created at boot by `tmpfiles.d` for `GAME_UID:GAME_GID` (use `--run-dir /run/my-game` with the
host installer, or `tmpfiles.d.example`) before Docker starts containers.

The release tool owns the drain and stop protocol too; a waiting release leaves the drain
file in place until the game reports ready and the game decides when that is
([releases.md](../../docs/reference/releases.md)). It recovers interrupted transactions at
the next tick. If you stop the game on purpose, stop its tick timer too.

## Backups and recovery

Back up `/etc/peekaboo/releases.d`, `/etc/peekaboo/adapters.d`, `/opt/game-host/.env` and the
key files with your normal host configuration backup; they contain secrets and private paths.
Peekaboo's own database backup and restore is documented in [backups.md](../../docs/guides/backups.md)
and the Docker volume variant in [docker.md](../../docs/guides/docker.md). `/var/lib/peekaboo-releases`
can be recreated from the game's release archives, but keeping its `state.json` helps diagnose a
failed apply; the Caddy certificate data lives in the `caddy_data` volume.

After a reboot, check that `/run/my-game` exists with the game uid, the game container is
healthy, the tick timer recovered any interrupted apply, and the game reconnected to Peekaboo.
The game runs and reconnects without Peekaboo; if Peekaboo is unavailable the game keeps
serving.

## Removal

```sh
sudo systemctl disable --now peekaboo-release-tick@my-game.prod-1.timer
cd /opt/game-host
sudo docker compose --env-file .env \
  --env-file /var/lib/peekaboo-releases/my-game.prod-1/release.env down
sudo rm -rf /opt/game-host
sudo rm -f /etc/peekaboo/releases.d/my-game.prod-1.toml \
  /etc/peekaboo/adapters.d/my-game.prod-1.toml /etc/peekaboo/keys/my-game.prod-1.json
```

Remove the `d /run/my-game ...` line from `/etc/tmpfiles.d/peekaboo-games.conf` (delete the
file if it is empty; re-running the installer without `--run-dir` leaves existing entries in
place unless `--game-user` is given explicitly), remove the `authorized_keys` line and the matching sudoers lines (edit with `visudo`),
and optionally
remove `/var/lib/peekaboo-releases/my-game.prod-1`. To remove the host tools and shared
network, follow the uninstall section of [docker-host.md](../../docs/guides/docker-host.md); it
keeps releases, configs and the network unless the matching `--purge-*` / `--remove-network`
flags are given.

## Open items to confirm in trial

- **Outgoing network blocking:** the template does not block the game container's outgoing
  network (for example with a systemd slice and `IPAddressDeny`). Confirm what is needed in a
  trial before adding it.
- **Caddy in a container as default:** still open. The template ships a `caddy` service behind
  the `caddy` profile and `.env.example` enables it; clear `COMPOSE_PROFILES` and use the host
  Caddy or another proxy if preferred, with the same game site and `/telemetry` routes. The
  game host, telemetry host and game port are configurable through `.env`.
- **VM checks:** verify `docker stop` and a host reboot record no crash (the stop entrypoint),
  the `/run` folder is recreated at boot, a release deploy during a match waits for drain, a
  rollback works, the game survives Peekaboo being stopped, and removal leaves no timers.
