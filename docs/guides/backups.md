# Backups and restore

Peekaboo includes `backup` and `restore` subcommands used by the systemd timer
(`deploy/systemd/peekaboo-backup.timer` → `peekaboo-backup.service`). For the
Docker Compose volume equivalents (`docker compose cp`, `restore` via
`docker compose run`, hourly backup container), see
[docker.md](docker.md#9-backup-restore-and-upgrade).

## Daily backup

The unit runs:

```sh
/opt/peekaboo/bin/peekaboo backup --config /etc/peekaboo/peekaboo.toml
```

`--out DIR` overrides `[backup].dir` for one run. The command:

1. opens the live SQLite database and writes a consistent snapshot with `VACUUM INTO` to a temporary
   file in the backup directory;
2. opens the snapshot read-only and requires `PRAGMA integrity_check` to return `ok`;
3. zstd-compresses it to a temporary dot file in the backup directory, renames it to
   `<dir>/peekaboo-<UTC timestamp>.db.zst` (mode `0600`) and syncs the directory (best effort);
4. writes the `<file>.sha256` sidecar (`<hex>  <basename>`, mode `0600`) and publishes it
   just before the archive, so a visible archive always has a complete sidecar;
5. rotates archives matching `peekaboo-*.db.zst`, keeping the newest `[backup].keep_daily`
   archives and their sidecars (default `14`), and removes leftover temp files and orphan
   sidecars older than an hour from an interrupted run.

It prints the archive path on stdout. The service's `ReadWritePaths` allow the database directory
and `/var/backups/peekaboo`.

For the Docker Compose install, the automatic updater
([docker.md](docker.md#automatic-updates)) takes a verified pre-update snapshot with the old
image in `/var/backups/peekaboo/pre-update` before switching versions. That subfolder is rotated
by count with the same `keep_daily` setting, and the hourly `backup` container ignores it
(`-maxdepth 1`). If a new version fails to start or does not stay healthy, the updater writes
the old image pin back, stops both services and restores that snapshot only when the database
versions differ. Restoring it loses data written after the snapshot was taken, and a completed
restore is recorded so it is never run twice.

Verify any archive:

```sh
peekaboo backup verify --file /var/backups/peekaboo/peekaboo-20261228T000000Z.db.zst
```

Verification checks the `.sha256` sidecar when present, decompresses the archive, runs a read-only
`PRAGMA integrity_check` and reports `user_version` and size as JSON.

## Restore

Stop the service first, then:

```sh
systemctl stop peekaboo
peekaboo restore --config /etc/peekaboo/peekaboo.toml \
  --file /var/backups/peekaboo/peekaboo-20261228T000000Z.db.zst --yes
systemctl start peekaboo
```

`restore` takes an exclusive advisory lock beside the database (`<db>.lock`, also held by a
running `serve`) and refuses to proceed if the service is still using the database; pass `--force`
only when you have confirmed no service process is running. It then:

1. verifies the archive checksum (when the sidecar exists);
2. decompresses to a temp file next to the database and runs read-only `integrity_check`;
3. refuses an archive whose `user_version` is newer than this binary supports;
4. moves the current database to `<db>.pre-restore-<UTC timestamp>` (along with its `-wal`/`-shm`
   files if present);
5. moves the verified copy into place, ensures no stale `-wal`/`-shm` remains beside it, and
   prints a JSON result with the previous file path.

## Restore drill

Run this on a disposable copy or a quiet host at least quarterly so a real incident is not the
first time restore is exercised:

1. Take a fresh backup: `peekaboo backup --config /etc/peekaboo/peekaboo.toml --out /tmp/drill`.
2. Verify it: `peekaboo backup verify --file /tmp/drill/peekaboo-*.db.zst`.
3. Stop the service (or use a separate temp config pointing at a scratch DB path).
4. Restore: `peekaboo restore --config ... --file /tmp/drill/peekaboo-*.db.zst --yes`.
5. Start the service and confirm `/api/v1/games/<game>/overview` returns the expected data, the
   server appears in `/nav`, and `peekaboo list-servers` matches.
6. Remove the drill files and the `<db>.pre-restore-*` copy once satisfied.

If restore refuses an archive as newer (`user_version`), upgrade the binary first; do not edit
`user_version` by hand. If `integrity_check` fails, try an older archive and keep the failed file
for investigation.

## What is and is not backed up

Backed up (in the SQLite database): all games, servers and their key material, manifests and
activity rules, events, samples, runs, matches/rounds/player scores, players, departures, error
groups/events, commands, ops jobs, alert rules/alerts/transitions, installs and install-day
activity, latest device snapshots (`client_devices`), player feedback (forms, responses, answers,
prompts and deletion tombstones), audit log, aggregates and rollup state.

Not backed up by this command:

- configuration files (`/etc/peekaboo/peekaboo.toml`, `roles.toml`, adapter TOMLs) and the
  `peekaboo` binary — keep them in configuration management or a server image;
- game-server files and saves outside Peekaboo;
- the backup directory itself once it is on the same disk.

## Off-site copies

The daily timer only writes to the local backup directory. Both install types include an optional
backup copy hook that copies new archives off the host each hour. The hook files and timer are
installed on native hosts and Docker hosts (`deploy/install.sh` and
`deploy/install-docker-host.sh`), but the timer is **disabled** until you configure and enable it:

```sh
sudoedit /etc/peekaboo-backup-hook.conf
sudo systemctl enable --now peekaboo-backup-hook.timer
```

`/etc/peekaboo-backup-hook.conf` is created only when missing (`0644 root:root`) with a commented
sample. It holds `KEY=VALUE` lines, not shell:

| Key | Default | Meaning |
|---|---|---|
| `HOOK` | — (required) | absolute path of a root-owned, not group/other-writable executable, called with one argument: the path of a copied archive, beside its `.sha256` sidecar |
| `PROJECT_DIR` | — | Compose project directory on Docker hosts; reads archives through `docker compose exec -T backup`; leave unset on native installs (they read as user `peekaboo` via `runuser`) |
| `BACKUP_DIR` | `/var/backups/peekaboo` | backup directory (inside the container on Docker hosts) |
| `TIMEOUT` | `30m` | timeout for each copy and for the hook run |

Extra arguments belong in a small root-owned wrapper script named as `HOOK`. For example, to copy
with `rclone` to an encrypted remote:

```sh
#!/bin/sh
set -e
name=${1##*/}
rclone copyto "$1" "remote:peekaboo-backups/$name"
exec rclone copyto "$1.sha256" "remote:peekaboo-backups/$name.sha256"
```

Or with `restic`:

```sh
#!/bin/sh
exec restic backup -- "$1" "$1.sha256"
```

A run scans only the top level of `BACKUP_DIR` (`peekaboo-*.db.zst`; `pre-update/` is not copied).
On the first run it copies only the newest backup present and marks the rest as already seen; later
runs copy every new archive oldest first. Each archive and its sidecar is copied as the service
user into a root-only temporary folder, its SHA-256 is checked, `HOOK` is run, and its name is
recorded only after the hook succeeds; the copy is removed afterwards. A failure stops the run and
the next hourly run retries it. Nothing changes the local backups, and a failing hook never fails
or delays a backup. While an image update is running, the hook skips that hour silently.

Delivery is at-least-once: a crash between the hook and recording its success re-sends that archive
once, so `HOOK` should tolerate duplicates (`rclone`, `restic` and `rsync` do). State is in
`/var/lib/peekaboo-backup-hook/state.json` (`0600 root`). The result is in
`/var/lib/peekaboo-update/backup-hook.json` (`0644`):

```json
{"schema":1,"result":"delivered","archive":"peekaboo-20261228T000000Z.db.zst","last_success_at":"2026-12-28T01:00:00Z","finished_at":"2026-12-28T01:00:05Z","message":""}
```

`result` is `delivered`, `unchanged`, `failed` or `error`; the hook exits `0` for `delivered` and
`unchanged`, and `1` for `failed` and `error`. With `docker-compose.helper.yml` on a Docker stack
or on a native install (the service reads the host path directly), the Overview screen shows the
last off-site copy result, the last successful copy time, and warns when no copy has succeeded for
over 36 hours. There is no row when the hook has never run. The hook runs as root, so keep the
wrapper and its config root-owned and not group/other-writable. See
[docker-host.md](docker-host.md) for the Docker-host layout.

Archives hold server keys, player feedback comments and deleted feedback until rotation;
gzip/zstd is not encryption. Use an encrypted destination (an `rclone crypt` remote or `restic`)
and restrict it to trusted storage. Test a restore from the off-site copy periodically.

Rotation keeps the newest `keep_daily` (default `14`) local archives, so a stopped hook can lose
unsent archives when older ones are rotated out.

## Retention

The database keeps raw data for `[retention].raw_days` (default 90 days) and aggregates/error
groups/audit/manifests indefinitely; `backup.keep_daily` only controls the number of local backup
archives and defaults to 14. Adjust `keep_daily` in `/etc/peekaboo/peekaboo.toml` according to disk
space and how far back you need to restore.

Install rows (`installs`) and daily install activity (`install_days`) are kept until "Forget this
device". Setting `[retention].install_inactive_days` to a positive number removes installs with no
diagnostics activity for that many days and all their day rows; 0 (the default) keeps them. Day
rows older than `max(raw_days, 120)` days are pruned. Deleted installs remain in existing backup
archives until those archives are rotated out.

Player feedback is kept separately for `[retention].feedback_days` (default 365 days, minimum 1;
an explicit 0 becomes the default). It covers five tables:

- `feedback_forms` — registered form versions (immutable definitions, kept as registry history);
- `feedback_responses` — one row per submitted response;
- `feedback_answers` — answer values and comment text (cascade-deleted with the response);
- `feedback_prompts` — one row per `feedback.shown` prompt;
- `feedback_deleted` — deletion tombstones that stop queued retries from restoring a deleted
  response or prompt.

Responses and prompts older than `feedback_days` are removed by the background worker, including
**unreviewed comments**; registered `feedback_forms` rows stay as registry history. Feedback
retention is independent of `raw_days`, so feedback older than 90 days survives the raw purge until
`feedback_days` expires. Deletion markers in `feedback_deleted`
are kept for at least **8 days** (the larger of `feedback_days` and 8) because both the WebSocket and
HTTP paths accept records up to 7 days old; expiring a tombstone sooner would let a retried record
restore deleted text.

Deleting a response in the dashboard or receiving "Forget this device" removes it from the live
database (with tombstones), but **deleted comments remain in existing database backups until those
backups are rotated out** by `backup.keep_daily`. Treat every backup archive as containing feedback
text; when a deletion must also cover backups, rotate or destroy the relevant archives. Restoring an
older snapshot also brings back feedback rows that were deleted after it was taken.
