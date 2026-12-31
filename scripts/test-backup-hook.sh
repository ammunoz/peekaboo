#!/usr/bin/env bash
# Test deploy/docker/peekaboo-backup-hook without root, Docker or systemd.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$ROOT/deploy/docker/peekaboo-backup-hook"
WORKROOT="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-backup-hook-test.XXXXXX")"
trap 'rm -rf -- "$WORKROOT"' EXIT
chmod 0755 "$WORKROOT"

PASS=0
FAIL=0
ok() {
  PASS=$((PASS + 1))
  printf 'PASS: %s\n' "$1"
}
bad() {
  FAIL=$((FAIL + 1))
  printf 'FAIL: %s\n' "$1"
}
assert_eq() {
  local desc="$1" want="$2" got="$3"
  if [ "$want" = "$got" ]; then ok "$desc"; else bad "$desc (want '$want', got '$got')"; fi
}
assert_contains() {
  local desc="$1" text="$2" file="$3"
  if [ -f "$file" ] && grep -qF -- "$text" "$file"; then ok "$desc"; else bad "$desc (missing '$text' in $file)"; fi
}
assert_not_contains() {
  local desc="$1" text="$2" file="$3"
  if [ -f "$file" ] && grep -qF -- "$text" "$file"; then bad "$desc (unexpected '$text' in $file)"; else ok "$desc"; fi
}
assert_out_has() {
  local desc="$1" text="$2"
  case "$OUT" in
    *"$text"*) ok "$desc" ;;
    *) bad "$desc (missing '$text' in output: $OUT)" ;;
  esac
}
assert_file() {
  local desc="$1" file="$2"
  if [ -f "$file" ]; then ok "$desc"; else bad "$desc (missing $file)"; fi
}
assert_no_file() {
  local desc="$1" file="$2"
  if [ -e "$file" ] || [ -L "$file" ]; then bad "$desc ($file exists)"; else ok "$desc"; fi
}
assert_mode() {
  local desc="$1" want="$2" file="$3"
  local got
  got="$(stat -c '%a' "$file" 2>/dev/null || true)"
  assert_eq "$desc" "$want" "$got"
}

# Stub docker: compose exec -T backup <cmd...> against a fake container root.
cat >"$WORKROOT/stub-docker" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
: "${STUB_DIR:?}" "${FAKE_ROOT:?}"
printf 'docker %s\n' "$*" >>"$STUB_DIR/calls.log"
if [ "${1:-}" != "compose" ] || [ "${2:-}" != "exec" ]; then
  echo "unexpected docker args: $*" >&2
  exit 90
fi
shift 2
if [ "${1:-}" != "-T" ] || [ "${2:-}" != "backup" ]; then
  echo "unexpected compose exec args: $*" >&2
  exit 91
