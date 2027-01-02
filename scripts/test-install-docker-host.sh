#!/usr/bin/env bash
# Test deploy/install-docker-host.sh, deploy/uninstall-docker-host.sh and
# deploy/update-host-tools.sh without root or a real Docker/systemd host.
# Every tool call uses --root inside a temporary directory and stubbed
# systemctl, systemd-tmpfiles, docker and curl commands.
set -u

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORKROOT="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-docker-host.XXXXXX")"
trap 'rm -rf -- "$WORKROOT"' EXIT

STUB_BIN="$WORKROOT/bin"
STUB_NETDIR="$WORKROOT/nets"
STUB_RELEASES="$WORKROOT/releases"
STUB_LOG="$WORKROOT/stub.log"
mkdir -p "$STUB_BIN" "$STUB_NETDIR" "$STUB_RELEASES"

cat >"$STUB_BIN/systemctl" <<'STUB'
#!/usr/bin/env bash
printf 'systemctl %s\n' "$*" >>"${STUB_LOG:?}"
exit 0
STUB
cat >"$STUB_BIN/systemd-tmpfiles" <<'STUB'
#!/usr/bin/env bash
printf 'systemd-tmpfiles %s\n' "$*" >>"${STUB_LOG:?}"
exit 0
STUB
cat >"$STUB_BIN/docker" <<'STUB'
#!/usr/bin/env bash
printf 'docker %s\n' "$*" >>"${STUB_LOG:?}"
case "${1:-}" in
  info)
    if [ "${2:-}" = "--format" ]; then
      printf '%s\n' "${STUB_CGROUP_DRIVER:-systemd}"
    fi
    exit 0
    ;;
  network)
    op="${2:-}"
    name="${3:-}"
    case "$op" in
      inspect)
        [ "${STUB_NETWORK_FAIL:-0}" != "1" ] || exit 1
        [ -f "${STUB_NETDIR:?}/${name}" ] || exit 1
        cat "${STUB_NETDIR}/${name}"
        ;;
      create)
        if [ -n "${STUB_NETWORK_SUBNET:-}" ]; then
          printf '%s\n' "$STUB_NETWORK_SUBNET" >"${STUB_NETDIR:?}/${name}"
        else
          : >"${STUB_NETDIR:?}/${name}"
        fi
        ;;
      rm) rm -f "${STUB_NETDIR:?}/${name}" ;;
      *) exit 0 ;;
    esac
    ;;
  *) exit 0 ;;
esac
STUB
cat >"$STUB_BIN/curl" <<'STUB'
#!/usr/bin/env bash
printf 'curl %s\n' "$*" >>"${STUB_LOG:?}"
out=""
url=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o)
      out="$2"
      shift 2
      ;;
    --retry)
      shift 2
      ;;
    -?*)
      shift
      ;;
    *)
      url="$1"
      shift
      ;;
  esac
done
base="${url##*/}"
if [ ! -f "${STUB_RELEASES:?}/${base}" ]; then
  exit 22
fi
cp "${STUB_RELEASES}/${base}" "$out"
STUB
for identity_tool in groupadd groupdel usermod gpasswd; do
  cat >"$STUB_BIN/$identity_tool" <<STUB
#!/usr/bin/env bash
printf '$identity_tool %s\n' "\$*" >>"\${STUB_LOG:?}"
exit 0
STUB
done
chmod +x "$STUB_BIN/"*

ARCH="$(uname -m)"
case "$ARCH" in
  x86_64 | amd64) ARCH=amd64 ;;
  aarch64 | arm64) ARCH=arm64 ;;
esac

pass_count=0
fail_count=0
ok() {
  pass_count=$((pass_count + 1))
  echo "PASS: $1"
}
bad() {
  fail_count=$((fail_count + 1))
  echo "FAIL: $1"
}
assert_file() {
  if [ -f "$1" ]; then ok "$2"; else bad "$2 (missing $1)"; fi
}
assert_no_file() {
  if [ -e "$1" ] || [ -L "$1" ]; then bad "$2 ($1 exists)"; else ok "$2"; fi
}
assert_dir() {
  if [ -d "$1" ]; then ok "$2"; else bad "$2 (missing directory $1)"; fi
}
assert_contains() {
  local file="$1" text="$2" desc="$3"
  if [ -f "$file" ] && grep -qF -- "$text" "$file"; then
    ok "$desc"
  else
    bad "$desc ($file lacks '$text')"
  fi
}
assert_not_contains() {
  local file="$1" text="$2" desc="$3"
  if [ -f "$file" ] && grep -qF -- "$text" "$file"; then
    bad "$desc ($file contains '$text')"
  else
    ok "$desc"
  fi
}
assert_eq() {
  local actual="$1" expected="$2" desc="$3"
  if [ "$expected" = "$actual" ]; then
    ok "$desc"
  else
    bad "$desc (got '$actual', expected '$expected')"
  fi
}
assert_log() {
  if grep -qF -- "$1" "$STUB_LOG"; then ok "$2"; else bad "$2 (log lacks '$1')"; fi
}
assert_no_log() {
  if grep -qF -- "$1" "$STUB_LOG"; then bad "$2 (log contains '$1')"; else ok "$2"; fi
}

EXTRA_ENV=()
run_tool() {
  local tool="$1"
  shift
  env -u PEEKABOO_RUN_DIRS -u PEEKABOO_FROM_RELEASE -u PEEKABOO_BINARY \
    -u PEEKABOO_RELEASE_BASE_URL -u PEEKABOO_RELEASE_REPO \
    -u PEEKABOO_GAME_USER -u PEEKABOO_HELPER_USER \
    -u PEEKABOO_OPERATOR -u PEEKABOO_EGRESS_BLOCK \
    -u STUB_CGROUP_DRIVER -u STUB_NETWORK_SUBNET -u STUB_NETWORK_FAIL \
    PATH="$STUB_BIN:$PATH" STUB_LOG="$STUB_LOG" STUB_NETDIR="$STUB_NETDIR" \
    STUB_RELEASES="$STUB_RELEASES" \
    PEEKABOO_NON_INTERACTIVE=0 \
    PEEKABOO_NETWORK=peekaboo PEEKABOO_PROJECT_DIR=/opt/peekaboo \
    PEEKABOO_UPDATER=1 "${EXTRA_ENV[@]}" \
    bash "$tool" "$@"
}
run_installer() {
  run_tool "$ROOT/deploy/install-docker-host.sh" "$@"
}
run_update() {
  run_tool "$ROOT/deploy/update-host-tools.sh" "$@"
}

expect_rc() {
  local expected="$1" desc="$2"
  shift 2
  local rc=0
  "$@" >"$WORKROOT/out" 2>&1 || rc=$?
  if [ "$rc" -eq "$expected" ]; then
    ok "$desc"
  else
    bad "$desc (rc=$rc, expected $expected)"
    sed 's/^/    /' "$WORKROOT/out" | head -n 20
  fi
}

fake_binary() {
  local path="$1" marker="$2"
  cat >"$path" <<EOF
#!/bin/sh
echo "$marker"
EOF
  chmod 0755 "$path"
}

fake_binary "$WORKROOT/fake-ctl-0.2.0" "peekaboo-ctl-0.2.0"
fake_binary "$WORKROOT/fake-ctl-0.3.0" "peekaboo-ctl-0.3.0"

# Build a synthetic release tarball from the repository tree.
make_release() {
  local version="$1" marker="$2" with_updater="${3:-1}" unit_note="${4:-}"
  local backup_hook_note="${5:-}" with_backup_hook="${6:-1}"
  local stage="$WORKROOT/stage/${version}"
  local top="peekaboo-${version}-linux-${ARCH}"
  rm -rf "$stage"
  mkdir -p "$stage/${top}/bin"
  fake_binary "$stage/${top}/bin/peekaboo-ctl" "$marker"
  cp -R "$ROOT/deploy" "$stage/${top}/deploy"
  chmod 0755 "$stage/${top}/deploy/install-docker-host.sh" \
    "$stage/${top}/deploy/uninstall-docker-host.sh" \
    "$stage/${top}/deploy/update-host-tools.sh" \
    "$stage/${top}/deploy/docker/peekaboo-update" \
    "$stage/${top}/deploy/docker/peekaboo-backup-hook"
  cp "$ROOT/docker-compose.shared-network.yml" "$stage/${top}/docker-compose.shared-network.yml"
  cp "$ROOT/docker-compose.helper.yml" "$stage/${top}/docker-compose.helper.yml"
  if [ -n "$unit_note" ]; then
    printf '\n# %s\n' "$unit_note" >>"$stage/${top}/deploy/systemd/peekaboo-release@.service"
    printf '\n# %s\n' "$unit_note" >>"$stage/${top}/deploy/systemd/peekaboo-release-shutdown@.service"
    printf '\n# %s\n' "$unit_note" >>"$stage/${top}/deploy/docker/peekaboo-update"
  fi
  if [ -n "$backup_hook_note" ]; then
    printf '\n# %s\n' "$backup_hook_note" >>"$stage/${top}/deploy/docker/peekaboo-backup-hook.service"
  fi
  if [ "$with_updater" = "0" ]; then
    rm -rf "$stage/${top}/deploy/docker"
  elif [ "$with_backup_hook" = "0" ]; then
    rm -f "$stage/${top}/deploy/docker/peekaboo-backup-hook" \
      "$stage/${top}/deploy/docker/peekaboo-backup-hook.service" \
      "$stage/${top}/deploy/docker/peekaboo-backup-hook.timer"
  fi
  tar -czf "$STUB_RELEASES/${top}.tar.gz" -C "$stage" "$top"
  rm -rf "$stage"
  (
    cd "$STUB_RELEASES" || exit 1
    sha256sum peekaboo-*-linux-"${ARCH}".tar.gz >SHA256SUMS
  )
}

# ---------------------------------------------------------------------------
# 1. Usage errors and help.
# ---------------------------------------------------------------------------
expect_rc 2 "installer unknown flag exits 2" run_installer --bogus
expect_rc 2 "installer non-numeric game user exits 2" run_installer --game-user abc
expect_rc 2 "installer non-numeric helper user exits 2" run_installer --helper-user abc
expect_rc 2 "installer rejects equal helper and game user" \
  run_installer --helper-user 10001 --game-user 10001
