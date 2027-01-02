# Deployment

Peekaboo runs on the same Linux VPS as the game servers, as the dedicated
unprivileged user `peekaboo`, with one small root helper (`peekaboo-ctl`) for
restart/rollback/hold actions. Admins reach the dashboard through Tailscale
Serve; game servers talk to it over loopback; players' clients send telemetry
through `POST /telemetry` on Caddy.

For a Docker Compose deployment (with Peekaboo and/or game servers in containers),
see [docker.md](docker.md). This guide covers the native systemd install.

| Listener | Address | Reached by |
|---|---|---|
| Admin UI and API | `127.0.0.1:8787` | Tailscale Serve only (never Funnel) |
| Game agent WebSocket | `ws://127.0.0.1:8788/v1/server` | game servers on this VPS |
| Public ingest | `127.0.0.1:8789` | Caddy `POST /telemetry` |

The deploy artifacts live in [`deploy/`](../../deploy/):
systemd units (`deploy/systemd/`), the root-helper socket, a tmpfiles entry,
the nftables guard (`deploy/nftables/peekaboo.nft`), the Caddy fragment
(`deploy/caddy/peekaboo.caddy`), configuration examples, `install.sh` and
`uninstall.sh`.

## 1. VPS prerequisites

- Ubuntu 24.04 LTS (or a comparable systemd distribution) on a VPS large enough for the game
  servers and Peekaboo together. Peekaboo needs very little (see
  [Resource budget](#12-resource-budget)); each game server's own budget is separate.
- `systemd`, `nftables`, `curl`, `ca-certificates`.
- **Caddy 2.10 or newer** (`caddy`), for the public telemetry route only (the snippet uses `request_body` and `log_skip`).
- **Tailscale** from the official apt repository, for admin access.
- A release archive from GitHub Releases (or from `make dist`), built on a
  build host or on the VPS. See [Release assets](#release-assets).

The installer does not install game servers, game units, Caddy, or Tailscale
packages; it configures Peekaboo and stops if a prerequisite is missing.

### Host layout created by the installer

| Path | Owner / mode | Contents |
|---|---|---|
| `/opt/peekaboo/bin/peekaboo` | root 0755 | service binary |
| `/opt/peekaboo/bin/peekaboo-ctl` | root 0755 | root helper |
| `/usr/local/lib/peekaboo/deploy/lib/common.sh` | root 0644 | shared shell rules used by `adapter add/remove` to refresh helper writable paths |
| `/etc/peekaboo` | root:peekaboo 0750 | configuration directory |
| `/etc/peekaboo/peekaboo.toml` | root:peekaboo 0640 | service config |
| `/etc/peekaboo/roles.toml` | root:peekaboo 0640 | role grants, default deny |
| `/etc/peekaboo/adapters.d` | root 0755 | root-owned adapter TOMLs |
| `/etc/peekaboo/keys` | root 0700 (you create it) | server key files for `LoadCredential` |
| `/var/lib/peekaboo` | peekaboo 0700 | SQLite database (`peekaboo.db` + WAL) |
| `/var/backups/peekaboo` | peekaboo 0700 | daily `VACUUM INTO` backups |
| `/run/peekaboo-ctl` | root:peekaboo 0750 | helper socket directory (tmpfiles) |
| `/usr/local/sbin/peekaboo-backup-hook` | root 0755 | off-site backup copy hook |
| `/etc/peekaboo-backup-hook.conf` | root 0644 | hook config, created only when missing |
| `/var/lib/peekaboo-backup-hook` | root 0700 | hook state directory (`state.json` is `0600`) |
| `/var/lib/peekaboo-update/backup-hook.json` | root 0644 | last hook result, appears after the first run |

`peekaboo.toml` and `roles.toml` are readable by the service user through the
`peekaboo` group (0640), editable only by root, and readable by no other local
user. The installer never overwrites an existing `peekaboo.toml`.

The service unit (`peekaboo.service`) has **no `After=`, `Requires=` or
`Wants=` on any game unit**. Restarting or stopping Peekaboo never touches a
game server; starting a game never starts Peekaboo. It does require
`peekaboo-firewall.service`, so Peekaboo does not start without the admin guard.

## 2. Install

### Release assets

Each `vX.Y.Z` release tag, including a pre-release such as `vX.Y.Z-rc1`, publishes:

- `peekaboo-<version>-linux-amd64.tar.gz` and
  `peekaboo-<version>-linux-arm64.tar.gz`. Each extracts to one top-level
  directory, `peekaboo-<version>-linux-<arch>/`, containing `bin/peekaboo`,
  `bin/peekaboo-ctl`, `bin/SHA256SUMS` and `deploy/`.
- `peekaboo-addon-<version>.zip`. Unzip it into a Godot project root; it
  creates `addons/peekaboo/`.
- `SHA256SUMS` covering the three archives.

The container image is published as `ghcr.io/ammunoz/peekaboo` for `amd64` and `arm64`, tagged
`X.Y.Z` (plus the pre-release suffix for a pre-release tag). The `X.Y` and `latest` tags and the
GitHub release marked latest move only for the highest full release; see
[docker.md](docker.md#3-install).

To build the same files locally (including the addon zip), run `make dist` on a
build machine or on the VPS. It writes them to `dist/`.

Copy the matching archive to the VPS, extract it, verify the binaries and run the
installer from the extracted top-level directory. On the VPS:

```sh
tar -xzf peekaboo-*-linux-amd64.tar.gz
cd peekaboo-*-linux-amd64
sha256sum -c bin/SHA256SUMS
./bin/peekaboo version

sudo deploy/install.sh \
  --bins bin \
  --sha256 bin/SHA256SUMS \
  --tailscale-host vps.example.ts.net:8443 \
  --telemetry-host telemetry.example.com \
  --admin alice@example.com \
  --tailscale-authkey-file /root/tailscale-authkey
```

What `install.sh` does (idempotent — re-run with the same flags after changing
units or binaries; adapters are refreshed by `peekaboo-ctl adapter add/remove`):

1. Checks root, required binaries and their SHA-256 sums (when `--sha256` is
   given), that `nft`, `systemctl` and (unless `--skip-caddy` / `--skip-tailscale`)
   `caddy` and `tailscale` exist, and that an existing Caddyfile imports
   `/etc/caddy/conf.d/*.caddy`.
2. Creates the system user/group `peekaboo` (`nologin`), the directories in the
   table above, and installs the tmpfiles entry `/usr/lib/tmpfiles.d/peekaboo.conf`.
3. Atomically replaces `/opt/peekaboo/bin/peekaboo` and
   `/opt/peekaboo/bin/peekaboo-ctl`.
4. Creates `/etc/peekaboo/peekaboo.toml` from `deploy/peekaboo.toml.example`
   with `tailscale_host` set to `--tailscale-host` (an existing file is kept).
   Writes `/etc/peekaboo/roles.toml` when `--admin` is given; otherwise keeps
   an existing file, or writes a comment-only default-deny file.
5. Installs the units, including `peekaboo-backup-hook.service` and
   `peekaboo-backup-hook.timer` (installed but not enabled) and the hook script and
   config (created only when missing), substitutes the numeric `peekaboo` uid into
   `peekaboo-ctl@.service`, and writes
   `/etc/systemd/system/peekaboo-ctl@.service.d/10-readwrite-paths.conf` with
   `/run/peekaboo-ctl` plus every adapter's `hold_file`/`native_lock` directory
   and `writable_paths`. Later `peekaboo-ctl adapter add`/`remove` calls refresh
   this drop-in automatically (reload systemd, and restart the helper only when
   active and idle).
6. Installs `/etc/nftables.d/peekaboo.nft` and `peekaboo-firewall.service`,
   checks the `.nft` file with `nft -c -f`, then runs `systemctl daemon-reload`,
   `systemctl enable peekaboo-firewall.service` and
   `systemctl restart peekaboo-firewall.service`. The firewall unit loads the
   guard at boot without flushing UFW's or Docker's rules. **Never enable
   `nftables.service` to persist the guard.** If `nftables.service` is enabled,
   the installer warns that reloading it, or running
   `nft -f /etc/nftables.conf`, removes the guard until
   `systemctl restart peekaboo-firewall.service`.
7. Installs the Caddy fragment and the `PEEKABOO_TELEMETRY_HOST` environment
   drop-in for `caddy.service`, validates the Caddyfile with
   `caddy validate` (rolling the fragment back on failure), and reloads or
   starts Caddy. On a fresh host with no `/etc/caddy/Caddyfile` it writes one
   that imports `/etc/caddy/conf.d/*.caddy`. On a host with an existing
   Caddyfile it **never rewrites it**: if the file does not contain
   `import /etc/caddy/conf.d/*.caddy`, the installer stops before making
   changes and tells you to add that line yourself.
8. Configures Tailscale if `--tailscale-authkey-file` is given:
   `tailscale up --auth-key=file:<path>` (the key value is never placed on the
   command line) and
   `tailscale serve --bg --https=8443 http://127.0.0.1:8787`. Without an auth
   key file it only prints those two commands.
9. Enables and starts `peekaboo-firewall.service`, `peekaboo.service`,
   `peekaboo-ctl.socket`, `peekaboo-backup.timer` and Caddy. `peekaboo-backup-hook.timer` is
   optional and stays disabled until you configure and enable it. Because
   `peekaboo.service` has `Requires=peekaboo-firewall.service`, stopping the
   firewall unit stops Peekaboo; restarting it can briefly restart the dashboard.
10. Verifies the admin guard: root (Tailscale Serve) must be able to connect
    to `127.0.0.1:8787`, uid 65534 (`nobody`) must be rejected, and
    `tailscaled` should run as uid 0. The installer fails if a non-root process
    can reach the admin listener, and stops and disables `peekaboo.service`
    first.

Useful flags: `--dry-run` prints every action and changes nothing (it still
runs the preflight checks; add `--skip-tailscale --skip-caddy` to preview on a
machine without them), `--non-interactive` never prompts, `--skip-caddy` and
`--skip-tailscale` skip those parts.

`--admin SPEC` is repeatable: `LOGIN` grants owner on `*`,
`LOGIN:operator@example-game` grants a role on one game (a non-owner role
requires `@GAME`). The roles format is documented in
`deploy/roles.toml.example`; after editing `roles.toml` by hand, restart the
service or wait for it to be reloaded (grants are read at startup).

## 3. Tailscale

Use Tailscale's official Ubuntu repository; do not pipe `curl` into a shell.
The installer prints the pinned repository steps for your Ubuntu codename if
`tailscale` is missing.

```sh
. /etc/os-release
curl -fsSL "https://pkgs.tailscale.com/stable/ubuntu/${VERSION_CODENAME}.noarmor.gpg" \
  | sudo tee /usr/share/keyrings/tailscale-archive-keyring.gpg >/dev/null
curl -fsSL "https://pkgs.tailscale.com/stable/ubuntu/${VERSION_CODENAME}.tailscale-keyring.list" \
  | sudo tee /etc/apt/sources.list.d/tailscale.list >/dev/null
sudo apt-get update && sudo apt-get install -y tailscale
```

### Join the tailnet

Tagged server nodes are recommended so ACLs can treat this VPS differently
from users' devices. Put the auth key in a root-only file and pass it by
reference:

```sh
sudo install -o root -g root -m 0600 /dev/null /root/tailscale-authkey
sudoedit /root/tailscale-authkey                       # paste the key (tskey-auth-...)
sudo tailscale up --auth-key=file:/root/tailscale-authkey --advertise-tags=tag:peekaboo
# or simply re-run deploy/install.sh with --tailscale-authkey-file /root/tailscale-authkey
```

The installer passes the key as `file:` too; `tailscale up` reads it from disk.
If the auth key itself carries a tag (for example `tag:peekaboo`), passing
`--advertise-tags` is not needed. Add a tailnet ACL that allows your admin
devices to reach `tag:peekaboo` on TCP 8443 only.

### Serve the admin UI (no Funnel)

```sh
sudo tailscale serve --bg --https=8443 http://127.0.0.1:8787
sudo tailscale serve status
```

The dashboard is then at `https://<node>.<tailnet>.ts.net:8443`. Set
`tailscale_host` in `/etc/peekaboo/peekaboo.toml` to exactly that
`host:port` (for example `vps.example.ts.net:8443`), with no scheme or path,
and restart Peekaboo after changing it.

**Never enable Tailscale Funnel.** Funnel would expose the admin listener to
the public internet, and Peekaboo refuses any request carrying
`Tailscale-Funnel-Request` with 403 as a second line of defence.

### Identity header behaviour

Tailscale Serve adds `Tailscale-User-Login: <login>` for requests from
**user-owned devices** (a laptop or phone signed in to a user's tailnet
account). **Tagged devices have no user identity**, so Serve sends no
`Tailscale-User-Login` header for them and Peekaboo answers `401 unauthorized`.
Therefore:

- The VPS itself may be a tagged node (`tag:peekaboo`); that is recommended.
- An admin's browser must run on a user-owned device, not a tagged one.
- A tagged machine, CI runner or service account cannot open the admin UI in a
  browser; use a user-owned device or an interactive user-owned node.

Peekaboo also rejects requests whose `Host` is not `tailscale_host` (403),
requests that are not from a loopback peer (403), and mutations without a
matching `Origin` and `X-Peekaboo-CSRF` header.

### Verify the admin guard

Run these on the VPS:

```sh
# The nftables rule exists and blocks non-root local processes:
sudo nft list table inet peekaboo
sudo setpriv --reuid=65534 --regid=65534 --clear-groups \
  timeout 2 bash -c 'exec 3<>/dev/tcp/127.0.0.1/8787' \
  && echo 'UNEXPECTED: non-root connected' || echo 'blocked as expected'

# Root (Tailscale Serve) can connect; tailscaled must be uid 0:
sudo bash -c 'exec 3<>/dev/tcp/127.0.0.1/8787' && echo 'root ok'
ps -o uid=,comm= -C tailscaled        # must show uid 0

# HTTP checks from loopback, using the configured tailscale_host:
H='vps.example.ts.net:8443'
sudo curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8787/healthz   # root: the nftables guard blocks non-root loopback access
curl -sS -o /dev/null -w '%{http_code}\n' -H "Host: $H" \
  http://127.0.0.1:8787/api/v1/me                     # 401, identity missing
curl -sS -o /dev/null -w '%{http_code}\n' -H "Host: $H" \
  -H 'Tailscale-User-Login: alice@example.com' \
  http://127.0.0.1:8787/api/v1/me                     # 200 for a granted login
curl -sS -o /dev/null -w '%{http_code}\n' -H "Host: $H" \
  -H 'Tailscale-User-Login: alice@example.com' \
  -H 'Tailscale-Funnel-Request: 1' \
  http://127.0.0.1:8787/api/v1/me                     # 403, funnel refused
```

If Serve traffic is not uid 0 (for example `tailscaled` runs unprivileged),
**stop and fix that before trusting any identity header**: the nftables rule
allows uid 0 and rejects everyone else.

The guard is loaded at boot by `peekaboo-firewall.service` (which loads
`/etc/nftables.d/peekaboo.nft`). If `nft list table inet peekaboo` is empty,
run `sudo systemctl restart peekaboo-firewall.service`: `start` does nothing
while the unit is active. Peekaboo refuses to start if the guard cannot load;
this is intended. Never enable `nftables.service` to persist the guard: the
firewall unit already does that, and Ubuntu's default `/etc/nftables.conf`
flushes UFW's and Docker's rules. Known limit: `systemctl reload nftables`,
`nft flush ruleset` or deleting the table by hand removes the guard while
Peekaboo keeps running; restart `peekaboo-firewall.service` afterwards to
reload it. Because `peekaboo.service` has `Requires=peekaboo-firewall.service`,
restarting the firewall unit can briefly restart the dashboard.

## 4. Caddy telemetry route

The public ingest listener on `127.0.0.1:8789` is only reachable through
Caddy's `POST /telemetry` site. `deploy/caddy/peekaboo.caddy` is installed as
`/etc/caddy/conf.d/peekaboo.caddy` and uses the site address placeholder
`{$PEEKABOO_TELEMETRY_HOST}`. The installer writes the environment for the
Caddy systemd service in
`/etc/systemd/system/caddy.service.d/10-peekaboo-telemetry-host.conf`.

### Fresh host

With no `/etc/caddy/Caddyfile`, the installer creates:

```caddyfile
# Managed by the Peekaboo installer (deploy/install.sh).
import /etc/caddy/conf.d/*.caddy
```

### Existing Caddy host (never rewritten)

Add this line yourself at the top level of your existing
`/etc/caddy/Caddyfile` (inside your global options or next to your site
blocks; it can coexist with sites already in the file):

```caddyfile
import /etc/caddy/conf.d/*.caddy
```

Then re-run `deploy/install.sh` with `--telemetry-host telemetry.example.com`.
If the existing Caddyfile does not contain that import, the installer stops
with a message instead of modifying your file. To do it by hand instead:

```sh
sudo install -m 0644 deploy/caddy/peekaboo.caddy /etc/caddy/conf.d/peekaboo.caddy
sudo mkdir -p /etc/systemd/system/caddy.service.d
printf '[Service]\nEnvironment=PEEKABOO_TELEMETRY_HOST=telemetry.example.com\n' \
  | sudo tee /etc/systemd/system/caddy.service.d/10-peekaboo-telemetry-host.conf
PEEKABOO_TELEMETRY_HOST=telemetry.example.com sudo -E caddy validate --config /etc/caddy/Caddyfile
sudo systemctl daemon-reload && sudo systemctl reload caddy
```

The fragment:

- sets `request_body { max_size 32768 }` (the service also enforces its own
  limit);
- skips access logging with `log_skip`;
- returns `405` for methods other than `POST`/`OPTIONS` (Caddy forwards
  `OPTIONS` so the ingest listener can answer CORS preflight: 204 for a
  configured web origin, 403 otherwise);
- reverse-proxies to `127.0.0.1:8789` and sets
  `X-Peekaboo-Client-IP: {remote_host}` for the service's in-memory rate
  limiting (the IP is never stored or logged by Peekaboo);
- adds **no CORS headers**. Cross-origin Web builds must list their exact
  origin in `[games.<id>].web_origins` in `/etc/peekaboo/peekaboo.toml`; the
  ingest listener then sets `Access-Control-Allow-Origin` for those origins
  only. Same-origin builds need no configuration.

Validate without starting Caddy:

```sh
PEEKABOO_TELEMETRY_HOST=telemetry.example.com sudo -E caddy validate \
  --config /etc/caddy/Caddyfile --adapter caddyfile
```

## 5. Registering a game

All three commands run as the `peekaboo` user so the SQLite files keep their
owner. No game-specific content is added to Peekaboo's units or code.

```sh
PB='sudo -u peekaboo /opt/peekaboo/bin/peekaboo'
CFG=/etc/peekaboo/peekaboo.toml

# 1. Create or rename the game.
$PB game add --config "$CFG" --id example-game --name "Example Game"

# 2. Create a dedicated server and write its key file (printed once).
$PB server add --config "$CFG" --game example-game --id prod --kind dedicated \
  --if-missing --key-out /tmp/example-game.prod.json
sudo install -d -o root -g root -m 0700 /etc/peekaboo/keys
sudo install -o root -g root -m 0600 /tmp/example-game.prod.json \
  /etc/peekaboo/keys/example-game.prod.json
sudo shred -u /tmp/example-game.prod.json

# 3. Validate and register the game's manifest (peekaboo.json).
$PB manifest add --config "$CFG" --game example-game /path/to/peekaboo.json
```

`manifest add` refuses a change to an existing activity's `rules_version`
(scoring definitions are immutable once registered) and marks connected servers
of that game as drifted until they reconnect with the new manifest.

`--if-missing` makes a setup script repeatable: if the server already exists
with the same kind, `server add` exits 0 without changing or printing its key
and restores missing default alert rules; the `--key-out` file is not rewritten.
Without the flag a duplicate `server add` fails. The key file is JSON with
`key_id` and `secret`; it is the only copy printed by `server add` (the secret
is also stored in the database, but keep the file safe).

If the key file or secret is lost, rotate it with
`$PB server rotate-key --config "$CFG" --game example-game --id prod --key-out FILE`.
The new key works on the next connection; an already connected server keeps
its connection until it reconnects, then the old key fails. Deploy the new key
file and restart the game (see [cli.md](../reference/cli.md#peekaboo-server-rotate-key)).
Hand the key file to the game's systemd unit as a credential rather than putting
it in the game repo, `Environment=` or world-readable files:

```ini
# example-server.service (the game's own unit, owned by the game's own user)
[Service]
User=game
LoadCredential=peekaboo-key.json:/etc/peekaboo/keys/example-game.prod.json
Environment=PEEKABOO_URL=ws://127.0.0.1:8788/v1/server
Environment=PEEKABOO_GAME_ID=example-game
Environment=PEEKABOO_SERVER_ID=prod
Environment=PEEKABOO_AUTH_KEY_FILE=%d/peekaboo-key.json
```

`LoadCredential=` copies the root-owned source into a per-service credentials
directory readable only by the game's user, exposed as
`$CREDENTIALS_DIRECTORY/peekaboo-key.json`; `%d` expands to that directory.
The addon reads `PEEKABOO_AUTH_KEY_FILE` if `key_file` is not passed to
`install_server` (see [commands.md](commands.md) and [api-gdscript.md](../reference/api-gdscript.md)). For a `kind=client` server, the same flow applies; client telemetry that
names an unprovisioned server is stored under `server_id = "client"` with an
auto-created client server row.

Optional per-game settings go in `/etc/peekaboo/peekaboo.toml` under
`[games.<id>]` (currently `web_origins` for cross-origin browser builds).
Restart the service after editing the config:

```sh
sudo systemctl restart peekaboo.service
```

## 6. Adapters and the root helper

Peekaboo never has sudo and runs with `NoNewPrivileges=yes`. Operations that
need root (restart, apply pending, rollback, discard pending, logs, probe,
hold set/clear) go through `peekaboo-ctl`, which is socket-activated on
`/run/peekaboo-ctl/control.sock` (`root:peekaboo 0660`) and checks peer uid via
`SO_PEERCRED`. Only the fixed argv in root-owned adapter files is executed — no
paths, units or arguments come from the request. Each action is logged to
journald.

Adapter files live at `/etc/peekaboo/adapters.d/<game>.<server>.toml` and must
be root-owned, not a symlink, and not group/other writable. The format
(actions, probe JSON, hold contract) is defined in
[helper.md](../reference/helper.md). Register and probe an adapter with:

```sh
sudo peekaboo-ctl adapter add ./example-game.prod.toml
sudo peekaboo-ctl adapter remove example-game prod
sudo peekaboo-ctl adapter test example-game prod
sudo peekaboo-ctl hold status --game example-game --server prod
```

`adapter add` validates the file and writes the normalized copy to
`/etc/peekaboo/adapters.d/`; `adapter remove GAME SERVER` removes it. Both
refresh the helper's systemd drop-in
(`peekaboo-ctl@.service.d/10-readwrite-paths.conf`) when run as root against
`/etc/peekaboo/adapters.d`, so `writable_paths`, `hold_file` and `native_lock`
are granted without re-running the installer. The helper runs with
`ProtectSystem=strict` and can only write where its unit allows. The refresh
uses `systemctl daemon-reload` and restarts active helper instances only when
idle; if the helper is busy it prints the `systemctl restart` command to run
later.

**Hold contract:** the helper creates/removes `hold_file` while holding
`native_lock` (`flock`). The game's automatic deployer must take the same lock
and skip while the hold file exists (an explicit operator deploy may bypass
it). Order in the UI: hold → drain (game command) → act → show probe result →
resume only with nothing pending → clear hold. `peekaboo-ctl hold clear` works
without the service. Without a hold the UI warns that an external deployer may
race.

**Docker-hosted game servers:** configure the adapter's `argv` to fixed
`docker` commands (for example `["/usr/bin/docker", "restart", "game-server"]`)
and put the docker socket or data paths the helper needs under writable paths.
The helper runs as root, so an adapter that can run `docker` commands gives
root-equivalent reach over anything the Docker daemon controls; treat adapter
files as root-only configuration and review them like sudoers rules. Keep game
data outside `/home` and `/root`: the helper has `ProtectHome=yes` and cannot
read or write there.

If the game server itself runs in a container (Docker or another PID
namespace), set `containerized = true` under `[games.<id>]` in
`peekaboo.toml`. Peekaboo cannot check that process through `/proc`: after a
disconnect the server reports `link_down` for 30 s and then `down`, and a
reconnect resets it to `ok`. A network fault longer than 30 s therefore looks
like a crash. Use one hosting style per game id. For a full Docker Compose
deployment see [docker.md](docker.md).

## 7. Stopping a game server cleanly

Godot 4 exits on `SIGTERM` without notifying scripts. A plain `systemctl
restart` or `docker stop` therefore closes the agent connection without a
`goodbye`, and Peekaboo records the run as an unclean exit (a crash). To stop
cleanly, have the game poll for a stop file; when it appears, call
`LiveOps.shutdown()` (which sends `goodbye {reason:"shutdown"}` and ends the run
cleanly as `shutdown`) and quit:

```gdscript
const STOP_FILE := "/run/example-game/stop"
var _stopping := false

func _process(_delta: float) -> void:
	if _stopping or not FileAccess.file_exists(STOP_FILE):
		return
	_stopping = true
	LiveOps.flush()
	await get_tree().create_timer(0.8).timeout
	LiveOps.shutdown(500)
	await get_tree().create_timer(0.1).timeout
	get_tree().quit(0)
```

`LiveOps.shutdown()` does not block waiting for the server to receive the
goodbye, hence the short wait afterwards. Remove the stop file before starting
the server again.

### systemd `ExecStop`

Create a writable runtime directory for the game user, then touch the stop file
and wait for the process to exit before systemd sends its default signal:

```ini
[Service]
User=game
RuntimeDirectory=example-game
ExecStartPre=/bin/rm -f /run/example-game/stop
ExecStop=/bin/sh -c 'touch /run/example-game/stop; while kill -0 "$MAINPID" 2>/dev/null; do sleep 0.2; done; rm -f /run/example-game/stop'
TimeoutStopSec=20s
```

The `ExecStop` shell runs as the service user (`$MAINPID` is provided by
systemd). If the game does not exit within `TimeoutStopSec`, systemd sends
`SIGTERM` and then `SIGKILL` as usual. `systemctl restart` and
`systemctl stop` both use `ExecStop`.

### Container entrypoint

A container running Godot directly as PID 1 gets `SIGTERM` on `docker stop` and
exits without running scripts. Start the game behind a small entrypoint that
turns `SIGTERM` into the stop file and waits for the game to quit:

```sh
#!/bin/sh
set -eu
STOP=/run/game/stop
rm -f "$STOP"
trap 'touch "$STOP"' TERM INT
# Start the game as a child; "$@" is the game command and args.
"$@" &
child=$!
while kill -0 "$child" 2>/dev/null; do
  sleep 0.2
done
wait "$child"
```

The stop path must be writable by the game user (`/run/game` or a mounted
directory). Give Docker enough time to wait for the poll and quit:

```yaml
services:
  game:
    stop_grace_period: 20s
    entrypoint: ["/usr/local/bin/stop-entrypoint.sh"]
    command: ["godot", "--headless", "--path", "/game", "--", ...]
```

```sh
docker stop -t 20 game
```

### Alert during planned restarts

A stopped server still becomes `down` (the containerized 30 s delay only delays
`link_down` to `down`; a dead host PID is `down` immediately), so `server_down`
with `for_s: 0` can fire during a restart that takes longer than an evaluator
tick. Set a 30 s delay on the rule:

```sh
sudo curl -sS -X PUT 'http://127.0.0.1:8787/api/v1/games/<game>/alert-rules/server_down?server=<server>' \
  -H "Host: $H" -H 'Tailscale-User-Login: alice@example.com' \
  -H 'X-Peekaboo-CSRF: <csrf>' -H 'Content-Type: application/json' \
  --data '{"enabled":true,"params":{},"for_s":30,"hold_s":120}'
```

Replace `H`, the CSRF token and the ids for your deployment; `for_s: 30` makes
the alert fire only when the server has been `down` for 30 s.

## 8. Backups, restore, retention and disk

- **Retention:** raw events, samples, rounds and other raw tables are kept for
  `[retention] raw_days` (default 90 days). Events older than 7 days are
  rejected at ingest. Installs and their daily activity rows are kept until
  "Forget this device"; set `[retention] install_inactive_days` to a positive
  number of days to remove installs with no diagnostics activity for that long
  (`0`, the default, keeps them forever). Their day rows older than
  `max(raw_days, 120)` days are pruned. Aggregates, error groups (with their last sample),
  audit log and manifests are kept forever; commands/jobs for 1 year.
- **Daily backups:** `peekaboo-backup.timer` runs `peekaboo-backup.service`
  daily (with `Persistent=true`) as user `peekaboo`:
  `peekaboo backup --config /etc/peekaboo/peekaboo.toml`. Backups use
  `VACUUM INTO`, run an integrity check, and rotate `keep_daily` (default 14)
  copies in `/var/backups/peekaboo`. The backup directory is `peekaboo` 0700.
- **Off-site copies:** the installer also adds the optional
  `peekaboo-backup-hook.timer` (disabled by default) and
  `/etc/peekaboo-backup-hook.conf`. Configure `HOOK` and enable the timer to copy
  new archives off the host hourly; see
  [backups.md](backups.md#off-site-copies) for the config, hook behaviour and an
  encrypted-destination example. Archives hold server keys and feedback text
  until rotation; gzip/zstd is not encryption.

  > The backup timer runs `peekaboo backup` daily as user `peekaboo` and keeps the newest
  > copies per `[backup] keep_daily`. Check the first run with
  > `systemctl status peekaboo-backup.service` (see [backups.md](backups.md)).

- **Restore:** stop the service first, then restore a backup over
  `/var/lib/peekaboo/peekaboo.db` as user `peekaboo`, removing stale
  `peekaboo.db-wal` and `peekaboo.db-shm` files:

  ```sh
  sudo systemctl stop peekaboo.service
  sudo install -o peekaboo -g peekaboo -m 0600 /var/backups/peekaboo/<file>.db \
    /var/lib/peekaboo/peekaboo.db
  sudo rm -f /var/lib/peekaboo/peekaboo.db-wal /var/lib/peekaboo/peekaboo.db-shm
  sudo systemctl start peekaboo.service
  ```

  `peekaboo restore` performs the same operation with checks; it also
  requires the service to be stopped. A database written by a newer binary is
  refused, so restore the matching backup when rolling back binaries.
- **Disk:** the database lives in `/var/lib/peekaboo` (SQLite WAL). Plan disk
  for raw data at roughly the event/sample rate × 90 days plus 14 backup
  copies of the database size. Check `du -sh /var/lib/peekaboo
  /var/backups/peekaboo` and the Overview host disk gauge.

## 9. Multi-game and multi-server layout

One Peekaboo install serves many games and many server processes on the same
VPS. Every stored record is scoped by `(game_id, server_id)`; the UI only shows
screens for capabilities the selected game's manifest declares.

- Each game has its own `peekaboo.json` manifest registered with
  `manifest add`, its own `[games.<id>]` config entry when it needs
  `web_origins`, and its own grants in `roles.toml` (`game = "<id>"`, or
  `game = "*"` with role `owner`).
- A game can have multiple servers (`prod`, `staging`, `eu`, …), each with its
  own `server add` key and its own adapter file
  `/etc/peekaboo/adapters.d/<game>.<server>.toml`.
- Each game server keeps its own systemd unit and OS user. Give each game a
  user different from `peekaboo` and from other games' users; the `peekaboo`
  user is dedicated to the service. Game units do not depend on Peekaboo and
  Peekaboo does not depend on them.
- Client telemetry for player-hosted and single-player runs is stored under
  game `(game_id, "client")` unless the record names a provisioned server.
- Resources are shared: with multiple games on one VPS, keep each game's unit within its own
  memory cap and remember Peekaboo's own ceiling is 128 MB for the service plus 32 MB for the
  helper.

## 10. Local development

For local UI/API work without Tailscale, Caddy or root:

```sh
make dev
```

`make dev` builds the binaries and runs

```sh
./bin/peekaboo serve --dev --config scripts/dev.toml
```

using a temporary SQLite DB under `/tmp/peekaboo-dev` and loopback listeners.
Dev mode (`dev = true` in the config, or `--dev`) relaxes the Host check to
loopback hosts and requires a loopback admin bind. Because roles default to
deny, pass dev grants either on the command line or in the config:

```sh
./bin/peekaboo serve --dev --config scripts/dev.toml \
  --dev-auth admin@example.com:owner
# or per game: --dev-auth alice@example.com:operator@minimal-game
```

`--dev-auth login:role` grants `owner` on `*`; `login:role@game` grants a role
on one game. `--dev-login <login>` is a local-only convenience: it uses that login for header-less
loopback requests, while `--dev-auth` still supplies the role. It requires dev mode and a loopback
admin listener. In config, `[dev] grants = ["admin@example.com:owner"]` enables
dev mode with grants (the `dev = true` scalar and `[dev]` table cannot both
appear in one TOML document). `scripts/dev.toml` is not a production config
and must never be installed as `/etc/peekaboo/peekaboo.toml`.

## 11. Upgrading and rolling back Peekaboo

Migrations run automatically when the service starts and have **no down
migrations**: a newer database is refused by an older binary. Always take a
pre-migration snapshot before replacing the `peekaboo` binary.

1. Build and verify the new binaries on the build host; copy
   `bin/peekaboo` (and a checksum) to the VPS.
2. Take a pre-migration snapshot as `peekaboo`, while the old service is still
   running (or stopped):
   ```sh
   sudo -u peekaboo /opt/peekaboo/bin/peekaboo backup --config /etc/peekaboo/peekaboo.toml
   # (or stop the service and copy /var/lib/peekaboo/peekaboo.db aside)
   ```
   Keep the previous binary next to the new one:
   `sudo cp -p /opt/peekaboo/bin/peekaboo /opt/peekaboo/bin/peekaboo.prev`.
3. **Routine service upgrade replaces only `/opt/peekaboo/bin/peekaboo`.** It
   never replaces `peekaboo-ctl`: the root helper is root-privileged and is
   upgraded deliberately and separately (review its unit/adapters, then run
   `deploy/install.sh` with `--bins` containing the new pair, or install just
   `peekaboo-ctl` and reload the socket/service). If units or the helper did not
   change, install the new service binary atomically and restart:
   ```sh
   sudo install -o root -g root -m 0755 ./peekaboo /opt/peekaboo/bin/.peekaboo.new
   sudo mv -f /opt/peekaboo/bin/.peekaboo.new /opt/peekaboo/bin/peekaboo
   sudo systemctl restart peekaboo.service
   sudo systemctl status peekaboo.service
   ```
   The installer is idempotent and keeps `peekaboo.toml` and `roles.toml`; it
   is safe to use when unit files also changed.
4. **Rollback:** stop the service, restore `peekaboo.prev` over
   `/opt/peekaboo/bin/peekaboo`, restore the pre-upgrade database snapshot
   (removing `-wal`/`-shm`), and start the service. If only the binary is
   rolled back without restoring the snapshot, the old binary may refuse the
   newer database.

Add `peekaboo-ctl` upgrades and config changes to the same change window, and
smoke-test the admin UI through Tailscale Serve after the restart.

## 12. Resource budget

Peekaboo is designed to stay small next to the game server(s) on the same host:

| Component | Limit |
|---|---|
| `peekaboo.service` | `MemoryHigh=96M`, `MemoryMax=128M`, `CPUQuota=25%`, `TasksMax=64`, `LimitNOFILE=1024` |
| `peekaboo-ctl` | `MemoryMax=32M`, `CPUQuota=10%`, `TasksMax=32` |
| `peekaboo-backup.service` | same limits as the service, runs once daily |

Worst case both Peekaboo processes together stay near 160 MB and a quarter of
one core; SQLite's total cache is bounded around 16 MB. Caddy (telemetry route
only), Tailscale and the game server share the rest of the machine. If a game
is added, size its own unit cap so the machine still leaves headroom for the
OS page cache.

## 13. Troubleshooting and removal

- Service logs: `journalctl -u peekaboo.service -n 50 -f` (JSON logs to
  journald). Helper audit/action log: `journalctl -u 'peekaboo-ctl@main.service' -n 50`.
- Units: `systemctl status peekaboo.service peekaboo-ctl.socket peekaboo-backup.timer`,
  `systemctl cat 'peekaboo-ctl@main.service'`.
- Health: `sudo curl -sS http://127.0.0.1:8787/healthz`; `ss -ltnp | grep -E '8787|8788|8789'`.
- Server connection: `sudo -u peekaboo /opt/peekaboo/bin/peekaboo server status
  --config /etc/peekaboo/peekaboo.toml --game GAME --id SERVER` (add `--json` for
  machine output; exit `0` connected, `3` not connected, `4` service not running, `1`
  could not check).
- A game project: `peekaboo doctor --project /path/to/game --key /path/to/key.json --service-url http://127.0.0.1:8787`
  checks manifest validity, key file correctness and service reachability.
- Tailscale: `tailscale status`, `tailscale serve status`, `tailscale funnel status`
  (Funnel must be off).
- Admin guard (`peekaboo-firewall.service`): `sudo nft list table inet peekaboo`,
  `systemctl status peekaboo-firewall.service` and
  `journalctl -u peekaboo-firewall.service -n 50`. If the table is missing, run
  `sudo systemctl restart peekaboo-firewall.service`; `start` does nothing while
  the unit is active. Peekaboo refuses to start if the guard cannot load; this
  is intended. Never enable `nftables.service` to persist the guard: the
  firewall unit already loads it at boot, and Ubuntu's default
  `/etc/nftables.conf` flushes UFW's and Docker's rules. Known limit:
  `systemctl reload nftables`, `nft flush ruleset` or deleting the table by
  hand removes the guard while Peekaboo keeps running; restart the firewall
  unit afterwards to reload it. Restarting the firewall unit can briefly
  restart the dashboard because `peekaboo.service` has
  `Requires=peekaboo-firewall.service`.
- Caddy: `PEEKABOO_TELEMETRY_HOST=telemetry.example.com caddy validate --config /etc/caddy/Caddyfile`
  and `journalctl -u caddy -n 50`.
- Start-up failure after an upgrade ("database is newer"): restore the
  pre-upgrade snapshot or reinstall the newer binary; see [section 11](#11-upgrading-and-rolling-back-peekaboo).
- See the [troubleshooting guide](troubleshooting.md).

Remove Peekaboo without touching game units or Tailscale Serve:

```sh
sudo deploy/uninstall.sh           # keeps /etc/peekaboo, /var/lib/peekaboo, backups
sudo deploy/uninstall.sh --purge   # also removes config, data, backups, user/group
```

`uninstall.sh` stops/disables the units (including the backup copy hook timer), removes the
installed shared helper rules under `/usr/local/lib/peekaboo/`, removes the binaries, hook script
and units, `/var/lib/peekaboo-update/backup-hook.json`
and the hook state folder, tmpfiles, nftables file/table and Caddy fragment (and the
Caddyfile only if the installer created it), and leaves an existing Caddyfile and
Tailscale Serve in place; `/etc/peekaboo-backup-hook.conf` is kept unless `--purge` is
given. Use `tailscale serve reset` to remove the Serve configuration.
