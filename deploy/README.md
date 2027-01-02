# deploy/

Installation and hardening assets for a Linux VPS (systemd + nftables +
Caddy + Tailscale). The native operator guide is
[`docs/guides/deployment.md`](../docs/guides/deployment.md); for the Docker
Compose deployment of Peekaboo and game servers, see
[`docs/guides/docker.md`](../docs/guides/docker.md), and for installing the host
tools on a Docker host without the native service, see
[`docs/guides/docker-host.md`](../docs/guides/docker-host.md).

| Path | Installed to | Purpose |
|---|---|---|
| `systemd/peekaboo.service` | `/etc/systemd/system/` | unprivileged service (user `peekaboo`), hardened, loopback only; requires `peekaboo-firewall.service` |
| `systemd/peekaboo-firewall.service` | `/etc/systemd/system/` | oneshot guard that loads `nftables/peekaboo.nft` at boot; required by `peekaboo.service`, `PartOf=nftables.service` |
| `systemd/peekaboo-ctl.socket` | `/etc/systemd/system/` | helper socket `/run/peekaboo-ctl/control.sock`, `root:peekaboo 0660` |
| `systemd/peekaboo-ctl@.service` | `/etc/systemd/system/` | root helper daemon, socket-activated as `peekaboo-ctl@main.service`; `@PEEKABOO_UID@` replaced by `install.sh` or rendered by `install-docker-host.sh` |
| `systemd/peekaboo-backup.service` | `/etc/systemd/system/` | daily `peekaboo backup` (oneshot, user `peekaboo`) |
| `systemd/peekaboo-backup.timer` | `/etc/systemd/system/` | daily timer with `Persistent=true` |
| `systemd/peekaboo-release@.service` | `/etc/systemd/system/` | oneshot root release command for `<game>.<server>.<verb>`; `SuccessExitStatus=4 8` |
| `systemd/peekaboo-release-tick@.timer` | `/etc/systemd/system/` | 15 s release tick timer for `<game>.<server>` (`tick` recovers and applies waiting releases) |
| `systemd/peekaboo-release-shutdown@.service` | `/etc/systemd/system/` | per-server oneshot unit for `<game>.<server>`: `boot` removes the shutdown flag and `shutdown` stops the container cleanly before a host shutdown or reboot |
| `tmpfiles/peekaboo.conf` | `/usr/lib/tmpfiles.d/` | native install: creates `/run/peekaboo-ctl`, data, backup and config directories |
| `tmpfiles/peekaboo-docker-host.conf` | `/usr/lib/tmpfiles.d/` | Docker host: creates `/run/peekaboo-ctl`, config and release directories |
| `nftables/peekaboo.nft` | `/etc/nftables.d/` | blocks non-root loopback access to `tcp/8787`; loaded by `peekaboo-firewall.service` |
| `caddy/peekaboo.caddy` | `/etc/caddy/conf.d/` | `POST /telemetry` site fragment using `{$PEEKABOO_TELEMETRY_HOST}` |
| `peekaboo.toml.example` | `/etc/peekaboo/peekaboo.toml` | service configuration matching `internal/config` |
| `roles.toml.example` | `/etc/peekaboo/roles.toml` | role grants matching `internal/config/roles.go` |
| `install.sh` | run from repo checkout | native idempotent installer (`--dry-run` supported; never rewrites an existing Caddyfile) |
| `uninstall.sh` | run from repo checkout | stops/removes native units and files; keeps data unless `--purge` |
| `docker/peekaboo-update` | `/usr/local/sbin/peekaboo-update` | Docker image updater (works without `peekaboo-ctl`) |
| `docker/peekaboo-update.service` | `/etc/systemd/system/` | oneshot service for the image updater |
| `docker/peekaboo-update.timer` | `/etc/systemd/system/` | daily image update timer with a boot catch-up |
| `docker/peekaboo-backup-hook` | `/usr/local/sbin/peekaboo-backup-hook` | off-site backup hook: delivers each new backup archive to the admin `HOOK` |
| `docker/peekaboo-backup-hook.service` | `/etc/systemd/system/` | oneshot service for the off-site backup hook (Docker host) |
| `docker/peekaboo-backup-hook.timer` | `/etc/systemd/system/` | hourly off-site backup hook timer (installed disabled) |
| `systemd/peekaboo-backup-hook.service` | `/etc/systemd/system/` | oneshot service for the off-site backup hook (native) |
| `systemd/peekaboo-backup-hook.timer` | `/etc/systemd/system/` | hourly off-site backup hook timer (native, installed disabled) |
| `peekaboo-backup-hook.conf` (created by installers) | `/etc/peekaboo-backup-hook.conf` | backup hook settings (`HOOK`, optional `PROJECT_DIR`, `BACKUP_DIR`, `TIMEOUT`); never overwritten |
| `install-docker-host.sh` | run from repo checkout or installed copy | Docker-host installer (idempotent, unattended, `--from-release VERSION`, `--check`, `--uninstall`) |
| `uninstall-docker-host.sh` | run from repo checkout or installed copy | wrapper for `install-docker-host.sh --uninstall` |
| `update-host-tools.sh` | run from repo checkout or `/usr/local/sbin/peekaboo-update-host-tools` | download, verify and atomically update the Docker-host tools from a release |
| `lib/common.sh` | `/usr/local/lib/peekaboo/deploy/lib/common.sh` | shared writable-path, file-writing and install helpers; also sourced by `peekaboo-ctl adapter add/remove` to refresh helper paths |