expect_rc 2 "installer invalid run dir exits 2" run_installer --run-dir /etc/game
expect_rc 2 "uninstall flags without --uninstall exit 2" run_installer --remove-network
expect_rc 2 "installer rejects --binary with --from-release" \
  run_installer --binary "$WORKROOT/fake-ctl-0.2.0" --from-release 0.2.0
expect_rc 2 "installer rejects --check with --uninstall" run_installer --check --uninstall
expect_rc 2 "installer rejects --check with --binary" \
  run_installer --check --binary "$WORKROOT/fake-ctl-0.2.0"
expect_rc 2 "installer rejects --check with --from-release" \
  run_installer --check --from-release 0.2.0
expect_rc 0 "installer --help exits 0" run_installer --help
assert_contains "$WORKROOT/out" "Usage: sudo deploy/install-docker-host.sh" "installer help shows usage"
expect_rc 2 "update-host-tools without version exits 2" run_update
expect_rc 2 "update-host-tools unknown flag exits 2" run_update --bogus 0.2.0

# ---------------------------------------------------------------------------
# 2. Install unattended with flags, adapters and tmpfiles.
# ---------------------------------------------------------------------------
root1="$WORKROOT/root1"
mkdir -p "$root1/etc/peekaboo/adapters.d"
cat >"$root1/etc/peekaboo/adapters.d/my-game.toml" <<'EOF'
hold_file = "/run/my-game/hold"
native_lock = "/var/lib/peekaboo-releases/my-game.prod-1/lock"
writable_paths = ["/run/my-game/web"]
EOF

: >"$STUB_LOG"
expect_rc 0 "unattended install with flags exits 0" \
  run_installer --root "$root1" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --game-user 12345 --helper-user 23456 --network sharednet --run-dir /run/my-game \
  --run-dir /run/my-other --project-dir /srv/my-project --yes

assert_file "$root1/usr/local/bin/peekaboo-ctl" "peekaboo-ctl installed"
assert_eq "$("$root1/usr/local/bin/peekaboo-ctl")" "peekaboo-ctl-0.2.0" "peekaboo-ctl content"
assert_file "$root1/usr/local/sbin/peekaboo-update" "updater script installed"
assert_file "$root1/etc/systemd/system/peekaboo-ctl.socket" "helper socket unit installed"
assert_file "$root1/etc/systemd/system/peekaboo-ctl@.service" "helper service unit installed"
assert_file "$root1/etc/systemd/system/peekaboo-release@.service" "release unit installed"
assert_file "$root1/etc/systemd/system/peekaboo-release-tick@.timer" "release tick timer installed"
assert_file "$root1/etc/systemd/system/peekaboo-release-shutdown@.service" "release shutdown unit installed"
assert_file "$root1/etc/systemd/system/peekaboo-update.service" "updater service installed"
assert_file "$root1/etc/systemd/system/peekaboo-update.timer" "updater timer installed"
assert_file "$root1/usr/local/sbin/peekaboo-backup-hook" "backup hook script installed"
assert_eq "$(stat -c '%a' "$root1/usr/local/sbin/peekaboo-backup-hook")" "755" "backup hook script mode 755"
assert_file "$root1/etc/systemd/system/peekaboo-backup-hook.service" "backup hook service installed"
assert_file "$root1/etc/systemd/system/peekaboo-backup-hook.timer" "backup hook timer installed"
assert_file "$root1/etc/peekaboo-backup-hook.conf" "backup hook config created"
assert_eq "$(stat -c '%a' "$root1/etc/peekaboo-backup-hook.conf")" "644" "backup hook config mode 644"
assert_contains "$root1/etc/peekaboo-backup-hook.conf" "# HOOK=/usr/local/sbin/copy-backups-offsite" "backup hook config has commented HOOK example"
assert_contains "$root1/etc/peekaboo-backup-hook.conf" "# PROJECT_DIR=/srv/my-project" "backup hook config has commented project dir"
assert_contains "$root1/etc/peekaboo-backup-hook.conf" "# BACKUP_DIR=/var/backups/peekaboo" "backup hook config has commented BACKUP_DIR"
assert_contains "$root1/etc/peekaboo-backup-hook.conf" "# TIMEOUT=30m" "backup hook config has commented TIMEOUT"
assert_no_log "peekaboo-backup-hook" "install never enables backup hook timer"
assert_contains "$WORKROOT/out" "systemctl enable --now peekaboo-backup-hook.timer" "Next steps mentions enabling backup hook timer"
assert_contains "$WORKROOT/out" "systemctl enable peekaboo-release-shutdown@<game>.<server>.service" "Next steps mentions enabling the release shutdown unit"
assert_file "$root1/etc/systemd/system/peekaboo-ctl.socket.d/10-docker-host.conf" "socket drop-in installed"
assert_file "$root1/etc/systemd/system/peekaboo-ctl@.service.d/10-docker-host.conf" "helper drop-in installed"
assert_file "$root1/etc/systemd/system/peekaboo-ctl@.service.d/10-readwrite-paths.conf" "readwrite drop-in installed"
assert_file "$root1/usr/lib/tmpfiles.d/peekaboo-docker-host.conf" "tmpfiles entry installed"
assert_file "$root1/etc/tmpfiles.d/peekaboo-games.conf" "game tmpfiles entry installed"
assert_file "$root1/etc/peekaboo-update.conf" "updater config created"
assert_dir "$root1/var/lib/peekaboo-update" "helper override mount folder exists (with updater)"
assert_file "$root1/usr/local/lib/peekaboo/docker-compose.shared-network.yml" "shared-network compose file installed"
assert_file "$root1/usr/local/lib/peekaboo/docker-compose.helper.yml" "helper compose override installed"
assert_file "$root1/usr/local/lib/peekaboo/deploy/lib/common.sh" "shared lib installed for adapter refresh"
assert_contains "$root1/usr/local/lib/peekaboo/deploy/lib/common.sh" "peekaboo_readwrite_paths()" "shared lib has readwrite rules"
assert_dir "$root1/etc/peekaboo/adapters.d" "adapters directory exists"
assert_dir "$root1/etc/peekaboo/releases.d" "releases directory exists"
assert_dir "$root1/var/lib/peekaboo-releases" "release state directory exists"
assert_dir "$root1/run/peekaboo-ctl" "helper run directory exists"
assert_dir "$root1/run/my-game" "game run directory exists"
assert_contains "$root1/etc/group" "peekaboo-helper:x:23456:" "installer creates peekaboo-helper at helper gid"
assert_file "$root1/var/lib/peekaboo-update/installer-state" "installer state file recorded"
assert_contains "$root1/var/lib/peekaboo-update/installer-state" \
  "HELPER_GROUP_CREATED=peekaboo-helper" "installer state records created helper group"

assert_contains "$root1/etc/systemd/system/peekaboo-ctl.socket.d/10-docker-host.conf" \
  "SocketGroup=23456" "socket drop-in uses numeric helper group"
assert_contains "$root1/etc/systemd/system/peekaboo-ctl@.service.d/10-docker-host.conf" \
  "ExecStart=/usr/local/bin/peekaboo-ctl serve --socket /run/peekaboo-ctl/control.sock --adapters-dir /etc/peekaboo/adapters.d --allow-uid 23456" \
  "helper drop-in uses numeric helper allow-uid and /usr/local/bin path"
assert_contains "$root1/etc/systemd/system/peekaboo-ctl@.service" \
  "--allow-uid 23456" "base helper unit rendered with helper uid"
assert_not_contains "$root1/etc/systemd/system/peekaboo-ctl@.service" \
  "@PEEKABOO_UID@" "base helper unit has no uid placeholder"
rwdropin="$root1/etc/systemd/system/peekaboo-ctl@.service.d/10-readwrite-paths.conf"
assert_contains "$rwdropin" "ReadWritePaths=/run/peekaboo-ctl " "readwrite drop-in starts with helper run dir"
assert_contains "$rwdropin" "/run/my-game" "readwrite drop-in includes adapter hold dir"
assert_contains "$rwdropin" "/run/my-game/web" "readwrite drop-in includes adapter writable path"
assert_contains "$rwdropin" "-/var/lib/peekaboo-releases/my-game.prod-1" "readwrite drop-in prefixes missing path"
tmpfile="$root1/usr/lib/tmpfiles.d/peekaboo-docker-host.conf"
assert_contains "$tmpfile" "d /run/peekaboo-ctl 0755 root root -" "base tmpfiles creates helper run dir"
game_tmpfile="$root1/etc/tmpfiles.d/peekaboo-games.conf"
assert_contains "$game_tmpfile" "d /run/my-game 0755 12345 12345 -" "game tmpfiles line for my-game"
assert_contains "$game_tmpfile" "d /run/my-other 0755 12345 12345 -" "game tmpfiles line for second game"
assert_contains "$root1/etc/peekaboo-update.conf" "/srv/my-project" "updater config has project dir"
assert_log "docker network create sharednet" "shared Docker network created"
assert_log "systemctl daemon-reload" "daemon-reload called"
assert_log "systemctl enable --now peekaboo-ctl.socket" "helper socket enabled"
assert_log "systemctl try-restart peekaboo-ctl.socket" "helper socket restarted"
assert_log "systemctl enable --now peekaboo-update.timer" "updater timer enabled"
assert_log "systemd-tmpfiles --root=$root1 --create" "tmpfiles applied in root"
assert_contains "$WORKROOT/out" "WARNING: host check: helper socket" \
  "install reports host check findings as warnings"

# ---------------------------------------------------------------------------
# 3. Re-run is idempotent and never overwrites existing config.
# ---------------------------------------------------------------------------
: >"$STUB_LOG"
expect_rc 0 "re-run idempotent install exits 0" \
  run_installer --root "$root1" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --game-user 12345 --helper-user 23456 --network sharednet --run-dir /run/my-game \
  --run-dir /run/my-other --project-dir /srv/my-project --yes
assert_no_log "docker network create sharednet" "re-run does not create existing network"
assert_log "docker network inspect sharednet" "re-run inspects network"
assert_contains "$WORKROOT/out" "keeping existing /etc/peekaboo-update.conf" "re-run keeps updater config"
assert_eq "$(cat "$root1/etc/peekaboo-update.conf")" \
  $'# Compose project directory for deploy/docker/peekaboo-update.\n# Set PEEKABOO_CHANNEL in .env to enable automatic image updates.\n/srv/my-project' \
  "updater config content stable"
