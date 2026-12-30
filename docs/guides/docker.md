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

The dashboard's restart/rollback/hold buttons (`peekaboo-ctl` and adapters) are only available in
the native systemd install. For integrating a game with the addon, see the
[worked example](worked-example.md).

## 2. Requirements

- Docker Engine **29+** (it starts the namespace owner before its dependants after a reboot) and
  Docker Compose **2.23.1+** (inline `configs` with `content`). Podman is not supported because
  `podman-compose` does not support `configs`.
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

Then pick one of two paths. No image is published until the first release, so until then use the
[source build](#source-build).

### Registry image

```sh
docker compose pull && docker compose up -d --force-recreate
```

The default image is `ghcr.io/ammunoz/peekaboo:latest`. Pin a version instead of `latest` in
production by setting `PEEKABOO_IMAGE=ghcr.io/ammunoz/peekaboo:0.1.0` in `.env` (or
`PEEKABOO_IMAGE=ghcr.io/ammunoz/peekaboo:0.1` to follow patch releases). `latest` and a
minor tag such as `0.1` move as releases are published; a pinned version tag does not. An
out-of-order patch release (for example `0.1.5` after `0.2.0`) takes `latest` too, so pin an
exact version where that matters.

`edge` is rebuilt from `main` and can include unreleased changes and database migrations that
cannot be rolled back. Use `edge` on test servers only.

The compose file has both `image` and `build` for Peekaboo. If the image is not on the machine,
`docker compose up -d` pulls it, and builds from the checkout if the registry does not have it.
Upgrade with `docker compose pull` rather than relying on `up -d` to fetch a newer image. A local
build tagged with the registry name can stand in for the registry image until `docker compose pull`
replaces it, so set `PEEKABOO_IMAGE=peekaboo:local` for source builds.

### Source build

```sh
PEEKABOO_IMAGE=peekaboo:local docker compose up -d --build
```

Or put `PEEKABOO_IMAGE=peekaboo:local` in `.env` and run `docker compose up -d --build`. Use
`--build` after pulling source changes. Without it, Compose uses the existing local image.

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
loaded image instead of pulling the registry image. Use `up -d` without `--build` on the VPS.
Alternatively `docker save ghcr.io/ammunoz/peekaboo:0.1.0 | ssh vps docker load` after
`docker pull` to transfer a released image under its registry name.

The published host ports are loopback-only (`127.0.0.1:8788` for game servers, `127.0.0.1:8789`
for telemetry). With Docker's default `userland-proxy`, host systemd games reach the agent at
`127.0.0.1:8788`.

## 4. Register a game

```sh
docker compose exec peekaboo peekaboo game add --id my-game --name "My Game"
(umask 077; docker compose exec -T peekaboo peekaboo server add \
  --game my-game --id prod --kind dedicated > my-game.prod.json)
docker compose cp peekaboo.json peekaboo:/tmp/peekaboo.json
docker compose exec peekaboo peekaboo manifest add --game my-game /tmp/peekaboo.json
```

`server add` always prints the secret to stdout once, so redirect it (the `umask 077` keeps
`my-game.prod.json` private). `peekaboo.json` is the game's manifest. No restart is needed after
adding a game, server or manifest.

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

To upgrade, back up first: migrations run at startup and cannot be undone.

```sh
# registry image (default, or a pinned PEEKABOO_IMAGE version)
docker compose exec peekaboo peekaboo backup --config /etc/peekaboo/peekaboo.toml
docker compose pull && docker compose up -d --force-recreate

# source build
docker compose exec peekaboo peekaboo backup --config /etc/peekaboo/peekaboo.toml
git pull && PEEKABOO_IMAGE=peekaboo:local docker compose up -d --build
```

Always run `docker compose pull` before `up -d` when upgrading the registry image; `up -d` alone
may keep the image already on the machine. If you built from source before the default image
changed, set `PEEKABOO_IMAGE=peekaboo:local` to keep doing so.
Check the new version with `docker compose exec peekaboo peekaboo version`. `edge` can migrate
the database irreversibly; use it on test servers only.

Never use `restore --force` while Peekaboo is running. `docker compose down -v` deletes all data
volumes (`data`, `backups`, `tailscale`, `caddy`); use plain `docker compose down` to keep data.
For backup format and verification details see [backups.md](backups.md).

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
- **A server never reconnects after Peekaboo restarts.** Known gap: after Peekaboo (or the `net`
  container) restarts, a game server that never reconnects stays `unknown` in the hub, so
  `server_down` never fires and an open alert for it resolves. Check the game server's own logs
  and reconnect it; do not rely on `server_down` for a server that disappeared during the restart.
- **Game container cannot connect.** Confirm it is attached to external network `peekaboo`,
  uses `ws://peekaboo:18788/v1/server`, has a readable key secret, and the game id has
  `containerized = true` in `EXTRA_CONFIG`. `docker compose logs relay` shows proxy errors.
- **Game server stops show as crashes.** Godot exits on `SIGTERM` without notifying scripts; use
  the stop-file pattern in
  [Stopping a game server cleanly](deployment.md#7-stopping-a-game-server-cleanly) and consider a
  `for_s` delay on the `server_down` rule.
