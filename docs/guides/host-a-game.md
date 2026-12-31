# Host a game server in Docker

This guide runs one game server in a container from a release archive, with Peekaboo on the
same host (or on the shared Docker network), optional Caddy serving the game page, WebSockets
and telemetry, clean stops for releases and reboots, and CI deployments over a restricted SSH
key. The starting
point is [`deploy/host-template/`](../../deploy/host-template/): copy it to `/opt/game-host` and
fill in the placeholders. The short checklist is in
[`staging.md`](../../deploy/host-template/staging.md).

Game releases are deployed with `peekaboo-ctl release`, **not** with `docker compose up`. The
release tool writes `release.env` (`GAME_RELEASE_ID`), switches the release files, waits for the
game to drain, stops it cleanly through the stop file, starts the new release and checks its
health. See [releases.md](../reference/releases.md) for the release protocol and exit codes.

## 1. What the template contains

| File | Purpose |
|---|---|
| [`docker-compose.yml`](../../deploy/host-template/docker-compose.yml) | `game` service, optional `caddy` service (profile `caddy`), shared network, limits and healthcheck |
| [`docker-compose.staging.yml`](../../deploy/host-template/docker-compose.staging.yml) | Caddy override that adds the staging game site |
| [`.env.example`](../../deploy/host-template/.env.example) | ids, pinned image digests, paths, ports, hostnames, UID/GID, stop timeouts, limits |
| [`Caddyfile`](../../deploy/host-template/Caddyfile) | telemetry site and `GAME_HOST` game site (web files, WebSockets, `/telemetry` with the same limits as `deploy/caddy/peekaboo.caddy`) |
| [`staging.caddy`](../../deploy/host-template/staging.caddy), [`staging-disabled.caddy`](../../deploy/host-template/staging-disabled.caddy) | staging site when enabled; comment-only default import |
| [`release.toml.example`](../../deploy/host-template/release.toml.example) | release config for `my-game`/`prod-1`; matches the `.env` defaults |
| [`stop-entrypoint.sh`](../../deploy/host-template/stop-entrypoint.sh) | turns `SIGTERM` into the game stop file and waits for the game |
| [`Dockerfile.game`](../../deploy/host-template/Dockerfile.game) | Debian 12 runtime image recipe (glibc 2.36, bash) |
| [`tmpfiles.d.example`](../../deploy/host-template/tmpfiles.d.example) | recreates `/run/my-game` at boot |
| [`release-gate`](../../deploy/host-template/release-gate), [`release-gate.sudoers`](../../deploy/host-template/release-gate.sudoers), [`authorized_keys.example`](../../deploy/host-template/authorized_keys.example) | restricted SSH deployment key for CI |
| [`staging.md`](../../deploy/host-template/staging.md) | short setup, update, recovery and removal checklist |

The game container runs read-only, as a non-root numeric user, with all capabilities dropped,
`no-new-privileges`, memory/CPU/process limits, its port published on host loopback only, and
the server key mounted read-only. It never mounts the Docker socket. The template does not
modify firewalls or iptables.

## 2. Requirements

- A Docker host with the host tools from [docker-host.md](docker-host.md): `peekaboo-ctl`, the
  helper socket, release units, shared Docker network (`peekaboo` by default) and the optional
  image updater. Docker Compose **2.24.4+**.
- Peekaboo running with access to that shared network, for example the Compose stack in
  [docker.md](docker.md) with `docker-compose.shared-network.yml`. Register the game, server
  and manifest there, and set `containerized = true` for the game id.
  A Peekaboo installed as a systemd service listens on loopback only, so a game container cannot
  reach it: use the Compose stack for games in Docker.
- A game server that writes the status file at least every 2 seconds and exits cleanly when the
  stop file appears. How it reacts to the drain file is up to the game. The template's `command`
  has the arguments of `examples/minimal-game`; change them to suit your game. Keep the `--`
  after the binary for Godot, which hides earlier arguments from the game, and remove it if your
  engine does not accept it.
- A runtime image pinned by digest with bash and glibc 2.34 or newer. Build one from
  `Dockerfile.game` (Debian 12 bookworm, glibc 2.36) for the architecture of your game binary.
- A server key file created by `peekaboo server add`/`rotate-key`, readable by the game uid
  (default `10002`).

## 3. Prepare the host