assert_contains "$WORKROOT/out" "keeping existing /etc/peekaboo-backup-hook.conf" "re-run keeps backup hook config"
assert_contains "$root1/etc/peekaboo-backup-hook.conf" "# PROJECT_DIR=/srv/my-project" "backup hook config stays unchanged on re-run"

printf '# admin edit\n/srv/custom-project\n' >"$root1/etc/peekaboo-update.conf"
printf '# admin hook edit\nHOOK=/srv/my-offsite-hook\n' >"$root1/etc/peekaboo-backup-hook.conf"
: >"$STUB_LOG"
expect_rc 1 "re-run rejects peekaboo-helper with another gid" \
  run_installer --root "$root1" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --game-user 54321 --helper-user 34567 --network sharednet --project-dir /srv/other --yes
assert_contains "$WORKROOT/out" "peekaboo-helper already exists with gid 23456" \
  "helper gid conflict reports existing group"
: >"$STUB_LOG"
expect_rc 0 "re-run with different project dir exits 0" \
  run_installer --root "$root1" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --game-user 54321 --helper-user 23456 --network sharednet --project-dir /srv/other --yes
assert_contains "$root1/etc/systemd/system/peekaboo-ctl.socket.d/10-docker-host.conf" \
  "SocketGroup=23456" "re-run keeps socket group drop-in"
assert_contains "$root1/etc/systemd/system/peekaboo-ctl@.service" \
  "--allow-uid 23456" "re-run keeps rendered base unit"
assert_contains "$root1/etc/tmpfiles.d/peekaboo-games.conf" \
  "d /run/my-game 0755 54321 54321 -" "explicit game user rewrites existing tmpfiles entries"
assert_log "systemctl try-restart peekaboo-ctl.socket" "re-run restarts helper socket"
assert_eq "$(cat "$root1/etc/peekaboo-update.conf")" \
  $'# admin edit\n/srv/custom-project' "existing updater config is never overwritten"
assert_eq "$(cat "$root1/etc/peekaboo-backup-hook.conf")" \
  $'# admin hook edit\nHOOK=/srv/my-offsite-hook' "existing backup hook config is never overwritten"
assert_contains "$WORKROOT/out" "keeping existing /etc/peekaboo-update.conf" "re-run says config kept"
assert_contains "$WORKROOT/out" "keeping existing /etc/peekaboo-backup-hook.conf" "re-run says backup hook config kept"

# A native installation's peekaboo group is kept for /etc/peekaboo.
printf 'peekaboo:x:999:999::/var/lib/peekaboo:/usr/sbin/nologin\n' >>"$root1/etc/group"
: >"$STUB_LOG"
expect_rc 0 "re-run with native peekaboo group exits 0" \
  run_installer --root "$root1" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 54321 --network sharednet --project-dir /srv/my-project --yes
assert_contains "$root1/usr/lib/tmpfiles.d/peekaboo-docker-host.conf" \
  "d /etc/peekaboo 0750 root peekaboo -" "tmpfiles keeps native peekaboo config group"

# ---------------------------------------------------------------------------
# 4. --no-updater and environment-only unattended configuration.
# ---------------------------------------------------------------------------
root2="$WORKROOT/root2"
mkdir -p "$root2"
expect_rc 0 "--no-updater install exits 0" \
  run_installer --root "$root2" --binary "$WORKROOT/fake-ctl-0.2.0" --no-updater --yes
assert_file "$root2/usr/local/bin/peekaboo-ctl" "--no-updater still installs peekaboo-ctl"
assert_file "$root2/etc/systemd/system/peekaboo-ctl.socket" "--no-updater still installs helper unit"
assert_file "$root2/etc/systemd/system/peekaboo-release@.service" "--no-updater still installs release unit"
assert_file "$root2/etc/systemd/system/peekaboo-release-shutdown@.service" "--no-updater still installs release shutdown unit"
assert_no_file "$root2/usr/local/sbin/peekaboo-update" "--no-updater skips updater script"
assert_no_file "$root2/etc/systemd/system/peekaboo-update.service" "--no-updater skips updater service"
assert_no_file "$root2/etc/systemd/system/peekaboo-update.timer" "--no-updater skips updater timer"
assert_no_file "$root2/etc/peekaboo-update.conf" "--no-updater skips updater config"
assert_file "$root2/usr/local/sbin/peekaboo-backup-hook" "--no-updater still installs backup hook script"
assert_file "$root2/etc/systemd/system/peekaboo-backup-hook.service" "--no-updater still installs backup hook service"
assert_file "$root2/etc/systemd/system/peekaboo-backup-hook.timer" "--no-updater still installs backup hook timer"
assert_file "$root2/etc/peekaboo-backup-hook.conf" "--no-updater still creates backup hook config"
assert_no_log "peekaboo-backup-hook" "--no-updater never enables backup hook timer"
assert_dir "$root2/var/lib/peekaboo-update" "helper override mount folder exists (without updater)"
assert_contains "$root2/etc/systemd/system/peekaboo-ctl.socket.d/10-docker-host.conf" \
  "SocketGroup=10001" "default helper user is 10001"
assert_contains "$root2/etc/systemd/system/peekaboo-ctl@.service" \
  "--allow-uid 10001" "default helper uid is rendered into base unit"

expect_rc 0 "re-run enables updater and creates default config" \
  run_installer --root "$root2" --binary "$WORKROOT/fake-ctl-0.2.0" --yes
assert_file "$root2/usr/local/sbin/peekaboo-update" "updater added on re-run"
assert_contains "$root2/etc/peekaboo-update.conf" "/opt/peekaboo" "default project dir written"

root3="$WORKROOT/root3"
mkdir -p "$root3"
EXTRA_ENV=(PEEKABOO_GAME_USER=22222 PEEKABOO_HELPER_USER=33333 PEEKABOO_NETWORK=envnet
  PEEKABOO_PROJECT_DIR=/srv/env PEEKABOO_RUN_DIRS="/run/env-game /run/env-two"
  PEEKABOO_BINARY="$WORKROOT/fake-ctl-0.2.0" PEEKABOO_NON_INTERACTIVE=1
  PEEKABOO_UPDATER=0)
: >"$STUB_LOG"
expect_rc 0 "install with environment variables only exits 0" \
  run_installer --root "$root3" </dev/null
EXTRA_ENV=()
assert_contains "$root3/etc/systemd/system/peekaboo-ctl.socket.d/10-docker-host.conf" \
  "SocketGroup=33333" "environment helper user used"
assert_contains "$root3/etc/systemd/system/peekaboo-ctl@.service.d/10-docker-host.conf" \
  "--allow-uid 33333" "environment helper allow-uid used"
assert_contains "$root3/etc/systemd/system/peekaboo-ctl@.service" \
  "--allow-uid 33333" "environment helper uid rendered into base unit"
assert_contains "$root3/etc/tmpfiles.d/peekaboo-games.conf" \
  "d /run/env-game 0755 22222 22222 -" "environment run dirs used"
assert_log "docker network create envnet" "environment network used"
assert_no_file "$root3/etc/peekaboo-update.conf" "environment updater=0 skips config"

# Game tmpfiles merge: preserve comments and other entries, keep owners unless
# --game-user is explicit, then rewrite all entries and chown existing folders.
root_merge="$WORKROOT/root-merge"
mkdir -p "$root_merge/etc/tmpfiles.d"
cat >"$root_merge/etc/tmpfiles.d/peekaboo-games.conf" <<'EOF'
# keep this comment
d /run/old-game 0755 10001 10001 -
# another comment
d /run/keep-game 0700 1234 1234 -
d "/run/quoted game" 0755 1234 1234 -
EOF
expect_rc 0 "install merges existing game tmpfiles" \
  run_installer --root "$root_merge" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --no-updater --run-dir /run/new-game --yes
game_merge="$root_merge/etc/tmpfiles.d/peekaboo-games.conf"
assert_contains "$game_merge" "# keep this comment" "merge preserves comments"
assert_contains "$game_merge" "# another comment" "merge preserves all comments"
assert_contains "$game_merge" "d /run/old-game 0755 10001 10001 -" \
  "merge keeps existing entry owner without explicit game user"
assert_contains "$game_merge" "d /run/keep-game 0700 1234 1234 -" \
  "merge keeps other entry unchanged"
assert_contains "$game_merge" "d /run/new-game 0755 10002 10002 -" \
  "merge adds new entry with default game user"
merge_before="$(cat "$game_merge")"
expect_rc 0 "merge re-run exits 0" \
  run_installer --root "$root_merge" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --no-updater --run-dir /run/new-game --yes
assert_eq "$(cat "$game_merge")" "$merge_before" "merge re-run is byte-identical"
expect_rc 0 "explicit game user rewrites merged entries" \
  run_installer --root "$root_merge" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --no-updater --run-dir /run/new-game --game-user 22000 --yes
assert_contains "$game_merge" "# keep this comment" "rewrite preserves comments"
assert_contains "$game_merge" "d /run/old-game 0755 22000 22000 -" \
  "explicit game user rewrites existing entry"
assert_contains "$game_merge" "d /run/keep-game 0700 22000 22000 -" \
  "explicit game user rewrites other entry"
assert_contains "$game_merge" "d /run/new-game 0755 22000 22000 -" \
  "explicit game user rewrites new entry"
assert_contains "$game_merge" 'd "/run/quoted game" 0755 1234 1234 -' \
  "explicit game user leaves unusual entries untouched"
assert_contains "$WORKROOT/out" "+ install -d -m 0700 /run/keep-game" \
  "owner change makes existing run folder match"

# ---------------------------------------------------------------------------
# 4b. P1: helper group creation, reuse and uninstall.
# ---------------------------------------------------------------------------
root_gid="$WORKROOT/root-gid-reuse"
mkdir -p "$root_gid/etc"
printf 'existinggrp:x:23456:\n' >"$root_gid/etc/group"
: >"$STUB_LOG"
expect_rc 0 "install reuses existing group at helper gid" \
  run_installer --root "$root_gid" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 12345 --network sharednet --no-updater --yes
