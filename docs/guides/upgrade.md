# Upgrading and compatibility

Peekaboo has three independently versioned parts that must keep talking to each other:

| Part | Version marker | Where it lives | Upgraded by |
|---|---|---|---|
| Service + admin UI | binary build, database `user_version` | `/opt/peekaboo/bin/peekaboo` (UI embedded in the binary) | replacing the binary and restarting |
| Game agent protocol | WebSocket subprotocol `peekaboo.v1`, auth transcript `peekaboo-auth-v1` | service and `addons/peekaboo/core/` | changing both sides together only for a new subprotocol |
| Addon | `addon_version` `0.1.0` (`addons/peekaboo/plugin.cfg`) | copied into each game repository | copying `addons/peekaboo/` and redeploying the game |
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
  report them). Unknown non-fatal message types are ignored.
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
   registered before the service is upgraded.
2. Register the manifest with its `feedback` capability and forms (`peekaboo manifest add`, or let
   an upgraded game server declare it). This registers every form version; the same `(form id,
   version)` with a different definition is rejected — bump the version instead.
3. Only then ship the game build that calls `LiveOps.feedback` / `LiveOps.feedback_shown` or sends
   feedback over HTTP ingest. A build that ships before its form is registered loses those
   submissions (`undeclared_form` for the missing version, `undeclared_capability` over the agent
   socket if the capability is not declared); registering the form later does not recover them
   because the client drops rejected batches. Registering a new version later does not stop older
   clients on earlier registered versions.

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
rewrite roles, and does not rewrite an existing Caddyfile. If only adapters changed, re-running the
installer regenerates the helper `ReadWritePaths` drop-in; for adapter file syntax and probe
changes see [reference/helper.md](../reference/helper.md).

### 3.3 Addon in a game

The addon is vendored into each game repository, not loaded from Peekaboo. In the game repo:

1. Replace `addons/peekaboo/` with the new copy from the Peekaboo checkout (do not merge old and
   new files by hand).
2. Let Godot rebuild the global class cache, especially for headless runs:

   ```sh
   godot --headless --path <game-project> --import
   ```

3. Read the new `reference/api-gdscript.md` and manifest notes for any changed signatures. Public
   helpers are stable within `peekaboo.v1`, but optional fields may be added.
4. Run the game against a staging or dev Peekaboo, check `LiveOps.status()` (`configured`,
   `state == "ready"`, `capabilities`, `noops`, `handlers`), and watch for `push_warning("Peekaboo:
   …")` lines.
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

---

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
      off-box if the change is large.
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
