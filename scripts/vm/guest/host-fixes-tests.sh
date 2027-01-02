#!/usr/bin/env bash
# Functional VM checks for the I1 installer features: created helper/operator
# groups, operator read access limited to run folders, and the egress slice.
# Usage: host-fixes-tests.sh phase1 | host-fixes-tests.sh post-reboot
set -euo pipefail

HELPER_UID=23456
GAME_UID=12345
NETWORK="hostfixes"
OPERATOR="game-operator"
KEY_FILE="/etc/peekaboo/keys/host-fixes.json"
RUN_DIR="/run/op-game"
STATUS="$RUN_DIR/status.json"
SLICE="/etc/systemd/system/peekaboo-egress.slice"
STATE="/var/lib/peekaboo-update/installer-state"
SOCKET="/run/peekaboo-ctl/control.sock"

PASSED=0
FAILED=0

pass() {
  PASSED=$((PASSED + 1))
  printf 'PASS: %s\n' "$1"
}
fail() {
  FAILED=$((FAILED + 1))
  printf 'FAIL: %s\n' "$1" >&2
}
check_eq() {
  local actual="$1" expected="$2" desc="$3"
  if [ "$actual" = "$expected" ]; then
    pass "$desc"
  else
    fail "$desc (got '$actual', want '$expected')"
  fi
}
check_true() {
  local desc="$1"
  shift
  if "$@"; then
    pass "$desc"
  else
    fail "$desc"
  fi
}

run_in_egress_slice() {
  systemd-run --quiet --collect --scope -p Slice=peekaboo-egress.slice -- "$@"
}

egress_blocks_internet() {
  # The shell marks a successful request with exit 1, while a blocked request
  # exits 0; a systemd-run failure also exits 1 and fails the check.
  run_in_egress_slice sh -c \
    'curl -fsS --max-time 5 https://example.com >/dev/null 2>&1 && exit 1; exit 0'
}

egress_allows_loopback() {
  local pid port=18080 rc=0
  python3 -m http.server "$port" --bind 127.0.0.1 >/dev/null 2>&1 &
  pid=$!
  sleep 0.5
  run_in_egress_slice curl -fsS --max-time 5 "http://127.0.0.1:${port}/" >/dev/null 2>&1 || rc=$?
  kill "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
  [ "$rc" -eq 0 ]
}

check_common() {
  local subnet
  check_eq "$(getent group peekaboo-helper | cut -d: -f3)" "$HELPER_UID" \
    "peekaboo-helper group has helper gid"
  check_eq "$(getent group peekaboo-operators | awk -F: '{ print "," $4 "," }' | grep -c ",${OPERATOR}," || true)" \
    "1" "operator belongs to peekaboo-operators"
  check_true "helper socket exists" test -S "$SOCKET"
  check_eq "$(stat -c '%a %g' "$SOCKET" 2>/dev/null || true)" "660 ${HELPER_UID}" \
    "helper socket mode and group"
  check_eq "$(stat -c '%a %g' "$RUN_DIR" 2>/dev/null || true)" \
    "2750 $(getent group peekaboo-operators | cut -d: -f3)" \
    "run folder is mode 2750 with peekaboo-operators"
  check_true "state records created helper group" \
    grep -q '^HELPER_GROUP_CREATED=peekaboo-helper$' "$STATE"
  check_true "state records created operator group" \
    grep -q '^OPERATOR_GROUP_CREATED=peekaboo-operators$' "$STATE"
  check_true "state records egress block" grep -q '^EGRESS_BLOCK=1$' "$STATE"
  subnet="$(docker network inspect "$NETWORK" --format '{{range .IPAM.Config}}{{.Subnet}}{{"\n"}}{{end}}' | head -n 1)"
  check_true "egress slice allows shared-network subnet ${subnet}" \
    grep -Fq "$subnet" "$SLICE"
  check_true "egress slice is active" systemctl is-active --quiet peekaboo-egress.slice
  check_true "internet works outside the egress slice" \
    curl -fsS --max-time 5 https://example.com >/dev/null 2>&1
  check_true "egress slice blocks internet" egress_blocks_internet
  check_true "egress slice allows loopback" egress_allows_loopback
}

phase1() {
  local rc=0
  echo "== installer features phase"
  check_common
  check_true "operator can read group-readable status file" \
    runuser -u "$OPERATOR" -- cat "$STATUS" >/dev/null
  rc=0
  runuser -u "$OPERATOR" -- cat "$KEY_FILE" >/dev/null 2>&1 || rc=$?
  check_true "operator cannot read the server key" test "$rc" -ne 0
  rc=0
  runuser -u "$OPERATOR" -- test -r "$SOCKET" || rc=$?
  check_true "operator cannot read the helper socket" test "$rc" -ne 0
  echo "guest host-fixes tests phase1: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

post_reboot() {
  echo "== post-reboot installer feature checks"
  check_common
  printf '{"schema":1,"build_id":"vm-reboot"}\n' >"$STATUS"
  chown "${GAME_UID}:peekaboo-operators" "$STATUS"
  chmod 0640 "$STATUS"
  check_true "operator still reads status file after reboot" \
    runuser -u "$OPERATOR" -- cat "$STATUS" >/dev/null
  echo "guest host-fixes tests post-reboot: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

case "${1:-}" in
  phase1) phase1 ;;
  post-reboot) post_reboot ;;
  *)
    echo "usage: host-fixes-tests.sh phase1|post-reboot" >&2
    exit 2
    ;;
esac