Install the host tools and create the game's runtime folder so it exists after every reboot:

```sh
sudo deploy/install-docker-host.sh --run-dir /run/my-game --game-user 10002 --yes
```

Pick a number that no account on the host uses (`getent passwd 10002` prints nothing). An account
with the same number, such as a CI deploy user, could read the game's key.

`--run-dir` writes `d /run/my-game 0755 10002 10002 -` to
`/etc/tmpfiles.d/peekaboo-games.conf` and applies it now. To add the folder later without
rerunning the installer, install [`tmpfiles.d.example`](../../deploy/host-template/tmpfiles.d.example)
as `/etc/tmpfiles.d/peekaboo-games.conf` and run
`sudo systemd-tmpfiles --create /etc/tmpfiles.d/peekaboo-games.conf`. The same uid/gid must
match `GAME_UID`/`GAME_GID` in `.env`. The game container mounts this folder read-write at the
same path and creates the status, drain and stop files there.

For Docker itself, enable `live-restore` and log limits in `/etc/docker/daemon.json`:

```json
{
  "live-restore": true,
  "log-driver": "json-file",
  "log-opts": {"max-size": "10m", "max-file": "3"}
}
```

Restart Docker after editing it. `live-restore` keeps containers running while the Docker
daemon is upgraded or reloaded; it does not cover larger host or Docker upgrades or a host
reboot, which stop games, so plan a maintenance window (drain or hold first). The compose
template also sets per-container log limits.

## 4. Build and pin the game runtime image

The template's `GAME_RUNTIME_IMAGE` must be a digest, not a moving tag. `Dockerfile.game`
provides a minimal Debian 12 runtime; push it to your registry and update `.env`:

```sh
docker build -f Dockerfile.game -t registry.example.com/my-game-runtime:1 .
docker push registry.example.com/my-game-runtime:1
docker buildx imagetools inspect registry.example.com/my-game-runtime:1
# Set in .env:
# GAME_RUNTIME_IMAGE=registry.example.com/my-game-runtime@sha256:<manifest-digest>
```

Your own image works if it has bash (the healthcheck uses bash's `/dev/tcp` and the entrypoint
is `/bin/bash`), glibc 2.34 or newer plus the runtime libraries for the Godot export, and can
run as `GAME_UID:GAME_GID`. The release tool runs Compose with `--pull never`, so pull a new
digest on the host (`docker pull IMAGE@sha256:...`) before restarting the game with it.

## 5. Configure the template and Peekaboo

```sh
sudo install -d -m 0755 /opt/game-host
sudo cp deploy/host-template/{docker-compose.yml,docker-compose.staging.yml,Caddyfile,staging.caddy,staging-disabled.caddy,stop-entrypoint.sh} /opt/game-host/
sudo install -m 0600 deploy/host-template/.env.example /opt/game-host/.env
sudoedit /opt/game-host/.env
sudo install -m 0644 deploy/host-template/release.toml.example \
  /etc/peekaboo/releases.d/my-game.prod-1.toml
```

Edit `/opt/game-host/.env` for your game. The important values:

- `GAME_ID`, `SERVER_ID`, `COMPOSE_PROJECT_NAME`, `GAME_RELEASES_ROOT`, `GAME_RUN_DIR`,
  `GAME_STATUS_FILE`, `GAME_DRAIN_FILE`, `GAME_STOP_FILE`, `GAME_KEY_FILE`,
  `GAME_BINARY`, `GAME_PORT`/`GAME_PUBLISH_PORT` and `GAME_MATCH_SECONDS`.
- `GAME_RUNTIME_IMAGE` pinned by digest, `GAME_UID`/`GAME_GID`, resource limits, and
  `GAME_STOP_TIMEOUT`/`GAME_STOP_GRACE_PERIOD`.
- `PEEKABOO_URL` (default `ws://peekaboo:18788/v1/server` on the shared network),
  `PEEKABOO_NETWORK`, `GAME_HOST` and `PEEKABOO_TELEMETRY_HOST`.
- `CADDY_IMAGE` pinned by digest and `COMPOSE_PROFILES`. Leave `COMPOSE_PROFILES=caddy` to run
  the template's Caddy container, or remove `caddy` to use the host Caddy or another proxy.
  When no Caddy container is used, the Caddy values may stay unset.

