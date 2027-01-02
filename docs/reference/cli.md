# CLI reference: version, server keys, server status and manifest checks

This page documents `peekaboo version`, `peekaboo release-info`, `peekaboo server add`,
`peekaboo server rotate-key`, `peekaboo server status` and `peekaboo manifest check`. For the backup and restore commands
see [backups.md](../guides/backups.md); for the manifest format see [manifest.md](manifest.md).

## `peekaboo version [--json]`

Without flags it prints the same single line as before:

```text
peekaboo 0.3.1
```

With `--json` it prints one JSON object:

```json
{"version":"0.3.1","commit":"abc123def456","database_version":8}
```

| Field | Meaning |
|---|---|
| `version` | Build version, or `dev` for an untagged local build. |
| `commit` | Short git commit the binary was built from, or `dev`. |
| `database_version` | Highest database migration version embedded in this binary (`PRAGMA user_version` after migrating). |

Use `database_version` to compare two builds before an upgrade.

## `peekaboo release-info`

```text
peekaboo release-info --game GAME [--json] [--config PATH] [--db PATH]
```

Reads the database read-only (no migration, snapshot or directory creation) and prints one
JSON line with the running binary's service version and every feedback form version registered
for the game:

```json
{"service_version":"0.3.1","forms":[{"id":"post_match","version":1}]}
```

`forms` is an array sorted by form id and version, and is `[]` when the game has no registered
forms (or is not registered yet). `service_version` is the build version shown by `peekaboo
version`, or `dev` for an untagged build. `--json` is accepted for symmetry; the output is
always JSON.