assert_contains "$root_gid/etc/group" "existinggrp:x:23456:" "existing group by gid is kept"
assert_not_contains "$root_gid/etc/group" "peekaboo-helper" "installer does not add a second group for same gid"
assert_not_contains "$root_gid/var/lib/peekaboo-update/installer-state" \
  "HELPER_GROUP_CREATED" "reused helper group is not recorded as created"
assert_no_log "groupadd " "root install never calls groupadd"
expect_rc 0 "uninstall keeps reused helper group" \
  run_installer --uninstall --root "$root_gid" --yes
assert_contains "$root_gid/etc/group" "existinggrp:x:23456:" "uninstall keeps pre-existing helper group"

root_conflict="$WORKROOT/root-group-conflict"
mkdir -p "$root_conflict/etc"
printf 'peekaboo-helper:x:11111:\n' >"$root_conflict/etc/group"
expect_rc 1 "install rejects peekaboo-helper with another gid" \
  run_installer --root "$root_conflict" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 12345 --no-updater --yes
assert_contains "$WORKROOT/out" "peekaboo-helper already exists with gid 11111" \
  "helper group gid conflict is explained"
assert_contains "$root_conflict/etc/group" "peekaboo-helper:x:11111:" \
  "conflicting helper group is left unchanged"

root_groupdel="$WORKROOT/root-groupdel"
mkdir -p "$root_groupdel/etc"
printf 'alice:x:1234:23456:Alice:/home/alice:/bin/bash\n' >"$root_groupdel/etc/passwd"
expect_rc 0 "install creates helper group before groupdel test" \
  run_installer --root "$root_groupdel" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 12345 --no-updater --run-dir /run/g --yes
assert_contains "$root_groupdel/etc/group" "peekaboo-helper:x:23456:" \
  "helper group created in fresh root"
expect_rc 0 "uninstall warns when helper group is still used" \
  run_installer --uninstall --root "$root_groupdel" --yes
assert_contains "$WORKROOT/out" "still in use as a primary group" \
  "uninstall warns about in-use helper group"
assert_contains "$root_groupdel/etc/group" "peekaboo-helper:x:23456:" \
  "in-use helper group is kept"
printf 'alice:x:1234:1234:Alice:/home/alice:/bin/bash\n' >"$root_groupdel/etc/passwd"
expect_rc 0 "second uninstall removes now unused helper group" \
  run_installer --uninstall --root "$root_groupdel" --yes
assert_not_contains "$root_groupdel/etc/group" "peekaboo-helper" \
  "unused created helper group is removed"

# ---------------------------------------------------------------------------
# 4c. P5: optional operator account and run-folder modes.
# ---------------------------------------------------------------------------
root_op_bad="$WORKROOT/root-operator-reject"
mkdir -p "$root_op_bad/etc"
cat >"$root_op_bad/etc/group" <<'EOF'
root:x:0:
staff:x:2000:
EOF
cat >"$root_op_bad/etc/passwd" <<'EOF'
helperuid:x:10001:2000:Helper UID:/home/helperuid:/bin/bash
helpergid:x:2000:10001:Helper GID:/home/helpergid:/bin/bash
gameuid:x:10002:2000:Game UID:/home/gameuid:/bin/bash
gamegid:x:2000:10002:Game GID:/home/gamegid:/bin/bash
plain:x:2000:2000:Plain:/home/plain:/bin/bash
EOF
expect_rc 1 "operator with helper uid rejected" \
  run_installer --root "$root_op_bad" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --operator helperuid --helper-user 10001 --game-user 10002 --no-updater --yes
assert_contains "$WORKROOT/out" "operator user helperuid" "helper uid rejection is explained"
expect_rc 1 "operator with helper primary gid rejected" \
  run_installer --root "$root_op_bad" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --operator helpergid --helper-user 10001 --game-user 10002 --no-updater --yes
expect_rc 1 "operator with game uid rejected" \
  run_installer --root "$root_op_bad" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --operator gameuid --helper-user 10001 --game-user 10002 --no-updater --yes
expect_rc 1 "operator with game primary gid rejected" \
  run_installer --root "$root_op_bad" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --operator gamegid --helper-user 10001 --game-user 10002 --no-updater --yes
expect_rc 1 "missing operator login rejected" \
  run_installer --root "$root_op_bad" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --operator nobodyhere --helper-user 10001 --game-user 10002 --no-updater --yes
assert_contains "$WORKROOT/out" "operator user does not exist" "missing operator is explained"
expect_rc 0 "valid operator accepted" \
  run_installer --root "$root_op_bad" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --operator plain --helper-user 10001 --game-user 10002 --no-updater --yes

root_op="$WORKROOT/root-operator"
mkdir -p "$root_op/etc" "$root_op/etc/tmpfiles.d" "$root_op/run/op-old" "$root_op/run/op-keep"
cat >"$root_op/etc/group" <<'EOF'
root:x:0:
staff:x:2000:
EOF
cat >"$root_op/etc/passwd" <<'EOF'
alice:x:2000:2000:Alice:/home/alice:/bin/bash
EOF
cat >"$root_op/etc/tmpfiles.d/peekaboo-games.conf" <<'EOF'
# operator test
d /run/op-game 0755 12345 12345 -
d /run/op-old 0700 12345 12345 -
d /run/op-keep 2750 12345 12345 -
d "/run/quoted game" 0755 12345 12345 -
EOF
chmod 0700 "$root_op/run/op-old"
chmod 0755 "$root_op/run/op-keep"
: >"$STUB_LOG"
expect_rc 0 "install with --operator exits 0" \
  run_installer --root "$root_op" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --operator alice --helper-user 23456 --game-user 12345 \
  --run-dir /run/op-game --run-dir /run/op-new --no-updater --yes
assert_no_log "groupadd " "root operator install never calls groupadd"
assert_contains "$root_op/etc/group" "peekaboo-operators:" "operator group is created"
assert_eq "$(awk -F: '$1 == "peekaboo-operators" && index("," $4 ",", ",alice,") { print "yes" }' "$root_op/etc/group")" \
  "yes" "operator user is added to peekaboo-operators"
op_state="$root_op/var/lib/peekaboo-update/installer-state"
assert_contains "$op_state" "OPERATOR_USER=alice" "state records operator user"
assert_contains "$op_state" "OPERATOR_GROUP=peekaboo-operators" "state records operator group"
assert_contains "$op_state" "OPERATOR_GROUP_CREATED=peekaboo-operators" "state records created operator group"
assert_contains "$op_state" "OPERATOR_MEMBERSHIP=1" "state records added operator membership"
op_tmp="$root_op/etc/tmpfiles.d/peekaboo-games.conf"
assert_contains "$op_tmp" "d /run/op-game 2750 12345 peekaboo-operators -" \
  "operator install creates 2750 run-dir entry"
assert_contains "$op_tmp" "d /run/op-new 2750 12345 peekaboo-operators -" \
  "operator install creates 2750 entry for new run dir"
assert_contains "$op_tmp" "d /run/op-old 2750 12345 peekaboo-operators -" \
  "operator install rewrites existing entry to 2750"
assert_contains "$op_tmp" "d /run/op-keep 2750 12345 peekaboo-operators -" \
  "operator install accepts existing four-digit mode entry"
assert_contains "$op_tmp" 'd "/run/quoted game" 0755 12345 12345 -' \
  "operator install leaves unusual entries untouched"
for op_dir in op-game op-new op-old op-keep; do
  assert_eq "$(stat -c '%a' "$root_op/run/$op_dir")" "2750" \
    "operator install sets /run/$op_dir mode 2750"
done
assert_contains "$WORKROOT/out" "0640" "operator next steps mention 0640 status files"

# Re-run without --operator or --run-dir must persist and reapply the operator.
sed -i 's/^\(peekaboo-operators:[^:]*:[^:]*:\)alice$/\1/' "$root_op/etc/group"
chmod 0700 "$root_op/run/op-old"
: >"$STUB_LOG"
expect_rc 0 "re-run without --operator persists operator" \
  run_installer --root "$root_op" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 12345 --no-updater --yes
assert_eq "$(awk -F: '$1 == "peekaboo-operators" && index("," $4 ",", ",alice,") { print "yes" }' "$root_op/etc/group")" \
  "yes" "re-run re-adds operator membership"
assert_contains "$root_op/etc/tmpfiles.d/peekaboo-games.conf" \
  "d /run/op-old 2750 12345 peekaboo-operators -" "re-run keeps operator tmpfiles entries"
assert_eq "$(stat -c '%a' "$root_op/run/op-old")" "2750" \
  "re-run restores live folder mode to 2750"
assert_contains "$op_state" "OPERATOR_USER=alice" "re-run keeps operator in state"

expect_rc 0 "uninstall removes created operator group and membership" \
  run_installer --uninstall --root "$root_op" --yes
assert_not_contains "$root_op/etc/group" "peekaboo-operators" \
  "uninstall removes created operator group"
assert_not_contains "$root_op/etc/group" "peekaboo-helper" \
  "uninstall removes created helper group"
assert_contains "$root_op/etc/passwd" "alice:x:2000:2000:" "uninstall keeps operator login"
assert_not_contains "$op_state" "OPERATOR_USER" "uninstall clears operator state"
assert_file "$op_state" "plain uninstall keeps installer state file"

root_op_reuse="$WORKROOT/root-operator-reuse"
mkdir -p "$root_op_reuse/etc"
cat >"$root_op_reuse/etc/group" <<'EOF'
root:x:0:
peekaboo-operators:x:3000:
EOF
cat >"$root_op_reuse/etc/passwd" <<'EOF'
alice:x:2000:2000:Alice:/home/alice:/bin/bash
EOF
expect_rc 0 "install reuses existing operator group" \
  run_installer --root "$root_op_reuse" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --operator alice --helper-user 23456 --game-user 12345 \
  --run-dir /run/op-reuse --no-updater --yes
assert_eq "$(awk -F: '$1 == "peekaboo-operators" && index("," $4 ",", ",alice,") { print "yes" }' "$root_op_reuse/etc/group")" \
  "yes" "membership added to reused operator group"
reuse_state="$root_op_reuse/var/lib/peekaboo-update/installer-state"
assert_not_contains "$reuse_state" "OPERATOR_GROUP_CREATED" \
  "reused operator group is not recorded as created"
