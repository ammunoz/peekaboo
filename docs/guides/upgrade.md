# Upgrading and compatibility

Peekaboo has three independently versioned parts that must keep talking to each other:

| Part | Version marker | Where it lives | Upgraded by |
|---|---|---|---|
| Service + admin UI | binary build, database `user_version` | `/opt/peekaboo/bin/peekaboo` (UI embedded in the binary) | replacing the binary and restarting |
| Game agent protocol | WebSocket subprotocol `peekaboo.v1`, auth transcript `peekaboo-auth-v1` | service and `addons/peekaboo/core/` | changing both sides together only for a new subprotocol |
| Addon | `addon_version` `0.3.1` (`addons/peekaboo/plugin.cfg`) | copied into each game repository | extracting the release zip (or copying `addons/peekaboo/`) and redeploying the game; see [addons/peekaboo/CHANGELOG.md](../../addons/peekaboo/CHANGELOG.md) |
| Manifest | `manifest_version: 1` | `peekaboo.json` in each game repository | `peekaboo manifest add` or the server's `declarations` message |

The root helper `peekaboo-ctl` is a separate root-privileged binary and adapter format (see
[reference/helper.md](../reference/helper.md)); it is upgraded deliberately, not as a side effect
of replacing `peekaboo`.

This page covers compatibility rules, the safe upgrade sequence, rolling manifest changes and what
rollback can and cannot undo. Installation layout and first-time setup are in
[deployment.md](deployment.md); snapshot commands in detail are in [backups.md](backups.md).
Docker Compose backup, restore and upgrade commands are in [docker.md](docker.md#9-backup-restore-and-upgrade).

---

## 1. Compatibility rules

**Wire protocol is fixed at `peekaboo.v1`.** A connection must request subprotocol `peekaboo.v1`
and sign the `peekaboo-auth-v1` transcript. There is no negotiation of a different protocol in
this release. A changed protocol would be a new subprotocol; old and new binaries do not silently
reinterpret each other's frames.

**Addon and service degrade through capability negotiation and optional fields:**

- The addon offers wire capabilities `core`, `gauges`, `events`, `commands`, `error_capture`,
  `rooms`, `players`, `matches`, `scores`, `participation`, `feedback` (each version 1). The service
  answers with the intersection at the lower version. Only `core:1` is mandatory.
- A newer addon talking to an older service counts calls for capabilities the service did not
  offer as no-ops (`status().noops`); it does not error or disconnect.
- A newer service accepts an older addon that omits newer optional fields (for example
  `hello.handlers` is treated as "no handlers", so commands are offered only after the addon can
  report them; `hello.addon.commit` is optional and older services ignore it, leaving
  `addon_commit` empty). Unknown non-fatal message types are ignored. The addon `0.3.0`
  `device_snapshot` diagnostic is rejected per record by older services (the client drops it), so
  upgrade the service before the addon.
- A manifest from an older addon is validated against the same rules. A manifest that uses a
  newer manifest schema version is rejected (`invalid_declaration` / `manifest_version`).

**The database is migrated forward only.** `internal/store/migrations/*.sql` are applied in order
inside transactions when the service opens the database; `PRAGMA user_version` records the
schema version. An older binary refuses a database whose `user_version` is newer than it supports
(`store: database … has user_version N, newer than supported version M`) and exits. There are no
down migrations. Before applying migrations to a non-empty database, `store` writes an automatic
snapshot next to the database named `<db>.v<old-version>.<UTC timestamp>.bak` using `VACUUM INTO`.
That snapshot is a convenience, not a substitute for the verified backup described below.

**Manifests are immutable and additive.** Bodies are stored once by hash; `rules_version` pins
scoring definitions; registered feedback form definitions are immutable per `(game_id, form id,
version)` (any edit needs a new `version`; old form versions stay registered and readable); old
manifests and old activity versions stay queryable. A manifest change never requires a service
restart or database migration — but an older service rejects an unknown `feedback` manifest field, so
feedback needs the upgrade order below.

**Roles and configuration are read at startup.** `roles.toml`, grants, `[games].web_origins`,
`tailscale_host`, `tailscale_protocol`, listeners and helper socket path take effect only after restarting
`peekaboo.service`. New optional config keys normally have defaults, but check
`deploy/peekaboo.toml.example` and `internal/config` when a release notes a new required key.

---

## 2. Before any upgrade

1. **Read the change list** and note whether it touches the service binary, the root helper, unit
   files, the addon, the manifest schema or the wire protocol.
2. **Build and test on the build host:**

   ```sh
   make build
   make test
   make conformance     # needs godot, curl, jq
   ```

   `make build` also rebuilds the embedded web UI, so `bin/peekaboo` contains matching server and
   UI code.
3. **Take and verify a snapshot** with the currently installed binary (or the new one, provided
   the database is not newer than it). Run it as the `peekaboo` user; the backup directory must be
   writable by that user.

   ```sh
   sudo -u peekaboo /opt/peekaboo/bin/peekaboo backup \
     --config /etc/peekaboo/peekaboo.toml
   # prints e.g. /var/backups/peekaboo/peekaboo-20261228T120000Z.db.zst

   sudo -u peekaboo /opt/peekaboo/bin/peekaboo backup verify \
     --file /var/backups/peekaboo/peekaboo-20261228T120000Z.db.zst
   ```

   `backup` writes a consistent snapshot with `VACUUM INTO`, verifies it with
   `PRAGMA integrity_check`, zstd-compresses it to `peekaboo-<UTC>.db.zst` (mode `0600`), writes a
   `.sha256` sidecar and rotates to `[backup].keep_daily` (default 14). `--out DIR` overrides the
   directory for one run; `--db PATH` overrides the database path. `backup verify` checks the
   sidecar when present, decompresses and integrity-checks the archive, and prints JSON with
   `user_version` and size. Copy the archive off the VPS before starting if the change is large.

   The database contains server key secrets; treat every snapshot as sensitive.
4. **Keep the previous binary and configuration.** For a package-installed VPS:

   ```sh
   sudo cp -p /opt/peekaboo/bin/peekaboo /opt/peekaboo/bin/peekaboo.prev
   sudo cp -p /etc/peekaboo/peekaboo.toml /etc/peekaboo/peekaboo.toml.prev
   sudo cp -p /etc/peekaboo/roles.toml /etc/peekaboo/roles.toml.prev
   ```

5. **Announce a short maintenance window** if you expect a service restart. Restarting clears
   in-memory state: live rooms/health vanish until game servers reconnect, and connected game
   servers see a socket close and reconnect with 1–30 s backoff. Stored telemetry is unaffected.
   Player clients retry their queued telemetry with backoff.

`backup` can run while the service is live; the restore lock is only taken by `restore` and by
`serve` (an exclusive advisory lock `<db>.lock`). If a backup reports the database locked by
another process, you are pointing at a database an old binary or a manual restore holds.

---

## 3. Routine upgrade

The order below is the safe default: snapshot, service, helper/units only if changed, then addon
and manifest rollouts at your own pace. Because of capability negotiation, upgrading the addon
first is also safe when the service does not yet offer a new capability — the new addon simply
no-ops it until the service catches up.

**Player feedback upgrade order:** **server first**, then **register the manifest**, then **ship
the game**.

1. Upgrade the Peekaboo service binary first. An older server rejects a manifest containing the
   `feedback` section as an unknown field (`invalid_declaration`), so the new manifest cannot be
   registered before the service is upgraded. Check the new binary with
   `peekaboo version --json` and compare its `database_version` with the running version.
2. Register the manifest with its `feedback` capability and forms (`peekaboo manifest add`, or let
   an upgraded game server declare it). This registers every form version; the same `(form id,
   version)` with a different definition is rejected — bump the version instead. Use
   `peekaboo manifest check` first to see whether forms and activity versions are `ok`, `missing`
   or `conflict` without touching the database (see [reference/cli.md](../reference/cli.md)).
3. Only then ship the game build that calls `LiveOps.feedback` / `LiveOps.feedback_shown` or sends
   feedback over HTTP ingest. A build that ships before its form is registered loses those
   submissions (`undeclared_form` for the missing version, `undeclared_capability` over the agent
   socket if the capability is not declared); registering the form later does not recover them
   because the client drops rejected batches. Registering a new version later does not stop older
   clients on earlier registered versions.

The order is service, manifest, game. For example, after replacing the service binary:

```sh
# 1. Service is upgraded and running (check binary/database version as needed).
peekaboo version --json

# 2. Check the manifest read-only; exit 0 ready, 3 missing, 4 conflict, 1 error, 2 usage.
check_status=0
peekaboo manifest check --game my-game --config /etc/peekaboo/peekaboo.toml \
  --json path/to/game/peekaboo.json || check_status=$?
if [ "$check_status" -eq 0 ] || [ "$check_status" -eq 3 ]; then
  peekaboo manifest add --game my-game --config /etc/peekaboo/peekaboo.toml \
    path/to/game/peekaboo.json
fi

# Under Docker the manifest is on the host; pipe it through stdin instead.
docker compose exec -T peekaboo peekaboo manifest check \
  --game my-game --json - < path/to/game/peekaboo.json

# 3. Ship the game build only after its manifest is registered.
```

### 3.1 Service binary (unprivileged)

1. Copy the new `bin/peekaboo` and its checksum to the VPS and verify the checksum.
2. Install atomically and restart:

   ```sh
   sudo install -o root -g root -m 0755 ./peekaboo /opt/peekaboo/bin/.peekaboo.new
   sudo mv -f /opt/peekaboo/bin/.peekaboo.new /opt/peekaboo/bin/peekaboo
   sudo systemctl restart peekaboo.service
   sudo systemctl status peekaboo.service --no-pager
   ```

3. Watch the log while it starts. If migrations were pending they are applied automatically; an
   older binary opening a migrated database would instead fail with `database … has user_version …
   newer than supported version`.
   An automatic pre-migration snapshot, if written, is in `/var/lib/peekaboo/` named
   `peekaboo.db.v<old>.<timestamp>.bak`.

   ```sh
   journalctl -u peekaboo.service -n 50 --no-pager
   curl -fsS http://127.0.0.1:8787/healthz
   ```

4. Confirm the new version's CLI surface and that the UI is served:

   ```sh
   /opt/peekaboo/bin/peekaboo version
   /opt/peekaboo/bin/peekaboo help
   sudo -u peekaboo /opt/peekaboo/bin/peekaboo list-servers \
     --config /etc/peekaboo/peekaboo.toml
   ```

5. Game servers reconnect on their own and re-declare their manifests (the addon is not
   restarted by a Peekaboo outage). Confirm them on Overview or `/api/v1/games/{game}/servers`;
   health returns to `ok` after the next heartbeats. File descriptors and queues held by the old
   service are gone, so anything that was pending in memory is resent by the addon (unacked
   batches are retried; unsent batches stay queued).

### 3.2 Helper and unit files (only when changed)

`peekaboo-ctl` runs as root, and unit drop-ins grant write access to adapter paths. Replace it
only with a reviewed binary and reviewed adapter files:

```sh
sudo systemctl status peekaboo-ctl.socket 'peekaboo-ctl@main.service' --no-pager
# follow deployment §10 / deploy/README.md; re-run the installer with the new --bins directory
# when units or helper binaries changed, and reload the helper socket/service afterwards
sudo deploy/install.sh --bins /path/to/new/bin --tailscale-host <existing-host> \
  --telemetry-host <existing-host> --skip-tailscale --skip-caddy
```

The installer is intended to be idempotent, keeps existing config unless explicitly told to
rewrite roles, never overwrites `/etc/peekaboo-backup-hook.conf`, and does not rewrite an existing
Caddyfile. It installs the backup copy hook units and timer (disabled); an existing enabled timer
stays as it is. If only adapters changed, `peekaboo-ctl adapter add` and `adapter remove` refresh
the helper `ReadWritePaths` drop-in automatically (reload systemd, restart the helper only when
active and idle); for adapter file syntax and probe changes see
[reference/helper.md](../reference/helper.md).

### 3.3 Addon in a game

The addon is vendored into each game repository, not loaded from Peekaboo. Version `0.3.1` is
current (`0.2.0` was the first release); read
[addons/peekaboo/CHANGELOG.md](../../addons/peekaboo/CHANGELOG.md) for breaking changes and the
service version each addon version needs. Addon `0.3.1` adds no service requirement and only
ships Godot `.uid` files; it works with any `0.3.x` service. **Upgrade the Peekaboo service before
deploying addon `0.3.0`** if you still use it: its `device_snapshot` diagnostic is unknown to
older services, which reject it per record; the rest of telemetry keeps working, but hardware
details and GPU/OS grouping stay empty until the service is upgraded. In the game repo:

1. Download `peekaboo-addon-<version>.zip` from the matching Peekaboo release and extract it into
   the project root (`unzip peekaboo-addon-0.3.1.zip -d .`), or run
   `scripts/fetch-addon.sh --channel latest --out .`; both create `addons/peekaboo/`. Replace the
   whole folder (do not merge old and new files by hand). Contributors working from a checkout
   can copy `addons/peekaboo/` instead. See [reference/addon.md](../reference/addon.md).
2. Let Godot rebuild the global class cache, especially for headless runs:

   ```sh
   godot --headless --path <game-project> --import
   ```

3. Read the new `reference/api-gdscript.md` and manifest notes for any changed signatures. Public
   helpers are stable within `peekaboo.v1`, but optional fields may be added.
4. Run the game against a staging or dev Peekaboo, check `LiveOps.status()` (`configured`,
   `state == "ready"`, `addon_version`, `addon_commit`, `capabilities`, `noops`, `handlers`), and
   watch for `push_warning("Peekaboo: …")` lines. The dashboard's server details show the addon
   version and short commit once the service is 0.2.0 or newer.
5. Deploy the game build. On reconnect the server declares its manifest as usual.

Client builds also contain the addon. Their local files under `user://peekaboo/<game_id>/`
(`consent.json`, `queue.json`, `install.json`, `session.json`, `delete.pending`) are compatible
across addon upgrades in v1; do not tell players to clear them unless support asks. A client
`install_id` that has been forgotten is rotated and its deletion request is retried from
`delete.pending`.

### 3.4 Configuration changes

After editing `/etc/peekaboo/peekaboo.toml` or `/etc/peekaboo/roles.toml`, validate with
`peekaboo doctor` where applicable and restart the service; config is read once at startup.
`roles.toml` changes (new admins, role changes, revoked grants) do not take effect until restart,
and a browser session must fetch `/api/v1/me` again for the new role. Never edit the live SQLite
database by hand during an upgrade.

### 3.5 Upgrading from v0.3.0 to v0.3.1

v0.3.1 has no database migration and no required change to `peekaboo.toml`, `roles.toml` or an
existing release config. The addon `0.3.1` works with any `0.3.x` service (see §3.3). Existing
hosts need the following by hand.

**Host tools and installer**

- **Native install:** re-run `deploy/install.sh` with the new `--bins` directory as in §3.2.
  Besides the binaries it installs `/usr/local/lib/peekaboo/deploy/lib/common.sh`, which
  `peekaboo-ctl adapter add` and `adapter remove` use to refresh the helper's `ReadWritePaths`
  drop-in. Without that file the refresh warns and is skipped; adapter changes still no longer
  need an installer re-run once it is installed.
- **Docker host:** run `sudo peekaboo-update-host-tools 0.3.1`. It installs the new
  `peekaboo-ctl` commands (`adapter remove`, `release stop`/`start`), the `boot`/`shutdown` run
  verbs, `peekaboo-release-shutdown@.service` and `/usr/local/lib/peekaboo/deploy/lib/common.sh`,
  and refreshes the installed deploy assets under `/usr/local/lib/peekaboo/deploy/`. It never
  touches `/opt/game-host`, `/etc/peekaboo`, releases or holds, and never restarts a game.
- **new installer options (all off by default):**
  `--operator USER` gives an existing login read access to the game run folders through group
  `peekaboo-operators` (mode `2750`; the game must write its status file group-readable, for
  example `0640`); `--egress-block` creates and enables `peekaboo-egress.slice` (requires Docker's
  `systemd` cgroup driver; also set `GAME_CGROUP_PARENT=peekaboo-egress.slice` in the game's
  `.env` and recreate the game container); `--check` checks an installed host without changing
  anything (exit `0` with warnings allowed, `1` on errors, `2` on usage). The installer records
  created groups, operator membership and the egress setting in
  `/var/lib/peekaboo-update/installer-state`.
- Existing v0.3.0 Docker hosts did not get a `peekaboo-helper` group. After updating, run
  `sudo deploy/install-docker-host.sh --check` (from the release or a checkout); if it reports no
  group with the helper gid (default `10001`), re-run the v0.3.1 installer with your existing
  options to create it. Re-running the installer is not needed for adapter add/remove itself.
- **new unit to enable:** enable `peekaboo-release-shutdown@<game>.<server>.service` per game
  server, beside the release tick timer:

  ```sh
  sudo systemctl enable peekaboo-release-shutdown@my-game.prod-1.service
  ```

  The updater installs the unit and matching `peekaboo-ctl` together but never enables it. The
  tick timer was already required and stays enabled; it is still what starts the game after boot.

**Host template files (`/opt/game-host`)**

The updater does not touch `/opt/game-host`. Copy the changed files from `deploy/host-template/`
(a release tarball, a checkout, or `/usr/local/lib/peekaboo/deploy/host-template/`) and keep local
edits:

- **Caddy:** copy `Caddyfile` and the new always-mounted files `caddy-global.caddy`,
  `caddy-game-site.caddy`, `caddy-extra.caddy`, `telemetry.caddy` and `telemetry-site.caddy` into
  `/opt/game-host/`. The updated `docker-compose.yml` mounts all of them with
  `create_host_path: false`, so they must exist even when still comment-only. If you customized
  `Caddyfile`, keep your site routes and merge in `admin unix//run/caddy/admin.sock`, the global,
  site and extra imports, and the telemetry import.
- **`docker-compose.yml`:** adds the `/run/caddy` admin-socket tmpfs, the extension-file mounts,
  optional `cgroup_parent: ${GAME_CGROUP_PARENT:-}`, the `GAME_RELEASE_ID:-none` and
  `--build-id none` defaults (so Caddy can start before the first release) and updated stop
  comments. In the one-file setup keep your local `command:` edits and merge this file; in the
  two-file setup copy the base file over and keep your settings in `docker-compose.game.yml`.
  `docker-compose.game.example.yml` is new and optional; `docker-compose.staging.yml`,
  `staging.caddy` and `staging-disabled.caddy` did not change.
- **`stop-entrypoint.sh`:** copy the new version for the protected clean-stop behaviour (the game
  ignores `SIGTERM`/`SIGINT` when `GAME_STOP_FILE` is set; the timeout and a second signal go
  straight to `SIGKILL`) and the idle `wait` loop. Keep any local edits.
- **Release gate:** copy `release-gate` to `/usr/local/sbin/peekaboo-release-gate` (root:root
  0755) to gain the `deploy` verb, and add the exact `--apply` line from `release-gate.sudoers`
  for each game/server to `/etc/sudoers.d/peekaboo-release-gate` with `visudo`. Keep existing
  lines, user and keys; `authorized_keys.example` did not change.
- **Reference files, not overwritten:** do not replace `/opt/game-host/.env`. New optional
  settings are `GAME_CGROUP_PARENT=peekaboo-egress.slice` (with `--egress-block`), and
  `PEEKABOO_TELEMETRY_HOST` is now optional (leaving it empty serves only the game site's
  same-origin `/telemetry`); an existing telemetry host keeps working with the new Compose/Caddy
  files. Add optional `warnings_command` (and `stopped_file` if you need a custom path) to
  `/etc/peekaboo/releases.d/*.toml` from `release.toml.example`; existing configs need no change
  unless you use those features. `tmpfiles.d.example` only gained comments.

**Release warnings (`requires`) and the deploy gate**

Release archives may now carry a `requires` object from `release pack
--requires-addon-version` and `--requires-form`. **Older release tools reject archives containing
`requires`**, so update host tools before a game's CI starts producing them. When an archive
carries `requires`, `stage`, `stage --apply` and the gate's `deploy` print non-blocking `warnings`
from `warnings_command`, which runs the v0.3.1 service command `peekaboo release-info --game GAME`
(inside the Peekaboo container for the Compose install). Without `warnings_command`, or with an
older Peekaboo service that lacks `release-info`, the check reports `could_not_check_*` warnings;
archives without `requires` are not checked. It never fails or changes a release. The new gate
`deploy` verb requires both the updated `release-gate` script and its `--apply` sudoers line
above.

**Downgrade limits**

- There is no schema migration in v0.3.1, so the service binary can be rolled back to v0.3.0
  against the same database. The new service features (`release-info`, `server status --wait`,
  `releases?range=all`) and host-tools commands (`adapter remove`, `release stop`/`start`,
  `boot`/`shutdown`) disappear with the older binary.
- v0.3.0 release tools reject the new release config keys `warnings_command` and `stopped_file`
  as unknown. Remove them from `/etc/peekaboo/releases.d/*.toml` before downgrading host tools.
- v0.3.0 release tools reject archives containing `requires` (`rejected`, exit `7`). Do not ship
  such archives until host tools are upgraded again, or pack them without the `--requires-*`
  flags.
- Older release tools ignore `<root>/stopped`, so a deliberate `release stop` is not honoured
  after a downgrade; clear the stop before downgrading or keep v0.3.1 host tools.
- Disable/remove `peekaboo-release-shutdown@<game>.<server>.service` before downgrading host
  tools below v0.3.1: the older `peekaboo-ctl` has no `boot`/`shutdown` run verbs, and an older
  updater will not update or remove the unit.
- The result JSON added optional fields (`warnings`, `stopped` and `game.stopped*`) and the
  `stopped` result/reason. Scripts that parse release results should tolerate unknown fields and
  account for the new outcomes: a successful stop returns result `stopped` (exit `0`), while a
  stop that cannot drain returns `waiting` with reason `stopped` (exit `4`). Addon downgrade to
  `0.3.0` is not required for a service rollback in `0.3.x`.

---

### Docker Compose automatic updates

The Docker Compose install can use `deploy/docker/peekaboo-update` with its daily systemd timer.
It follows `PEEKABOO_CHANNEL` in `.env` and writes the verified image digest to
`PEEKABOO_IMAGE`. Live servers should follow `latest`; use `edge` only on test servers. `latest`
(image and GitHub release) moves only for the highest full release, never for a pre-release or an
older release line; pre-release tags publish versioned tags and a pre-release GitHub release
only. Before switching it takes and verifies a pre-update backup with the old image,
compares `database_version`, and checks that the new version stays healthy. A failed update is
rolled back, restoring the backup only when the database version changed; restoring loses data
written after the snapshot. A rollback that fails is reported as `rollback_failed` and names the
backup file. A manual `PEEKABOO_IMAGE` pin or an empty `PEEKABOO_CHANNEL` disables automatic
updates; source builds are not updated automatically. Installation, status file and exit codes
are in [docker.md](docker.md#automatic-updates).

### Docker host tools

On a Docker host without the native Peekaboo service, update `peekaboo-ctl`, the helper and
release units, the updater and installed deploy assets to a release with
`sudo peekaboo-update-host-tools VERSION` (from a checkout: `sudo deploy/update-host-tools.sh VERSION`).
The download is verified against the release `SHA256SUMS` before anything changes. Configuration
(`/etc/peekaboo*`, `/etc/peekaboo-update.conf`, `/etc/peekaboo-backup-hook.conf`) and releases and
holds (`/var/lib/peekaboo-releases`) are never touched, and no game is restarted. The backup copy
hook files are updated only where the hook is already installed, and its timer is never enabled by
an update. A host whose tools predate the backup copy hook needs the installer run again to gain
it; `/etc/peekaboo-backup-hook.conf` is never overwritten. A changed `peekaboo-ctl` may restart
`peekaboo-ctl@main.service`; an action in flight is interrupted and recovered by the release tick
timer. v0.3.1 adds `peekaboo-release-shutdown@.service`, the matching `peekaboo-ctl`
`boot`/`shutdown` run verbs and `/usr/local/lib/peekaboo/deploy/lib/common.sh`; the updater
installs the unit and binary together but never enables the unit. See §3.5 for the v0.3.1
checklist (shutdown unit, template files, release gate and `requires`). Use `--dry-run` to verify
and print changes only. See [docker-host.md](docker-host.md#updating-host-tools).

Unknown keys in `peekaboo.toml` are now rejected instead of ignored, so run
`peekaboo serve --help` or the service once after editing the config: a typo such as `webhook_urll` fails
startup with the key name instead of silently disabling the setting. Check custom configs before upgrading.

## 4. Rolling manifest changes

Manifests change far more often than binaries and need no service restart. Two valid paths:

**A. Publish first with the CLI, then roll game servers.**

```sh
# In the game repo: edit peekaboo.json
bin/peekaboo doctor --project path/to/game
bin/peekaboo manifest add --game GAME path/to/game/peekaboo.json --config /etc/peekaboo/peekaboo.toml
```

`manifest add` validates the whole file, refuses a changed definition under an already-registered
`(activity, rules_version)`, stores the body immutably, sets it current, marks other servers of the
game as drifted and audits `manifest.add` (actor `cli`). Drift is visible in `/servers` and
`/overview` (`manifest_hash` vs `current_manifest_hash`, `drift: true`). Servers still on the old
manifest keep sending data that is validated against the old body; only the dashboard's
capabilities/labels/Explore vocabulary follow the current manifest. Roll the game servers, then
watch `/servers` until each reports the new hash and its own drift clears.

**B. Let the first upgraded server declare it.**

A game server sends its manifest in the `declarations` message after auth. If it validates, the
service stores it, makes it current, marks the other servers of that game as drifted, clears the
declaring server's drift and audits `manifest.changed` with the old hash, new hash, server id and a
changed-pointer diff. If it is invalid, the connection gets `invalid_declaration` with a JSON
pointer, stays in `declarations` and sends no data until the manifest is fixed and redeployed.
`game_id` in the manifest must equal the connection's `game_id`.

Rules for a safe manifest change:

- **Changing scoring semantics** (activity stats, types, labels, `score_direction`, etc.): bump
  `rules_version` (for example `gather-1` → `gather-2`) and update the addon's `record_scores`
  call to send it. Reusing a version with a different definition is rejected both by the CLI and
  over the agent socket. Old data stays under the old version; Scores never merges versions, so
  expect two series during the transition.
- **Changing event props** incompatibly: bump the event's `version`. The service stores the
  event payload with its manifest version; old data remains queryable.
- **Adding** fields, events, metrics or commands is additive; old servers omit them and new
  servers can use them once the manifest is current. Removing a field/event/command is allowed
  in a new manifest, but old servers still sending it will start getting rejects after they
  declare the new manifest; roll them together.
- **Feedback forms** are registered when the manifest is added or declared, before the manifest
  body is stored. A form definition never changes for `(game_id, form id, version)`; any edit
  (including wording or labels) needs a new `version`, and results for versions are never merged.
  Adding a new version is additive; removing a form from the manifest does not unregister it, so
  old game builds keep working. See the feedback upgrade order in §3.
- **Capability changes** alter which screens `/nav` offers immediately for the game when the
  manifest becomes current. Data already stored is not deleted by removing a capability.
- **Game client manifest** matters at ingest: client `screens`, `funnel`, `events` and consent
  policy are checked against the game's current manifest. Publish a client-affecting manifest
  before or with the client rollout; otherwise new screens/steps are dropped client-side (the
  addon validates against its bundled manifest) and undeclared events are rejected at ingest.

If an activity was removed in the new manifest but old data exists, the Scores screen can still
show it because it groups stored data by `activity`/`rules_version`; `/nav` only gates the screen
by capability, not by the activity list.

---

## 5. Rollback and its limits

Decide what actually needs rolling back: binary, configuration, database, helper, addon or client
build.

### Binary-only rollback (no schema change happened)

```sh
sudo systemctl stop peekaboo.service
sudo install -o root -g root -m 0755 /opt/peekaboo/bin/peekaboo.prev /opt/peekaboo/bin/peekaboo
sudo systemctl start peekaboo.service
```

This works only if the database `user_version` is still supported by the old binary. If the new
binary applied migrations, the old binary will refuse to start; restore the pre-upgrade snapshot
as well. Do not restore an old single-file database over a WAL database while the service is
running.

### Full rollback (binary + database)

1. Stop the service (and anything else using the database):

   ```sh
   sudo systemctl stop peekaboo.service
   ```

2. Restore the verified archive with `peekaboo restore`. It takes the exclusive `<db>.lock`,
   refuses if another process still holds it (use `--force` only after confirming no service
   process is running), verifies the `.sha256` sidecar when present, decompresses to a temp file
   beside the database, runs `PRAGMA integrity_check`, refuses an archive with a `user_version`
   newer than the binary supports, moves the current database to
   `<db>.pre-restore-<UTC timestamp>` (with stale `-wal`/`-shm` files removed), moves the
   snapshot into place and prints a JSON result including the previous path.

   ```sh
   sudo -u peekaboo /opt/peekaboo/bin/peekaboo restore \
     --config /etc/peekaboo/peekaboo.toml \
     --file /var/backups/peekaboo/peekaboo-20261228T120000Z.db.zst --yes
   ```

   `restore` only checks that the archive is not newer than the binary doing the restore; the
   snapshot was taken under the old schema, so it is not newer than either binary. Restoring it
   with the old binary is simplest. `restore` does not copy files; the database path comes from
   `--config` (or `--db PATH`).

3. Put the old binary back and start the service:

   ```sh
   sudo install -o root -g root -m 0755 /opt/peekaboo/bin/peekaboo.prev /opt/peekaboo/bin/peekaboo
   sudo systemctl start peekaboo.service
   ```

4. Keep `<db>.pre-restore-*` until you have confirmed the restored state, then remove it (it
   contains server key secrets). Live rooms and health repopulate as servers reconnect.

### What rollback does not undo

- **Data written after the snapshot** is lost when you restore the database: telemetry, audits,
  commands and ops jobs recorded after the snapshot disappear. Game-side consequences of commands
  (a player already kicked, a server already restarted) remain.
- **Manifests stored after the snapshot** disappear with the database rows; servers still sending
  them will re-declare and recreate them, but any CLI-published manifest that no running server
  declares is gone and must be re-added.
- **Newer-database protection:** an old binary cannot open a migrated database without restoring
  the snapshot. Do not edit `PRAGMA user_version` to bypass this.
- **Helper and game-side changes:** rolling back `peekaboo` does not revert `peekaboo-ctl`,
  adapter files, changed game servers, deployed addons or shipped game clients. Protocol-version
  bumps require redeploying both sides together; within `peekaboo.v1` older addons keep working
  through capability negotiation.
- **Client local state:** rolling back a game client does not revert `user://peekaboo/<game_id>/`
  files. Consent choices persist; a queue written by a newer addon is read best-effort by the
  older one. A forgotten device's deletion request remains queued in `delete.pending` and is
  retried.
- **Generated migrations snapshot:** `<db>.v<old>.<timestamp>.bak` is made automatically before
  migrating a non-empty database, but it is not verified or compressed and is not rotated by the
  backup command. Use it only as a fallback if the explicit pre-upgrade backup is missing.
- **Do not retry a failed restore blindly.** If `integrity_check` fails, try an older archive and
  keep the failed file for investigation; if restore says the database is locked, stop the
  process holding the lock instead of forcing it.

### Restore drill

Run the backup/verify/restore drill in [backups.md](backups.md#restore-drill) on a disposable copy
or quiet host at least quarterly, and after any change to the backup units, so a real incident is
not the first time restore is exercised.

---

## 6. Upgrade checklist

- [ ] Change list reviewed; service/helper/addon/manifest impact classified.
- [ ] `make build`, `make test`, `make conformance` pass on the build host.
- [ ] `peekaboo backup` taken and `peekaboo backup verify` reports `"ok": true`; archive copied
      off-box (the optional backup copy hook in [backups.md](backups.md#off-site-copies) does this
      hourly when enabled) if the change is large.
- [ ] `peekaboo.prev`, `peekaboo.toml.prev`, `roles.toml.prev` kept.
- [ ] New service binary installed atomically and restarted; `/healthz` is 200; log shows no
      migration or startup error.
- [ ] Servers reconnected, health `ok`, `manifest_hash` matches current or drift is expected.
- [ ] For feedback: service upgraded **first**, then manifest/forms registered, then the game build
      shipped (a build shipped before its form is registered loses submissions).
- [ ] Addon updated in game repos and re-imported; game checked against staging.
- [ ] Helper/units updated only if changed; adapters re-tested with
      `peekaboo-ctl adapter test GAME SERVER`.
- [ ] Dashboard smoke-tested through Tailscale Serve as a real user-owned device; commands and
      (if configured) one operations preview checked.
- [ ] Post-upgrade backup scheduled or confirmed with
      `systemctl status peekaboo-backup.timer`.
