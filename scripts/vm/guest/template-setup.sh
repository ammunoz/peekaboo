#!/usr/bin/env bash
# Prepare the VM for the deploy/host-template phase. Runs as root after the
# default release suite. It follows docs/guides/host-a-game.md with the real
# template files copied from deploy/host-template.
set -euo pipefail

LOG_TAG="vm-template-setup"
# shellcheck disable=SC1091
. "$(dirname -- "${BASH_SOURCE[0]}")/template-common.sh"

GAME="my-game"
SERVER="prod-1"

log() { common_log "$@"; }
export DEBIAN_FRONTEND=noninteractive

grow_root
stop_default_suite
write_docker_daemon
install_host_tools /run/my-game
copy_template_files
prepare_game_runtime_image
pull_caddy_image

log "starting the relay from the shared network gateway to native Peekaboo"
GATEWAY="$(docker network inspect peekaboo -f '{{(index .IPAM.Config 0).Gateway}}' | head -n 1)"
case "$GATEWAY" in
  '' | *[!0-9.]*)
    echo "[$LOG_TAG] ERROR: could not determine the peekaboo network gateway: $GATEWAY" >&2
    exit 1
    ;;
esac
cat >/etc/systemd/system/peekaboo-vm-agent-relay.service <<UNIT
[Unit]
Description=Peekaboo VM agent relay for the shared Docker network
After=network.target docker.service
Requires=docker.service
# Stop after the game shutdown unit so the game's goodbye still reaches Peekaboo.
Before=peekaboo-release-shutdown@my-game.prod-1.service

[Service]
ExecStart=/usr/bin/python3 $VM_DIR/agent-relay.py --listen ${GATEWAY}:18788 --target 127.0.0.1:8788
Restart=always
RestartSec=1

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable --now peekaboo-vm-agent-relay.service

log "filling /opt/game-host/.env values"
set_env_values "$HOST_DIR/.env" \
  "COMPOSE_PROJECT_NAME=game-host" \
  "GAME_ID=my-game" \
  "SERVER_ID=prod-1" \
  "PEEKABOO_NETWORK=peekaboo" \
  "PEEKABOO_URL=ws://${GATEWAY}:18788/v1/server" \
  "GAME_RUNTIME_IMAGE=$RUNTIME_REF" \
  "GAME_UID=10002" \
  "GAME_GID=10002" \
  "GAME_BINARY=game" \
  "GAME_PORT=9080" \
  "GAME_PUBLISH_PORT=9080" \
  "GAME_MATCH_SECONDS=20" \
  "GAME_RELEASES_ROOT=/var/lib/peekaboo-releases/my-game.prod-1" \
  "GAME_RUN_DIR=/run/my-game" \
  "GAME_STATUS_FILE=/run/my-game/status.json" \
  "GAME_DRAIN_FILE=/run/my-game/drain" \
  "GAME_STOP_FILE=/run/my-game/stop" \
  "GAME_KEY_FILE=/etc/peekaboo/keys/my-game.prod-1.json" \
  "COMPOSE_PROFILES=caddy" \
  "PEEKABOO_TELEMETRY_HOST=telemetry.example.com" \
  "GAME_HOST=game.example.com"
chmod 0600 "$HOST_DIR/.env"

log "adding my-game to Peekaboo with containerized = true"
if ! grep -q '^\[games\.my-game\]' "$CONFIG"; then
  cat >>"$CONFIG" <<'TOML'

[games.my-game]
containerized = true
web_origins = []
TOML
fi
systemctl restart peekaboo.service
for _ in $(seq 1 60); do
  if curl -fsS --max-time 2 http://127.0.0.1:8787/healthz >/dev/null 2>&1; then
    break
  fi
  sleep 0.5
done
curl -fsS --max-time 2 http://127.0.0.1:8787/healthz >/dev/null

log "registering my-game, its manifest, server key and release gate"
cat >"$VM_DIR/my-game.json" <<'JSON'
{"manifest_version":1,"game_id":"my-game","display_name":"My Game"}
JSON
chmod 0644 "$VM_DIR/my-game.json"
runuser -u peekaboo -- env HOME="$DB_DIR" "$PEEKABOO" \
  game add --id "$GAME" --name "My Game" --config "$CONFIG" >/dev/null
runuser -u peekaboo -- env HOME="$DB_DIR" "$PEEKABOO" \
  manifest add --game "$GAME" --config "$CONFIG" "$VM_DIR/my-game.json" >/dev/null
runuser -u peekaboo -- env HOME="$DB_DIR" "$PEEKABOO" \
  server add --game "$GAME" --id "$SERVER" --kind dedicated \
  --key-out "$DB_DIR/my-game.prod-1.key.json" --config "$CONFIG" >/dev/null
install -d -m 0700 -o root -g root /etc/peekaboo/keys
install -m 0640 -o root -g "$GAME_UID" "$DB_DIR/my-game.prod-1.key.json" "$KEY_FILE"
rm -f "$DB_DIR/my-game.prod-1.key.json"

install_release_adapter "$GAME" "$SERVER"
# adapter add refreshes the helper's ReadWritePaths drop-in without a second installer run.
if ! grep -q '/var/lib/peekaboo-releases/my-game.prod-1' \
  /etc/systemd/system/peekaboo-ctl@.service.d/10-readwrite-paths.conf; then
  echo "[$LOG_TAG] ERROR: helper ReadWritePaths lacks the release root" >&2
  exit 1
fi
systemctl enable --now peekaboo-release-tick@my-game.prod-1.timer
systemctl enable --now peekaboo-release-shutdown@my-game.prod-1.service
install_release_gate

log "template setup complete"