assert_contains "$reuse_state" "OPERATOR_MEMBERSHIP=1" \
  "added membership is recorded for reused group"
expect_rc 0 "uninstall keeps reused operator group but removes added membership" \
  run_installer --uninstall --root "$root_op_reuse" --yes
assert_contains "$root_op_reuse/etc/group" "peekaboo-operators:x:3000:" \
  "uninstall keeps pre-existing operator group"
assert_not_contains "$root_op_reuse/etc/group" "peekaboo-operators:x:3000:alice" \
  "uninstall removes installer-added membership"

root_op_member="$WORKROOT/root-operator-member"
mkdir -p "$root_op_member/etc"
cat >"$root_op_member/etc/group" <<'EOF'
root:x:0:
peekaboo-operators:x:3000:alice
EOF
cat >"$root_op_member/etc/passwd" <<'EOF'
alice:x:2000:2000:Alice:/home/alice:/bin/bash
EOF
expect_rc 0 "install with pre-existing operator membership exits 0" \
  run_installer --root "$root_op_member" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --operator alice --helper-user 23456 --game-user 12345 \
  --run-dir /run/op-member --no-updater --yes
member_state="$root_op_member/var/lib/peekaboo-update/installer-state"
assert_not_contains "$member_state" "OPERATOR_MEMBERSHIP" \
  "pre-existing membership is not recorded as created"
expect_rc 0 "uninstall keeps pre-existing operator membership" \
  run_installer --uninstall --root "$root_op_member" --yes
assert_contains "$root_op_member/etc/group" "peekaboo-operators:x:3000:alice" \
  "uninstall leaves pre-existing operator membership alone"

# ---------------------------------------------------------------------------
# 4d. P4: egress slice and cgroup parent.
# ---------------------------------------------------------------------------
root_egress="$WORKROOT/root-egress"
mkdir -p "$root_egress"
printf '172.18.0.0/16\nfd00:1::/64\n' >"$STUB_NETDIR/egressnet"
: >"$STUB_LOG"
expect_rc 0 "install --egress-block exits 0" \
  run_installer --root "$root_egress" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 12345 --network egressnet \
  --egress-block --no-updater --yes
slice="$root_egress/etc/systemd/system/peekaboo-egress.slice"
assert_file "$slice" "egress slice installed"
assert_contains "$slice" "IPAddressDeny=any" "egress slice denies all addresses"
assert_contains "$slice" "IPAddressAllow=127.0.0.0/8 ::1/128 172.18.0.0/16 fd00:1::/64" \
  "egress slice allows loopback and all Docker subnets"
assert_contains "$slice" "WantedBy=multi-user.target" "egress slice has install target"
assert_contains "$root_egress/var/lib/peekaboo-update/installer-state" "EGRESS_BLOCK=1" \
  "egress setting is recorded in installer state"
assert_log "systemctl enable --now peekaboo-egress.slice" "egress slice is enabled"
assert_log "systemctl daemon-reload" "egress install reloads systemd"
assert_contains "$WORKROOT/out" "GAME_CGROUP_PARENT=peekaboo-egress.slice" \
  "installer prints GAME_CGROUP_PARENT line"
assert_no_file "$root_egress/opt/game-host/.env" "installer never edits /opt/game-host/.env"

printf '10.10.0.0/16\n' >"$STUB_NETDIR/egressnet"
: >"$STUB_LOG"
expect_rc 0 "re-run --egress-block refreshes subnets" \
  run_installer --root "$root_egress" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 12345 --network egressnet \
  --egress-block --no-updater --yes
assert_contains "$slice" "IPAddressAllow=127.0.0.0/8 ::1/128 10.10.0.0/16" \
  "egress slice refreshed with new subnet"
assert_not_contains "$slice" "172.18.0.0/16" "egress refresh removes old subnet"
assert_log "systemctl enable --now peekaboo-egress.slice" "egress refresh enables slice"

printf '10.20.0.0/16\n' >"$STUB_NETDIR/egressnet"
: >"$STUB_LOG"
EXTRA_ENV=(STUB_CGROUP_DRIVER=cgroupfs)
expect_rc 1 "egress rejects non-systemd cgroup driver" \
  run_installer --root "$root_egress" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 12345 --network egressnet \
  --egress-block --no-updater --yes
EXTRA_ENV=()
assert_contains "$WORKROOT/out" "requires systemd" "cgroup driver failure is explained"
assert_contains "$slice" "10.10.0.0/16" "failed refresh leaves existing slice unchanged"
assert_not_contains "$slice" "10.20.0.0/16" "failed refresh does not write new subnet"

printf '192.168.50.0/24\n' >"$STUB_NETDIR/egressnet"
: >"$STUB_LOG"
expect_rc 0 "re-run without --egress-block keeps existing slice" \
  run_installer --root "$root_egress" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 12345 --network egressnet \
  --no-updater --yes
assert_contains "$slice" "10.10.0.0/16" "slice kept when flag absent"
assert_not_contains "$slice" "192.168.50.0/24" "flag-absent run does not refresh subnets"
assert_contains "$root_egress/var/lib/peekaboo-update/installer-state" "EGRESS_BLOCK=1" \
  "egress state persists without flag"
assert_no_log "systemctl enable --now peekaboo-egress.slice" \
  "flag-absent re-run does not re-enable slice"

root_egress_empty="$WORKROOT/root-egress-empty"
mkdir -p "$root_egress_empty"
: >"$STUB_NETDIR/emptynet"
expect_rc 1 "egress aborts when network has no subnet" \
  run_installer --root "$root_egress_empty" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 12345 --network emptynet \
  --egress-block --no-updater --yes
assert_contains "$WORKROOT/out" "has no IPAM subnet" "empty subnet failure is explained"
assert_no_file "$root_egress_empty/etc/systemd/system/peekaboo-egress.slice" \
  "empty subnet failure writes no slice"
assert_no_file "$root_egress_empty/var/lib/peekaboo-update/installer-state" \
  "empty subnet failure records no state"

root_egress_fail="$WORKROOT/root-egress-inspect-fail"
mkdir -p "$root_egress_fail"
: >"$STUB_LOG"
EXTRA_ENV=(STUB_NETWORK_FAIL=1)
expect_rc 1 "egress aborts when network inspect fails" \
  run_installer --root "$root_egress_fail" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 12345 --network failnet \
  --egress-block --no-updater --yes
EXTRA_ENV=()
assert_no_file "$root_egress_fail/etc/systemd/system/peekaboo-egress.slice" \
  "inspect failure writes no slice"

root_egress_bad="$WORKROOT/root-egress-badcidr"
mkdir -p "$root_egress_bad"
printf 'not-a-cidr\n' >"$STUB_NETDIR/badnet"
expect_rc 1 "egress rejects invalid subnet CIDR" \
  run_installer --root "$root_egress_bad" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user 23456 --game-user 12345 --network badnet \
  --egress-block --no-updater --yes
assert_contains "$WORKROOT/out" "invalid subnet" "invalid CIDR is explained"
assert_no_file "$root_egress_bad/etc/systemd/system/peekaboo-egress.slice" \
  "invalid CIDR writes no slice"

: >"$STUB_LOG"
expect_rc 0 "uninstall removes egress slice and warns about GAME_CGROUP_PARENT" \
  run_installer --uninstall --root "$root_egress" --yes
assert_no_file "$slice" "uninstall removes egress slice"
assert_contains "$WORKROOT/out" "WARNING" "uninstall warns about egress cleanup"
assert_contains "$WORKROOT/out" "GAME_CGROUP_PARENT" "uninstall warning names GAME_CGROUP_PARENT"
assert_not_contains "$root_egress/var/lib/peekaboo-update/installer-state" "EGRESS_BLOCK" \
  "uninstall clears egress state"
expect_rc 0 "uninstall --purge-config removes installer state" \
  run_installer --uninstall --root "$root_egress" --yes --purge-config
assert_no_file "$root_egress/var/lib/peekaboo-update/installer-state" \
  "--purge-config removes installer state"

# ---------------------------------------------------------------------------
# 5. Uninstall and purge flags.
# ---------------------------------------------------------------------------
mkdir -p "$root1/var/lib/peekaboo-releases/my-game.prod-1"
printf '{}\n' >"$root1/var/lib/peekaboo-releases/my-game.prod-1/state.json"
printf 'game_id = "my-game"\n' >"$root1/etc/peekaboo/releases.d/my-game.prod-1.toml"
mkdir -p "$root1/etc/systemd/system/timers.target.wants"
ln -s /etc/systemd/system/peekaboo-release-tick@.timer \
  "$root1/etc/systemd/system/timers.target.wants/peekaboo-release-tick@my-game.prod-1.timer"
mkdir -p "$root1/etc/systemd/system/multi-user.target.wants"
ln -s /etc/systemd/system/peekaboo-release-shutdown@.service \
  "$root1/etc/systemd/system/multi-user.target.wants/peekaboo-release-shutdown@my-game.prod-1.service"
mkdir -p "$root1/var/lib/peekaboo-update" "$root1/var/lib/peekaboo-backup-hook"
printf '{"schema":1,"delivered":[],"last_success_at":""}\n' >"$root1/var/lib/peekaboo-update/backup-hook.json"
printf '{"schema":1,"delivered":[],"last_success_at":""}\n' >"$root1/var/lib/peekaboo-backup-hook/state.json"
: >"$STUB_LOG"
expect_rc 0 "uninstall via wrapper exits 0" \
  run_tool "$ROOT/deploy/uninstall-docker-host.sh" --root "$root1" --yes --network sharednet

