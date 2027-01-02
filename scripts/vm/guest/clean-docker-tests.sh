#!/usr/bin/env bash
# Functional VM checks for the clean Docker-only install phase. Setup installs
# only Docker; these tests assert the guest starts without Peekaboo identities,
# then run the installer with its defaults and check the created helper group
# and socket before and after a reboot.
# Usage: clean-docker-tests.sh phase1 | clean-docker-tests.sh post-reboot
set -euo pipefail

HELPER_GID=10001
VM_DIR="/opt/peekaboo-vm"
INSTALLER="$VM_DIR/deploy/install-docker-host.sh"
BINARY="$VM_DIR/bin/peekaboo-ctl"
SOCKET="/run/peekaboo-ctl/control.sock"
STATE="/var/lib/peekaboo-update/installer-state"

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
check_absent() {
  local desc="$1"
  shift
  if "$@" >/dev/null 2>&1; then
    fail "$desc (found)"
  else
    pass "$desc"
  fi
}

assert_no_peekaboo_identities() {
  local prefix="$1"
  check_absent "${prefix}: no group has gid ${HELPER_GID}" getent group "$HELPER_GID"
  check_absent "${prefix}: no passwd entry has uid ${HELPER_GID}" getent passwd "$HELPER_GID"
  check_absent "${prefix}: no peekaboo group exists" getent group peekaboo
  check_absent "${prefix}: no peekaboo user exists" getent passwd peekaboo
  check_absent "${prefix}: no peekaboo-helper group exists" getent group peekaboo-helper
  check_absent "${prefix}: no peekaboo-helper user exists" getent passwd peekaboo-helper
}

check_installer() {
  local out rc=0
  out="$("$INSTALLER" --check 2>&1)" || rc=$?
  if [ "$rc" -eq 0 ]; then
    pass "installer --check exits 0"
  else
    fail "installer --check exits 0 (rc=$rc): $out"
  fi
}

assert_helper_state() {
  check_eq "$(getent group peekaboo-helper | cut -d: -f3)" "$HELPER_GID" \
    "peekaboo-helper group has gid ${HELPER_GID}"
  check_absent "no peekaboo group was created" getent group peekaboo
  check_absent "no peekaboo user was created" getent passwd peekaboo
  check_absent "no peekaboo-helper user was created" getent passwd peekaboo-helper
  check_true "helper socket exists" test -S "$SOCKET"
  check_true "helper socket unit is active" systemctl is-active --quiet peekaboo-ctl.socket
  check_eq "$(stat -c '%a %g' "$SOCKET" 2>/dev/null || true)" "660 ${HELPER_GID}" \
    "helper socket mode and group"
}

phase1() {
  local install_rc=0
  echo "== clean Docker-only install phase"
  assert_no_peekaboo_identities "pre-install"
  "$INSTALLER" --binary "$BINARY" --yes || install_rc=$?
  check_eq "$install_rc" "0" "installer exits 0 with default helper/user ids"
  assert_helper_state
  check_installer
  check_true "state records created helper group" \
    grep -q '^HELPER_GROUP_CREATED=peekaboo-helper$' "$STATE"
  echo "guest clean-docker tests phase1: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

post_reboot() {
  echo "== post-reboot clean Docker checks"
  assert_helper_state
  check_installer
  echo "guest clean-docker tests post-reboot: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

case "${1:-}" in
  phase1) phase1 ;;
  post-reboot) post_reboot ;;
  *)
    echo "usage: clean-docker-tests.sh phase1|post-reboot" >&2
    exit 2
    ;;
esac