Keep `release.toml` consistent with `.env`: `root` matches `GAME_RELEASES_ROOT`, the game file
paths match, and `[compose] project`/`directory` match the Compose project and `/opt/game-host`.
Set `web = false` if your archive has no `web/` folder. The file must be root-owned and not
group/world writable. Register the game server in Peekaboo, write its key to `GAME_KEY_FILE`
(readable by `GAME_UID`, for example `root:10002` mode `0640`), add the manifest, and set
`containerized = true` for the game id in the config as described in [docker.md](docker.md).
Register dashboard controls and enable the release tick timer:

```sh
tmp="$(mktemp)"
rm -f "$tmp"
sudo peekaboo-ctl release adapter --game my-game --server prod-1 | sudo tee "$tmp" >/dev/null
sudo peekaboo-ctl adapter add "$tmp"
sudo rm -f "$tmp"
sudo systemctl enable --now peekaboo-release-tick@my-game.prod-1.timer
```

The tick timer applies a waiting release when the game is drained and recovers an interrupted
apply after a reboot. If you stop the game on purpose, stop its tick timer too.

## 6. Set up the release gate for CI

CI needs only an SSH key that can stage, inspect and roll back releases; it gets no shell and no
Docker access.

1. Create a dedicated `deploy` user with no Docker group and no other sudo rules.
2. Install `release-gate` as `/usr/local/sbin/peekaboo-release-gate` (root:root 0755).
3. Edit [`release-gate.sudoers`](../../deploy/host-template/release-gate.sudoers) with your
   user and exact `(game, server)` ids, then install it with
   `sudo visudo -f /etc/sudoers.d/peekaboo-release-gate`. Each line is one exact absolute
   command (`release stage`, `release status`, `release rollback`) with no wildcards or optional
   arguments; add three lines per additional game/server. `env_reset`, `!setenv` and `!use_pty`
   are set; `NOEXEC` is not used because the release tool runs Docker and systemd commands.
4. Put the CI public key in `~deploy/.ssh/authorized_keys` (file 0600, directory 0700) with the
   `restrict,command="/usr/local/sbin/peekaboo-release-gate"` prefix shown in
   [`authorized_keys.example`](../../deploy/host-template/authorized_keys.example). Keep the
   private key only in CI; optionally add `from="..."` for your CI egress addresses.

The forced command reads `SSH_ORIGINAL_COMMAND` and accepts exactly:

```text
stage <game> <server>      # archive on stdin
status <game> <server>
rollback <game> <server>
```

Any other verb, extra argument, option, dash, control character or invalid id is rejected with
exit `2` before `sudo` runs. The gate never uses `eval` and does not accept file paths. `stage`
reads the archive from stdin and the release tool validates and unpacks it under its own
limits. The release command's stdout JSON and exit code (`0` success, `3` refused, `4` waiting,
`5` failed and rolled back, `6` rollback failed, `7` bad archive, `8` busy, `1` error) pass
through unchanged. The key cannot run Docker, read the server key or change `.env`.

Test the key:

```sh
ssh -i ci-release-key deploy@host status my-game prod-1
```

## 7. First deploy with the example game

Build a release archive with the release tool. The example game's script exports the Linux
Server preset (and Web unless `--no-web`), runs `peekaboo-ctl release pack` and writes
`dist/example/minimal-game-example.tar`:

```sh
./examples/minimal-game/release.sh
ssh -i ci-release-key deploy@host stage my-game prod-1 \
  < dist/example/minimal-game-example.tar
ssh -i ci-release-key deploy@host status my-game prod-1
```

The archive contains `release.json`, `server/minimal-game.x86_64` (the binary embeds
`peekaboo.json`) and `web/`. For your own game use the same `release pack --server DIR [--web
DIR] --commit SHA --out FILE` command. `stage` prints a result JSON and exits `0` with
`result: "staged"` (or `4`/`waiting` etc. only if combined with apply locally). After staging,
the tick timer applies the waiting release when the game is drained; to apply immediately from
an admin shell on the host:

```sh
sudo peekaboo-ctl release apply --game my-game --server prod-1
sudo peekaboo-ctl release status --game my-game --server prod-1
```

