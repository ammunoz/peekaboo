# Docker Compose deployment

Run Peekaboo, its admin proxy and Tailscale Serve from one `docker-compose.yml` and a single
`.env`, while game servers stay under systemd on the host or run in their own containers. The
native systemd install is described in [deployment.md](deployment.md).

## 1. When to use it

Use this guide for a quick install that covers monitoring, game commands and alerts:

- `net` owns one network namespace; `peekaboo`, `relay` and `tailscale` join it.
- `relay` publishes the game-agent and telemetry listeners on host loopback only.
- `tailscale` serves the dashboard over HTTPS on Tailscale, or over HTTP on Headscale without
  certificates.
- `backup` runs `peekaboo backup` hourly when the newest archive is over 23 hours old.

The dashboard's restart/rollback/hold buttons (`peekaboo-ctl` and adapters) and the image update
status need the optional helper override described in
[Dashboard controls with Docker-host tools](#dashboard-controls-with-docker-host-tools). For
integrating a game with the addon, see the [worked example](worked-example.md).

## 2. Requirements

- Docker Engine **29+** (it starts the namespace owner before its dependants after a reboot) and
  Docker Compose **2.23.1+** (inline `configs` with `content`). Docker Compose **2.24.4+** is
  needed for the shared-network override (`docker-compose.shared-network.yml`). Podman is not
  supported because `podman-compose` does not support `configs`.
- Docker enabled at boot, so the stack returns after a VM reboot.
- `/dev/net/tun` on the host. If it is missing, Tailscale exits; it does not fall back.
- A tailnet with **MagicDNS** enabled: Tailscale, or a self-hosted Headscale server. On Tailscale
  enable **HTTPS certificates** and an ACL that allows your admin devices to reach the server on
  **TCP 8443 only**. On Headscale set `TAILSCALE_LOGIN_SERVER` and, unless your Headscale issues
  certificates, `TAILSCALE_PROTOCOL=http`.
- A **non-ephemeral** auth key for that control server. Tailscale keys are normally tagged;
  Headscale pre-auth keys work too. The browser device that opens the dashboard must belong to a
  user, not a tag.
- Host loopback ports `8788` and `8789` free. A native Peekaboo install uses the same ports.

## 3. Install

Copy and fill in `.env` first:

```sh
cp .env.example .env
# Edit .env: set TS_AUTHKEY, TAILSCALE_HOST and PEEKABOO_ADMIN.
# For Headscale also set TAILSCALE_LOGIN_SERVER and TAILSCALE_PROTOCOL=http.
```

Then pick one of two paths: the published image is the default, and the
[source build](#source-build) is for local changes or when no image is available.

### Registry image

```sh
docker compose pull && docker compose up -d --force-recreate
```

The default image is `ghcr.io/ammunoz/peekaboo:latest`, and live servers should follow `latest`
(for example `PEEKABOO_CHANNEL=ghcr.io/ammunoz/peekaboo:latest`). Pin a version instead by
setting `PEEKABOO_IMAGE=ghcr.io/ammunoz/peekaboo:0.3.1` in `.env` (or
`PEEKABOO_IMAGE=ghcr.io/ammunoz/peekaboo:0.3` to follow patch releases on that line while it is
the highest full release; pin exact versions on an older maintenance line). `latest`
and the `X.Y` image tag move only when the highest full release is published, never for a
pre-release or an older release line. Pre-release tags (for example `v0.2.0-rc1`) publish only
their versioned image tag (`0.2.0-rc1`) and a pre-release GitHub release; the GitHub release
marked latest follows the same rule as the image tag. A pinned version tag does not move.

`edge` is rebuilt from `main` and can include unreleased changes and database migrations that
cannot be rolled back. Use `edge` on test servers only, not on live servers.

The compose file only pulls the image; it never builds from the checkout. If the pull fails,
the stack does not start. Upgrade with `docker compose pull` rather than relying on `up -d` to
fetch a newer image.

### Source build

Build and start from this checkout:

```sh
docker compose -f docker-compose.yml -f docker-compose.build.yml up -d --build
```

The build override runs `peekaboo` and `backup` from `peekaboo:local` and ignores
`PEEKABOO_IMAGE`. Use `--build` after pulling source changes; without it, Compose uses the
existing local image. To stay on source builds, put
`COMPOSE_FILE=docker-compose.yml:docker-compose.build.yml` in `.env`. Otherwise a plain
`docker compose up -d` switches back to the published image.

Either path starts the default profile services, including `tailscale`, so set `TS_AUTHKEY`
first. `TAILSCALE_HOST` is the full tailnet name (for example
`peekaboo.your-tailnet.ts.net`); the compose file appends `:8443`. `TS_AUTHKEY` can be blanked
after the first start because Tailscale state is kept in the `tailscale` volume.

Check the stack with `docker compose ps`: `peekaboo` becomes healthy and `relay` runs. The
dashboard is served at `https://<TAILSCALE_HOST>:8443` to a user-owned device on the tailnet
(a browser on a tagged device has no user identity and gets 401). With
`TAILSCALE_PROTOCOL=http` the address is `http://<TAILSCALE_HOST>:8443` instead. Check the
running version with:

```sh
docker compose exec peekaboo peekaboo version
```

### Headscale

Headscale runs the control server and all devices still use the Tailscale client. Set these
values in `.env`:

```sh
TS_AUTHKEY=<Headscale pre-auth key>
TAILSCALE_HOST=peekaboo.your-headscale-domain
PEEKABOO_ADMIN=<Headscale login>
TAILSCALE_LOGIN_SERVER=https://headscale.example.com
TAILSCALE_PROTOCOL=http
```

`PEEKABOO_ADMIN` must match the `Tailscale-User-Login` header, which for Headscale is the
user's login name (not an email unless that is the login). `TAILSCALE_LOGIN_SERVER` is passed
to `tailscale up --login-server`. Leave `TAILSCALE_PROTOCOL` unset or `https` if your Headscale
is configured with a DNS certificate provider and issues certificates; otherwise use `http`.

Changing `TAILSCALE_LOGIN_SERVER` on an existing install needs fresh node state for the new
control server. With the default compose project name, reset only the Tailscale volume:

```sh
docker compose rm -sf tailscale
docker volume rm peekaboo_tailscale
docker compose up -d tailscale
```

HTTP mode serves plain HTTP inside the WireGuard-encrypted tailnet. Peekaboo accepts mutations
only from the exact `http://<TAILSCALE_HOST>:8443` origin and omits the `Secure` cookie flag in
this mode. Do not expose port 8443 outside the tailnet or put the HTTP address behind a
non-tailnet proxy.

For a small VPS, build on a larger machine and copy the image without building on the VPS:

```sh
# build host
docker build -t peekaboo:local .
docker save peekaboo:local | ssh vps docker load

# VPS, in the repository checkout with .env filled in
PEEKABOO_IMAGE=peekaboo:local docker compose up -d
```

Set `PEEKABOO_IMAGE=peekaboo:local` (in `.env` or on the command line) so Compose uses the
loaded image instead of pulling the registry image. Do not use the build override on the VPS.
Alternatively `docker save ghcr.io/ammunoz/peekaboo:0.3.1 | ssh vps docker load` after
`docker pull` to transfer a released image under its registry name.

The published host ports are loopback-only (`127.0.0.1:8788` for game servers, `127.0.0.1:8789`
for telemetry). With Docker's default `userland-proxy`, host systemd games reach the agent at
`127.0.0.1:8788`.

### Dashboard controls with Docker-host tools

The Compose stack can reach a host-installed `peekaboo-ctl` helper without mounting the Docker
socket into the `peekaboo` service. Install and configure the host tools first with
[`deploy/install-docker-host.sh`](docker-host.md) (the default `--helper-user 10001`
matches the image's uid/gid `10001`; game containers use `--game-user`, default `10002`),
register adapters with `peekaboo-ctl adapter add` or `peekaboo-ctl release adapter`, and keep
the helper socket running (`systemctl enable --now peekaboo-ctl.socket`). The helper must allow
uid `10001`, and its socket `/run/peekaboo-ctl/control.sock` (root:gid `10001`, mode `0660`)
must be readable by that uid. Do not remap the service user: root-owned adapter and release
files would look foreign.

Enable the opt-in override by adding the Compose files in `.env`:

```sh
# helper controls and update status only
COMPOSE_FILE=docker-compose.yml:docker-compose.helper.yml

# with the shared Docker network override too
COMPOSE_FILE=docker-compose.yml:docker-compose.helper.yml:docker-compose.shared-network.yml

# source build with helper controls
COMPOSE_FILE=docker-compose.yml:docker-compose.build.yml:docker-compose.helper.yml
```

The same files work on the command line, for example
`docker compose -f docker-compose.yml -f docker-compose.helper.yml up -d`. Put the entries in
the order shown; `docker compose` in the project directory then uses them for every command,
including the updater. `docker-compose.helper.yml` changes only the `peekaboo` service: it runs
`serve --config /etc/peekaboo/peekaboo.toml` (without the image's two empty
`--helper-socket ""` and `--adapters-dir ""` flags) and mounts these host paths read-only:

| Host path | Container path | Purpose |
|---|---|---|
| `/run/peekaboo-ctl` | `/run/peekaboo-ctl` | helper socket (`control.sock`) |
| `/etc/peekaboo/adapters.d` | `/etc/peekaboo/adapters.d` | root-owned adapter registrations |
| `/var/lib/peekaboo-update` | `/var/lib/peekaboo-update` | updater `status.json` and backup copy hook `backup-hook.json`; the installer creates the folder, each file appears after its first run |

The service container checks adapter files for trust and syntax only; the helper checks that
adapter commands exist on the host before running them and carries out every action and hold
read. The host folders stay host-owned and the mounts never include the Docker socket. The
release files and hold files under `/var/lib/peekaboo-releases` stay on the host for the helper;
they do not need to be mounted into the service. If the helper is on an older host-tools release
without the read-only `status` action, the service falls back to a local hold check; when the
hold folder is not mounted it reports the hold as unknown, not off. `peekaboo-ctl adapter add`
and `adapter remove` refresh the helper writable paths and reload systemd; the helper restarts
automatically when active and idle, or warns with the restart command when busy. See
[docker-host.md](docker-host.md).

With the override enabled and `/var/lib/peekaboo-update/status.json` present, the Overview
screen shows the last automatic update result. When `/var/lib/peekaboo-update/backup-hook.json`
is present it also shows the last off-site copy result, the last successful copy time, and warns
when no copy has succeeded for over 36 hours. The updater itself still walks the full
`COMPOSE_FILE` chain, so it updates only the `peekaboo` image, not the host helper.

## 4. Register a game

```sh
docker compose exec peekaboo peekaboo game add --id my-game --name "My Game"
(umask 077; docker compose exec -T peekaboo peekaboo server add \
  --game my-game --id prod --kind dedicated --if-missing > my-game.prod.json.new)
if grep -q '"secret":' my-game.prod.json.new; then mv my-game.prod.json.new my-game.prod.json; else rm my-game.prod.json.new; fi
docker compose cp peekaboo.json peekaboo:/tmp/peekaboo.json
docker compose exec peekaboo peekaboo manifest add --game my-game /tmp/peekaboo.json
```

`server add` prints the secret to stdout once, so redirect it (the `umask 077` keeps
`my-game.prod.json` private). Writing to a temporary name and moving it only when the output has
a `secret` keeps a re-run from overwriting an existing key file. With `--if-missing`, re-running
exits 0 for an existing server of the same kind without printing a key (`"created":false`).
Without the flag a duplicate fails. To replace a lost key, run
`(umask 077; docker compose exec -T peekaboo peekaboo server rotate-key --game my-game --id prod > my-game.prod.json.new) && mv my-game.prod.json.new my-game.prod.json || rm -f my-game.prod.json.new`:
the new key works on the next connection; a connected server stays connected until it reconnects,
then the old key fails. Deploy the new key file and restart the game. `peekaboo.json` is the
game's manifest. No restart is needed after adding a game, server or manifest.

## 5. Connect a systemd game

On the host, point the game at the agent loopback URL and pass the key file with
`LoadCredential`:

```ini
[Service]
Environment=PEEKABOO_URL=ws://127.0.0.1:8788/v1/server
Environment=PEEKABOO_GAME_ID=my-game
Environment=PEEKABOO_SERVER_ID=prod
Environment=PEEKABOO_AUTH_KEY_FILE=%d/peekaboo-key.json
LoadCredential=peekaboo-key.json:/etc/peekaboo/keys/my-game.prod.json
```

Keep `/etc/peekaboo/keys` root-only and the credential source mode `0600`; see
[deployment.md](deployment.md#5-registering-a-game) for the key file and `LoadCredential`
details. No `containerized` setting is needed for a game running under systemd on the host.
For clean restarts see [Stopping a game server cleanly](deployment.md#7-stopping-a-game-server-cleanly).

## 6. Connect a Docker game

The game's container must join the external network `peekaboo` and connect through the relay:

- Compose network (in the game's own compose file):

  ```yaml
  networks:
    peekaboo:
      external: true
  services:
    game:
      networks: [peekaboo]
      environment:
        PEEKABOO_URL: ws://peekaboo:18788/v1/server
        PEEKABOO_GAME_ID: my-game
        PEEKABOO_SERVER_ID: prod
        PEEKABOO_AUTH_KEY_FILE: /run/secrets/peekaboo-key.json
      secrets:
        - peekaboo-key.json
  secrets:
    peekaboo-key.json:
      file: ./my-game.prod.json
  ```

  The key mounted as a secret must be readable by the user the game runs as.
- Set `containerized = true` for that game in `EXTRA_CONFIG` in `.env` (or keep it with the
  game stack):

  ```toml
  [games.my-game]
  containerized = true
  ```

  Peekaboo cannot check a container PID through `/proc`, so a disconnected containerized game is
  `link_down` for the first 30 s and then `down`. A reconnect resets it to `ok`. A network fault
  longer than 30 s therefore looks like a crash and fires `server_down` (unless the rule has a
  delay).
- Use one hosting style per game id: do not serve the same game id from both a host systemd
  server and a container; use separate game ids if you need both.

For clean container stops, see [Stopping a game server cleanly](deployment.md#7-stopping-a-game-server-cleanly).

## 7. Telemetry

The `relay` forwards host `127.0.0.1:8789` to the ingest listener inside the namespace. From the
host, `curl -i http://127.0.0.1:8789/telemetry` should return Peekaboo's response (for a GET,
`405 method_not_allowed`), not a proxy error.

### Existing web server or reverse proxy

Proxy `POST /telemetry` to `127.0.0.1:8789` using `deploy/caddy/peekaboo.caddy`. Caddy must be
**2.10+** (the snippet uses `request_body` and `log_skip`; Ubuntu 26.04's own package is 2.6.2).
The proxy must overwrite `X-Peekaboo-Client-IP` with the real client IP or all players share one
rate limit; the bundled Caddy fragment sets it with `header_up X-Peekaboo-Client-IP {remote_host}`.
Caddy also returns `405` for methods other than `POST`/`OPTIONS`. The site address comes from
`PEEKABOO_TELEMETRY_HOST`.

### Built-in HTTPS (`public` profile)

If nothing else on the host uses ports 80 and 443, uncomment in `.env`:

```sh
COMPOSE_PROFILES=public
TELEMETRY_HOST=telemetry.example.com
# ENABLE_IPV6=true   # if TELEMETRY_HOST has an AAAA record
```

Then run `docker compose up -d`. The `public` Caddy container publishes ports 80 and 443, which
**bypass UFW** on the host. It proxies `/telemetry` to `peekaboo:18789` and sets
`X-Peekaboo-Client-IP` to the remote address. `ENABLE_IPV6` defaults to `false`; without IPv6
enabled on the `peekaboo` network, IPv6 players share one rate limit.

## 8. Changing settings

Edit `.env`, then apply it:

```sh
docker compose up -d
```

`up -d` recreates containers whose configuration changed. The compose file includes
`TAILSCALE_HOST`, `TAILSCALE_PROTOCOL`, `PEEKABOO_ADMIN`, `EXTRA_CONFIG` and `EXTRA_ROLES` in
labels so edits to these variables recreate the affected containers and their inline configs;
changing `PEEKABOO_ADMIN` therefore rewrites the generated roles file. `up -d` also starts
`tailscale` if it is not already running, so set `TS_AUTHKEY` before running it in a fresh
environment.

`EXTRA_CONFIG` and `EXTRA_ROLES` are multi-line TOML values (quote them in `.env`); they parse as
TOML, the generated serve configs parse as JSON, and both Caddyfiles validate on `caddy:2.11.9`.
`TAILSCALE_PROTOCOL` selects `/config/serve-https.json` or `/config/serve-http.json`; both are
mounted into `tailscale` and use `TAILSCALE_HOST` as the Serve hostname. Preview the rendered
result with:

```sh
docker compose config
```

## 9. Backup, restore and upgrade

The `backup` container checks hourly and runs `peekaboo backup --config
/etc/peekaboo/peekaboo.toml` when the newest archive is over 23 hours old. Archives are
`peekaboo-<UTC timestamp>.db.zst` plus a `.sha256` sidecar in the `backups` volume. The containers
run as uid `10001`, which owns `/var/lib/peekaboo` and `/var/backups/peekaboo`. Restarting the stack
repeatedly does not create extra archives while the newest one is under 23 hours old.

Copy backups off the server and restore them with the service stopped:

```sh
docker compose cp peekaboo:/var/backups/peekaboo ./peekaboo-backups   # copy off the server
# restore
docker compose stop peekaboo backup
docker compose run --rm peekaboo restore --config /etc/peekaboo/peekaboo.toml \
  --file /var/backups/peekaboo/FILE.db.zst --yes
docker compose up -d
```

For regular off-site copies, the Docker-host installer adds a `peekaboo-backup-hook.timer`
(disabled by default) with `/etc/peekaboo-backup-hook.conf`; see
[backups.md](backups.md#off-site-copies) and
[docker-host.md](docker-host.md#backup-copy-hook).

To upgrade, back up first: migrations run at startup and cannot be undone.

```sh
# registry image (default, or a pinned PEEKABOO_IMAGE version)
docker compose exec peekaboo peekaboo backup --config /etc/peekaboo/peekaboo.toml
docker compose pull && docker compose up -d --force-recreate

# source build
docker compose exec peekaboo peekaboo backup --config /etc/peekaboo/peekaboo.toml
git pull && docker compose -f docker-compose.yml -f docker-compose.build.yml up -d --build
```

Always run `docker compose pull` before `up -d` when upgrading the registry image; `up -d` alone
may keep the image already on the machine. `docker-compose.build.yml` is only for source builds
and always sets the image to `peekaboo:local`.
Check the new version with `docker compose exec peekaboo peekaboo version`. `edge` can migrate
the database irreversibly; use it on test servers only.

### Automatic updates

`deploy/docker/peekaboo-update` is a small updater for the registry image path. It follows
`PEEKABOO_CHANNEL` in `.env` (for example `ghcr.io/ammunoz/peekaboo:latest`,
`ghcr.io/ammunoz/peekaboo:edge` or `ghcr.io/ammunoz/peekaboo:0.3.1`) and pins
`PEEKABOO_IMAGE=ghcr.io/ammunoz/peekaboo@sha256:...` in `.env` to the exact digest that came up
healthy. A manual `docker compose up -d` therefore always starts the last good version, never a
half-tested one. The updater works without `peekaboo-ctl` (it then records `host_tools.matches` as `null`) and
needs only `docker`, `flock` and standard shell tools. When `peekaboo-ctl` is installed it
compares its `version --json` with the image's and records `host_tools` in `status.json`.

Install and enable the daily timer from the repository checkout. Put the absolute path of the
Compose project directory (the directory containing `docker-compose.yml` and `.env`) in
`/etc/peekaboo-update.conf`:

```sh
sudo install -m 0755 deploy/docker/peekaboo-update /usr/local/sbin/peekaboo-update
sudo install -m 0644 deploy/docker/peekaboo-update.service /etc/systemd/system/
sudo install -m 0644 deploy/docker/peekaboo-update.timer /etc/systemd/system/
printf '%s\n' /opt/peekaboo | sudo tee /etc/peekaboo-update.conf >/dev/null
sudo systemctl daemon-reload
sudo systemctl enable --now peekaboo-update.timer
sudo systemctl start peekaboo-update.service   # optional first run
```

Replace `/opt/peekaboo` with your project directory. The timer runs daily with a random delay
and again 5 minutes after boot, so an interrupted update recovers after a reboot. The service
runs with `ProtectSystem=full` plus `ProtectHome=yes`; it can use the Docker socket and write
`.env` in `/opt` or `/srv`. If the Compose project lives elsewhere, add a drop-in with
`ReadWritePaths=/path/to/project`.

What the updater does:

- With `PEEKABOO_CHANNEL` empty it exits 0 and does nothing. The same happens on the first run
  with a set channel and no recorded pin (it takes over). After that, if `PEEKABOO_IMAGE` differs
  from the digest the updater last wrote, the pin was set by hand: it skips and reports `pinned`.
- Pulls the channel image. A pull failure (offline) records `offline` and exits 0. If the pulled
  digest equals the running digest or the recorded failed digest, it records `unchanged` and
  exits 0. A locally built running image has no registry digest and is refused with a message
  explaining how to switch to a published image.
- Compares `database_version` from `peekaboo version --json` of both images. An unknown version
  counts as different.
- Takes and verifies a backup with the **old** image in `/var/backups/peekaboo/pre-update`
  (inside the `backups` volume) before changing the pin. That subfolder is rotated by count
  using `keep_daily` and does not count as the daily backup. The backup is verified before any
  change; a failure aborts with nothing changed.
- Tags the old image `peekaboo-update:previous`, writes the new pinned digest to `.env`
  atomically (keeping the file's owner and mode and every other byte), then runs
  `docker compose up -d --no-deps --no-build --pull never --wait --wait-timeout 180 peekaboo
  backup` and checks after 15 s that neither container restarted.
- On a failed start or unhealthy check, it stops both services (confirming both are stopped
  before touching the database), writes the old pin back, restores the pre-update backup only
  when the database versions differ, starts the old version and checks it is healthy. Restore
  runs through the `backup` service with the old image and without `--force`. Restoring loses
  everything written after the pre-update snapshot. A failed rollback is reported as
  `rollback_failed` with a message naming the backup file; a failed digest is recorded and not
  retried by later runs.
- If the `tailscale` service exists and is running, its image is pulled and updated separately;
  on failure its old image is put back and Peekaboo is left alone.
- Removes only old images of the Peekaboo repository that are neither current nor
  `peekaboo-update:previous`. It never runs `docker system prune`.

An interrupted run is finished by the next run from the recorded state, including a reboot: a
healthy new version is kept as a success, a failed one is rolled back, and a completed restore
is never run twice.

Inspect the result in `/var/lib/peekaboo-update/status.json` (mode `0644`):

```json
{"schema":1,"channel":"ghcr.io/ammunoz/peekaboo:latest","digest":"ghcr.io/ammunoz/peekaboo@sha256:...","previous_digest":"ghcr.io/ammunoz/peekaboo@sha256:...","failed_digest":"","result":"updated","tailscale":"unchanged","host_tools":{"version":"0.3.1","commit":"4f0c2a1b3d5e","matches":true},"finished_at":"2026-12-30T03:00:00Z"}
```

`result` is `updated`, `unchanged`, `pinned`, `rolled_back`, `rollback_failed`, `offline` or
`error`. `host_tools` compares the installed `peekaboo-ctl version --json` with the new image's
`peekaboo version --json`: `matches` is `true` or `false` when both are readable, and `null` when
`peekaboo-ctl` is missing or the image version cannot be read. A mismatch is logged as a warning
and never fails the update; update the host tools with `deploy/update-host-tools.sh`.
The updater exits `0` for `updated`, `unchanged`, `pinned` and `offline`, except that a failed
Tailscale update still reports `result` as `updated` but exits `1`; anything else
needs attention and exits `1`. The state file is `/var/lib/peekaboo-update/state`, and
`journalctl -u peekaboo-update.service` shows what happened. Source builds
(`docker-compose.build.yml` / `COMPOSE_FILE`) are not updated automatically.

When `docker-compose.helper.yml` is enabled, the service reads this `status.json` read-only and
shows the result, running digest, time, Tailscale result and host-tools comparison on the
Overview screen. A missing file means no updater is installed or its folder is not mounted
(normal). Failed, rolled-back and error results stand out, and `host_tools.matches == false`
shows a hint to update the host tools with `peekaboo-update-host-tools VERSION`. The dashboard
never exposes the channel, `failed_digest` or any other local status-file data.

Never use `restore --force` while Peekaboo is running. `docker compose down -v` deletes all data
volumes (`data`, `backups`, `tailscale`, `caddy`); use plain `docker compose down` to keep data.
For backup format and verification details see [backups.md](backups.md).

### Host tools on a Docker host

To install `peekaboo-ctl`, the helper socket, game release units, the shared Docker network and
the image updater without the native Peekaboo service, follow [docker-host.md](docker-host.md).
To run this Compose stack on the shared network created by that installer, place
`docker-compose.shared-network.yml` beside `docker-compose.yml` and set in `.env`:
`COMPOSE_FILE=docker-compose.yml:docker-compose.shared-network.yml` and
`PEEKABOO_NETWORK=peekaboo`. Needs Docker Compose 2.24.4 or newer.

Update host tools to a release with `sudo peekaboo-update-host-tools VERSION` (from a checkout,
`sudo deploy/update-host-tools.sh VERSION`). It verifies the release SHA-256 first, keeps
configuration, releases and holds, and never restarts a game; a changed `peekaboo-ctl` may
restart `peekaboo-ctl@main.service`. If the host tools and image versions differ,
`peekaboo-update` records the mismatch in `status.json` and warns in its log without blocking the
update.

## 10. Security notes

- **Never publish 8787.** The admin port is loopback-only inside the `net` namespace and is
  reachable only through `tailscale` Serve. It is not in the relay and must not be added to
  host ports.
- **`TS_USERSPACE: "false"` is required.** The image default (`true`) forwards tailnet port 8787
  to loopback and would let any permitted tailnet device forge an admin login. Keep it false;
  `/dev/net/tun` must exist. This applies to Headscale too.
- **`TAILSCALE_PROTOCOL=http` is only for Headscale without certificates.** Traffic is still
  encrypted by Tailscale between devices, but the browser treats the page as plain HTTP. In this
  mode Peekaboo accepts the exact `http://<TAILSCALE_HOST>:8443` origin and sets a non-`Secure`
  session cookie. Keep the default `https` on Tailscale and never expose either port outside the
  tailnet.
- **Loopback trust.** Peekaboo accepts only loopback listeners and trusts
  `Tailscale-User-Login` from any loopback peer. `relay` and `tailscale` are trusted components
  in the shared namespace.
- **Network peers are trusted.** Any container attached to the `peekaboo` network can reach
  `peekaboo:18788` (agent) and `peekaboo:18789` (ingest), and can spoof the
  `X-Peekaboo-Client-IP` header if it talks to the ingest listener directly. Only attach your
  own game containers to that network.
- **`pid: host` shows host processes to Peekaboo.** It is needed so Peekaboo can check whether a
  host systemd game is alive; plant containers on the network accordingly.
- The guard checks pass: host `127.0.0.1:8787` refuses connections and `peekaboo:8787` refuses
  connections from a container on network `peekaboo`.

## 11. Troubleshooting

- **Device named `peekaboo-1`; dashboard unreachable or returns 404/403.** Tailscale appended a
  suffix because the hostname was already taken in the tailnet. The Serve config uses
  `TAILSCALE_HOST`, so requests to another name do not match; with HTTPS the certificate can also
  fail to provision. Rename the device (or recreate it with a clean `tailscale` volume) or update
  `TAILSCALE_HOST` in `.env` to the actual full name, then run `docker compose up -d`. A `Host`
  mismatch that reaches Peekaboo is a 403.
- **Dashboard unreachable: HTTPS, MagicDNS or protocol mismatch.** On Tailscale enable MagicDNS
  and HTTPS certificates in the tailnet DNS settings. On Headscale enable MagicDNS; set
  `TAILSCALE_PROTOCOL=http` unless your Headscale issues certificates (use `https` only then).
  The URL scheme must match: `https://` with `https`, `http://` with `http`. An invalid
  `TAILSCALE_PROTOCOL` (anything other than `http` or `https`) makes `peekaboo` exit at startup.
  Check `docker compose logs tailscale` and `docker compose logs peekaboo`.
- **Mutations return 403 (`origin`).** The browser's `Origin` must exactly match the configured
  scheme and `TAILSCALE_HOST` with `:8443`. Check `TAILSCALE_HOST` has no scheme, that
  `TAILSCALE_PROTOCOL` matches the address you opened, and run `docker compose up -d` after
  changing either.
- **Tailscale container exits immediately.** `/dev/net/tun` is missing or not exposed; check
  `ls -l /dev/net/tun` on the host. Tailscale does not fall back to userspace mode.
- **`net` fails to start: ports 8788/8789 already in use.** A native Peekaboo install is
  probably running. Stop it (`sudo systemctl stop peekaboo.service`) or remove it before starting
  the compose stack; both bind the same host loopback ports.
- **`net` crashed or was killed.** Recover with:

  ```sh
  docker compose kill net
  docker compose up -d --force-recreate
  ```

  Use the Compose service name `net`; bare `docker kill net` does not match the project-prefixed
  container name. In testing, `docker compose restart` also recovered (it restarts all services,
  including `net`). After a host reboot, the four core services (`net`, `peekaboo`, `relay`,
  `backup`) start again automatically; UFW remains active and the security checks still pass.
  Tailscale uses the same restart policy once configured.
- **`docker compose down` cannot remove the network while a game is attached.** Stop or detach
  the game container from the external `peekaboo` network first, then run `docker compose down`.
- **A host systemd game's crash detection stops working.** Check whether `/proc` is mounted with
  `hidepid=2`; it hides host processes from Peekaboo inside the container, so crash detection for
  host systemd games cannot see their PIDs. Mount `/proc` without `hidepid` or use containerized
  game servers with `containerized = true`.
- **A server never reconnects after Peekaboo restarts.** Check its connection state with
  `docker compose exec peekaboo peekaboo server status --game GAME --id SERVER` (exit `0`
  connected, `3` not connected, `4` service not running, `1` could not check). Known gap: after
  Peekaboo (or the `net` container) restarts, a game server that never reconnects stays `unknown`
  in the hub, so
  `server_down` never fires and an open alert for it resolves. Check the game server's own logs
  and reconnect it; do not rely on `server_down` for a server that disappeared during the restart.
- **Game container cannot connect.** Confirm it is attached to external network `peekaboo`,
  uses `ws://peekaboo:18788/v1/server`, has a readable key secret, and the game id has
  `containerized = true` in `EXTRA_CONFIG`. `docker compose logs relay` shows proxy errors.
- **Game server stops show as crashes.** Godot exits on `SIGTERM` without notifying scripts; use
  the stop-file pattern in
  [Stopping a game server cleanly](deployment.md#7-stopping-a-game-server-cleanly) and consider a
  `for_s` delay on the `server_down` rule.