Notes:

- `install.sh` writes the initial `ReadWritePaths` drop-in for `peekaboo-ctl@.service`
  from the adapters in `/etc/peekaboo/adapters.d`; `peekaboo-ctl adapter add/remove`
  refreshes that drop-in from then on, reloading systemd and restarting the helper
  only when active and idle.
- `peekaboo backup`/`restore` are implemented and the backup timer uses them
  (see `docs/guides/backups.md`).
- The release units run `/usr/local/bin/peekaboo-ctl release run`; see
  `docs/reference/releases.md` for configuration, triggers and the writable paths they need.
  Enable `peekaboo-release-tick@<game>.<server>.timer` to apply releases and start games after
  boot, and `peekaboo-release-shutdown@<game>.<server>.service` beside it for clean stops at
  host shutdown and reboot. The shutdown unit needs the matching `peekaboo-ctl` binary, so
  `update-host-tools.sh` installs both together.
- `install-docker-host.sh` installs the same helper and release units but no native
  service: it renders `@PEEKABOO_UID@` in the base helper unit and writes numeric
  `SocketGroup` and `--allow-uid` drop-ins from `--helper-user` (default 10001),
  merges `d` entries in `/etc/tmpfiles.d/peekaboo-games.conf` from `--run-dir`
  flags owned by `--game-user` (default 10002), creates the shared Docker network
  and installs the image updater unless `--no-updater` is given. It never
  overwrites `/etc/peekaboo-update.conf`. The Compose override for the shared
  network is `docker-compose.shared-network.yml` in the repository root.
- The admin guard is loaded by `peekaboo-firewall.service` at boot. If
  `nft list table inet peekaboo` is empty, run
  `sudo systemctl restart peekaboo-firewall.service` (`start` is a no-op while
  the unit is active). Peekaboo refuses to start if the guard cannot load.
  Never enable `nftables.service` to persist the guard: its default
  `/etc/nftables.conf` flushes UFW's and Docker's rules, and reloading it,
  `nft flush ruleset` or deleting the table by hand removes the guard until
  `systemctl restart peekaboo-firewall.service`. Restarting the firewall unit
  can briefly restart the dashboard because `peekaboo.service` has
  `Requires=peekaboo-firewall.service`.
- Never run `install.sh` against a production host without reading the guide
  and testing on a disposable VM first (nftables behaviour, Serve identity
  headers, and hardening need a real boot to verify).
