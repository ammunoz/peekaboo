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
3. zstd-compresses it to `<dir>/peekaboo-<UTC timestamp>.db.zst` (mode `0600`);
4. writes a `<file>.sha256` sidecar (`<hex>  <basename>`);
5. rotates archives matching `peekaboo-*.db.zst`, keeping the newest `[backup].keep_daily`
   archives and their sidecars (default `14`).

It prints the archive path on stdout. The service's `ReadWritePaths` allow the database directory
and `/var/backups/peekaboo`.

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
groups/events, commands, ops jobs, alert rules/alerts/transitions, player feedback (forms,
responses, answers, prompts and deletion tombstones), audit log, aggregates and rollup state.

Not backed up by this command:

- configuration files (`/etc/peekaboo/peekaboo.toml`, `roles.toml`, adapter TOMLs) and the
  `peekaboo` binary — keep them in configuration management or a server image;
- game-server files and saves outside Peekaboo;
- the backup directory itself once it is on the same disk.

## Off-box copy

The daily timer only writes to the local backup directory. Copy archives off the VPS regularly
(for example with `rsync`/`restic` to a separate host or object store), keeping the `.zst` and
`.sha256` files together. Test a restore from the off-box copy periodically. The database contains
server key secrets, so restrict off-box copies to trusted storage.

## Retention

The database keeps raw data for `[retention].raw_days` (default 90 days) and aggregates/error
groups/audit/manifests indefinitely; `backup.keep_daily` only controls the number of local backup
archives and defaults to 14. Adjust `keep_daily` in `/etc/peekaboo/peekaboo.toml` according to disk
space and how far back you need to restore.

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