assert_no_file "$root1/usr/local/bin/peekaboo-ctl" "uninstall removes peekaboo-ctl"
assert_no_file "$root1/usr/local/sbin/peekaboo-update" "uninstall removes updater when no updates recorded"
assert_no_file "$root1/etc/systemd/system/peekaboo-ctl.socket" "uninstall removes helper socket unit"
assert_no_file "$root1/etc/systemd/system/peekaboo-ctl@.service" "uninstall removes helper service unit"
assert_no_file "$root1/etc/systemd/system/peekaboo-release@.service" "uninstall removes release unit"
assert_no_file "$root1/etc/systemd/system/peekaboo-release-tick@.timer" "uninstall removes release timer"
assert_no_file "$root1/etc/systemd/system/peekaboo-release-shutdown@.service" "uninstall removes release shutdown unit"
assert_no_file "$root1/etc/systemd/system/peekaboo-update.service" "uninstall removes updater service"
assert_no_file "$root1/etc/systemd/system/peekaboo-update.timer" "uninstall removes updater timer"
assert_no_file "$root1/usr/local/sbin/peekaboo-backup-hook" "uninstall removes backup hook script"
assert_no_file "$root1/etc/systemd/system/peekaboo-backup-hook.service" "uninstall removes backup hook service"
assert_no_file "$root1/etc/systemd/system/peekaboo-backup-hook.timer" "uninstall removes backup hook timer"
assert_no_file "$root1/var/lib/peekaboo-backup-hook" "uninstall removes backup hook state dir"
assert_no_file "$root1/var/lib/peekaboo-update/backup-hook.json" "uninstall removes backup hook status file"
assert_file "$root1/etc/peekaboo-backup-hook.conf" "uninstall keeps backup hook config without --purge-config"
assert_log "systemctl disable --now peekaboo-backup-hook.timer" "uninstall disables backup hook timer"
assert_log "systemctl stop peekaboo-backup-hook.service" "uninstall stops backup hook service"
assert_no_file "$root1/etc/systemd/system/peekaboo-ctl@.service.d/10-docker-host.conf" "uninstall removes helper drop-in"
assert_no_file "$root1/usr/lib/tmpfiles.d/peekaboo-docker-host.conf" "uninstall removes tmpfiles entry"
assert_no_file "$root1/etc/tmpfiles.d/peekaboo-games.conf" "uninstall removes game tmpfiles"
assert_no_file "$root1/usr/local/lib/peekaboo" "uninstall removes installed deploy assets"
assert_no_file "$root1/usr/local/lib/peekaboo/deploy/lib/common.sh" "uninstall removes shared adapter refresh lib"
assert_no_file "$root1/run/peekaboo-ctl" "uninstall removes helper run dir"
assert_no_file "$root1/etc/systemd/system/timers.target.wants/peekaboo-release-tick@my-game.prod-1.timer" \
  "uninstall disables/removes release tick timer link"
assert_no_file "$root1/etc/systemd/system/multi-user.target.wants/peekaboo-release-shutdown@my-game.prod-1.service" \
  "uninstall disables/removes release shutdown unit link"
assert_file "$root1/etc/peekaboo/adapters.d/my-game.toml" "uninstall keeps adapter config"
assert_file "$root1/etc/peekaboo/releases.d/my-game.prod-1.toml" "uninstall keeps release config"
assert_file "$root1/var/lib/peekaboo-releases/my-game.prod-1/state.json" "uninstall keeps game releases"
assert_file "$root1/etc/peekaboo-update.conf" "uninstall keeps updater config"
if [ -f "$STUB_NETDIR/sharednet" ]; then ok "uninstall keeps shared network"; else bad "uninstall keeps shared network"; fi
assert_dir "$root1/run/my-game" "uninstall leaves game run folder"
assert_log "systemctl disable --now peekaboo-ctl.socket" "uninstall disables helper socket"
assert_log "systemctl disable --now peekaboo-release-tick@my-game.prod-1.timer" "uninstall disables release timer"
assert_log "systemctl disable --now peekaboo-release-shutdown@my-game.prod-1.service" "uninstall disables release shutdown unit"

# Recorded update state keeps updater and state unless --purge-update-state.
root4="$WORKROOT/root4"
mkdir -p "$root4"
expect_rc 0 "install root4 for updater-state test" \
  run_installer --root "$root4" --binary "$WORKROOT/fake-ctl-0.2.0" --yes
mkdir -p "$root4/var/lib/peekaboo-update" "$root4/var/lib/peekaboo-releases/a.b"
printf 'LAST_WRITTEN=sha256:abc\n' >"$root4/var/lib/peekaboo-update/state"
printf '{"schema":1}\n' >"$root4/var/lib/peekaboo-update/backup-hook.json"
printf '{}\n' >"$root4/var/lib/peekaboo-releases/a.b/state.json"
printf 'x = 1\n' >"$root4/etc/peekaboo/releases.d/a.b.toml"
expect_rc 0 "unattended uninstall with recorded update state exits 0" \
  run_installer --uninstall --root "$root4" --yes
assert_file "$root4/usr/local/sbin/peekaboo-update" "recorded state keeps updater script"
assert_file "$root4/etc/systemd/system/peekaboo-update.timer" "recorded state keeps updater timer"
assert_file "$root4/var/lib/peekaboo-update/state" "recorded state keeps update state"
assert_file "$root4/var/lib/peekaboo-update/backup-hook.json" "recorded state keeps backup hook status file"
assert_no_file "$root4/usr/local/bin/peekaboo-ctl" "recorded state still removes peekaboo-ctl"
assert_no_file "$root4/usr/local/sbin/peekaboo-backup-hook" "recorded state still removes backup hook script"
assert_contains "$WORKROOT/out" "kept peekaboo-update" "uninstall says updater kept"
expect_rc 0 "uninstall with --purge-update-state exits 0" \
  run_installer --uninstall --root "$root4" --yes --purge-update-state
assert_no_file "$root4/usr/local/sbin/peekaboo-update" "--purge-update-state removes updater script"
assert_no_file "$root4/etc/systemd/system/peekaboo-update.timer" "--purge-update-state removes updater timer"
assert_no_file "$root4/var/lib/peekaboo-update" "--purge-update-state removes state dir"
assert_no_file "$root4/var/lib/peekaboo-update/backup-hook.json" "--purge-update-state removes backup hook status file"
assert_file "$root4/etc/peekaboo/releases.d/a.b.toml" "uninstall without --purge-releases keeps release config"

: >"$STUB_LOG"
expect_rc 0 "uninstall --purge-releases --remove-network exits 0" \
  run_installer --uninstall --root "$root4" --yes --purge-releases --remove-network --network peekaboo
assert_no_file "$root4/var/lib/peekaboo-releases" "--purge-releases removes release state"
assert_no_file "$root4/etc/peekaboo/releases.d" "--purge-releases removes release configs"
assert_dir "$root4/etc/peekaboo/adapters.d" "--purge-releases keeps adapter configs"
if [ ! -f "$STUB_NETDIR/peekaboo" ]; then ok "--remove-network removes network"; else bad "--remove-network removes network"; fi
assert_log "docker network rm peekaboo" "network removal logged"

expect_rc 0 "uninstall --purge-config exits 0" \
  run_installer --uninstall --root "$root4" --yes --purge-config
assert_no_file "$root4/etc/peekaboo/adapters.d" "--purge-config removes adapters dir"
assert_no_file "$root4/etc/peekaboo-update.conf" "--purge-config removes updater config"
assert_no_file "$root4/etc/peekaboo-backup-hook.conf" "--purge-config removes backup hook config"

# ---------------------------------------------------------------------------
# 6. update-host-tools: good update, unchanged files, dry-run, bad checksum,
#    missing updater.
# ---------------------------------------------------------------------------
make_release 0.2.0 "peekaboo-ctl-0.2.0" 1 "release 0.2.0"
make_release 0.3.0 "peekaboo-ctl-0.3.0" 1 "release 0.3.0"

root_update="$WORKROOT/root-update"
mkdir -p "$root_update"
: >"$STUB_LOG"
EXTRA_ENV=(PEEKABOO_RELEASE_BASE_URL="https://releases.test/v0.2.0")
expect_rc 0 "install-docker-host --from-release 0.2.0 exits 0" \
  run_installer --root "$root_update" --from-release 0.2.0 --yes \
  --game-user 12345 --helper-user 4242 --network peekaboo --project-dir /srv/project
EXTRA_ENV=()
assert_eq "$("$root_update/usr/local/bin/peekaboo-ctl")" "peekaboo-ctl-0.2.0" \
  "--from-release uses downloaded peekaboo-ctl"
assert_contains "$root_update/etc/systemd/system/peekaboo-release@.service" \
  "# release 0.2.0" "--from-release installs release unit from tarball"
assert_file "$root_update/etc/systemd/system/peekaboo-release-shutdown@.service" \
  "--from-release installs release shutdown unit from tarball"
assert_file "$root_update/usr/local/sbin/peekaboo-update" "--from-release installs updater"
assert_file "$root_update/usr/local/lib/peekaboo/deploy/update-host-tools.sh" \
  "--from-release installs update script"
assert_eq "$(readlink "$root_update/usr/local/sbin/peekaboo-update-host-tools")" \
  "/usr/local/lib/peekaboo/deploy/update-host-tools.sh" "update wrapper symlink installed"
assert_eq "$(readlink "$root_update/usr/local/sbin/peekaboo-install-docker-host")" \
  "/usr/local/lib/peekaboo/deploy/install-docker-host.sh" "installer wrapper symlink installed"
assert_file "$root_update/usr/local/lib/peekaboo/deploy/lib/common.sh" "shared lib installed from tarball"
assert_file "$root_update/usr/local/lib/peekaboo/docker-compose.shared-network.yml" \
  "compose shared-network override installed from tarball"
assert_file "$root_update/usr/local/lib/peekaboo/docker-compose.helper.yml" \
  "helper compose override installed from tarball"
assert_file "$root_update/etc/systemd/system/peekaboo-ctl@.service.d/10-docker-host.conf" \
  "--from-release keeps helper drop-in"
assert_contains "$root_update/etc/systemd/system/peekaboo-ctl@.service" \
  "--allow-uid 4242" "--from-release renders helper uid in base unit"
assert_contains "$root_update/etc/systemd/system/peekaboo-ctl@.service.d/10-docker-host.conf" \
  "--allow-uid 4242" "--from-release helper drop-in uses helper uid"
assert_contains "$root_update/etc/peekaboo-update.conf" "/srv/project" "config written before release update"

