#!/usr/bin/env bash
# Run the repository's real-Docker updater test unchanged from the source
# payload. Usage: update-docker-tests.sh
set -euo pipefail

SRC="/opt/peekaboo-vm/src"
LOG="/var/log/peekaboo-vm-tests.log"
: >"$LOG"
cd "$SRC"
rc=0
bash scripts/test-update-docker.sh 2>&1 | tee -a "$LOG" || rc=$?
if [ "$rc" -ne 0 ]; then
  echo "FAIL: scripts/test-update-docker.sh exited $rc" >&2
  exit "$rc"
fi
echo "test-update-docker phase: ok"