This command is what `peekaboo-ctl` calls through a release config's `warnings_command` to
check a release's `requires` during `release stage`; see
[releases.md](releases.md#warnings). The database must exist and be readable by the caller.
The command never changes the database bytes and works while the service is running.

Exit codes: `0` success, `1` the database could not be opened or read, `2` wrong usage or an
invalid `--game` id (message on stderr, no JSON).

## `peekaboo server add`

```text
peekaboo server add --game GAME --id ID --kind dedicated|client \
  [--if-missing] [--key-out PATH] [--config PATH] [--db PATH]
```

Creates a server row for the game and generates a new `key_id` (`k_` plus 12 hex characters)
and 32-byte random `secret` (base64url). The game must already exist (`peekaboo game add`).

Without `--if-missing`, adding an existing server fails with exit `1`. With `--if-missing`, an
existing server of the same `kind` is left unchanged: the command restores any missing default
alert rules, prints no key material, exits `0` and reports `"created": false`. An existing
server of a different kind is an error (exit `1`) whose message names both kinds. A setup script
can therefore run this again after stopping at any point. If the server was created but its key
file could not be written, `server add` exits `1` and says so; recover with `server rotate-key`.

The JSON printed to stdout has these fields:

| Field | Meaning |
|---|---|
| `game_id` | Game id. |
| `server_id` | Server id. |
| `kind` | `dedicated` or `client`. |
| `key_id` | New key id. Printed only when this invocation created the server. |
| `secret` | New secret. Printed only when this invocation created the server. |
| `key_file` | Path passed with `--key-out`, when given and written. |
| `created` | Present with `--if-missing`: `true` when a server was created, `false` when it already existed. |

A created server prints the key once (it is stored in the database, but keep the key file
safe). An existing server never prints its key id or secret.

With `--key-out`, the key file is written as JSON `{"key_id":"…","secret":"…"}` with mode
`0600` in a folder created with mode `0700` if needed. The write is atomic: a temporary file in
the target folder is synced, renamed over the path, and the folder is synced. If the path is a
symlink, the link itself is replaced; the file it pointed to is not written. When `--if-missing`
finds an existing server, the key file is not touched.

Exit codes: `0` success (including an existing server with `--if-missing`), `1` validation,
database or kind error, `2` wrong usage or unknown subcommand.

## `peekaboo server rotate-key`

```text
peekaboo server rotate-key --game GAME --id ID [--key-out PATH] [--config PATH] [--db PATH]
```

Generates a new `key_id` and `secret` for an existing server and replaces the stored key. It
leaves history, existing alert rules and other servers' keys unchanged, and restores any
missing default alert rules for a half-finished registration. An unknown server exits `1` with a
clear message. Two rotations at once are not locked against each other; the last one wins.

If `--key-out` is given, the new key file is written atomically first (same `0600` mode and
folder/symlink rules as `server add`). If updating the database fails, the file just written is
removed and the old key stays in effect. The stdout JSON matches a created server from
`server add`: `game_id`, `server_id`, `kind`, `key_id`, `secret`, and `key_file` when
`--key-out` was given. Rotating is a recovery path and always prints the new key; an existing
secret is never printed.

**When the old key stops working:** the new key works on the next connection. A server that is
already connected keeps its authenticated connection until it reconnects; after it reconnects
with the new key, the old key fails authentication. To rotate a key: run `rotate-key` with
`--key-out`, deploy that key file to where the game reads it, then restart the game.

Exit codes: `0` success, `1` validation, database or unknown-server error, `2` wrong usage or
unknown subcommand.

## `peekaboo manifest check`

```text
peekaboo manifest check --game GAME FILE [--json] [--config PATH] [--db PATH]
```

`FILE` is a `peekaboo.json`; `-` reads it from stdin (capped at the manifest size limit).
`manifest add` accepts `-` too. The check opens the database read-only: it does not create
the file or its directory, does not migrate or snapshot the schema, and never changes the
database bytes. It works while the service holds the database open.

The manifest must be valid and its `game_id` must equal `--game`. The check compares its
feedback forms and activity definitions with the registered rows:

- a declared form `(id, version)` is `ok` when registered with the same definition,
  `missing` when not registered, and `conflict` when that version is registered with a
  different definition;
- a declared activity `(id, rules_version)` is `ok`, `missing` or `conflict` the same way.

A `conflict` needs a new version number in the manifest. A `missing` entry is fixed by
running `peekaboo manifest add`.

### Exit codes

| Exit | Meaning |
|---|---|
| `0` | Ready to add/ship: the game is registered and every form and activity matches. |
| `1` | Could not check: the database is missing or unreadable, its schema version differs from this binary's, or the manifest is invalid (including a mismatched `game_id`). |
| `2` | Wrong usage, including an unknown `manifest` subcommand or an invalid `--game` id. A service too old to know `manifest check` also exits 2. |
| `3` | Not ready: the game, a form or an activity version is missing. |
| `4` | Not ready: a form or activity version is registered with a different definition. Conflict wins over missing. |

### JSON output

With `--json` the command writes one JSON object to stdout, including on exit `1`. Usage
errors (exit `2`) go to stderr and print no JSON.

```json
{
  "status": "ready",
  "game_id": "my-game",
  "game_registered": true,
  "manifest_hash": "sha256:...",
  "forms": [
    {"id": "post_match", "version": 1, "status": "ok"}
  ],
  "activities": [
    {"id": "gather", "rules_version": "gather-1", "status": "ok"}
  ],
  "message": ""
}
```

`status` is `ready`, `missing`, `conflict` or `error`. Form and activity entries use
`ok`, `missing` or `conflict`. `message` is empty when ready and explains the failure,
missing entries or conflicts otherwise. For an unknown game, `game_registered` is
`false`, all form and activity entries are `missing`, and the exit code is `3`.

### Example: check a host manifest inside Docker

The manifest usually lives on the host, so pipe it through stdin:

```sh
docker compose exec -T peekaboo peekaboo manifest check \
  --game my-game --json - < my-game/peekaboo.json
```

Check the exit code and `status` before publishing with `manifest add`. Without `--json`
the command prints a short `ready`, `missing`, `conflict` or error line.

## `peekaboo server status`

```text
peekaboo server status --game GAME --id ID [--json] [--wait DURATION] [--build-id ID] [--config PATH] [--db PATH]
```

Shows whether a registered game server is connected to the running Peekaboo service, its
health, and the last build identity the service saw. It reads the database read-only (no
migration, snapshot or directory creation) and then queries the service's status socket at
`<db path>.status.sock` (mode `0600`, owned by the service user). The socket is local to the
host or container; run the command where the database and service live:

```sh
docker compose exec -T peekaboo peekaboo server status --game my-game --id prod-1 --json
sudo -u peekaboo peekaboo server status --game my-game --id prod-1 --json
```

`--wait DURATION` polls every second for up to `DURATION` (for example `60s`). It returns as
soon as the server is connected with live health and, if `--build-id ID` was given, the live
connection's reported build matches `ID`. On timeout it prints the last known state and exits
with the code for that state. `--build-id` without `--wait` is a one-shot filter. A build is
matched only against a live connection's reply, not the last known `build_id` after a
disconnect. If a connected server reports a different build, the command exits `3` with
`status: "connected"`, `connected: true` and the actual `build_id`, and puts the mismatch in
`message`. A `1` error aborts a wait at once. `Ctrl-C`, `SIGTERM` (or context cancellation) during a wait
prints no JSON and exits `1`.

### Exit codes

| Exit | Meaning |
|---|---|
| `0` | Connected: the server is connected, hello was received, health is `starting`, `ok` or `degraded`, and the live build matches `--build-id` when given. |
| `1` | Could not check: database missing, unreadable or wrong schema version, the status socket returned an error (permissions, timeout, bad reply), or the command was interrupted. |
| `2` | Wrong usage: missing `--game` or `--id`, unknown flag or extra argument, invalid or non-positive `--wait`, or empty `--build-id`. Usage errors go to stderr and print no JSON. |
| `3` | Not connected: the server is not registered, is disconnected, has not sent hello yet, or is unresponsive. Also used when the server is connected but its live build does not match `--build-id`. |
| `4` | The status socket is not there (`ENOENT`/`ECONNREFUSED`) or its path is too long: the Peekaboo service is not running. Also the result at timeout when the service was still not running. |

### JSON output

With `--json` the command prints one pretty-printed JSON object to stdout at the end, including
on exits `1`, `3` and `4`, except when interrupted (Ctrl-C, `SIGTERM` or context cancellation), which prints
no JSON. Every field is always present; unknown string fields are `null`, never `""`.

```json
{
  "status": "connected",
  "connected": true,
  "registered": true,
  "health": "ok",
  "game_version": "1.2.3",
  "build_id": "abc123",
  "addon_version": "0.4.0",
  "addon_commit": "deadbeef",
  "last_seen_at": 1790000000000,
  "message": ""
}
```

| Field | Meaning |
|---|---|
| `status` | `connected`, `not_connected`, `service_not_running` or `error`. |
| `connected` | `true` only when `status` is `connected`; false for every other status. |
| `registered` | Whether the game/server row exists in the database. |
| `health` | Hub health: `starting` until declarations, `ok`/`degraded` for fresh heartbeats, `unresponsive` after 7 seconds without a heartbeat, or a disconnected state name when not connected. Empty when the service never saw the server. |
| `game_version` | Last known `build.app_version` from hello, or `null`. |
| `build_id` | Last known `build.build_id` from hello, or `null`. |
| `addon_version` | Last known addon version, or `null`. |
| `addon_commit` | Last known addon commit, or `null`. |
| `last_seen_at` | Unix milliseconds, the later of the hub snapshot and the database row, or `null`. |
| `message` | Empty when connected to the expected build; names the reason otherwise (for example `server is not registered`, `no hello yet`, `unresponsive`, `service is not running`, or the `--build-id` mismatch when a connected server reports another build). |

`build_id`, `game_version`, `addon_version` and `addon_commit` are the **last known** values and
stay populated with `connected: false` after a disconnect. They are `null` only when the service
never saw the server (or when the command could not reach the socket). Check `status` or
`connected`, not the presence of `build_id`, before treating a build as live.

**Half-open connections.** The agent WebSocket has no read deadline, so a server whose process or
network vanished can stay `connected` until its heartbeat goes stale. `server status` reports
`not_connected` with `health: "unresponsive"` after 7 seconds without a heartbeat even though the
socket may still look open.

Without `--json` the command prints one short line, such as `connected: build_id abc123 health ok`,
`connected: build_id old health ok: connected build "old" does not match --build-id "new"`,
`not connected: no hello yet`, `service not running` or `error: ...`. Error lines
(`status: "error"` and exit `1`) go to stderr. The output contract is
[`contracts/server-status.schema.json`](../../contracts/server-status.schema.json).

## `peekaboo-ctl`

The root helper has its own reference in [helper.md](helper.md). Game release deployment with
`peekaboo-ctl release` is in [releases.md](releases.md); `peekaboo-ctl release stop` and
`peekaboo-ctl release start` deliberately stop a game through the release tool or start it again
(only `release start` clears the stop; every release command reports it). `peekaboo-ctl version
[--json]` prints `peekaboo-ctl <version> (<commit>)` or `{"version":"...","commit":"..."}`.
