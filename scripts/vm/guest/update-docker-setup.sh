#!/usr/bin/env bash
# Prepare the VM for the updater Docker test. Runs on its own clone of the
# default VM state, stops the native Peekaboo service so ports 8788/8789 are
# free, and checks the source payload used by scripts/test-update-docker.sh.
set -euo pipefail

LOG_TAG="vm-update-docker-setup"
# shellcheck disable=SC1091
. "$(dirname -- "${BASH_SOURCE[0]}")/template-common.sh"

SRC="$VM_DIR/src"
log() { common_log "$@"; }

grow_root
stop_default_suite

log "stopping and disabling the native Peekaboo service to free loopback ports"
systemctl disable --now peekaboo.service 2>/dev/null || true
if systemctl is-active --quiet peekaboo.service; then
  echo "[$LOG_TAG] ERROR: native Peekaboo is still active" >&2
  exit 1
fi
sleep 1
python3 - <<'PY'
import socket
for port in (8788, 8789):
    s = socket.socket()
    try:
        s.bind(("127.0.0.1", port))
    except OSError as exc:
        raise SystemExit(f"[vm-update-docker-setup] ERROR: loopback port {port} is busy: {exc}")
    finally:
        s.close()
PY
check_compose_version
test -f "$SRC/Dockerfile"
test -f "$SRC/docker-compose.yml"
test -f "$SRC/scripts/test-update-docker.sh"
test -f "$SRC/deploy/docker/peekaboo-update"
log "update Docker test setup complete"