`apply` writes the drain file and leaves it in place while a release is waiting; the game
decides when it is ready (for example after the current match). Peekaboo sets no time limit.
Then `apply` writes the stop file, turns off the restart policy for the stop, stops the
container, starts the new release and checks the healthcheck. See
[releases.md](../reference/releases.md) for the drain rules and choices. A failed release is
rolled back automatically (`5`) or reports `rollback_failed` (`6`). A hold set with
`release hold set` or `peekaboo-ctl hold set` pauses applies until cleared.

### Confirm the new build is reporting

After `apply`, check that the game reconnected with the new build. `peekaboo server status`
runs inside the Peekaboo container (or as the native `peekaboo` user with `sudo -u peekaboo`)
so it can read the database and query the service's status socket. Exit `3` means the server is
not connected yet, hello has not arrived or it is unresponsive; exit `4` means the Peekaboo
service itself is not running; exit `1` is a database or socket error.

```sh
expected_build=abc123
for attempt in $(seq 1 30); do
  code=0
  out=$(cd /opt/game-host && sudo docker compose exec -T peekaboo peekaboo server status \
    --game my-game --id prod-1 --json) || code=$?
  if [ "$code" -eq 0 ] &&
     [ "$(printf '%s' "$out" | jq -r '.status')" = "connected" ] &&
     [ "$(printf '%s' "$out" | jq -r '.connected')" = "true" ] &&
     [ "$(printf '%s' "$out" | jq -r '.build_id')" = "$expected_build" ]; then
    echo "connected to build $expected_build"
    break
  fi
  case "$code" in
    3) echo "not connected yet: $(printf '%s' "$out" | jq -r '.message')" ;;
    4) echo "peekaboo service is not running yet" ;;
    0) echo "connected with build $(printf '%s' "$out" | jq -r '.build_id // "unknown"'), want $expected_build" ;;
    *) echo "status failed with exit $code: $out" ;;
  esac
  if [ "$attempt" -eq 30 ]; then
    echo "build $expected_build did not report connected" >&2
    exit 1
  fi
  sleep 2
done
```

The build fields are the last known values and remain set with `"connected": false` after a
disconnect, so always check both `.status`/`.connected` and `.build_id`.

### Game domain and DNS

Set `GAME_HOST` to the game's public hostname (for example `game.example.com`) and
`PEEKABOO_TELEMETRY_HOST` to the telemetry hostname. Point DNS records for both names at the
host; Caddy obtains and renews TLS certificates for both. The game site serves the current
release's `web/` files at `https://GAME_HOST/`, `/telemetry` on the same origin with the limits
below, and WebSocket upgrades on any path (the example client uses `/ws`) to the game on
`127.0.0.1:GAME_PUBLISH_PORT`. Telemetry on `PEEKABOO_TELEMETRY_HOST` stays as before.

### First start

Caddy mounts the whole release root read-only at the same path so it follows the `live/web`
symlink when a release switches. The folder `<GAME_RELEASES_ROOT>/live` must exist before
Caddy starts (root:root, mode 0755). Staging a release with `peekaboo-ctl release` creates it;
if no release has been staged yet, create it yourself:

```sh
sudo install -d -m 0755 -o root -g root /var/lib/peekaboo-releases/my-game.prod-1/live
```

Start the template's Caddy container once the first release has created `release.env` (skip
this if you use host Caddy):

```sh
cd /opt/game-host
sudo docker compose --env-file .env \
  --env-file /var/lib/peekaboo-releases/my-game.prod-1/release.env \
  --profile caddy up -d --no-deps caddy
```

Before any release is staged there is no `release.env`; pass any `GAME_RELEASE_ID` value for
that command instead (`sudo env GAME_RELEASE_ID=dev docker compose --env-file .env --profile
caddy up -d --no-deps caddy`).

Caddy has the same `/telemetry` limits on both hostnames as `deploy/caddy/peekaboo.caddy`
(32 KiB body, POST/OPTIONS, `405` for other methods, `log_skip`, `X-Peekaboo-Client-IP`
overwritten from the peer). COOP/COEP headers are only in the `Caddyfile` as comments for
threaded web exports that need SharedArrayBuffer; uncomment them there.

### If web = false

With `web = false` in `release.toml`, or before a release with `web/` is deployed, there is
no `live/web` link: the game site returns 404 for static paths. WebSockets and `/telemetry`
still work. The template has no `try_files` fallback.

### Firewall

