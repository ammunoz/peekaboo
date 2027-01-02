# Root helper `peekaboo-ctl` and adapters

`peekaboo` runs as an unprivileged user with `NoNewPrivileges=yes` and no sudo. Restarts,
releases/rollbacks and maintenance holds are carried out by the small root helper binary
`peekaboo-ctl` over a Unix socket. The HTTP/admin side is documented in `api-http.md`; this file
describes the helper, the adapter TOML format, the probe JSON contract, the hold contract and the
install layout. Systemd unit files and the installer are under `deploy/`.

## Install layout (production)

| Path | Owner / mode | Purpose |
|---|---|---|
| `/opt/peekaboo/bin/peekaboo-ctl` | `root:root 0755` | helper binary |
| `/run/peekaboo-ctl/control.sock` | `root:peekaboo 0660` | helper socket (systemd socket-activated, or created by `peekaboo-ctl serve`) |
| `/etc/peekaboo/adapters.d/` | `root:root 0755` | adapter registrations, one file per `(game, server)` |
| `/etc/peekaboo/adapters.d/<game>.<server>.toml` | `root:root 0644` | adapter file; must not be group/other writable |
| `/usr/local/lib/peekaboo/deploy/lib/common.sh` | `root:root 0644` | shared shell rules used to refresh the helper writable paths |
| service flags | — | `peekaboo serve --helper-socket /run/peekaboo-ctl/control.sock --adapters-dir /etc/peekaboo/adapters.d` (these are the defaults; pass `--helper-socket ""` to disable the helper) |

The helper checks `SO_PEERCRED` on every connection and only accepts the configured client uid:
by default the uid of the `peekaboo` user, or the value of `--allow-uid UID` (repeatable for
tests/dev). No uid in the allow list is rejected with `{"ok":false,"error":"forbidden"}`.

Socket activation: when `LISTEN_FDS=1` (with matching `LISTEN_PID`) is present, `peekaboo-ctl
serve` uses fd 3 as the listening socket. Otherwise it listens on `--socket PATH` (default
`/run/peekaboo-ctl/control.sock`), removing a stale socket, creating the parent directory if
needed, and applying mode `0660`.

## CLI

```text
peekaboo-ctl serve [--socket PATH] [--adapters-dir DIR] [--allow-uid UID]...
peekaboo-ctl adapter add FILE [--adapters-dir DIR]
peekaboo-ctl adapter remove GAME SERVER [--adapters-dir DIR]
peekaboo-ctl adapter test GAME SERVER [--adapters-dir DIR]
peekaboo-ctl hold set   --game G --server S [--reason TEXT] [--adapters-dir DIR]
peekaboo-ctl hold clear --game G --server S [--adapters-dir DIR]
peekaboo-ctl hold status --game G --server S [--adapters-dir DIR]
peekaboo-ctl version [--json]
peekaboo-ctl release VERB --game G --server S [options]    (see releases.md)
```

Defaults: `--adapters-dir /etc/peekaboo/adapters.d`, `--socket /run/peekaboo-ctl/control.sock`.

- `adapter add FILE` validates FILE and atomically writes the normalized TOML to
  `<adapters-dir>/<game_id>.<server_id>.toml`, replacing any existing registration for the same
  ids. It prints a JSON summary including capabilities and normalized action timeouts/flags.
- `adapter remove GAME SERVER` removes `<adapters-dir>/<game_id>.<server_id>.toml` after checking
  the registered file with the same trust and name rules as loading an adapter. It prints the same
  JSON summary shape as `adapter add` for the removed adapter; a missing registration exits 1 and
  wrong usage exits 2.
