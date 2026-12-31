#!/usr/bin/env bash
# Prepare the VM for the Docker Compose Peekaboo phase. Runs as root on a
# fresh clone of the default VM state. Follows docs/guides/docker.md and
# docs/guides/docker-host.md: host tools first, then the Compose stack with the
# helper and shared-network overrides, then the real host-template game.
set -euo pipefail

LOG_TAG="vm-docker-setup"
# shellcheck disable=SC1091
. "$(dirname -- "${BASH_SOURCE[0]}")/template-common.sh"

SRC="$VM_DIR/src"
PROJECT_DIR="/opt/peekaboo"
GAME="my-game"
SERVER="prod-1"

log() { common_log "$@"; }
export DEBIAN_FRONTEND=noninteractive

grow_root
stop_default_suite
log "stopping and disabling the native Peekaboo service"
systemctl disable --now peekaboo.service 2>/dev/null || true
systemctl disable --now peekaboo-vm-agent-relay.service 2>/dev/null || true
if ! systemctl is-active --quiet peekaboo.service; then
  : # stopped as required
else
  echo "[$LOG_TAG] ERROR: native Peekaboo is still active" >&2
  exit 1
fi

write_docker_daemon
check_compose_version
install_host_tools /run/my-game
copy_template_files
prepare_game_runtime_image

if ! command -v nsenter >/dev/null 2>&1; then
  apt-get update >/dev/null
  apt-get install -y --no-install-recommends util-linux >/dev/null
fi

log "building the Peekaboo image from the repository Dockerfile"
test -f "$SRC/Dockerfile"
docker build --build-arg VERSION=vm-test --build-arg REVISION=vmtest \
  -t peekaboo:local "$SRC" >/dev/null

log "copying the Compose files to $PROJECT_DIR"
rm -rf "$PROJECT_DIR"
install -d -m 0755 "$PROJECT_DIR"
install -m 0644 "$SRC/docker-compose.yml" "$PROJECT_DIR/docker-compose.yml"
install -m 0644 "$SRC/docker-compose.helper.yml" "$PROJECT_DIR/docker-compose.helper.yml"
install -m 0644 "$SRC/docker-compose.shared-network.yml" "$PROJECT_DIR/docker-compose.shared-network.yml"
cat >"$PROJECT_DIR/.env" <<'ENV'
TS_AUTHKEY=
TAILSCALE_HOST=peekaboo.example.ts.net
PEEKABOO_ADMIN=admin@example.com
PEEKABOO_IMAGE=peekaboo:local
COMPOSE_FILE=docker-compose.yml:docker-compose.helper.yml:docker-compose.shared-network.yml
PEEKABOO_NETWORK=peekaboo
EXTRA_CONFIG='
[games.my-game]
containerized = true
web_origins = []
'
ENV
chmod 0600 "$PROJECT_DIR/.env"

log "starting Peekaboo Compose services on the shared network (without tailscale)"
(cd "$PROJECT_DIR" && docker compose up -d --wait --wait-timeout 180 \
  net peekaboo relay backup)

NET_CID="$(cd "$PROJECT_DIR" && docker compose ps -q net)"
NET_PID="$(docker inspect --format '{{.State.Pid}}' "$NET_CID")"
admin_health() {
  nsenter -t "$NET_PID" -n curl -fsS --max-time 3 \
    -H "Host: peekaboo.example.ts.net:8443" \
    -H "Tailscale-User-Login: admin@example.com" \
    http://127.0.0.1:8787/healthz >/dev/null 2>&1
}
for _ in $(seq 1 90); do
  if admin_health; then
    break
  fi
  sleep 1
done
if ! admin_health; then
  echo "[$LOG_TAG] ERROR: Docker Peekaboo did not become healthy" >&2
  (cd "$PROJECT_DIR" && docker compose logs --tail 80 peekaboo >&2) || true
  exit 1
fi

log "registering my-game, manifest and server key in the Docker Peekaboo"
cat >"$VM_DIR/my-game.json" <<'JSON'
{"manifest_version":1,"game_id":"my-game","display_name":"My Game"}
JSON
chmod 0644 "$VM_DIR/my-game.json"
(cd "$PROJECT_DIR" && docker compose exec -T peekaboo peekaboo game add \
  --id "$GAME" --name "My Game" >/dev/null)
(cd "$PROJECT_DIR" && docker compose cp "$VM_DIR/my-game.json" peekaboo:/tmp/peekaboo.json >/dev/null)
(cd "$PROJECT_DIR" && docker compose exec -T peekaboo peekaboo manifest add \
  --game "$GAME" /tmp/peekaboo.json >/dev/null)
NEW_KEY="$VM_DIR/docker-my-game.prod-1.key.json.new"
rm -f "$NEW_KEY"
(cd "$PROJECT_DIR" && umask 077 && docker compose exec -T peekaboo peekaboo server add \
  --game "$GAME" --id "$SERVER" --kind dedicated --if-missing >"$NEW_KEY")
if grep -q '"secret":' "$NEW_KEY"; then
  mv "$NEW_KEY" "$VM_DIR/docker-my-game.prod-1.key.json"
else
  rm -f "$NEW_KEY"
  echo "[$LOG_TAG] ERROR: Docker Peekaboo server add did not return a key" >&2
  exit 1
fi
install -d -m 0700 -o root -g root /etc/peekaboo/keys
install -m 0640 -o root -g "$GAME_UID" \
  "$VM_DIR/docker-my-game.prod-1.key.json" "$KEY_FILE"
rm -f "$VM_DIR/docker-my-game.prod-1.key.json"

log "filling /opt/game-host/.env values (PEEKABOO_URL stays the template default)"
# PEEKABOO_URL is left as the shipped ws://peekaboo:18788/v1/server value.
set_env_values "$HOST_DIR/.env" \
  "COMPOSE_PROJECT_NAME=game-host" \
  "GAME_ID=my-game" \
  "SERVER_ID=prod-1" \
  "PEEKABOO_NETWORK=peekaboo" \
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

log "registering the release adapter and refreshing helper writable paths"
install_release_adapter "$GAME" "$SERVER"
"$INSTALLER" --binary "$CTL_BIN" --yes --helper-user 10001 \
  --game-user "$GAME_UID" --run-dir /run/my-game >/dev/null
if ! grep -q '/var/lib/peekaboo-releases/my-game.prod-1' \
  /etc/systemd/system/peekaboo-ctl@.service.d/10-readwrite-paths.conf; then
  echo "[$LOG_TAG] ERROR: helper ReadWritePaths lacks the release root" >&2
  exit 1
fi
systemctl enable --now peekaboo-release-tick@my-game.prod-1.timer

log "docker setup complete"