fi
shift 2
cmd="${1:-}"
shift
map_path() {
  case "$1" in
    /*) printf '%s%s' "$FAKE_ROOT" "$1" ;;
    *) printf '%s' "$1" ;;
  esac
}
case "$cmd" in
  find)
    if [ -f "$STUB_DIR/fail_find" ]; then exit 1; fi
    dir="${1:-}"
    shift
    realdir="$(map_path "$dir")"
    {
      find "$realdir" "$@" || exit $?
      if [ -f "$STUB_DIR/inject_name" ]; then
        inject="$(cat "$STUB_DIR/inject_name")"
        printf '%s\0' "$dir/$inject"
      fi
    } | while IFS= read -r -d '' p; do
      printf '%s\0' "${p#"$FAKE_ROOT"}"
    done
    exit $?
    ;;
  stat)
    if [ -f "$STUB_DIR/fail_stat" ]; then exit 1; fi
    if [ "${1:-}" != "-c" ]; then
      echo "unexpected stat args: $*" >&2
      exit 92
    fi
    case "${2:-}" in
      %s) exec stat -c %s "$(map_path "${3:-}")" ;;
      %F) exec stat -c %F "$(map_path "${3:-}")" ;;
      *)
        echo "unexpected stat format: ${2:-}" >&2
        exit 92
        ;;
    esac
    ;;
  cat)
    if [ -f "$STUB_DIR/fail_cat" ]; then exit 1; fi
    p="$(map_path "${1:-}")"
    if [ -f "$STUB_DIR/truncate" ] && [[ "$p" == *.db.zst ]] && [[ "$p" != *.sha256 ]]; then
      rm -f "$STUB_DIR/truncate"
      sz="$(stat -c %s "$p")" || exit 1
      head -c $((sz / 2)) "$p"
      exit 0
    fi
    if [ -f "$STUB_DIR/grow" ] && [[ "$p" == *.db.zst ]] && [[ "$p" != *.sha256 ]]; then
      cat "$p" || exit $?
      i=0
      while [ "$i" -lt 1000 ]; do
        head -c 4096 /dev/zero || exit $?
        sleep 0.05
        i=$((i + 1))
      done
      exit 0
    fi
    exec cat "$p"
    ;;
  *)
    echo "unexpected container command: $cmd" >&2
    exit 93
    ;;
esac
STUB
chmod 0755 "$WORKROOT/stub-docker"

# Stub runuser: drop "-u peekaboo --" and exec the command.
cat >"$WORKROOT/stub-runuser" <<'STUB'
#!/usr/bin/env bash
while [ $# -gt 0 ]; do
  case "$1" in
    -u) shift 2 ;;
    --) shift; break ;;
    *) break ;;
  esac
done
exec "$@"
STUB
chmod 0755 "$WORKROOT/stub-runuser"

# Generic hook: logs archive basenames and can fail/sleep per archive name.
cat >"$WORKROOT/generic-hook" <<'STUB'
#!/usr/bin/env bash
set -u
log="${HOOK_LOG:?}"
control="${HOOK_CONTROL:?}"
name="$(basename -- "$1")"
printf '%s\n' "$name" >>"$log"
if [ -f "$control/fail_$name" ]; then
  exit "$(cat "$control/fail_$name")"
fi
if [ -f "$control/sleep_$name" ]; then
  sleep 5
fi
[ -f "$1" ] || exit 90
[ -f "$1.sha256" ] || exit 91
exit 0
STUB
chmod 0755 "$WORKROOT/generic-hook"

CASE=""
HOOK_PATH=""
HOOK_LOG=""
HOOK_CONTROL=""
CONF=""
STATE_DIR=""
STATUS_DIR=""
STATUS_FILE=""
STUB_DIR=""
BACKUP_REAL=""
BACKUP_DIR_VAL=""
FAKE_ROOT=""
PROJECT_DIR_VAL=""
OUT=""
RC=0
KILL_AFTER=""
EXPECT_UID_OVERRIDE=""
HOOK_PATH_PREFIX=""

write_conf() {
  local mode="$1" timeout="$2"
  {
    printf '# test config with comments, CRLF and padding\r\n'
    printf '  HOOK=%s  \r\n' "$HOOK_PATH"
    if [ "$mode" = "docker" ]; then
      printf 'PROJECT_DIR=%s\n' "$PROJECT_DIR_VAL"
    fi
    printf 'BACKUP_DIR=%s\n' "$BACKUP_DIR_VAL"
    printf 'TIMEOUT=%s\n' "$timeout"
  } >"$CONF"
}

setup_case() {
  local name="$1" mode="$2" timeout="${3:-30m}"
  CASE="$WORKROOT/$name"
  KILL_AFTER=""
  EXPECT_UID_OVERRIDE=""
  HOOK_PATH_PREFIX=""
  mkdir -p "$CASE/bin" "$CASE/state" "$CASE/stub" "$CASE/control"
  chmod 0755 "$CASE" "$CASE/bin"
  HOOK_PATH="$CASE/bin/hook"
  cp "$WORKROOT/generic-hook" "$HOOK_PATH"
  chmod 0755 "$HOOK_PATH"
  HOOK_LOG="$CASE/hook.log"
  : >"$HOOK_LOG"
  HOOK_CONTROL="$CASE/control"
  STUB_DIR="$CASE/stub"
  STATE_DIR="$CASE/state"
  STATUS_DIR="$CASE/status"
  STATUS_FILE="$STATUS_DIR/backup-hook.json"
  CONF="$CASE/backup-hook.conf"
  if [ "$mode" = "docker" ]; then
    FAKE_ROOT="$CASE/container"
    BACKUP_REAL="$FAKE_ROOT/var/backups/peekaboo"
    BACKUP_DIR_VAL=/var/backups/peekaboo
    PROJECT_DIR_VAL="$CASE/project"
    mkdir -p "$BACKUP_REAL" "$PROJECT_DIR_VAL"
  else
    FAKE_ROOT=""
    BACKUP_REAL="$CASE/backups"
    mkdir -p "$BACKUP_REAL"
    BACKUP_DIR_VAL="$BACKUP_REAL"
    PROJECT_DIR_VAL=""
  fi
  write_conf "$mode" "$timeout"
}

add_backup() {
  local name="$1"
  local content="${2:-contents of $1}"
  printf '%s\n' "$content" >"$BACKUP_REAL/$name"
  (cd -- "$BACKUP_REAL" && sha256sum "$name" >"$name.sha256")
}

run_hook() {
  local expect_uid="${EXPECT_UID_OVERRIDE:-$(id -u)}"
  local -a envargs=(
    "PEEKABOO_BACKUP_HOOK_CONF=$CONF"
    "PEEKABOO_BACKUP_HOOK_STATE_DIR=$STATE_DIR"
    "PEEKABOO_BACKUP_HOOK_STATUS_FILE=$STATUS_FILE"
    "PEEKABOO_BACKUP_HOOK_DOCKER=$WORKROOT/stub-docker"
    "PEEKABOO_BACKUP_HOOK_RUNUSER=$WORKROOT/stub-runuser"
    "PEEKABOO_BACKUP_HOOK_EXPECT_UID=$expect_uid"
    "STUB_DIR=$STUB_DIR"
    "FAKE_ROOT=$FAKE_ROOT"
    "HOOK_LOG=$HOOK_LOG"
    "HOOK_CONTROL=$HOOK_CONTROL"
    "PATH=${HOOK_PATH_PREFIX:+$HOOK_PATH_PREFIX:}$PATH"
  )
  if [ -n "$KILL_AFTER" ]; then
    envargs+=("PEEKABOO_BACKUP_HOOK_TEST_KILL_AFTER=$KILL_AFTER")
  fi
  OUT="$(env -u PEEKABOO_BACKUP_HOOK_TEST_KILL_AFTER "${envargs[@]}" "$SCRIPT" 2>&1)"
  RC=$?
}
run_hook_expect() {
  set +e
  run_hook
  set -e
}

json_get() {
  local file="$1" key="$2"
  python3 - "$file" "$key" <<'PY' 2>/dev/null || true
import json, sys
try:
    with open(sys.argv[1]) as f:
        data = json.load(f)
except Exception:
    sys.exit(0)
value = data.get(sys.argv[2], "")
if isinstance(value, list):
    print("\n".join(str(v) for v in value))
elif isinstance(value, bool):
    print("true" if value else "false")
else:
    print(value)
PY
}

status_field() { json_get "$STATUS_FILE" "$1"; }
state_field() { json_get "$STATE_DIR/state.json" "$1"; }
state_delivered() { json_get "$STATE_DIR/state.json" "delivered"; }
hook_lines() { cat "$HOOK_LOG"; }
hook_count() { wc -l <"$HOOK_LOG" | tr -d ' '; }
assert_status_message_has() {
  local desc="$1" text="$2" msg
  msg="$(status_field message)"
  case "$msg" in
    *"$text"*) ok "$desc" ;;
    *) bad "$desc (message '$msg' lacks '$text')" ;;
  esac
}

# ---------------------------------------------------------------------------
# 1. First run delivers only the newest and marks the rest delivered.
# ---------------------------------------------------------------------------
setup_case firstrun docker
add_backup "peekaboo-20260101T000000Z.db.zst" "oldest"
add_backup "peekaboo-20260102T000000Z.db.zst" "middle"
add_backup "peekaboo-20260103T000000Z.db.zst" "newest"
run_hook_expect
assert_eq "first run exit 0" 0 "$RC"
assert_eq "first run status delivered" delivered "$(status_field result)"
assert_eq "first run archive is newest" "peekaboo-20260103T000000Z.db.zst" "$(status_field archive)"
assert_eq "first run hook saw only newest" "peekaboo-20260103T000000Z.db.zst" "$(hook_lines)"
assert_eq "first run state delivered all" "$(printf '%s\n' peekaboo-20260101T000000Z.db.zst peekaboo-20260102T000000Z.db.zst peekaboo-20260103T000000Z.db.zst)" "$(state_delivered)"
assert_eq "first run schema" 1 "$(state_field schema)"
assert_eq "first run status schema" 1 "$(status_field schema)"
assert_eq "first run status last_success_at" "$(state_field last_success_at)" "$(status_field last_success_at)"
assert_eq "first run state mode 600" 600 "$(stat -c '%a' "$STATE_DIR/state.json")"
assert_eq "first run status mode 644" 644 "$(stat -c '%a' "$STATUS_FILE")"
assert_eq "first run status dir mode 755" 755 "$(stat -c '%a' "$STATUS_DIR")"
assert_eq "first run no temp files in state dir" "" "$(find "$STATE_DIR" -maxdepth 1 -name '.state.*' -o -name '.work.*')"
assert_eq "first run no temp files in status dir" "" "$(find "$STATUS_DIR" -maxdepth 1 -name '.status.*')"
if [[ "$(status_field finished_at)" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]]; then
  ok "first run finished_at is RFC3339 UTC"
else
  bad "first run finished_at is RFC3339 UTC (got '$(status_field finished_at)')"
fi
if [[ "$(status_field message)" == *delivered* ]]; then ok "first run message mentions delivered"; else bad "first run message mentions delivered"; fi
# Docker command shape and stray environment removal.
assert_contains "docker listing called" "docker compose exec -T backup find /var/backups/peekaboo -maxdepth 1 -type f -name peekaboo-*.db.zst" "$STUB_DIR/calls.log"
assert_contains "docker stat called" "stat -c %s /var/backups/peekaboo/peekaboo-20260103T000000Z.db.zst" "$STUB_DIR/calls.log"
assert_contains "docker cat called" "cat /var/backups/peekaboo/peekaboo-20260103T000000Z.db.zst" "$STUB_DIR/calls.log"

# ---------------------------------------------------------------------------
# 2. Later run delivers nothing (unchanged).
# ---------------------------------------------------------------------------
last_before="$(state_field last_success_at)"
run_hook_expect
assert_eq "unchanged run exit 0" 0 "$RC"
assert_eq "unchanged result" unchanged "$(status_field result)"
assert_eq "unchanged archive empty" "" "$(status_field archive)"
assert_eq "unchanged hook count" 1 "$(hook_count)"
assert_eq "unchanged keeps last_success_at" "$last_before" "$(state_field last_success_at)"
assert_eq "unchanged status last_success_at" "$last_before" "$(status_field last_success_at)"

# ---------------------------------------------------------------------------
# 3. New archives are delivered oldest first.
# ---------------------------------------------------------------------------
add_backup "peekaboo-20260105T000000Z.db.zst" "newer"
add_backup "peekaboo-20260104T000000Z.db.zst" "old"
run_hook_expect
assert_eq "new archives exit 0" 0 "$RC"
assert_eq "new archives result delivered" delivered "$(status_field result)"
assert_eq "new archives archive is last delivered" "peekaboo-20260105T000000Z.db.zst" "$(status_field archive)"
assert_eq "new archives delivered oldest first" "$(printf '%s\n' peekaboo-20260103T000000Z.db.zst peekaboo-20260104T000000Z.db.zst peekaboo-20260105T000000Z.db.zst)" "$(hook_lines)"
assert_eq "new archives recorded in state" "$(printf '%s\n' peekaboo-20260101T000000Z.db.zst peekaboo-20260102T000000Z.db.zst peekaboo-20260103T000000Z.db.zst peekaboo-20260104T000000Z.db.zst peekaboo-20260105T000000Z.db.zst)" "$(state_delivered)"

# ---------------------------------------------------------------------------
# 4. Same-second suffix ordering is numeric (-1 before -2 before -10).
# ---------------------------------------------------------------------------
setup_case suffix docker
add_backup "peekaboo-20260101T000000Z.db.zst" "base"
run_hook_expect
assert_eq "suffix baseline exit 0" 0 "$RC"
for n in -10 -2 -1; do
  add_backup "peekaboo-20260102T000000Z${n}.db.zst" "content $n"
done
add_backup "peekaboo-20260102T000000Z.db.zst" "unsuffixed"
run_hook_expect
assert_eq "suffix run exit 0" 0 "$RC"
assert_eq "suffix delivery order" "$(printf '%s\n' peekaboo-20260101T000000Z.db.zst peekaboo-20260102T000000Z.db.zst peekaboo-20260102T000000Z-1.db.zst peekaboo-20260102T000000Z-2.db.zst peekaboo-20260102T000000Z-10.db.zst)" "$(hook_lines)"

# ---------------------------------------------------------------------------
# 5. Truncated copy (size mismatch) fails and is retried next run.
# ---------------------------------------------------------------------------
setup_case truncated docker
add_backup "peekaboo-20260101T000000Z.db.zst" "this is a long enough archive body"
touch "$STUB_DIR/truncate"
run_hook_expect
assert_eq "truncated copy exit 1" 1 "$RC"
assert_eq "truncated copy status failed" failed "$(status_field result)"
assert_eq "truncated copy archive" "peekaboo-20260101T000000Z.db.zst" "$(status_field archive)"
assert_status_message_has "truncated copy reports size mismatch" "size mismatch"
assert_eq "truncated copy did not run hook" 0 "$(hook_count)"
run_hook_expect
assert_eq "truncated retry exit 0" 0 "$RC"
assert_eq "truncated retry delivered" delivered "$(status_field result)"
assert_eq "truncated retry hook count" 1 "$(hook_count)"

# ---------------------------------------------------------------------------
# 5b. A FIFO swapped in for an archive is rejected without copying.
# ---------------------------------------------------------------------------
setup_case fifo docker 10s
fifo_name="peekaboo-20260101T000000Z.db.zst"
mkfifo "$BACKUP_REAL/$fifo_name"
printf '%s' "$fifo_name" >"$STUB_DIR/inject_name"
run_hook_expect
assert_eq "fifo archive exit 1" 1 "$RC"
assert_eq "fifo archive status failed" failed "$(status_field result)"
assert_status_message_has "fifo archive rejected" "not a regular file"
assert_eq "fifo archive did not run hook" 0 "$(hook_count)"
assert_eq "fifo archive left no work dir" "" "$(find "$STATE_DIR" -maxdepth 1 \( -name '.work.*' -o -name '.list.*' \) -print)"

# ---------------------------------------------------------------------------
# 5c. A growing source is capped at the stat'ed size and fails cleanly.
# ---------------------------------------------------------------------------
setup_case growing docker 1s
grow_name="peekaboo-20260101T000000Z.db.zst"
add_backup "$grow_name" "tiny archive"
touch "$STUB_DIR/grow"
stop_monitor="$CASE/stop-monitor"
max_size_file="$CASE/max-size"
(
  max=0
  while [ ! -f "$stop_monitor" ]; do
    size_now="$(find "$STATE_DIR" -type f -printf '%s\n' 2>/dev/null | awk '{ sum += $1 } END { printf "%d", sum + 0 }')"
    [ -n "$size_now" ] || size_now=0
    if [ "$size_now" -gt "$max" ]; then max="$size_now"; fi
    sleep 0.01
  done
  printf '%s\n' "$max" >"$max_size_file"
) &
monitor_pid=$!
run_hook_expect
touch "$stop_monitor"
wait "$monitor_pid"
assert_eq "growing source exit 1" 1 "$RC"
assert_eq "growing source status failed" failed "$(status_field result)"
assert_status_message_has "growing source reports copy failure" "size mismatch"
assert_eq "growing source did not run hook" 0 "$(hook_count)"
assert_eq "growing source left no work dir" "" "$(find "$STATE_DIR" -maxdepth 1 \( -name '.work.*' -o -name '.list.*' \) -print)"
max_seen="$(cat "$max_size_file" 2>/dev/null || echo 0)"
if [ "$max_seen" -le 4096 ]; then
  ok "growing source copy stayed bounded (max ${max_seen} bytes)"
else
  bad "growing source copy stayed bounded (max ${max_seen} bytes)"
fi

# ---------------------------------------------------------------------------
# 6. Bad checksum fails, and a fixed sidecar is retried.
# ---------------------------------------------------------------------------
setup_case badsum docker
add_backup "peekaboo-20260101T000000Z.db.zst" "checksum body"
zeros="$(printf '0%.0s' {1..64})"
printf '%s  %s\n' "$zeros" "peekaboo-20260101T000000Z.db.zst" >"$BACKUP_REAL/peekaboo-20260101T000000Z.db.zst.sha256"
run_hook_expect
assert_eq "bad checksum exit 1" 1 "$RC"
assert_eq "bad checksum status failed" failed "$(status_field result)"
assert_status_message_has "bad checksum message" "checksum mismatch"
assert_eq "bad checksum did not run hook" 0 "$(hook_count)"
(cd -- "$BACKUP_REAL" && sha256sum "peekaboo-20260101T000000Z.db.zst" >"peekaboo-20260101T000000Z.db.zst.sha256")
run_hook_expect
assert_eq "fixed checksum retry exit 0" 0 "$RC"
assert_eq "fixed checksum retry delivered" delivered "$(status_field result)"

# ---------------------------------------------------------------------------
# 7. Missing sidecar fails.
# ---------------------------------------------------------------------------
setup_case nosidecar docker
printf 'archive body\n' >"$BACKUP_REAL/peekaboo-20260101T000000Z.db.zst"
run_hook_expect
assert_eq "missing sidecar exit 1" 1 "$RC"
assert_eq "missing sidecar status failed" failed "$(status_field result)"
assert_status_message_has "missing sidecar message" "sidecar"
assert_eq "missing sidecar did not run hook" 0 "$(hook_count)"
(cd -- "$BACKUP_REAL" && sha256sum "peekaboo-20260101T000000Z.db.zst" >"peekaboo-20260101T000000Z.db.zst.sha256")
run_hook_expect
assert_eq "missing sidecar retry exit 0" 0 "$RC"
assert_eq "missing sidecar retry delivered" delivered "$(status_field result)"

# ---------------------------------------------------------------------------
# 8. Hook failure stops at the first archive; later archives retry.
# ---------------------------------------------------------------------------
setup_case hookfail docker
add_backup "peekaboo-20260101T000000Z.db.zst" "baseline"
run_hook_expect
assert_eq "hook failure baseline exit 0" 0 "$RC"
baseline_success="$(state_field last_success_at)"
add_backup "peekaboo-20260102T000000Z.db.zst" "second"
add_backup "peekaboo-20260103T000000Z.db.zst" "third"
printf '3\n' >"$HOOK_CONTROL/fail_peekaboo-20260102T000000Z.db.zst"
run_hook_expect
assert_eq "hook failure exit 1" 1 "$RC"
assert_eq "hook failure status failed" failed "$(status_field result)"
assert_eq "hook failure archive" "peekaboo-20260102T000000Z.db.zst" "$(status_field archive)"
assert_eq "hook failure message" "hook exited 3" "$(status_field message)"
assert_eq "hook failure stopped after first" "$(printf '%s\n' peekaboo-20260101T000000Z.db.zst peekaboo-20260102T000000Z.db.zst)" "$(hook_lines)"
assert_eq "hook failure kept last_success_at" "$baseline_success" "$(state_field last_success_at)"
assert_eq "hook failure did not record failed archive" "peekaboo-20260101T000000Z.db.zst" "$(state_delivered)"
rm -f "$HOOK_CONTROL/fail_peekaboo-20260102T000000Z.db.zst"
run_hook_expect
assert_eq "hook failure retry exit 0" 0 "$RC"
assert_eq "hook failure retry delivered both" "$(printf '%s\n' peekaboo-20260101T000000Z.db.zst peekaboo-20260102T000000Z.db.zst peekaboo-20260102T000000Z.db.zst peekaboo-20260103T000000Z.db.zst)" "$(hook_lines)"
assert_eq "hook failure retry state" "$(printf '%s\n' peekaboo-20260101T000000Z.db.zst peekaboo-20260102T000000Z.db.zst peekaboo-20260103T000000Z.db.zst)" "$(state_delivered)"

# ---------------------------------------------------------------------------
# 9. Hook timeout fails.
# ---------------------------------------------------------------------------
setup_case hooktimeout docker 1s
add_backup "peekaboo-20260101T000000Z.db.zst" "slow hook"
touch "$HOOK_CONTROL/sleep_peekaboo-20260101T000000Z.db.zst"
run_hook_expect
assert_eq "hook timeout exit 1" 1 "$RC"
assert_eq "hook timeout status failed" failed "$(status_field result)"
assert_status_message_has "hook timeout message" "hook timed out"
assert_eq "hook timeout not recorded" "" "$(state_delivered)"
rm -f "$HOOK_CONTROL/sleep_peekaboo-20260101T000000Z.db.zst"
write_conf docker 30m
run_hook_expect
assert_eq "hook timeout retry exit 0" 0 "$RC"
assert_eq "hook timeout retry delivered" delivered "$(status_field result)"

# ---------------------------------------------------------------------------
# 10. Untrusted HOOK and missing HOOK configuration.
# ---------------------------------------------------------------------------
setup_case untrusted docker
add_backup "peekaboo-20260101T000000Z.db.zst" "data"
chmod 0775 "$HOOK_PATH"
run_hook_expect
assert_eq "group-writable HOOK exit 1" 1 "$RC"
assert_eq "group-writable HOOK status error" error "$(status_field result)"
assert_status_message_has "group-writable HOOK message" "writable"
assert_eq "group-writable HOOK did not run" 0 "$(hook_count)"
chmod 0755 "$HOOK_PATH"

real_hook="$CASE/bin/real-hook"
cp "$HOOK_PATH" "$real_hook"
chmod 0755 "$real_hook"
rm -f "$HOOK_PATH"
ln -s "$real_hook" "$HOOK_PATH"
run_hook_expect
assert_eq "symlink HOOK exit 1" 1 "$RC"
assert_eq "symlink HOOK status error" error "$(status_field result)"
assert_status_message_has "symlink HOOK message" "symlink"

rm -f "$HOOK_PATH"
cp "$real_hook" "$HOOK_PATH"
chmod 0644 "$HOOK_PATH"
run_hook_expect
assert_eq "non-executable HOOK exit 1" 1 "$RC"
assert_eq "non-executable HOOK status error" error "$(status_field result)"
assert_status_message_has "non-executable HOOK message" "executable"
chmod 0755 "$HOOK_PATH"

EXPECT_UID_OVERRIDE="1234567"
run_hook_expect
assert_eq "wrong-owner HOOK exit 1" 1 "$RC"
assert_eq "wrong-owner HOOK status error" error "$(status_field result)"
assert_status_message_has "wrong-owner HOOK message" "owned by uid"
EXPECT_UID_OVERRIDE=""

mkdir -p "$CASE/badparent"
chmod 0775 "$CASE/badparent"
bad_hook="$CASE/badparent/hook"
cp "$real_hook" "$bad_hook"
chmod 0755 "$bad_hook"
HOOK_PATH="$bad_hook"
write_conf docker 30m
run_hook_expect
assert_eq "group-writable HOOK dir exit 1" 1 "$RC"
assert_eq "group-writable HOOK dir status error" error "$(status_field result)"
assert_status_message_has "group-writable HOOK dir message" "directory"
HOOK_PATH="$CASE/bin/hook"
write_conf docker 30m

printf '# no HOOK configured\n# HOOK=/usr/local/sbin/copy-backups-offsite\nBACKUP_DIR=/var/backups/peekaboo\n' >"$CONF"
run_hook_expect
assert_eq "missing HOOK exit 1" 1 "$RC"
assert_eq "missing HOOK status error" error "$(status_field result)"
assert_eq "missing HOOK message" "HOOK is not configured" "$(status_field message)"

{
  printf 'HOOK=%s\n' "$HOOK_PATH"
  printf 'PROJECT_DIR=%s\n' "$PROJECT_DIR_VAL"
  printf 'BACKUP_DIR=%s\n' "$BACKUP_DIR_VAL"
  printf 'TIMEOUT=soon\n'
} >"$CONF"
run_hook_expect
assert_eq "invalid TIMEOUT exit 1" 1 "$RC"
assert_eq "invalid TIMEOUT status error" error "$(status_field result)"
assert_status_message_has "invalid TIMEOUT message" "TIMEOUT"
assert_eq "invalid TIMEOUT did not run hook" 0 "$(hook_count)"

# ---------------------------------------------------------------------------
# 11. Invalid state errors and leaves the state file untouched.
# ---------------------------------------------------------------------------
setup_case badstate docker
add_backup "peekaboo-20260101T000000Z.db.zst" "data"
printf 'not json at all\n' >"$STATE_DIR/state.json"
chmod 0600 "$STATE_DIR/state.json"
cp "$STATE_DIR/state.json" "$CASE/state.before"
run_hook_expect
assert_eq "invalid state exit 1" 1 "$RC"
assert_eq "invalid state status error" error "$(status_field result)"
assert_status_message_has "invalid state message" "invalid state"
if cmp -s "$CASE/state.before" "$STATE_DIR/state.json"; then ok "invalid state untouched"; else bad "invalid state changed"; fi
assert_eq "invalid state did not run hook" 0 "$(hook_count)"
printf '{"schema":1,"delivered":"nope","last_success_at":""}\n' >"$STATE_DIR/state.json"
cp "$STATE_DIR/state.json" "$CASE/state.before2"
run_hook_expect
assert_eq "malformed state shape exit 1" 1 "$RC"
assert_eq "malformed state shape status error" error "$(status_field result)"
if cmp -s "$CASE/state.before2" "$STATE_DIR/state.json"; then ok "malformed state untouched"; else bad "malformed state changed"; fi

# ---------------------------------------------------------------------------
# 12. Not enough free disk space fails.
# ---------------------------------------------------------------------------
setup_case diskfull docker
add_backup "peekaboo-20260101T000000Z.db.zst" "disk check body"
mkdir -p "$CASE/dfstub"
cat >"$CASE/dfstub/df" <<'STUB'
#!/usr/bin/env bash
printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\n'
printf 'fake 1000 1000 0 100%% /tmp\n'
STUB
chmod 0755 "$CASE/dfstub/df"
HOOK_PATH_PREFIX="$CASE/dfstub"
run_hook_expect
HOOK_PATH_PREFIX=""
assert_eq "disk full exit 1" 1 "$RC"
assert_eq "disk full status failed" failed "$(status_field result)"
assert_eq "disk full message" "not enough free disk space" "$(status_field message)"
assert_eq "disk full did not run hook" 0 "$(hook_count)"

# ---------------------------------------------------------------------------
# 13. Native mode reads as the peekaboo service user.
# ---------------------------------------------------------------------------
setup_case native native
add_backup "peekaboo-20260101T000000Z.db.zst" "native old"
add_backup "peekaboo-20260102T000000Z.db.zst" "native new"
add_backup "peekaboo-20260103T000000Z.db.zst" "native newest"
run_hook_expect
assert_eq "native first run exit 0" 0 "$RC"
assert_eq "native first run delivered" delivered "$(status_field result)"
assert_eq "native first run only newest" "peekaboo-20260103T000000Z.db.zst" "$(hook_lines)"
add_backup "peekaboo-20260104T000000Z.db.zst" "native next"
run_hook_expect
assert_eq "native second run exit 0" 0 "$RC"
assert_eq "native second run delivered" delivered "$(status_field result)"
assert_eq "native second run archive" "$(printf '%s\n' peekaboo-20260103T000000Z.db.zst peekaboo-20260104T000000Z.db.zst)" "$(hook_lines)"
assert_no_file "native mode does not call docker" "$STUB_DIR/calls.log"

# ---------------------------------------------------------------------------
# 14. Updater lock held skips without touching status.
# ---------------------------------------------------------------------------
setup_case updaterbusy docker
add_backup "peekaboo-20260101T000000Z.db.zst" "busy"
mkdir -p "$STATUS_DIR"
chmod 0755 "$STATUS_DIR"
printf 'sentinel\n' >"$STATUS_FILE"
(
  exec 8>"$STATUS_DIR/lock"
  flock 8
  touch "$CASE/lock-held"
  sleep 2
) &
holder=$!
for _ in $(seq 1 100); do
  [ -f "$CASE/lock-held" ] && break
  sleep 0.05
done
run_hook_expect
kill "$holder" 2>/dev/null || true
wait "$holder" 2>/dev/null || true
assert_eq "updater busy exit 0" 0 "$RC"
assert_out_has "updater busy says skipping" "update in progress; skipping"
assert_eq "updater busy status untouched" "sentinel" "$(cat "$STATUS_FILE")"
assert_eq "updater busy did not run hook" 0 "$(hook_count)"

# ---------------------------------------------------------------------------
# 15. Kill points keep state consistent; pre-commit kills re-deliver.
# ---------------------------------------------------------------------------
setup_case kill-after-copy docker
add_backup "peekaboo-20260101T000000Z.db.zst" "baseline"
run_hook_expect
assert_eq "kill baseline exit 0" 0 "$RC"
add_backup "peekaboo-20260102T000000Z.db.zst" "kill target"
KILL_AFTER="after_copy"
run_hook_expect
assert_eq "kill after_copy exits 137" 137 "$RC"
assert_eq "kill after_copy did not run hook for new archive" 1 "$(hook_count)"
assert_eq "kill after_copy state valid" "peekaboo-20260101T000000Z.db.zst" "$(state_delivered)"
KILL_AFTER=""
run_hook_expect
assert_eq "kill after_copy retry exit 0" 0 "$RC"
assert_eq "kill after_copy retry delivered" delivered "$(status_field result)"
assert_eq "kill after_copy retry archive" "$(printf '%s\n' peekaboo-20260101T000000Z.db.zst peekaboo-20260102T000000Z.db.zst)" "$(hook_lines)"
assert_eq "kill after_copy retry swept stale work dir" "" "$(find "$STATE_DIR" -maxdepth 1 -name '.work.*' -print)"

setup_case kill-after-hook docker
add_backup "peekaboo-20260101T000000Z.db.zst" "baseline"
run_hook_expect
assert_eq "kill after_hook baseline exit 0" 0 "$RC"
add_backup "peekaboo-20260102T000000Z.db.zst" "kill target"
KILL_AFTER="after_hook"
run_hook_expect
assert_eq "kill after_hook exits 137" 137 "$RC"
assert_eq "kill after_hook ran hook for target" 2 "$(hook_count)"
assert_eq "kill after_hook state lacks target" "peekaboo-20260101T000000Z.db.zst" "$(state_delivered)"
KILL_AFTER=""
run_hook_expect
assert_eq "kill after_hook retry exit 0" 0 "$RC"
assert_eq "kill after_hook redelivered" "$(printf '%s\n' peekaboo-20260101T000000Z.db.zst peekaboo-20260102T000000Z.db.zst peekaboo-20260102T000000Z.db.zst)" "$(hook_lines)"
assert_eq "kill after_hook retry state" "$(printf '%s\n' peekaboo-20260101T000000Z.db.zst peekaboo-20260102T000000Z.db.zst)" "$(state_delivered)"

setup_case kill-after-state docker
add_backup "peekaboo-20260101T000000Z.db.zst" "baseline"
run_hook_expect
assert_eq "kill after_state baseline exit 0" 0 "$RC"
add_backup "peekaboo-20260102T000000Z.db.zst" "kill target"
KILL_AFTER="after_state"
run_hook_expect
assert_eq "kill after_state exits 137" 137 "$RC"
assert_eq "kill after_state hook ran for target" 2 "$(hook_count)"
assert_eq "kill after_state state committed" "$(printf '%s\n' peekaboo-20260101T000000Z.db.zst peekaboo-20260102T000000Z.db.zst)" "$(state_delivered)"
KILL_AFTER=""
run_hook_expect
assert_eq "kill after_state rerun exit 0" 0 "$RC"
assert_eq "kill after_state rerun unchanged" unchanged "$(status_field result)"
assert_eq "kill after_state no second delivery" 2 "$(hook_count)"

# ---------------------------------------------------------------------------
# 16. pre-update/ and odd names are ignored.
# ---------------------------------------------------------------------------
setup_case oddnames docker
add_backup "peekaboo-20260101T000000Z.db.zst" "valid"
mkdir -p "$BACKUP_REAL/pre-update"
add_backup "peekaboo-20260102T000000Z.db.zst" "nested"
mv "$BACKUP_REAL/peekaboo-20260102T000000Z.db.zst" "$BACKUP_REAL/pre-update/"
mv "$BACKUP_REAL/peekaboo-20260102T000000Z.db.zst.sha256" "$BACKUP_REAL/pre-update/"
add_backup "peekaboo-latest.db.zst" "odd"
add_backup "peekaboo-20260103T000000Z.db.zst.bak" "odd ext"
add_backup "peekaboo-20260103T000000X.db.zst" "odd stamp"
printf 'hidden\n' >"$BACKUP_REAL/.peekaboo-20260104T000000Z.db.zst"
run_hook_expect
assert_eq "odd names run exit 0" 0 "$RC"
assert_eq "odd names delivered only valid" delivered "$(status_field result)"
assert_eq "odd names archive" "peekaboo-20260101T000000Z.db.zst" "$(status_field archive)"
assert_eq "odd names hook only valid" "peekaboo-20260101T000000Z.db.zst" "$(hook_lines)"
assert_eq "odd names state only valid" "peekaboo-20260101T000000Z.db.zst" "$(state_delivered)"

# ---------------------------------------------------------------------------
# 16b. A filename containing a newline is ignored and cannot inject names.
# ---------------------------------------------------------------------------
setup_case newlinename docker
add_backup "peekaboo-20260101T000000Z.db.zst" "valid"
newline_name=$'peekaboo-20260102T000000Z.db.zst\npeekaboo-20260105T000000Z.db.zst'
printf 'evil\n' >"$BACKUP_REAL/$newline_name"
run_hook_expect
assert_eq "newline name exit 0" 0 "$RC"
assert_eq "newline name status delivered" delivered "$(status_field result)"
assert_eq "newline name archive valid" "peekaboo-20260101T000000Z.db.zst" "$(status_field archive)"
assert_eq "newline name hook only valid" "peekaboo-20260101T000000Z.db.zst" "$(hook_lines)"
assert_eq "newline name state only valid" "peekaboo-20260101T000000Z.db.zst" "$(state_delivered)"
run_hook_expect
assert_eq "newline name rerun unchanged" unchanged "$(status_field result)"
assert_eq "newline name rerun hook count" 1 "$(hook_count)"

# ---------------------------------------------------------------------------
# 16c. Stale work/state temp paths are swept after taking the lock.
# ---------------------------------------------------------------------------
setup_case stalesweep docker
add_backup "peekaboo-20260101T000000Z.db.zst" "fresh"
mkdir -p "$STATE_DIR/.work.stale"
printf 'leftover archive\n' >"$STATE_DIR/.work.stale/archive"
printf 'leftover state\n' >"$STATE_DIR/.state.stale"
printf 'leftover list\0' >"$STATE_DIR/.list.stale"
run_hook_expect
assert_eq "stale sweep exit 0" 0 "$RC"
assert_no_file "stale work dir swept" "$STATE_DIR/.work.stale"
assert_no_file "stale state temp swept" "$STATE_DIR/.state.stale"
assert_no_file "stale list temp swept" "$STATE_DIR/.list.stale"
assert_eq "stale sweep delivered" delivered "$(status_field result)"

# ---------------------------------------------------------------------------
# 17. Docker find failure records failed status.
# ---------------------------------------------------------------------------
setup_case findfail docker
add_backup "peekaboo-20260101T000000Z.db.zst" "data"
touch "$STUB_DIR/fail_find"
run_hook_expect
assert_eq "find failure exit 1" 1 "$RC"
assert_eq "find failure status failed" failed "$(status_field result)"
assert_eq "find failure archive empty" "" "$(status_field archive)"
assert_status_message_has "find failure message" "listing backups failed"
assert_eq "find failure did not run hook" 0 "$(hook_count)"

# ---------------------------------------------------------------------------
# 18. Hook exit codes and filenames with punctuation keep status JSON valid.
# ---------------------------------------------------------------------------
setup_case statusjson docker
add_backup "peekaboo-20260101T000000Z.db.zst" "status json"
printf '5\n' >"$HOOK_CONTROL/fail_peekaboo-20260101T000000Z.db.zst"
run_hook_expect
assert_eq "status json failure parses" failed "$(status_field result)"
assert_eq "status json message" "hook exited 5" "$(status_field message)"
assert_eq "status json archive" "peekaboo-20260101T000000Z.db.zst" "$(status_field archive)"
assert_eq "status json finished_at nonempty" "yes" "$([ -n "$(status_field finished_at)" ] && echo yes || echo no)"

printf '\nresults: %s passed, %s failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
