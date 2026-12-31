#!/usr/bin/env bash
# Remove the Docker-host tools installed by deploy/install-docker-host.sh.
# Thin wrapper around: deploy/install-docker-host.sh --uninstall
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "$(readlink -f -- "${BASH_SOURCE[0]}")")" && pwd -P)"
exec "${SCRIPT_DIR}/install-docker-host.sh" --uninstall "$@"