# Add config/release data that updates must preserve.
mkdir -p "$root_update/var/lib/peekaboo-releases/my-game.prod-1" "$root_update/etc/peekaboo/adapters.d"
printf '{"held":true}\n' >"$root_update/var/lib/peekaboo-releases/my-game.prod-1/state.json"
printf 'keep-me\n' >"$root_update/etc/peekaboo/releases.d/my-game.prod-1.toml"
printf 'adapter = 1\n' >"$root_update/etc/peekaboo/adapters.d/my-game.toml"
printf '# custom update config\n/srv/keep\n' >"$root_update/etc/peekaboo-update.conf"
config_before="$(cat "$root_update/etc/peekaboo-update.conf")"
release_before="$(cat "$root_update/var/lib/peekaboo-releases/my-game.prod-1/state.json")"
adapter_before="$(cat "$root_update/etc/peekaboo/adapters.d/my-game.toml")"

: >"$STUB_LOG"
EXTRA_ENV=(PEEKABOO_RELEASE_BASE_URL="https://releases.test/v0.3.0")
expect_rc 0 "update-host-tools 0.3.0 exits 0" \
  run_update --root "$root_update" 0.3.0
EXTRA_ENV=()
assert_eq "$("$root_update/usr/local/bin/peekaboo-ctl")" "peekaboo-ctl-0.3.0" \
  "update replaces peekaboo-ctl"
assert_contains "$root_update/etc/systemd/system/peekaboo-release@.service" \
  "# release 0.3.0" "update replaces changed release unit"
assert_contains "$root_update/etc/systemd/system/peekaboo-release-shutdown@.service" \
  "# release 0.3.0" "update replaces changed release shutdown unit"
assert_contains "$root_update/usr/local/sbin/peekaboo-update" \
  "# release 0.3.0" "update replaces changed updater script"
assert_eq "$(cat "$root_update/etc/peekaboo-update.conf")" "$config_before" \
  "update keeps existing updater config"
assert_eq "$(cat "$root_update/var/lib/peekaboo-releases/my-game.prod-1/state.json")" "$release_before" \
  "update keeps game release state"
assert_eq "$(cat "$root_update/etc/peekaboo/adapters.d/my-game.toml")" "$adapter_before" \
  "update keeps adapter config"
assert_contains "$root_update/etc/systemd/system/peekaboo-ctl@.service" \
  "--allow-uid 4242" "update keeps rendered helper uid in base unit"
assert_not_contains "$root_update/etc/systemd/system/peekaboo-ctl@.service" \
  "@PEEKABOO_UID@" "update keeps base unit free of uid placeholder"
assert_contains "$root_update/etc/systemd/system/peekaboo-ctl@.service.d/10-docker-host.conf" \
  "--allow-uid 4242" "update keeps helper drop-in uid"
assert_log "systemctl daemon-reload" "update reloads systemd when units changed"
assert_log "systemctl try-restart peekaboo-ctl@main.service" "update restarts helper when binary changed"
assert_no_log "peekaboo-update.service" "update never restarts updater service"
assert_no_log "peekaboo-release@" "update never restarts release units"
assert_contains "$WORKROOT/out" "peekaboo-ctl@main.service" "update says helper may restart"

# Re-run with an identical release changes nothing.
bin_stat="$(stat -c '%i:%Y:%s' "$root_update/usr/local/bin/peekaboo-ctl")"
unit_stat="$(stat -c '%i:%Y:%s' "$root_update/etc/systemd/system/peekaboo-release@.service")"
: >"$STUB_LOG"
EXTRA_ENV=(PEEKABOO_RELEASE_BASE_URL="https://releases.test/v0.3.0")
expect_rc 0 "repeat update-host-tools 0.3.0 exits 0" \
  run_update --root "$root_update" 0.3.0
EXTRA_ENV=()
assert_eq "$(stat -c '%i:%Y:%s' "$root_update/usr/local/bin/peekaboo-ctl")" "$bin_stat" \
  "unchanged binary is not rewritten"
assert_eq "$(stat -c '%i:%Y:%s' "$root_update/etc/systemd/system/peekaboo-release@.service")" "$unit_stat" \
  "unchanged unit is not rewritten"
assert_no_log "systemctl" "unchanged update calls no systemctl"

# Release that changes only the backup hook service triggers daemon-reload and
# never enables or restarts the backup hook timer/service.
make_release 0.3.2 "peekaboo-ctl-0.3.0" 1 "release 0.3.0" "backup hook 0.3.2"
: >"$STUB_LOG"
EXTRA_ENV=(PEEKABOO_RELEASE_BASE_URL="https://releases.test/v0.3.2")
expect_rc 0 "update-host-tools backup hook unit change exits 0" \
  run_update --root "$root_update" 0.3.2
EXTRA_ENV=()
assert_contains "$root_update/etc/systemd/system/peekaboo-backup-hook.service" \
  "# backup hook 0.3.2" "update replaces changed backup hook unit"
assert_eq "$(stat -c '%i:%Y:%s' "$root_update/usr/local/bin/peekaboo-ctl")" "$bin_stat" \
  "unchanged binary stays untouched on backup hook update"
assert_log "systemctl daemon-reload" "backup hook unit change triggers daemon-reload"
assert_no_log "systemctl enable" "backup hook update never enables the timer"
assert_no_log "systemctl start" "backup hook update never starts the service"
assert_no_log "systemctl restart" "backup hook update never restarts the service"
assert_no_log "try-restart" "backup hook unit-only update does not restart the helper"
assert_no_log "peekaboo-backup-hook.timer" "backup hook update never touches the timer"

# Dry-run verifies and prints but writes nothing.
make_release 0.3.1 "peekaboo-ctl-0.3.1" 1 "release 0.3.1"
: >"$STUB_LOG"
EXTRA_ENV=(PEEKABOO_RELEASE_BASE_URL="https://releases.test/v0.3.1")
expect_rc 0 "update-host-tools --dry-run exits 0" \
  run_update --dry-run --root "$root_update" 0.3.1
EXTRA_ENV=()
assert_eq "$("$root_update/usr/local/bin/peekaboo-ctl")" "peekaboo-ctl-0.3.0" \
  "dry-run does not replace binary"
assert_contains "$WORKROOT/out" "[dry-run] install" "dry-run prints planned change"
assert_no_log "systemctl" "dry-run calls no systemctl"

# Bad checksum fails and changes nothing.
make_release 0.4.0 "peekaboo-ctl-0.4.0" 1 "release 0.4.0"
printf 'x' >>"$STUB_RELEASES/peekaboo-0.4.0-linux-${ARCH}.tar.gz"
: >"$STUB_LOG"
bin_before="$(cat "$root_update/usr/local/bin/peekaboo-ctl")"
config_before="$(cat "$root_update/etc/peekaboo-update.conf")"
EXTRA_ENV=(PEEKABOO_RELEASE_BASE_URL="https://releases.test/v0.4.0")
expect_rc 1 "update-host-tools rejects bad checksum with exit 1" \
  run_update --root "$root_update" 0.4.0
EXTRA_ENV=()
assert_eq "$(cat "$root_update/usr/local/bin/peekaboo-ctl")" "$bin_before" \
  "bad checksum leaves binary unchanged"
assert_eq "$(cat "$root_update/etc/peekaboo-update.conf")" "$config_before" \
  "bad checksum leaves updater config unchanged"
assert_contains "$WORKROOT/out" "sha256 mismatch" "bad checksum reports mismatch"
assert_no_log "systemctl" "bad checksum calls no systemctl"

# A checksummed archive containing a symlink is rejected before extraction.
make_release 0.4.1 "peekaboo-ctl-0.4.1" 1 "release 0.4.1"
mkdir -p "$WORKROOT/bad-tar"
tar -xzf "$STUB_RELEASES/peekaboo-0.4.1-linux-${ARCH}.tar.gz" -C "$WORKROOT/bad-tar"
ln -s /etc/passwd "$WORKROOT/bad-tar/peekaboo-0.4.1-linux-${ARCH}/evillink"
tar -czf "$STUB_RELEASES/peekaboo-0.4.1-linux-${ARCH}.tar.gz" -C "$WORKROOT/bad-tar" \
  "peekaboo-0.4.1-linux-${ARCH}"
(cd "$STUB_RELEASES" && sha256sum peekaboo-*-linux-"${ARCH}".tar.gz >SHA256SUMS)
: >"$STUB_LOG"
bin_before="$(cat "$root_update/usr/local/bin/peekaboo-ctl")"
EXTRA_ENV=(PEEKABOO_RELEASE_BASE_URL="https://releases.test/v0.4.1")
expect_rc 1 "update-host-tools rejects archive with links" \
  run_update --root "$root_update" 0.4.1
EXTRA_ENV=()
assert_contains "$WORKROOT/out" "links or special files" "link rejection is reported"
assert_eq "$(cat "$root_update/usr/local/bin/peekaboo-ctl")" "$bin_before" \
  "unsafe archive leaves binary unchanged"
assert_no_log "systemctl" "unsafe archive calls no systemctl"

# Missing updater on the host: update skips updater files and keeps config.
root_missing="$WORKROOT/root-missing"
mkdir -p "$root_missing"
expect_rc 0 "install host without updater exits 0" \
  run_installer --root "$root_missing" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --no-updater --yes
# Simulate a host that predates the backup hook.
rm -f "$root_missing/usr/local/sbin/peekaboo-backup-hook" \
  "$root_missing/etc/systemd/system/peekaboo-backup-hook.service" \
  "$root_missing/etc/systemd/system/peekaboo-backup-hook.timer"
printf '# keep this config\n/srv/manual\n' >"$root_missing/etc/peekaboo-update.conf"
: >"$STUB_LOG"
EXTRA_ENV=(PEEKABOO_RELEASE_BASE_URL="https://releases.test/v0.3.0")
expect_rc 0 "update-host-tools on host without updater exits 0" \
  run_update --root "$root_missing" 0.3.0
EXTRA_ENV=()
assert_eq "$("$root_missing/usr/local/bin/peekaboo-ctl")" "peekaboo-ctl-0.3.0" \
  "host without updater still updates peekaboo-ctl"
assert_no_file "$root_missing/usr/local/sbin/peekaboo-update" "update does not install missing updater"
assert_no_file "$root_missing/etc/systemd/system/peekaboo-update.service" \
  "update does not install missing updater service"
assert_no_file "$root_missing/etc/systemd/system/peekaboo-update.timer" \
  "update does not install missing updater timer"
assert_eq "$(cat "$root_missing/etc/peekaboo-update.conf")" $'# keep this config\n/srv/manual' \
  "update keeps existing updater config on host without updater"
