#!/usr/bin/env bash
# Prepare the VM for the I1 installer-features phase: helper group creation,
# optional operator access and the egress slice. Runs as root on a fresh clone
# of the default VM state.
set -euo pipefail

VM_DIR="/opt/peekaboo-vm"
HELPER_UID=23456
GAME_UID=12345
NETWORK="hostfixes"
OPERATOR="game-operator"
KEY_FILE="/etc/peekaboo/keys/host-fixes.json"
RUN_DIR="/run/op-game"

log() { printf '[vm-host-fixes-setup] %s\n' "$*"; }

log "creating the operator login and a protected key fixture"
if ! id "$OPERATOR" >/dev/null 2>&1; then
  useradd --uid 2500 --create-home --shell /bin/bash "$OPERATOR"
fi
install -d -m 0755 /etc/peekaboo/keys
printf '{"secret":"vm-fixture"}\n' >"$KEY_FILE"
chown root:"$GAME_UID" "$KEY_FILE"
chmod 0640 "$KEY_FILE"

log "running the installer with --operator and --egress-block"
"$VM_DIR/deploy/install-docker-host.sh" \
  --binary "$VM_DIR/bin/peekaboo-ctl" --yes \
  --helper-user "$HELPER_UID" --game-user "$GAME_UID" \
  --network "$NETWORK" --run-dir "$RUN_DIR" \
  --operator "$OPERATOR" --egress-block

log "creating a status file readable by game user and operator group"
printf '{"schema":1,"build_id":"vm"}\n' >"$RUN_DIR/status.json"
chown "${GAME_UID}:peekaboo-operators" "$RUN_DIR/status.json"
chmod 0640 "$RUN_DIR/status.json"

log "host-fixes setup complete"