- Both `adapter add` and `adapter remove` include `readwrite_paths_refresh` in their JSON
  (`skipped`, `unchanged`, `updated`, `deferred` or `warning`) and, when warned or deferred,
  `readwrite_paths_warning`. On the system adapters directory as root they refresh the helper
  drop-in; see [Refreshing helper writable paths](#refreshing-helper-writable-paths).
- `adapter test GAME SERVER` loads the registered adapter and runs **only** its probe, printing
  the parsed probe JSON. It never runs mutating actions.
- `hold set|clear|status` work directly on the adapter's `hold_file` and `native_lock` without the
  daemon (and without root when the paths are writable by the caller). `status` prints
  `{"game_id":...,"server_id":...,"hold_supported":bool,"hold":true|false|null}` plus, when
  readable from the hold file, `hold_actor`, `hold_reason` and `hold_at` (Unix milliseconds).
  If the hold folder is not visible it prints `"hold_unknown":true` and `hold:null` rather than
  claiming the hold is off. `set`/`clear` fail if the adapter has no hold support.

All of the above are testable without root using temp directories and fake adapter TOMLs pointing
at test executables (e.g. `/bin/true`, `/bin/echo`, scripts in a temp dir). Ownership checks
accept root-owned files, or the effective uid when not running as root; as root, adapter files
must be root-owned.

### Refreshing helper writable paths

After a successful `adapter add` or `adapter remove`, `peekaboo-ctl` refreshes
`/etc/systemd/system/peekaboo-ctl@.service.d/10-readwrite-paths.conf` only when running as root
(`euid 0`) and the adapters directory resolves to `/etc/peekaboo/adapters.d`. For any other
directory or a non-root caller the refresh is skipped (`readwrite_paths_refresh: "skipped"`) with
no error, so the installers still write the initial drop-in.

The rules are not duplicated in Go: `peekaboo-ctl` sources `deploy/lib/common.sh` through `bash`
and calls `peekaboo_readwrite_paths <adapters-dir> /run/peekaboo-ctl`. It looks for `common.sh`
at `$PEEKABOO_COMMON_SH` when set, then `/usr/local/lib/peekaboo/deploy/lib/common.sh`, then
paths relative to the `peekaboo-ctl` executable directory (`../lib/peekaboo/deploy/lib/common.sh`,
`../share/lib/common.sh`, `../share/peekaboo/deploy/lib/common.sh` and `../deploy/lib/common.sh`).
The installers install it to `/usr/local/lib/peekaboo/deploy/lib/common.sh`, and their uninstall
scripts remove it.

The drop-in is composed as the existing leading comment header (preserved when present)
followed by `[Service]` and `ReadWritePaths=<paths>`, and is written atomically only when its
content changed. If unchanged, nothing else runs (`"unchanged"`). If changed, it writes the file
and runs `systemctl daemon-reload`. It then checks each active `peekaboo-ctl@*.service`: for its
`MainPID`, `pgrep -P` must show no child processes. It polls every 250 ms for up to 120 s. When
idle it runs `systemctl try-restart` on the active helper units (`"updated"`). If the helper is
still busy after 120 s, or `pgrep` is unavailable, it leaves the helper running, prints a warning
with the manual `systemctl restart ...` command, reports `"deferred"`, and still exits 0. A
missing `common.sh` or any refresh/systemctl failure is reported as `"warning"` with a stderr
warning and exit 0; the adapter add/remove itself still succeeds.

## Adapter TOML

File name: `<adapters-dir>/<game>.<server>.toml`. The contents must match the file name.

```toml
[adapter]
game_id = "example-game"
server_id = "prod"
probe = ["/usr/local/libexec/peekaboo/example-probe"]   # optional, argv, absolute executable
hold_file = "/var/lib/example/deploy/deploy.hold"        # optional; set together with native_lock
native_lock = "/var/lib/example/deploy/deploy.lock"     # optional
writable_paths = ["/var/lib/example/deploy"]            # optional informational paths

[actions.restart]
argv = ["/usr/bin/systemctl", "restart", "example-server"]
timeout = "45s"          # optional, default 30s
needs_hold = true        # hold file must exist
needs_drained = true     # probe.drained must be true unless force && allow_force
allow_force = true       # action accepts force
# requires_no_pending = true  # probe.pending must be empty

[actions.rollback]
argv = ["/usr/local/sbin/example-deploy", "--rollback"]
requires_no_pending = true
needs_hold = true
needs_drained = true
```

Allowed action tables: `restart`, `apply_pending`, `rollback`, `discard_pending`, `logs`. `probe`
is configured at `[adapter].probe`; `hold_set`/`hold_clear` are built in when both `hold_file`
and `native_lock` are set. Unknown keys and unknown action tables are rejected. Missing actions
simply do not exist (capabilities are `false`; requests naming them are refused).

Validation rules (`adapter add`, `adapter remove`, helper loads and every load):

- Adapter file: regular file, not a symlink, at most 256 KiB, owned by root or (when not
  running as root) by the effective uid, not group- or other-writable. When running as root only
  root-owned files are accepted.
- `game_id` matches `^[a-z][a-z0-9-]{1,31}$`; `server_id` matches `^[A-Za-z0-9_-]{1,64}$`.
- Every `argv` is a non-empty array executed directly with `os/exec` (**no shell**). `argv[0]`
  must be an absolute path to a regular executable that is not group- or world-writable; the
  helper, `peekaboo-ctl adapter add/remove/test` and CLI tooling also require that it exists on disk.
  The `peekaboo` service in a container checks only the syntax and adapter-file trust: the host
  command paths are intentionally not present in its filesystem, and the helper checks them
  again before running anything. Other elements are passed as arguments (they may be flags such
  as `--rollback`).
- `probe`, `hold_file`, `native_lock` and `writable_paths` are absolute paths, contain no `..`,
  and must not point into `/dev` or at a device node. `hold_file` and `native_lock` must be set
  together (or both absent).
- `timeout` is a Go duration string (`45s`, `2m`), positive.

## Probe JSON contract

The probe command prints one JSON object on stdout (at most 64 KiB):

```json
{"unit":"active","version":"1.2.3","drained":true,"pending":null,"previous":"1.2.2","detail":""}
```

| Field | Meaning |
|---|---|
| `unit` | Service/unit state (e.g. `active`, `inactive`, `failed`) |
| `version` | Currently deployed version |
| `drained` | Whether the game server reports no active sessions / safe to restart |
| `draining` | Optional boolean: whether the game server is draining; absent means not reported |
| `pending` | Any pending release content: `null`/empty string/empty array/empty object means none |
| `previous` | Previous version (for rollback) |
| `detail` | Free-form detail for the UI |

Missing probe → state is unknown, never healthy. Probe failures (non-zero exit, timeout, invalid
JSON, output over 64 KiB) surface as `probe_failed`. Probe timeout is 5 seconds.

## Hold contract

Any automated deploy process for the game is expected to take an exclusive `flock` on `native_lock` and skip
applying while `hold_file` exists. The helper honours the same lock:

- `hold_set` opens `native_lock`, takes an exclusive blocking `flock`, creates `hold_file` (JSON
  with `actor`, `reason` and `at` Unix milliseconds), and releases the lock.
- `hold_clear` takes the same lock and removes `hold_file` (missing file is treated as already
  cleared).
- Both are idempotent. If the adapter has no `hold_file`/`native_lock`, both are unsupported
  (`hold_unsupported`).
- The read-only helper action `status` reports the current hold without taking the lock or
  creating or changing any file. The service uses it for the Operations screen and action
  previews, so a containerized service does not need the host hold folder mounted. If the
  helper is older and answers `unknown_action`, the service falls back to a local check; when
  the hold folder is not visible there it reports the hold as unknown rather than off (preview
  blocker `hold_unknown`).

The hold file persists across reboot. Typical operator sequence: hold → drain (game command) →
act → probe → resume (only with nothing pending) → clear hold. Without hold support the UI warns
that an external deployer may race.

## Helper protocol (Unix socket)

One JSON request per connection; at most 4 KiB; strict JSON (`DisallowUnknownFields`); trailing
data rejected; read/write deadline 5 seconds. Request schema is
`contracts/helper-request.schema.json`:

```json
{"id":"job_...","game_id":"minimal-game","server_id":"prod","action":"restart",
 "force":false,"reason":"apply hotfix","actor":"alice@example.com"}
```

`action` is one of `restart`, `apply_pending`, `rollback`, `discard_pending`, `logs`, `probe`,
`hold_set`, `hold_clear`, `status`. No paths, units, commands or argv can be sent.

Response:

```json
{"id":"job_...","ok":true,"action":"restart",
 "result":{"exit_code":0,"stdout":"","stderr":"","truncated":false,"duration_ms":42}}
```

For `status`, `ok` is `true` and `result` is
`{"duration_ms":0,"hold":true|false|null,"hold_supported":bool}`; when a hold file is present
and readable it also includes `hold_actor`, `hold_reason` and `hold_at`. If the hold folder is
not visible it includes `"hold_unknown":true` and `hold:null`. An adapter without hold support
returns `"hold_supported":false` and no `hold` value. `status` never changes hold or lock files.

On failure `ok` is `false` with `error` (code), `message`, optional `blockers` and optional
`result` (captured output/exit code). Error codes include `invalid_request`, `request_too_large`,
`unknown_action`, `forbidden`, `adapter_not_found`, `adapter_untrusted`, `adapter_invalid`, `unsupported_action`,
`hold_unsupported`, `preconditions_failed` (with `blockers`: `unsupported`, `hold_unsupported`,
`hold_not_set`, `probe_required`, `pending`, `not_drained`, `force_not_allowed`), `rate_limited`,
`timeout`, `exec_failed`, `probe_failed`, `hold_failed`, `audit_failed`, `internal_error`.

Preconditions are re-evaluated by the helper from the adapter config for each action:

1. Action must be registered in the adapter (or `probe` configured / hold supported).
2. `force` requires `allow_force`.
3. `needs_hold` requires a supported hold and an existing `hold_file`.
4. `requires_no_pending` runs the probe and refuses if `probe.pending` is non-empty. If the
   adapter has no probe this fails closed (`probe_required`, message "probe required").
5. `needs_drained` runs the probe and requires `probe.drained == true`, unless `force` is set and
   `allow_force` is true.
6. `restart` is rate-limited to 3 executions per 5 minutes per `(game, server)` in memory.

Execution: `os/exec` directly, fixed environment
`PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`, `HOME=/nonexistent`,
`LC_ALL=C`, working directory `/`, new process group (`Setpgid`). On timeout the whole process
group receives `SIGTERM`, then `SIGKILL` after a 500 ms grace period. Output is capped at 64 KiB
for all actions; `logs` is additionally capped at 200 lines. Probe JSON is capped at 64 KiB.
Default action timeout is 30 s (5 s for probe, 10 s for hold actions).

Audit: before every allowed action the helper writes one structured line to stderr:

```text
peekaboo-audit {"time":"...","id":"job_...","game_id":"minimal-game","server_id":"prod","action":"restart","force":false,"actor":"alice@example.com","reason":"apply hotfix","peer_uid":999,"result":"allowed"}
```

and a second line with `"result":"ok"` or `"error"` after execution. Refused requests are logged
with `"result":"refused"` and the error code. If the pre-action audit line cannot be written,
the action is refused with `audit_failed` and nothing is executed.

## Docker-hosted servers

Docker-hosted game servers work the same way by configuring fixed `docker` commands in the
adapter TOML. This gives the helper root-equivalent reach (e.g. through the Docker socket);
adapter files are therefore root-owned and only root/administrators can register them.

When Peekaboo itself runs under Docker Compose, enable the optional
`docker-compose.helper.yml` override (see [docker.md](../guides/docker.md#dashboard-controls-with-docker-host-tools)).
It runs the service as image uid/gid `10001`, mounts the helper socket folder
`/run/peekaboo-ctl`, the adapter folder `/etc/peekaboo/adapters.d` and the updater status folder
`/var/lib/peekaboo-update` read-only, and never mounts the Docker socket. The helper allows uid
`10001` and its socket group must be gid `10001` (the defaults of
`deploy/install-docker-host.sh --helper-user 10001`). Game containers and their run folders use
`--game-user` (default `10002`). Do not remap the service user: root-owned adapter and upgrade
files would look foreign, and the socket and allowed-uid checks would no longer match.


**Network:** the helper unit allows only `AF_UNIX` (no IP sockets). Adapter commands and probes must be local operations; a probe that needs HTTP or another TCP connection will fail. Use files, Unix sockets or local tools instead.
