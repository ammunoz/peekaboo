#!/usr/bin/env bash
# Shared guest setup helpers for the host-template, Docker, and update phases.
# Source this file; callers set LOG_TAG and log() first.

VM_DIR="${VM_DIR:-/opt/peekaboo-vm}"
TEMPLATE_SRC="${TEMPLATE_SRC:-$VM_DIR/deploy/host-template}"
INSTALLER="${INSTALLER:-$VM_DIR/deploy/install-docker-host.sh}"
CTL_BIN="${CTL_BIN:-$VM_DIR/bin/peekaboo-ctl}"
CTL="${CTL:-/usr/local/bin/peekaboo-ctl}"
PEEKABOO="${PEEKABOO:-/opt/peekaboo/bin/peekaboo}"
CONFIG="${CONFIG:-/etc/peekaboo/peekaboo-vm.toml}"
DB_DIR="${DB_DIR:-/var/lib/peekaboo}"
HOST_DIR="${HOST_DIR:-/opt/game-host}"
KEY_FILE="${KEY_FILE:-/etc/peekaboo/keys/my-game.prod-1.json}"
GAME_UID="${GAME_UID:-10002}"
LOG_TAG="${LOG_TAG:-vm-template-setup}"

common_log() { printf '[%s] %s\n' "$LOG_TAG" "$*"; }

grow_root() {
  local root_src disk_name part_num
  root_src="$(findmnt -n -o SOURCE / || true)"
  if [ -b "$root_src" ] && command -v growpart >/dev/null 2>&1; then
    disk_name="$(lsblk -no PKNAME "$root_src" 2>/dev/null | head -n 1 || true)"
    part_num="$(cat "/sys/class/block/$(basename "$root_src")/partition" 2>/dev/null || true)"
    if [ -n "$disk_name" ] && [ -n "$part_num" ]; then
      growpart "/dev/$disk_name" "$part_num" >/dev/null 2>&1 || true
      resize2fs "$root_src" >/dev/null 2>&1 || true
    fi
  fi
  df -h / | tail -n 1
}

stop_default_suite() {
  common_log "stopping the default minimal-game suite"
  systemctl disable --now peekaboo-release-tick@minimal-game.prod-1.timer 2>/dev/null || true
  if [ -f "$HOST_DIR/docker-compose.yml" ] && [ -f /var/lib/peekaboo-releases/minimal-game.prod-1/release.env ]; then
    docker compose -p game-host --env-file "$HOST_DIR/.env" \
      --env-file /var/lib/peekaboo-releases/minimal-game.prod-1/release.env \
      -f "$HOST_DIR/docker-compose.yml" down >/dev/null 2>&1 || true
  fi
  local old_ids
  old_ids="$(docker ps -aq --filter label=com.docker.compose.project=game-host 2>/dev/null || true)"
  if [ -n "$old_ids" ]; then
    # shellcheck disable=SC2086
    docker rm -f $old_ids >/dev/null 2>&1 || true
  fi
}

write_docker_daemon() {
  common_log "writing /etc/docker/daemon.json from the guide and restarting Docker"
  cat >/etc/docker/daemon.json <<'JSON'
{
  "live-restore": true,
  "log-driver": "json-file",
  "log-opts": {"max-size": "10m", "max-file": "3"}
}
JSON
  systemctl restart docker
  for _ in $(seq 1 60); do
    if docker info >/dev/null 2>&1; then
      break
    fi
    sleep 1
  done
  docker info >/dev/null 2>&1 || {
    echo "[$LOG_TAG] ERROR: Docker did not restart" >&2
    exit 1
  }
}

install_host_tools() {
  local run_dir="$1"
  common_log "installing host tools with the repository installer for $run_dir"
  "$INSTALLER" --binary "$CTL_BIN" --yes --helper-user 10001 \
    --game-user "$GAME_UID" --run-dir "$run_dir" >/dev/null
  test -d "$run_dir"
}

copy_template_files() {
  common_log "copying the real host template to $HOST_DIR"
  rm -rf "$HOST_DIR"
  install -d -m 0755 "$HOST_DIR" /etc/peekaboo/releases.d
  cp -a "$TEMPLATE_SRC/." "$HOST_DIR/"
  install -m 0600 "$TEMPLATE_SRC/.env.example" "$HOST_DIR/.env"
  install -m 0644 "$TEMPLATE_SRC/release.toml.example" \
    /etc/peekaboo/releases.d/my-game.prod-1.toml

  common_log "adding tls internal to the guest Caddyfile copy and test hostnames to /etc/hosts"
  python3 - "$HOST_DIR/Caddyfile" "$HOST_DIR/telemetry-site.caddy" <<'PY'
import pathlib
import sys

path = pathlib.Path(sys.argv[1])
tel = pathlib.Path(sys.argv[2])
text = path.read_text(encoding="utf-8")
needle_game = "(game_site) {\n\t{args[0]} {\n"
if text.count(needle_game) != 1:
    raise SystemExit("template Caddyfile game site block not found")
text = text.replace(needle_game, needle_game + "\t\ttls internal\n", 1)
path.write_text(text, encoding="utf-8")
tel_text = tel.read_text(encoding="utf-8")
needle_tel = "{$PEEKABOO_TELEMETRY_HOST} {\n"
if tel_text.count(needle_tel) != 1:
    raise SystemExit("template telemetry site block not found")
tel.write_text(tel_text.replace(needle_tel, needle_tel + "\t\ttls internal\n", 1), encoding="utf-8")
PY
  if ! grep -q 'game.example.com' /etc/hosts; then
    printf '127.0.0.1 game.example.com telemetry.example.com staging.example.com\n' >>/etc/hosts
  fi
  cat >/etc/systemd/system/peekaboo-vm-hostnames.service <<'UNIT'
[Unit]
Description=Add VM template hostnames to /etc/hosts
After=cloud-final.service

[Service]
Type=oneshot
ExecStart=/bin/sh -c 'grep -q game.example.com /etc/hosts || printf "127.0.0.1 game.example.com telemetry.example.com staging.example.com\n" >> /etc/hosts'
RemainAfterExit=yes

[Install]
WantedBy=cloud-init.target
UNIT
  systemctl daemon-reload
  systemctl enable --now peekaboo-vm-hostnames.service
}