assert_contains "$WORKROOT/out" "peekaboo-update is not installed" "update says updater missing"
assert_no_file "$root_missing/usr/local/sbin/peekaboo-backup-hook" \
  "update does not install missing backup hook script"
assert_no_file "$root_missing/etc/systemd/system/peekaboo-backup-hook.service" \
  "update does not install missing backup hook service"
assert_no_file "$root_missing/etc/systemd/system/peekaboo-backup-hook.timer" \
  "update does not install missing backup hook timer"
assert_contains "$WORKROOT/out" "peekaboo-backup-hook is not installed" \
  "update says backup hook missing"

# Release archive without updater files leaves the existing updater alone.
make_release 0.5.0 "peekaboo-ctl-0.5.0" 0 "release 0.5.0"
: >"$STUB_LOG"
updater_before="$(cat "$root_update/usr/local/sbin/peekaboo-update")"
EXTRA_ENV=(PEEKABOO_RELEASE_BASE_URL="https://releases.test/v0.5.0")
expect_rc 0 "update-host-tools with release lacking updater exits 0" \
  run_update --root "$root_update" 0.5.0
EXTRA_ENV=()
assert_eq "$("$root_update/usr/local/bin/peekaboo-ctl")" "peekaboo-ctl-0.5.0" \
  "release without updater still updates probe binary"
assert_eq "$(cat "$root_update/usr/local/sbin/peekaboo-update")" "$updater_before" \
  "release without updater keeps installed updater"
assert_eq "$(cat "$root_update/etc/peekaboo-update.conf")" "$config_before" \
  "release without updater keeps updater config"
assert_contains "$WORKROOT/out" "no updater files" "release without updater warns"

# Release archive with the updater but without backup hook files leaves the
# installed backup hook alone.
make_release 0.5.1 "peekaboo-ctl-0.5.1" 1 "release 0.5.1" "" 0
: >"$STUB_LOG"
hook_bin_before="$(cat "$root_update/usr/local/sbin/peekaboo-backup-hook")"
hook_service_before="$(cat "$root_update/etc/systemd/system/peekaboo-backup-hook.service")"
hook_timer_before="$(cat "$root_update/etc/systemd/system/peekaboo-backup-hook.timer")"
EXTRA_ENV=(PEEKABOO_RELEASE_BASE_URL="https://releases.test/v0.5.1")
expect_rc 0 "update-host-tools with release lacking backup hook exits 0" \
  run_update --root "$root_update" 0.5.1
EXTRA_ENV=()
assert_eq "$(cat "$root_update/usr/local/sbin/peekaboo-backup-hook")" "$hook_bin_before" \
  "release without backup hook keeps installed backup hook script"
assert_eq "$(cat "$root_update/etc/systemd/system/peekaboo-backup-hook.service")" "$hook_service_before" \
  "release without backup hook keeps installed backup hook service"
assert_eq "$(cat "$root_update/etc/systemd/system/peekaboo-backup-hook.timer")" "$hook_timer_before" \
  "release without backup hook keeps installed backup hook timer"
assert_contains "$WORKROOT/out" "no backup hook files" "release without backup hook warns"
assert_contains "$root_update/usr/local/sbin/peekaboo-update" "# release 0.5.1" \
  "release without backup hook still updates the updater"
assert_no_log "peekaboo-backup-hook.timer" "missing backup hook release never enables the timer"

# ---------------------------------------------------------------------------
# 9. Host check (--check) and install-time warnings.
# ---------------------------------------------------------------------------
check_gid="$(id -g)"
if [ "$check_gid" = "10002" ]; then check_game_gid=10003; else check_game_gid=10002; fi
root_check="$WORKROOT/root-check"
mkdir -p "$root_check"
expect_rc 0 "install fixture for host check exits 0" \
  run_installer --root "$root_check" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --helper-user "$check_gid" --game-user "$check_game_gid" --yes
assert_contains "$root_check/etc/group" "peekaboo-helper:x:${check_gid}:" \
  "host check fixture has helper group"
check_socket="$root_check/run/peekaboo-ctl/control.sock"
: >"$check_socket"
chmod 660 "$check_socket"
assert_eq "$(stat -c '%a %g' "$check_socket")" "660 ${check_gid}" "host check fixture socket mode and group"

expect_rc 0 "host check passes on a healthy fixture" \
  run_installer --root "$root_check" --helper-user "$check_gid" \
  --game-user "$check_game_gid" --check
assert_contains "$WORKROOT/out" "host check passed" "host check reports success"

next_gid=$((check_gid + 1))
expect_rc 1 "host check fails without the helper group" \
  run_installer --root "$root_check" --helper-user "$next_gid" \
  --game-user "$check_game_gid" --check
assert_contains "$WORKROOT/out" "no group with gid ${next_gid}" \
  "host check error names the missing helper group"

rm -f "$check_socket"
expect_rc 1 "host check fails when the helper socket is missing" \
  run_installer --root "$root_check" --helper-user "$check_gid" \
  --game-user "$check_game_gid" --check
assert_contains "$WORKROOT/out" "helper socket" "host check error names the helper socket"
assert_contains "$WORKROOT/out" "is missing" "host check error says the helper socket is missing"
: >"$check_socket"
chmod 644 "$check_socket"
expect_rc 1 "host check fails on wrong socket mode" \
  run_installer --root "$root_check" --helper-user "$check_gid" \
  --game-user "$check_game_gid" --check
assert_contains "$WORKROOT/out" "mode is 644, not 660" "host check error shows wrong socket mode"
chmod 660 "$check_socket"

printf 'othergrp:x:%s:\n' "$next_gid" >>"$root_check/etc/group"
expect_rc 1 "host check fails on wrong socket group" \
  run_installer --root "$root_check" --helper-user "$next_gid" \
  --game-user "$check_game_gid" --check
assert_contains "$WORKROOT/out" "group is ${check_gid}, not ${next_gid}" \
  "host check error shows wrong socket group"
assert_not_contains "$WORKROOT/out" "no group with gid ${next_gid}" \
  "host check accepts a group with the requested helper gid"

release_cfg="$root_check/etc/peekaboo/releases.d/my-game.prod-1.toml"
printf 'game_id = "my-game"\nserver_id = "prod-1"\n' >"$release_cfg"
expect_rc 0 "host check warns but passes without enabled release units" \
  run_installer --root "$root_check" --helper-user "$check_gid" \
  --game-user "$check_game_gid" --check
assert_contains "$WORKROOT/out" "release timer is not enabled for my-game.prod-1" \
  "host check warns release timer not enabled"
assert_contains "$WORKROOT/out" "shutdown unit is not enabled for my-game.prod-1" \
  "host check warns shutdown unit not enabled"
assert_contains "$WORKROOT/out" "host check passed" "host check passes with warnings"

mkdir -p "$root_check/etc/systemd/system/timers.target.wants" \
  "$root_check/etc/systemd/system/multi-user.target.wants"
ln -s /etc/systemd/system/peekaboo-release-tick@.timer \
  "$root_check/etc/systemd/system/timers.target.wants/peekaboo-release-tick@my-game.prod-1.timer"
ln -s /etc/systemd/system/peekaboo-release-shutdown@.service \
  "$root_check/etc/systemd/system/multi-user.target.wants/peekaboo-release-shutdown@my-game.prod-1.service"
expect_rc 0 "host check passes with enabled release units" \
  run_installer --root "$root_check" --helper-user "$check_gid" \
  --game-user "$check_game_gid" --check
assert_not_contains "$WORKROOT/out" "release timer is not enabled" \
  "host check accepts enabled release timer"
assert_not_contains "$WORKROOT/out" "shutdown unit is not enabled" \
  "host check accepts enabled shutdown unit"

printf 'game_id = "my-game"\nserver_id = "staging-1"\n' \
  >"$root_check/etc/peekaboo/releases.d/my-game.staging-1.toml"
mv "$root_check/etc/systemd/system/peekaboo-release-tick@.timer" "$WORKROOT/check-timer.bak"
mv "$root_check/etc/systemd/system/peekaboo-release-shutdown@.service" "$WORKROOT/check-shutdown.bak"
expect_rc 0 "host check warns but passes when release units are missing" \
  run_installer --root "$root_check" --helper-user "$check_gid" \
  --game-user "$check_game_gid" --check
assert_contains "$WORKROOT/out" "release timer unit /etc/systemd/system/peekaboo-release-tick@.timer is missing" \
  "host check warns missing release timer unit"
assert_contains "$WORKROOT/out" "shutdown unit /etc/systemd/system/peekaboo-release-shutdown@.service is missing" \
  "host check warns missing shutdown unit"
assert_eq "$(grep -c 'host check: release timer unit' "$WORKROOT/out" || true)" "1" \
  "host check reports a missing timer unit once for multiple release configs"
assert_eq "$(grep -c 'host check: shutdown unit /etc/systemd/system' "$WORKROOT/out" || true)" "1" \
  "host check reports a missing shutdown unit once for multiple release configs"
rm -f "$root_check/etc/peekaboo/releases.d/my-game.staging-1.toml"
mv "$WORKROOT/check-timer.bak" "$root_check/etc/systemd/system/peekaboo-release-tick@.timer"
mv "$WORKROOT/check-shutdown.bak" "$root_check/etc/systemd/system/peekaboo-release-shutdown@.service"

printf 'EGRESS_BLOCK=1\n' >>"$root_check/var/lib/peekaboo-update/installer-state"
expect_rc 0 "host check warns but passes when the recorded egress slice is missing" \
  run_installer --root "$root_check" --helper-user "$check_gid" \
  --game-user "$check_game_gid" --check
assert_contains "$WORKROOT/out" "egress blocking is recorded but /etc/systemd/system/peekaboo-egress.slice is missing" \
  "host check warns missing egress slice"
: >"$root_check/etc/systemd/system/peekaboo-egress.slice"
expect_rc 0 "host check passes when the egress slice exists" \
  run_installer --root "$root_check" --helper-user "$check_gid" \
  --game-user "$check_game_gid" --check
assert_not_contains "$WORKROOT/out" "egress blocking is recorded" \
  "host check accepts present egress slice"

echo
echo "install-docker-host tests: ${pass_count} passed, ${fail_count} failed"
[ "$fail_count" -eq 0 ]
