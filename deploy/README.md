# deploy/

Installation and hardening assets for a Linux VPS (systemd + nftables +
Caddy + Tailscale). The operator guide is
[`docs/guides/deployment.md`](../docs/guides/deployment.md).

| Path | Installed to | Purpose |
|---|---|---|
| `systemd/peekaboo.service` | `/etc/systemd/system/` | unprivileged service (user `peekaboo`), hardened, loopback only |
| `systemd/peekaboo-ctl.socket` | `/etc/systemd/system/` | helper socket `/run/peekaboo-ctl/control.sock`, `root:peekaboo 0660` |
| `systemd/peekaboo-ctl@.service` | `/etc/systemd/system/` | root helper daemon, socket-activated as `peekaboo-ctl@main.service`; `@PEEKABOO_UID@` replaced by `install.sh` |
| `systemd/peekaboo-backup.service` | `/etc/systemd/system/` | daily `peekaboo backup` (oneshot, user `peekaboo`) |
| `systemd/peekaboo-backup.timer` | `/etc/systemd/system/` | daily timer with `Persistent=true` |
| `tmpfiles/peekaboo.conf` | `/usr/lib/tmpfiles.d/` | creates `/run/peekaboo-ctl`, data, backup and config directories |
| `nftables/peekaboo.nft` | `/etc/nftables.d/` | blocks non-root loopback access to `tcp/8787` |
| `caddy/peekaboo.caddy` | `/etc/caddy/conf.d/` | `POST /telemetry` site fragment using `{$PEEKABOO_TELEMETRY_HOST}` |
| `peekaboo.toml.example` | `/etc/peekaboo/peekaboo.toml` | service configuration matching `internal/config` |
| `roles.toml.example` | `/etc/peekaboo/roles.toml` | role grants matching `internal/config/roles.go` |
| `install.sh` | run from repo checkout | idempotent installer (`--dry-run` supported; never rewrites an existing Caddyfile) |
| `uninstall.sh` | run from repo checkout | stops/removes units and files; keeps data unless `--purge` |

Notes:

- `install.sh` writes the `ReadWritePaths` drop-in for `peekaboo-ctl@.service`
  from the adapters in `/etc/peekaboo/adapters.d`; re-run it after changing
  adapters so the helper can write hold/lock files and `writable_paths`.
- `peekaboo backup`/`restore` are implemented and the backup timer uses them
  (see `docs/guides/backups.md`).
- Never run `install.sh` against a production host without reading the guide
  and testing on a disposable VM first (nftables behaviour, Serve identity
  headers, and hardening need a real boot to verify).