Caddy uses `network_mode: host`, so the host firewall filters ports 80 and 443 like any other
host process; open them there (for example in UFW) for ACME certificates and player traffic.
The game port is published on loopback only; do not open it. If you use the host Caddy or
another proxy instead, clear `caddy` from `COMPOSE_PROFILES` and give it the same routes and
`/telemetry` limits, pointing telemetry at `127.0.0.1:8789`.

### Staging on and off

Staging is off by default: the `Caddyfile` imports `staging-disabled.caddy`, a comment-only
file that is always mounted. To serve a staging game on the same Caddy:

1. Set up `/opt/game-host-staging` as a second copy of the template with its own `.env`:
   `COMPOSE_PROFILES=` (empty, no Caddy), own `COMPOSE_PROJECT_NAME`, `SERVER_ID`,
   `GAME_PUBLISH_PORT` (for example `9081`), `GAME_RELEASES_ROOT`, `GAME_RUN_DIR`,
   `GAME_KEY_FILE`, `release.toml` and tick timer (`peekaboo-release-tick@my-game.staging-1.timer`).
   Deploy it as a separate Compose project with the same release commands.
2. In `/opt/game-host/.env` set `STAGING_GAME_HOST`, `STAGING_GAME_RELEASES_ROOT` (the staging
   release root) and `STAGING_GAME_PUBLISH_PORT` (the staging loopback port). Create
   `<staging root>/live` (root:root 0755) first if no staging release has been staged.
3. Start Caddy with the staging override:

```sh
cd /opt/game-host
sudo docker compose --env-file .env \
  --env-file /var/lib/peekaboo-releases/my-game.prod-1/release.env \
  -f docker-compose.yml -f docker-compose.staging.yml \
  --profile caddy up -d --no-deps caddy
```

The staging site uses the same game site layout and its own hostname. To turn staging off,
start Caddy with `docker-compose.yml` only again, adding `--force-recreate` so the container
no longer mounts the staging files and root.

## 8. Rollback, holds and status

```sh
ssh -i ci-release-key deploy@host rollback my-game prod-1
```

Rollback is immediate by default and refuses while a release is waiting, when there is no
previous release, or when the previous files no longer match their manifest. To wait for a
drain (for example after a bad but still running release), use
`sudo peekaboo-ctl release rollback --game my-game --server prod-1 --if-drained`. A successful
rollback clears `previous`; a repeat reports `rolled_back` with `changed: false`.

Useful commands:

```sh
sudo peekaboo-ctl release status --game my-game --server prod-1
sudo peekaboo-ctl release probe --game my-game --server prod-1
sudo peekaboo-ctl release discard --game my-game --server prod-1
sudo peekaboo-ctl release hold set --game my-game --server prod-1
sudo peekaboo-ctl release hold clear --game my-game --server prod-1
```

Holds persist across reboot. `apply` returns `waiting/held` (exit `4`) while held; `rollback`
and `restart` are refused (`3`) unless `--override-hold` is passed to rollback. A waiting
release can still be discarded.

## 9. Logs

The release config's `env_file` and `release.env` supply `GAME_RELEASE_ID` to Compose; pass both
`--env-file` flags to Compose commands you run by hand:

```sh
cd /opt/game-host
sudo docker compose --env-file .env \
  --env-file /var/lib/peekaboo-releases/my-game.prod-1/release.env ps
sudo docker compose --env-file .env \
  --env-file /var/lib/peekaboo-releases/my-game.prod-1/release.env logs -f game
sudo docker compose --env-file .env \
  --env-file /var/lib/peekaboo-releases/my-game.prod-1/release.env logs caddy
sudo journalctl -u 'peekaboo-release@my-game.prod-1.*'
```

Add `-f docker-compose.staging.yml` to the Caddy command when you started it with the
staging override.

The healthcheck runs inside the container: a bash loop checks `/proc/net/tcp` and
`/proc/net/tcp6` for a listening socket (state `0A`) on `GAME_PORT`, with no network connection.
It fails when the game process is not listening even if Docker's host port proxy still accepts a
connection. `docker compose ps` shows `healthy` or `unhealthy`.

## 10. Updates

