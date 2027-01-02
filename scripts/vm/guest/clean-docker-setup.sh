#!/usr/bin/env bash
# First-boot setup for the clean Docker-only VM phase. Runs from the dedicated
# clean cloud-init seed against the pristine base image. Installs Docker from
# Docker's official Debian repository and copies guest scripts, deploy assets
# and binaries to /opt/peekaboo-vm without creating any Peekaboo group or user.
set -euo pipefail

PAYLOAD="${PAYLOAD_DIR:-/mnt/payload}"
VM_DIR="/opt/peekaboo-vm"
LOG_TAG="vm-clean-docker-setup"

log() { printf '[%s] %s\n' "$LOG_TAG" "$*"; }
# shellcheck source=scripts/vm/guest/install-docker.sh
. "$(dirname -- "${BASH_SOURCE[0]}")/install-docker.sh"

install_docker_from_official_repo "$LOG_TAG"

log "copying guest scripts, deploy assets and binaries to $VM_DIR"
rm -rf "$VM_DIR"
install -d -m 0755 "$VM_DIR"
cp -a "$PAYLOAD/guest/." "$VM_DIR/"
cp -a "$PAYLOAD/deploy" "$VM_DIR/deploy"
cp -a "$PAYLOAD/bin" "$VM_DIR/bin"
for script in "$VM_DIR"/*.sh "$VM_DIR"/*.py; do
  [ -e "$script" ] || continue
  chmod 0755 "$script"
done
find "$VM_DIR/deploy" -type f -name '*.sh' -exec chmod 0755 {} +

log "clean Docker setup complete"