# set_env_values FILE KEY=VALUE ...
set_env_values() {
  local file="$1"
  shift
  python3 - "$file" "$@" <<'PY'
import pathlib
import sys

path = pathlib.Path(sys.argv[1])
values = {}
order = []
for item in sys.argv[2:]:
    key, value = item.split("=", 1)
    values[key] = value
    order.append(key)
lines = path.read_text(encoding="utf-8").splitlines()
seen = set()
out = []
for line in lines:
    key = line.split("=", 1)[0] if "=" in line and not line.lstrip().startswith("#") else ""
    if key in values:
        out.append(f"{key}={values[key]}")
        seen.add(key)
    else:
        out.append(line)
for key in order:
    if key not in seen:
        out.append(f"{key}={values[key]}")
path.write_text("\n".join(out) + "\n", encoding="utf-8")
PY
}

prepare_game_runtime_image() {
  common_log "starting the local registry and building the runtime image from Dockerfile.game"
  docker pull registry:2 >/dev/null
  docker rm -f peekaboo-vm-registry >/dev/null 2>&1 || true
  docker run -d --restart unless-stopped --name peekaboo-vm-registry \
    -p 127.0.0.1:5000:5000 registry:2 >/dev/null
  for _ in $(seq 1 30); do
    if curl -fsS --max-time 2 http://127.0.0.1:5000/v2/ >/dev/null 2>&1; then
      break
    fi
    sleep 0.5
  done
  curl -fsS --max-time 2 http://127.0.0.1:5000/v2/ >/dev/null
  docker build -f "$HOST_DIR/Dockerfile.game" \
    -t 127.0.0.1:5000/my-game-runtime:1 "$HOST_DIR" >/dev/null
  docker push 127.0.0.1:5000/my-game-runtime:1 >/dev/null
  RUNTIME_REF="$(docker inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' \
    127.0.0.1:5000/my-game-runtime:1 | head -n 1)"
  case "$RUNTIME_REF" in
    127.0.0.1:5000/my-game-runtime@sha256:*) ;;
    *)
      echo "[$LOG_TAG] ERROR: could not read pushed runtime digest: $RUNTIME_REF" >&2
      exit 1
      ;;
  esac
  docker pull "$RUNTIME_REF" >/dev/null
}

pull_caddy_image() {
  local caddy_image
  caddy_image="$(sed -n 's/^CADDY_IMAGE=//p' "$HOST_DIR/.env" | head -n 1)"
  docker pull "$caddy_image" >/dev/null
}

install_release_adapter() {
  local game="$1" server="$2"
  local tmp
  tmp="$(mktemp)"
  rm -f "$tmp"
  "$CTL" release adapter --game "$game" --server "$server" >"$tmp"
  "$CTL" adapter add "$tmp" >/dev/null
  rm -f "$tmp"
}

install_release_gate() {
  common_log "installing the SSH release gate and unprivileged deploy user"
  if ! id deploy >/dev/null 2>&1; then
    useradd --uid 1500 --create-home --shell /bin/bash deploy
  fi
  install -o root -g root -m 0755 "$TEMPLATE_SRC/release-gate" \
    /usr/local/sbin/peekaboo-release-gate
  install -o root -g root -m 0440 "$TEMPLATE_SRC/release-gate.sudoers" \
    /etc/sudoers.d/peekaboo-release-gate
  visudo -cf /etc/sudoers.d/peekaboo-release-gate >/dev/null
  install -d -m 0700 -o deploy -g deploy /home/deploy/.ssh
  if [ ! -f "$VM_DIR/ci-release-key" ]; then
    ssh-keygen -q -t ed25519 -N '' -C ci-release -f "$VM_DIR/ci-release-key"
  fi
  chmod 0600 "$VM_DIR/ci-release-key"
  printf 'restrict,command="/usr/local/sbin/peekaboo-release-gate" %s\n' \
    "$(cat "$VM_DIR/ci-release-key.pub")" >/home/deploy/.ssh/authorized_keys
  chown deploy:deploy /home/deploy/.ssh/authorized_keys
  chmod 0600 /home/deploy/.ssh/authorized_keys
  systemctl is-active --quiet ssh || systemctl enable --now ssh
}

check_compose_version() {
  local version
  version="$(docker compose version --short 2>/dev/null || true)"
  version="${version#v}"
  [ -n "$version" ] || {
    echo "[$LOG_TAG] ERROR: docker compose version unavailable" >&2
    exit 1
  }
  python3 - "$version" <<'PY'
import sys

def parts(v):
    out = []
    for piece in v.split("."):
        digits = "".join(ch for ch in piece if ch.isdigit())
        out.append(int(digits or 0))
    return out + [0, 0]

want, have = parts("2.24.4"), parts(sys.argv[1])
if have < want:
    raise SystemExit(f"[vm] ERROR: Docker Compose {sys.argv[1]} is older than 2.24.4")
PY
  common_log "Docker Compose version $version (>= 2.24.4)"
}