**Host tools and Peekaboo.** Update the host tools to a release with
`sudo peekaboo-update-host-tools VERSION` (or `sudo deploy/update-host-tools.sh VERSION`). It
verifies SHA-256, updates `peekaboo-ctl`, units, release helpers and deploy assets, keeps
config, releases and holds, and never restarts a game. Update the Peekaboo stack with its
updater as described in [docker.md](docker.md#automatic-updates). Live servers follow
`latest`; `edge` is for test hosts only. A version mismatch between host tools and the service
is reported in the updater status and logs but never blocks releases. Host tools follow
GitHub releases (there is no `edge` build of host tools).

**Game runtime image.** Update the digest in `/opt/game-host/.env`, pull it on the host, then
use the release tool to restart the current release so it is recreated with the new image:

```sh
sudo docker pull registry.example.com/my-game-runtime@sha256:<new-digest>
sudoedit /opt/game-host/.env
sudo peekaboo-ctl release restart --game my-game --server prod-1
```

`restart` uses the same drain, stop and health checks as an apply and reuses the current
release files. Without `--force` it waits for a drain; `restart --force` skips that wait. The
release tool never pulls images, and changing `.env` alone does not recreate the container.

**Caddy image.** Pin a new digest in `CADDY_IMAGE`, pull it, then recreate only Caddy with the
Compose command from section 7 (add `-f docker-compose.staging.yml` when staging is on).
**Docker daemon and host updates** are covered by the `live-restore` note in section 3; do
larger upgrades in a maintenance window.

## 11. Backups, recovery and removal

Back up Peekaboo with its own backup commands ([backups.md](backups.md) and
[docker.md](docker.md#9-backup-restore-and-upgrade)). Back up `/etc/peekaboo/releases.d`,
`/etc/peekaboo/adapters.d`, `/opt/game-host/.env`, the server key file and any host config in
your normal configuration backup; they contain secrets and private paths. Keep the
`/var/lib/peekaboo-releases/my-game.prod-1/state.json` and `release.json` records if you need to
diagnose an interrupted apply; release archives can be rebuilt from source, and the Caddy
certificate data lives in the `caddy_data` volume.

After a host reboot:

- `tmpfiles.d` recreates `/run/my-game` owned by the game uid before Docker starts containers.
- The game container starts, `stop-entrypoint.sh` removes any stale stop file from the
  previous stop, and the game serves again.
- The release tick timer recovers an interrupted transaction and brings the current release
  back if it is not running.
- If Peekaboo was stopped or is missing, the game still runs; a game started while Peekaboo is
  absent reconnects when Peekaboo returns. Stopping Peekaboo mid-game does not stop games.

On a disposable VM, verify `docker stop` and a host reboot record a clean shutdown rather than
a crash, a deploy during a match waits for the drain, a release with a broken server rolls
back, and the game reconnects after Peekaboo restarts.

To remove the game server: disable its tick timer, run `docker compose ... down` in
`/opt/game-host` (do not add `-v` unless you also want to delete the Caddy volume), remove
`/opt/game-host`, the release config, adapter, key file, the `/run/my-game` tmpfiles line and
the game's release folder, and remove the CI key from `~deploy/.ssh/authorized_keys` and its
lines from `/etc/sudoers.d/peekaboo-release-gate` with `visudo`. If you ran staging, remove
its `/opt/game-host-staging`, timer, release config, key, run folder and release folder too.
To remove the host tools and
shared network, use the uninstall section of [docker-host.md](docker-host.md); it keeps
configs, releases and the network unless the matching `--purge-*` or `--remove-network` flags
are given. Rotate or delete the Peekaboo server key if the server is retired.

## 12. Open items to confirm in a trial

These are deliberately not fixed in the template yet:

- **Outgoing network blocking.** The template does not restrict the game container's outbound
  network (for example with a systemd slice and `IPAddressDeny`). Decide whether to add it
  after a trial; it is not configured here.
- **Caddy in a container as the default.** The `caddy` service is behind the `caddy` profile
  and enabled in `.env.example`, but whether it should be the default for every host is still
  open. To use the host Caddy or another reverse proxy, clear `caddy` from `COMPOSE_PROFILES`
  and give it the same game site and `/telemetry` routes. The game host, telemetry host and
  game port are configurable through `.env`.
- **VM verification.** The template's stop entrypoint is tested directly by
  `scripts/test-host-template.sh`; the Docker/VM checks above (reboot, `docker stop`, network
  policy and sandbox settings) still need a trial on a real host or VM.
