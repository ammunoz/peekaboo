#!/usr/bin/env bash
# First-boot setup inside the VM. Runs from the payload ISO as root. Installs
# Docker from Docker's official Debian apt repository, the Docker-host tools
# with the repository installer, a local game image, a test release config and
# a native Peekaboo service wired to the root helper socket.
set -euo pipefail

PAYLOAD="${PAYLOAD_DIR:-/mnt/payload}"
VM_DIR="/opt/peekaboo-vm"
GAME="minimal-game"
SERVER="prod-1"
HELPER_UID="10001"
GAME_UID="10002"
DB_DIR="/var/lib/peekaboo"
CONFIG="/etc/peekaboo/peekaboo-vm.toml"

log() { printf '[vm-setup] %s\n' "$*"; }

export DEBIAN_FRONTEND=noninteractive

log "installing base packages and Docker from the official Debian repository"
if ! apt-get update; then
  echo "[vm-setup] ERROR: apt-get update failed; outbound network is required" >&2
  exit 1
fi
if ! apt-get install -y --no-install-recommends ca-certificates curl gnupg jq python3; then
  echo "[vm-setup] ERROR: could not install base packages" >&2
  exit 1
fi
install -m 0755 -d /etc/apt/keyrings
if ! curl -fsSL --retry 3 https://download.docker.com/linux/debian/gpg \
  -o /etc/apt/keyrings/docker.asc; then
  echo "[vm-setup] ERROR: could not download Docker's official apt signing key from download.docker.com; outbound network is required" >&2
  exit 1
fi
chmod a+r /etc/apt/keyrings/docker.asc
VERSION_CODENAME="$(sed -n 's/^VERSION_CODENAME=//p' /etc/os-release | head -n 1)"
if [ -z "$VERSION_CODENAME" ]; then
  echo "[vm-setup] ERROR: could not determine Debian codename from /etc/os-release" >&2
  exit 1
fi
if ! printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian %s stable\n' \
  "$(dpkg --print-architecture)" "${VERSION_CODENAME}" \
  >/etc/apt/sources.list.d/docker.list; then
  echo "[vm-setup] ERROR: could not write Docker's apt source list" >&2
  exit 1
fi
if ! apt-get update; then
  echo "[vm-setup] ERROR: apt-get update failed for Docker's official Debian repository; outbound network is required" >&2
  exit 1
fi
if ! apt-get install -y --no-install-recommends \
  docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin; then
  echo "[vm-setup] ERROR: could not install Docker Engine from Docker's official Debian repository" >&2
  exit 1
fi

if ! systemctl enable --now docker; then
  echo "[vm-setup] ERROR: Docker failed to start; outbound network and Docker's official apt repository are required" >&2
  exit 1
fi
for _ in $(seq 1 60); do
  if docker info >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
if ! docker info >/dev/null 2>&1; then
  echo "[vm-setup] ERROR: Docker is not usable after installation" >&2
  exit 1
fi

log "copying guest scripts and release fixtures"
rm -rf "$VM_DIR"
install -d -m 0755 "$VM_DIR" "$VM_DIR/releases" "$VM_DIR/image"
cp -a "$PAYLOAD/guest/." "$VM_DIR/"
cp -a "$PAYLOAD/releases/." "$VM_DIR/releases/"
cp -a "$PAYLOAD/deploy" "$VM_DIR/deploy"
cp -a "$PAYLOAD/bin" "$VM_DIR/bin"
install -m 0755 "$PAYLOAD/testgame" "$VM_DIR/testgame"
install -m 0755 "$PAYLOAD/bin/wsprobe" "$VM_DIR/wsprobe"
if [ -d "$PAYLOAD/source" ]; then
  rm -rf "$VM_DIR/src"
  cp -a "$PAYLOAD/source" "$VM_DIR/src"
fi
if [ -d "$PAYLOAD/examples" ]; then
  rm -rf "$VM_DIR/examples"
  cp -a "$PAYLOAD/examples" "$VM_DIR/examples"
