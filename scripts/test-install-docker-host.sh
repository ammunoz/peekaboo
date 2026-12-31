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
  info) exit 0 ;;
  network)
    op="${2:-}"
    name="${3:-}"
    case "$op" in
      inspect) [ -f "${STUB_NETDIR:?}/${name}" ] ;;
      create) touch "${STUB_NETDIR:?}/${name}" ;;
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
assert_file "$root1/etc/systemd/system/peekaboo-ctl.socket.d/10-docker-host.conf" "socket drop-in installed"
assert_file "$root1/etc/systemd/system/peekaboo-ctl@.service.d/10-docker-host.conf" "helper drop-in installed"
assert_file "$root1/etc/systemd/system/peekaboo-ctl@.service.d/10-readwrite-paths.conf" "readwrite drop-in installed"
assert_file "$root1/usr/lib/tmpfiles.d/peekaboo-docker-host.conf" "tmpfiles entry installed"
assert_file "$root1/etc/tmpfiles.d/peekaboo-games.conf" "game tmpfiles entry installed"
assert_file "$root1/etc/peekaboo-update.conf" "updater config created"
assert_dir "$root1/var/lib/peekaboo-update" "helper override mount folder exists (with updater)"
assert_file "$root1/usr/local/lib/peekaboo/docker-compose.shared-network.yml" "shared-network compose file installed"
assert_file "$root1/usr/local/lib/peekaboo/docker-compose.helper.yml" "helper compose override installed"
assert_dir "$root1/etc/peekaboo/adapters.d" "adapters directory exists"
assert_dir "$root1/etc/peekaboo/releases.d" "releases directory exists"
assert_dir "$root1/var/lib/peekaboo-releases" "release state directory exists"
assert_dir "$root1/run/peekaboo-ctl" "helper run directory exists"
assert_dir "$root1/run/my-game" "game run directory exists"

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
expect_rc 0 "re-run with different project dir exits 0" \
  run_installer --root "$root1" --binary "$WORKROOT/fake-ctl-0.2.0" \
  --game-user 54321 --helper-user 34567 --network sharednet --project-dir /srv/other --yes
assert_contains "$root1/etc/systemd/system/peekaboo-ctl.socket.d/10-docker-host.conf" \
  "SocketGroup=34567" "re-run updates socket group drop-in"
assert_contains "$root1/etc/systemd/system/peekaboo-ctl@.service" \
  "--allow-uid 34567" "re-run updates rendered base unit"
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
  --network sharednet --project-dir /srv/my-project --yes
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
# 5. Uninstall and purge flags.
# ---------------------------------------------------------------------------
mkdir -p "$root1/var/lib/peekaboo-releases/my-game.prod-1"
printf '{}\n' >"$root1/var/lib/peekaboo-releases/my-game.prod-1/state.json"
printf 'game_id = "my-game"\n' >"$root1/etc/peekaboo/releases.d/my-game.prod-1.toml"
mkdir -p "$root1/etc/systemd/system/timers.target.wants"
ln -s /etc/systemd/system/peekaboo-release-tick@.timer \
  "$root1/etc/systemd/system/timers.target.wants/peekaboo-release-tick@my-game.prod-1.timer"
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
assert_no_file "$root1/run/peekaboo-ctl" "uninstall removes helper run dir"
assert_no_file "$root1/etc/systemd/system/timers.target.wants/peekaboo-release-tick@my-game.prod-1.timer" \
  "uninstall disables/removes release tick timer link"
assert_file "$root1/etc/peekaboo/adapters.d/my-game.toml" "uninstall keeps adapter config"
assert_file "$root1/etc/peekaboo/releases.d/my-game.prod-1.toml" "uninstall keeps release config"
assert_file "$root1/var/lib/peekaboo-releases/my-game.prod-1/state.json" "uninstall keeps game releases"
assert_file "$root1/etc/peekaboo-update.conf" "uninstall keeps updater config"
if [ -f "$STUB_NETDIR/sharednet" ]; then ok "uninstall keeps shared network"; else bad "uninstall keeps shared network"; fi
assert_dir "$root1/run/my-game" "uninstall leaves game run folder"
assert_log "systemctl disable --now peekaboo-ctl.socket" "uninstall disables helper socket"
assert_log "systemctl disable --now peekaboo-release-tick@my-game.prod-1.timer" "uninstall disables release timer"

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

echo
echo "install-docker-host tests: ${pass_count} passed, ${fail_count} failed"
[ "$fail_count" -eq 0 ]
