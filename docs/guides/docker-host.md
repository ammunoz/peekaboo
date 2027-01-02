# Docker-host tools

This guide installs the Peekaboo host tools on a Docker host that runs game servers in
containers, without the native Peekaboo service. For running Peekaboo itself with Docker
Compose, see [docker.md](docker.md); for the native VPS install, see
[deployment.md](deployment.md).

The installer can run unattended from a provisioning script. It never prompts when stdin is
not a terminal or when `--yes` / `--non-interactive` is given, and every setting has a flag or
an environment variable. Exit codes:

| Exit | Meaning |
|---|---|
| `0` | Installed, uninstalled, or `--check` passed (warnings allowed) |
| `1` | A check or install step failed |
| `2` | Wrong usage |

## Requirements

- Root access (use `sudo`). The host tools are root-owned and bind the helper socket.
- Docker Engine installed and running, with `docker info` working.
- systemd installed (`systemctl` and `systemd-tmpfiles` available).
- Docker Compose **2.24.4 or newer** if you use `docker-compose.shared-network.yml` (it uses
  the `!override` tag).
- The game containers use numeric uid/gid `10002` by default (`--game-user`), and the helper
  accepts the Peekaboo service uid `10001` by default (`--helper-user`). No host `peekaboo`
  account is needed. If no group has the helper gid, the installer creates the system group
  `peekaboo-helper` at that gid; an existing group with the same gid is reused. It never
  creates a group named `peekaboo` (that name marks a native install), and it fails if
  `peekaboo-helper` already exists with a different gid.
- The repository checkout has `bin/peekaboo-ctl` (run `make build`), or pass `--binary PATH`,
  or use `--from-release VERSION`.

## Install

From a checkout, with the release tools already built into `bin/`:

```sh
sudo deploy/install-docker-host.sh --yes
```