fi
chmod 0755 "$VM_DIR"/*.sh "$VM_DIR"/*.py 2>/dev/null || true

log "building the local game image from scratch (no registry pull)"
install -m 0755 "$PAYLOAD/testgame" "$VM_DIR/image/testgame"
printf 'FROM scratch\nCOPY testgame /testgame\n' >"$VM_DIR/image/Dockerfile"
docker build -t peekaboo-vm-game:1 "$VM_DIR/image" >/dev/null

if ! getent group "$HELPER_UID" >/dev/null 2>&1; then
  groupadd --system --gid "$HELPER_UID" peekaboo
fi
if ! getent passwd "$HELPER_UID" >/dev/null 2>&1; then
  useradd --system --uid "$HELPER_UID" --gid "$HELPER_UID" \
    --home-dir "$DB_DIR" --no-create-home --shell /usr/sbin/nologin peekaboo
fi
install -d -o peekaboo -g peekaboo -m 0700 "$DB_DIR" /var/backups/peekaboo
install -d -o root -g root -m 0755 /opt/peekaboo/bin
install -o root -g root -m 0755 "$PAYLOAD/bin/peekaboo" /opt/peekaboo/bin/peekaboo

log "installing Docker-host tools with the repository installer (unattended)"
"$PAYLOAD/deploy/install-docker-host.sh" \
  --binary "$PAYLOAD/bin/peekaboo-ctl" \
  --yes --helper-user "$HELPER_UID" --game-user "$GAME_UID" --run-dir /run/minimal-game
install -d -o root -g root -m 0755 /etc/peekaboo/releases.d /opt/game-host
cat >"/etc/peekaboo/releases.d/minimal-game.prod-1.toml" <<'EOF'
game_id = "minimal-game"
server_id = "prod-1"
root = "/var/lib/peekaboo-releases/minimal-game.prod-1"
lock_file = "/var/lib/peekaboo-releases/minimal-game.prod-1/lock"
hold_file = "/var/lib/peekaboo-releases/minimal-game.prod-1/hold"
keep = 5
web = true

[limits]
archive_bytes = 536870912
file_bytes = 268435456
files = 256

[game]
status_file = "/run/minimal-game/status.json"
status_max_age = "10s"
drain_file = "/run/minimal-game/drain"
drain_timeout = "5s"
stop_file = "/run/minimal-game/stop"
stop_timeout = "5s"

[compose]
project = "game-host"
directory = "/opt/game-host"
files = ["docker-compose.yml"]
env_file = ".env"
service = "game"
health_timeout = "15s"
EOF
chmod 0644 "/etc/peekaboo/releases.d/minimal-game.prod-1.toml"

cat >"/opt/game-host/docker-compose.yml" <<'EOF'
services:
  game:
    image: peekaboo-vm-game:1
    pull_policy: never
    restart: unless-stopped
    user: "10002:10002"
    stop_grace_period: 10s
    network_mode: host
    environment:
      MATCH_SECONDS: "30"
      PEEKABOO_AUTH_KEY_FILE: /run/secrets/peekaboo-key.json
      PEEKABOO_URL: ws://127.0.0.1:8788/v1/server
      PEEKABOO_GAME_ID: minimal-game
      PEEKABOO_SERVER_ID: prod-1
    volumes:
      - type: bind
        source: /var/lib/peekaboo-releases/minimal-game.prod-1/releases/${GAME_RELEASE_ID}/server
        target: /release
        read_only: true
        bind:
          create_host_path: false
      - type: bind
        source: /run/minimal-game
        target: /run/minimal-game
        bind:
          create_host_path: false
      - type: bind
        source: /opt/game-host/peekaboo-key.json
        target: /run/secrets/peekaboo-key.json
        read_only: true
        bind:
          create_host_path: false
    command: ["/release/game"]
EOF
printf '# Compose environment for the VM game host (release id comes from release.env).\n' >/opt/game-host/.env
chmod 0644 /opt/game-host/docker-compose.yml /opt/game-host/.env

log "registering the release adapter and refreshing helper writable paths"
/usr/local/bin/peekaboo-ctl release adapter --game "$GAME" --server "$SERVER" >/tmp/vm-adapter.toml
/usr/local/bin/peekaboo-ctl adapter add /tmp/vm-adapter.toml >/dev/null
rm -f /tmp/vm-adapter.toml
"$PAYLOAD/deploy/install-docker-host.sh" \
  --binary "$PAYLOAD/bin/peekaboo-ctl" \
  --yes --helper-user "$HELPER_UID" --game-user "$GAME_UID" --run-dir /run/minimal-game >/dev/null
if ! grep -q "/var/lib/peekaboo-releases/minimal-game.prod-1" \
  /etc/systemd/system/peekaboo-ctl@.service.d/10-readwrite-paths.conf; then
  echo "[vm-setup] ERROR: helper ReadWritePaths lacks the release root" >&2
  exit 1
fi
# The native service runs as the game user and reads the release configs.
chgrp -R peekaboo /etc/peekaboo
chmod -R g+rX /etc/peekaboo
# The installer's tmpfiles entry keeps the peekaboo group when it exists, so
# the native service can still read /etc/peekaboo after a reboot.

cat >"$CONFIG" <<EOF
dev = true

[listen]
admin = "127.0.0.1:8787"
agent = "127.0.0.1:8788"
ingest = "127.0.0.1:8789"

[db]
path = "$DB_DIR/peekaboo.db"

[retention]
raw_days = 90
feedback_days = 365

[backup]
dir = "/var/backups/peekaboo"
keep_daily = 1

[games.$GAME]
web_origins = []
EOF
chmod 0644 "$CONFIG"
printf '# Empty role grants for the VM test (dev grants come from the command line).\n' \
  >/etc/peekaboo/roles.toml
chmod 0644 /etc/peekaboo/roles.toml

cat >/etc/systemd/system/peekaboo.service <<'EOF'
[Unit]
Description=Peekaboo LiveOps dashboard (VM test)
After=network.target

[Service]
Type=simple
User=peekaboo
Group=peekaboo
ExecStart=/opt/peekaboo/bin/peekaboo serve --dev --dev-auth vm:owner --dev-login vm --config /etc/peekaboo/peekaboo-vm.toml
Restart=on-failure
RestartSec=2s
Environment=HOME=/var/lib/peekaboo

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now peekaboo.service

for _ in $(seq 1 60); do
  if curl -fsS --max-time 2 http://127.0.0.1:8787/healthz >/dev/null 2>&1; then
    break
  fi
  if ! systemctl is-active --quiet peekaboo.service; then
    break
  fi
  sleep 0.5
done
if ! curl -fsS --max-time 2 http://127.0.0.1:8787/healthz >/dev/null 2>&1; then
  echo "[vm-setup] ERROR: Peekaboo service did not become healthy" >&2
  systemctl status peekaboo.service --no-pager >&2 || true
  journalctl -u peekaboo.service -n 50 --no-pager >&2 || true
  exit 1
fi

runuser -u peekaboo -- env HOME="$DB_DIR" /opt/peekaboo/bin/peekaboo \
  game add --id "$GAME" --name "Minimal Game" --config "$CONFIG" >/dev/null
runuser -u peekaboo -- env HOME="$DB_DIR" /opt/peekaboo/bin/peekaboo \
  server add --game "$GAME" --id "$SERVER" --kind dedicated \
  --key-out "$DB_DIR/vm-key.json" --config "$CONFIG" >/dev/null
install -o root -g "$GAME_UID" -m 0640 "$DB_DIR/vm-key.json" \
  /opt/game-host/peekaboo-key.json
rm -f "$DB_DIR/vm-key.json"

log "setup complete"