From a published release (downloads the release tarball, verifies its SHA-256 checksum and
installs the release's `peekaboo-ctl`, units and updater):

```sh
sudo deploy/install-docker-host.sh --from-release 0.3.1 --yes
```

A fresh host can also run the installer copied out of a release tarball:

```sh
tar -xzf peekaboo-0.3.1-linux-amd64.tar.gz
sudo peekaboo-0.3.1-linux-amd64/deploy/install-docker-host.sh --from-release 0.3.1 --yes
```

The download base URL defaults to
`https://github.com/ammunoz/peekaboo/releases/download/vVERSION` and can be overridden with
`--base-url URL` on `update-host-tools.sh` or `PEEKABOO_RELEASE_BASE_URL` for mirrors and
tests. `PEEKABOO_RELEASE_REPO=OWNER/REPO` overrides the GitHub repository.

Common install options:

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `--binary PATH` | `PEEKABOO_BINARY` | repo `bin/peekaboo-ctl` | install this `peekaboo-ctl` |
| `--from-release VERSION` | `PEEKABOO_FROM_RELEASE` | — | update host tools from a release and use its binary |
| `--helper-user UID` | `PEEKABOO_HELPER_USER` | `10001` | numeric uid/gid for the helper socket and `--allow-uid` |
| `--game-user UID` | `PEEKABOO_GAME_USER` | `10002` | numeric uid/gid of game containers and run folders |
| `--operator USER` | `PEEKABOO_OPERATOR` | none | existing login allowed to read game run folders through `peekaboo-operators`; persisted |
| `--egress-block` | `PEEKABOO_EGRESS_BLOCK=1` | off | restrict game containers with `peekaboo-egress.slice`; persisted |
| `--network NAME` | `PEEKABOO_NETWORK` | `peekaboo` | shared Docker network to create or reuse |
| `--run-dir PATH` | `PEEKABOO_RUN_DIRS` (whitespace-separated) | none | repeatable `/run/<game>` folder for a game |
| `--project-dir DIR` | `PEEKABOO_PROJECT_DIR` | `/opt/peekaboo` | Compose project directory for a new updater config |
| `--with-updater` / `--no-updater` | `PEEKABOO_UPDATER=1` / `0` | `--with-updater` | install the image updater and timer |
| `--yes`, `--non-interactive` | `PEEKABOO_NON_INTERACTIVE=1` | prompts only on a terminal | never prompt |

`--helper-user` and `--game-user` must be numeric and different. `--binary` and
`--from-release` are mutually exclusive. The installer is idempotent: re-running
it with the same flags changes nothing, and it never overwrites an existing
`/etc/peekaboo-update.conf`, `/etc/peekaboo-backup-hook.conf` or any file in
`/etc/peekaboo/adapters.d`, `/etc/peekaboo/releases.d` or `/var/lib/peekaboo-releases`.
The installer always installs the backup copy hook files and creates
`/etc/peekaboo-backup-hook.conf` when missing (the timer stays disabled), even with
`--no-updater`. It records what it created in
`/var/lib/peekaboo-update/installer-state` (`key=value`: created helper/operator groups,
operator membership, operator user/group and the egress setting) so uninstall removes only
those resources.

### Check an installed host

```sh
sudo deploy/install-docker-host.sh --check
```

`--check` changes nothing and honours `--root DIR` and `--helper-user UID`. It exits `1` on
errors: no group has the helper gid (default `10001`), or the helper socket
`/run/peekaboo-ctl/control.sock` is missing, is not mode `0660`, or is in another group. It
exits `0` with warnings when a release config in `/etc/peekaboo/releases.d` has no installed
or enabled release timer or shutdown unit, or when the installer state records egress blocking
but `/etc/systemd/system/peekaboo-egress.slice` is missing. An install runs the same check at
the end and reports its findings as warnings, never failing the install.

### Updater and timer

Unless `--no-updater` is given, the installer installs
`/usr/local/sbin/peekaboo-update`, its service and daily timer, and enables the timer. If
`/etc/peekaboo-update.conf` does not exist, it is created with `--project-dir` (default
`/opt/peekaboo`). Existing config is never modified.

The installer does **not** set `PEEKABOO_CHANNEL`. With the channel empty in the project's
`.env`, the updater exits `0` and does nothing; set
`PEEKABOO_CHANNEL=ghcr.io/ammunoz/peekaboo:latest` in `.env` to opt in. Live servers should
follow `latest`; `edge` is rebuilt from `main` and is for testing only. See
[the automatic updates section](docker.md#automatic-updates) for the backup, verification and
rollback steps. With `--no-updater` the installer skips the updater script, units, timer and
config; uninstall does not remove pre-existing updater files unless they were installed and no
updates are recorded.

### Backup copy hook

The installer also installs `/usr/local/sbin/peekaboo-backup-hook`, its service and hourly timer
(installed but **not enabled**), and creates `/etc/peekaboo-backup-hook.conf` only when missing
(`0644 root:root`, commented sample). Edit the config, set `HOOK` and `PROJECT_DIR`, then enable
the timer:

```sh
sudoedit /etc/peekaboo-backup-hook.conf
sudo systemctl enable --now peekaboo-backup-hook.timer
```

`HOOK` is required and must be the absolute path of a root-owned, not group/other-writable
executable. It is called with one argument: the path of a copied archive, beside its `.sha256`
sidecar. Put extra arguments in a small wrapper script named as `HOOK`. `PROJECT_DIR` is the
Compose project directory (archives are read through `docker compose exec -T backup`);
`BACKUP_DIR` defaults to `/var/backups/peekaboo` (inside the container) and `TIMEOUT` to `30m`
for each copy and the hook run. The config holds `KEY=VALUE` lines, not shell.

A run copies only new top-level `peekaboo-*.db.zst` archives (not `pre-update/`) into a root-only
temporary folder as the service user, checks the SHA-256, runs `HOOK`, records the name only after
the hook succeeds, and removes the copy. On the first run only the newest archive is copied and the
rest are marked as already seen; later runs copy new archives oldest first. A failure stops the run
and the next hourly run retries it; local backups are never changed. While an image update runs,
the hook skips that hour silently. Delivery is at-least-once, so `HOOK` should tolerate duplicates.

State is in `/var/lib/peekaboo-backup-hook/state.json` (`0600 root`); the result is in
`/var/lib/peekaboo-update/backup-hook.json` (`0644`), with `result` set to `delivered`,
`unchanged`, `failed` or `error` and exit `0` for the first two. With
`docker-compose.helper.yml` enabled, the Overview screen shows the last result, the last successful
copy time, and warns when no copy has succeeded for over 36 hours. See
[backups.md](backups.md#off-site-copies) for an example wrapper and the encryption warning.

Uninstall stops and disables the timer, removes the script, units and state folder, and keeps
`/etc/peekaboo-backup-hook.conf` unless `--purge-config` is given. It also removes
`/var/lib/peekaboo-update/backup-hook.json` when it removes the updater; if recorded updates keep
the updater state folder, the result file stays with it (see [Uninstall](#uninstall)).

### Shared Docker network

The installer creates the Docker network named by `--network` (default `peekaboo`, or
`PEEKABOO_NETWORK`). To put the Peekaboo Compose stack on that network, copy
`docker-compose.shared-network.yml` beside `docker-compose.yml` (copies of it and the optional
`docker-compose.helper.yml` dashboard override are also installed under `/usr/local/lib/peekaboo/`)
and add to `.env`:

```sh
COMPOSE_FILE=docker-compose.yml:docker-compose.shared-network.yml
PEEKABOO_NETWORK=peekaboo
```

`docker-compose.shared-network.yml` overrides the `default` network to an external network
named `${PEEKABOO_NETWORK:-peekaboo}`. `COMPOSE_FILE` applies to every `docker compose`
command run in that project, including `deploy/docker/peekaboo-update`. Use a separate
`--network` name (and matching `PEEKABOO_NETWORK`) for each isolated host stack.

### Game run folders

Status, drain and stop files live under `/run/<game>`, which is emptied at boot. The installer
creates `/run/peekaboo-ctl` through `/usr/lib/tmpfiles.d/peekaboo-docker-host.conf` and, for
each `--run-dir /run/<game>` given, writes an entry to `/etc/tmpfiles.d/peekaboo-games.conf`:

```text
d /run/my-game 0755 10002 10002 -
```

The folder is owned by the numeric game user (`--game-user`, default `10002`). Pass `--run-dir`
for every game server that uses status, drain or stop files (see
[releases.md](../reference/releases.md#game-status-and-signal-files)). The installer merges
into `/etc/tmpfiles.d/peekaboo-games.conf`: comments and existing `d` entries stay, and new
`--run-dir` paths are added. Existing entries keep their owner unless `--game-user` (or
`PEEKABOO_GAME_USER`) is given explicitly; then all `d` entries are rewritten to that uid/gid
and their existing run folders are changed to match. Without `--run-dir` the installer leaves
an existing file alone unless `--game-user` was given explicitly. To add a game later, either
re-run the installer with all `--run-dir` flags or add the line yourself and run
`systemd-tmpfiles --create /etc/tmpfiles.d/peekaboo-games.conf`.

### Operator access (optional)

`--operator USER` names an existing login that should be able to read the game run folders
without joining the game's group and gaining its key access. The installer:

- Rejects a user whose uid or primary gid equals `--helper-user` or `--game-user` (default
  `10001` or `10002`); the root helper trusts the helper number.
- Creates or reuses the group `peekaboo-operators` and adds the user to it.
- Rewrites every eligible game `d` entry in `/etc/tmpfiles.d/peekaboo-games.conf`, including
  existing entries, to mode `2750` with owner `--game-user` and group `peekaboo-operators`,
  and updates existing live `/run/<game>` folders to match. Three- and four-digit modes are
  recognized.
- Records the operator user, group, created membership and whether it created the group in
  `installer-state`, and re-applies them on later installer runs without `--operator`.

The operator group gets the game run folders only. It must never be given the server key,
the helper socket or Peekaboo's data. The game itself must create files the operator may read
with group-readable permissions, for example `0640` for the status file. Without `--operator`
nothing changes. Uninstall removes the membership and the group only if the installer created
them; a pre-existing group or membership is kept.

### Blocking game egress (optional)

`--egress-block` creates `/etc/systemd/system/peekaboo-egress.slice` and enables it. It
requires Docker's `systemd` cgroup driver (`docker info --format '{{.CgroupDriver}}'` must
print `systemd`). On every run with the flag, the installer reads all subnet lines (IPv4 and
IPv6) from `docker network inspect <network> --format '{{range .IPAM.Config}}{{.Subnet}}{{"\n"}}{{end}}'`.
If inspection fails, a subnet is invalid
or there is no subnet, it exits without writing or changing the slice. The slice contains
`IPAddressDeny=any` and `IPAddressAllow=127.0.0.0/8`, `::1/128` and every shared-network
subnet, with `WantedBy=multi-user.target`; then it runs `systemctl daemon-reload` and
`systemctl enable --now peekaboo-egress.slice`.

The flag is persisted in `installer-state`. Re-running with `--egress-block` refreshes the
allowed subnets; re-running without the flag keeps the existing slice. The template's `game`
service has `cgroup_parent: ${GAME_CGROUP_PARENT:-}` and `.env.example` documents
`GAME_CGROUP_PARENT=peekaboo-egress.slice`. The installer prints that line but never edits
`/opt/game-host/.env`; set it there and recreate the game container. The empty default leaves
Docker's normal parent cgroup. With the slice set, the game cannot reach the internet but can
still reach Peekaboo on the shared network and its loopback-published port. Uninstall removes
the slice and warns you to clear `GAME_CGROUP_PARENT`.

### Release units

`peekaboo-release@.service`, `peekaboo-release-tick@.timer` and
`peekaboo-release-shutdown@.service` are installed but not enabled. Enable the tick timer for
each game server after configuring it; it is also what starts the game after a reboot:

```sh
systemctl enable --now peekaboo-release-tick@my-game.prod-1.timer
```

For clean stops at host shutdown and reboot, enable the shutdown unit beside the timer. It
needs the matching `peekaboo-ctl` binary (the updater installs both together):

```sh
systemctl enable peekaboo-release-shutdown@my-game.prod-1.service
```

Release configuration, archives, commands, triggers and the shutdown unit's `boot`/`shutdown`
verbs are in [releases.md](../reference/releases.md). The release units use `/usr/local/bin/peekaboo-ctl`
and `/etc/peekaboo/releases.d`; Docker itself should be enabled at boot. Host tuning such as
Docker `live-restore` and log limits is left to your Docker daemon configuration.

## Installed layout

| Path | Purpose |
|---|---|
| `/usr/local/bin/peekaboo-ctl` | host tools binary (release tool, helper, `version`) |
| `/usr/local/sbin/peekaboo-update` | Docker image updater (when installed) |
| `/usr/local/sbin/peekaboo-backup-hook` | off-site backup copy hook |
| `/etc/systemd/system/peekaboo-ctl.socket`, `peekaboo-ctl@.service` | helper units (base unit rendered with `--helper-user`) |
| `/etc/systemd/system/peekaboo-ctl.socket.d/10-docker-host.conf` | numeric `SocketGroup` (`--helper-user`) |
| `/etc/systemd/system/peekaboo-ctl@.service.d/10-docker-host.conf` | helper path and numeric `--allow-uid` (`--helper-user`) |
| `/etc/systemd/system/peekaboo-ctl@.service.d/10-readwrite-paths.conf` | writable paths for adapters |
| `/etc/systemd/system/peekaboo-release@.service`, `peekaboo-release-tick@.timer`, `peekaboo-release-shutdown@.service` | game release units |
| `/etc/systemd/system/peekaboo-update.service`, `peekaboo-update.timer` | image updater units |
| `/etc/systemd/system/peekaboo-backup-hook.service`, `peekaboo-backup-hook.timer` | backup copy hook units (timer disabled) |
| `/usr/lib/tmpfiles.d/peekaboo-docker-host.conf` | `/run/peekaboo-ctl` and state/config directories |
| `/etc/tmpfiles.d/peekaboo-games.conf` | generated `/run/<game>` entries |
| `/etc/peekaboo/adapters.d`, `/etc/peekaboo/releases.d` | adapter and release configs (kept by default) |
| `/var/lib/peekaboo-releases` | game release archives, state and holds (kept by default) |
| `/etc/peekaboo-update.conf` | updater project directory (created only when missing) |
| `/etc/peekaboo-backup-hook.conf` | backup copy hook config (created only when missing) |
| `/var/lib/peekaboo-update` | updater state; always created because the helper override mounts it |
| `/var/lib/peekaboo-update/installer-state` | installer-created resources (`key=value`); kept unless `--purge-config` or `--purge-update-state` |
| `/etc/systemd/system/peekaboo-egress.slice` | egress slice (when `--egress-block` was used) |
| `/var/lib/peekaboo-update/backup-hook.json` | last backup copy hook result (appears after the first run) |
| `/var/lib/peekaboo-backup-hook` | backup copy hook state (`state.json`) |
| `/usr/local/lib/peekaboo/` | installed deploy assets, wrappers and Compose override |
| `/usr/local/lib/peekaboo/deploy/lib/common.sh` | shared shell rules used by `peekaboo-ctl adapter add/remove` to refresh the helper writable paths |
| `/usr/local/sbin/peekaboo-update-host-tools`, `peekaboo-install-docker-host` | wrappers installed by `update-host-tools.sh` |

The helper socket is `/run/peekaboo-ctl/control.sock`, owned by root with group `--helper-user`
(default `10001`) and mode `0660`. Adapter files in `/etc/peekaboo/adapters.d` are picked up by
`peekaboo-ctl serve`. Registering or removing one with `sudo peekaboo-ctl adapter add` /
`sudo peekaboo-ctl adapter remove GAME SERVER` also refreshes the `ReadWritePaths` drop-in from
the adapter's `hold_file`, `native_lock` and `writable_paths` entries, reloads systemd, and
restarts the helper only when it is active and has no action in flight. If the helper is busy it
warns with the restart command; no second installer run is needed.

## Updating host tools

Host tools follow releases (there is no `edge` build of the host tools). Update them to a
release with one command:

```sh
sudo peekaboo-update-host-tools 0.3.1
```

or, from a checkout, `sudo deploy/update-host-tools.sh 0.3.1`. Add `--dry-run` to verify the
download and print changes without writing anything. The command:

- Downloads `peekaboo-<version>-linux-<arch>.tar.gz` and `SHA256SUMS` from the GitHub release,
  and refuses to continue if the tarball's SHA-256 does not match. There is no skip-verify
  option.
- Atomically replaces `/usr/local/bin/peekaboo-ctl` and updates the release units (including
  `peekaboo-release-shutdown@.service`, which needs the matching `peekaboo-ctl` boot/shutdown
  verbs), helper units (when already installed), updater script and units (when the host
  already has the updater), backup copy hook script and units (when the host already has the
  hook; the timer is never enabled), installed deploy assets and the Compose overrides under
  `/usr/local/lib/peekaboo/`. Files that did not change are left untouched. New units are
  installed but never enabled; enable `peekaboo-release-shutdown@<game>.<server>.service` per
  game server yourself. The numeric `--allow-uid` rendered into the helper base unit and
  drop-in is preserved.
- Runs `systemctl daemon-reload` only when a unit changed, and may restart
  `peekaboo-ctl@main.service` when `peekaboo-ctl` changed. An action in flight is interrupted
  and recovered by the release tick timer. It never restarts a game, and never restarts
  `peekaboo-update.service`.
- Never touches `/etc/peekaboo`, `/etc/peekaboo/adapters.d`, `/etc/peekaboo/releases.d`,
  `/etc/peekaboo-update.conf`, `/etc/peekaboo-backup-hook.conf`, `/var/lib/peekaboo-releases`,
  holds or `/var/lib/peekaboo-update/installer-state`.

If the host was installed with `--no-updater`, the update keeps it that way and does not add
the updater files or touch the config file. The same applies when a release archive lacks the
updater files: the installed updater and config are kept as they are. Backup copy hook files are
updated only where the hook is already installed; a host that got its tools before the hook
existed needs the installer run again to gain it.

A mismatch between the host tools and the Peekaboo image version is reported as a warning by
the image updater, never as a release failure; `peekaboo-ctl version --json` prints the host
tools version.

## Uninstall

```sh
sudo deploy/uninstall-docker-host.sh --yes
```

This is the same as `sudo deploy/install-docker-host.sh --uninstall --yes`. It stops and
disables the helper socket, per-game release tick timers, per-game release shutdown units and
the backup copy hook timer, and removes the units, helper drop-ins, tmpfiles entries,
`peekaboo-ctl`, updater files (see below),
the backup copy hook files and its state folder, installed deploy assets (including
`/usr/local/lib/peekaboo/deploy/lib/common.sh`) and `/run/peekaboo-ctl`.
It also removes the `peekaboo-helper` group, the `peekaboo-operators` group and operator
membership only when `installer-state` records that the installer created them (a group still
in use is kept with a warning), and removes `peekaboo-egress.slice` with a warning to clear
`GAME_CGROUP_PARENT`. The hook's result file `/var/lib/peekaboo-update/backup-hook.json` is
removed together with the updater state folder; when recorded updates make the updater files
and `/var/lib/peekaboo-update` stay (see below), that result file stays with them.

Kept by default:

- `/etc/peekaboo/adapters.d` and `/etc/peekaboo/releases.d` configuration.
- `/var/lib/peekaboo-releases` game release archives, state and holds.
- `/etc/peekaboo-update.conf`.
- `/etc/peekaboo-backup-hook.conf`.
- The shared Docker network.

Uninstall options:

| Flag | Effect |
|---|---|
| `--purge-update-state` | remove `/usr/local/sbin/peekaboo-update`, updater units and `/var/lib/peekaboo-update` even when updates are recorded |
| `--purge-releases` | also remove `/var/lib/peekaboo-releases` and `/etc/peekaboo/releases.d` |
| `--purge-config` | also remove `/etc/peekaboo/adapters.d`, `/etc/peekaboo/releases.d`, `/etc/peekaboo-update.conf`, `/etc/peekaboo-backup-hook.conf` and `/var/lib/peekaboo-update/installer-state` |
| `--remove-network` | also remove the Docker network (`--network NAME`, default `peekaboo`) |

When the updater state file records an update, uninstall keeps the updater files and
`/var/lib/peekaboo-update` unless `--purge-update-state` is given. On an interactive terminal
without `--yes` it asks first; when unattended it keeps them and reports that they were kept.
When no update is recorded, the updater files are removed.

A host that runs the native Peekaboo service uses [deployment.md](deployment.md) and
`deploy/uninstall.sh` instead.
