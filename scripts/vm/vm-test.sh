#!/usr/bin/env bash
# Run the game-release VM test suite in a Debian cloud image under qemu/KVM.
# Not part of `make check` or required CI jobs. Needs qemu-system-x86_64,
# qemu-img, /dev/kvm (or VM_TEST_ALLOW_TCG=1), cloud-localds, genisoimage,
# ssh, curl, Go and Python 3. See scripts/vm/README.md.
set -euo pipefail

REPO="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)"
readonly REPO
cd "$REPO"

readonly IMAGE_URL="https://cloud.debian.org/images/cloud/trixie/20261217-2695/debian-13-genericcloud-amd64-20261217-2695.qcow2"
readonly IMAGE_SHA256="439392024a2d372cd83d32f115196f3eec70436ae98a5d3adbf3f9232b1b4369"

CACHE_DIR="${VM_TEST_CACHE:-${TMPDIR:-/tmp}/peekaboo-vm-cache}"
KEEP="${VM_TEST_KEEP:-0}"
SKIP_DOWNLOAD="${VM_TEST_SKIP_DOWNLOAD:-0}"
ALLOW_TCG="${VM_TEST_ALLOW_TCG:-0}"
KILL_ITERATIONS="${VM_TEST_KILL_ITERATIONS:-20}"
TEMPLATE_FLAG="${VM_TEST_TEMPLATE:-0}"
DOCKER_FLAG="${VM_TEST_DOCKER:-0}"
UPDATE_DOCKER_FLAG="${VM_TEST_UPDATE_DOCKER:-0}"
HOST_FIXES_FLAG="${VM_TEST_HOST_FIXES:-0}"
CLEAN_DOCKER_FLAG="${VM_TEST_CLEAN_DOCKER:-0}"
EXAMPLE_ARCHIVE="${VM_TEST_EXAMPLE_ARCHIVE:-}"
VM_MEM_WAS_SET=0
[ -z "${VM_TEST_MEM:-}" ] || VM_MEM_WAS_SET=1
VM_CPUS_WAS_SET=0
[ -z "${VM_TEST_CPUS:-}" ] || VM_CPUS_WAS_SET=1
VM_MEM="${VM_TEST_MEM:-2048}"
VM_CPUS="${VM_TEST_CPUS:-2}"
GO_BIN="${GO:-}"

WORK=""
QEMU_PID=""
SSH_PID=""
SSH_PORT=""
SSH_KEY=""
SEED_ISO=""
CLEAN_SEED_ISO=""
PAYLOAD_ISO=""

usage() {
  cat <<'EOF'
Usage: scripts/vm/vm-test.sh

Runs the VM release test suite. Environment:
  VM_TEST_KEEP=1                 keep the overlay, ISO, logs and SSH key
  VM_TEST_KILL_ITERATIONS=N      number of kill-during-apply iterations (default 20; 0 skips)
  VM_TEST_CACHE=DIR              image cache directory (default ${TMPDIR:-/tmp}/peekaboo-vm-cache)
  VM_TEST_SKIP_DOWNLOAD=1        use only an already cached, checksummed image
  VM_TEST_ALLOW_TCG=1            allow slow TCG emulation when KVM is unavailable
  VM_TEST_TEMPLATE=1             also test the deploy/host-template host (default 0)
  VM_TEST_DOCKER=1               also test Peekaboo itself in Docker Compose (default 0)
  VM_TEST_UPDATE_DOCKER=1        also run scripts/test-update-docker.sh unchanged (default 0)
  VM_TEST_HOST_FIXES=1           also test installer group, operator and egress features (default 0)
  VM_TEST_CLEAN_DOCKER=1         also test a Docker-only install on the pristine base image (default 0)
  VM_TEST_EXAMPLE_ARCHIVE=FILE   with VM_TEST_TEMPLATE=1: deploy this real example archive
  VM_TEST_MEM=MB                 guest RAM (default 2048; 3072 optional, 4096 Docker/update)
  VM_TEST_CPUS=N                 guest CPUs (default 2; 4 with an optional phase)
  VM_TEST_SSH_PORT=PORT          fixed loopback SSH port (default: a free port per boot)

The first boot needs outbound network access to the Debian and Docker official
apt repositories (https://download.docker.com/linux/debian). Optional phases
also pull public images and build Dockerfiles in the guest. A failed download
fails the run with a clear error.
EOF
}

log() { printf '[vm-test] %s\n' "$*"; }
die() {
  printf '[vm-test] ERROR: %s\n' "$*" >&2
  exit 1
}

while [ $# -gt 0 ]; do
  case "$1" in
    -h | --help)
      usage
      exit 0
      ;;
    *)
      printf '[vm-test] ERROR: unknown argument: %s\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

case "$KEEP" in 0 | 1) ;; *) die "VM_TEST_KEEP must be 0 or 1" ;; esac
case "$SKIP_DOWNLOAD" in 0 | 1) ;; *) die "VM_TEST_SKIP_DOWNLOAD must be 0 or 1" ;; esac
case "$ALLOW_TCG" in 0 | 1) ;; *) die "VM_TEST_ALLOW_TCG must be 0 or 1" ;; esac
case "$TEMPLATE_FLAG" in 0 | 1) ;; *) die "VM_TEST_TEMPLATE must be 0 or 1" ;; esac
case "$DOCKER_FLAG" in 0 | 1) ;; *) die "VM_TEST_DOCKER must be 0 or 1" ;; esac
case "$UPDATE_DOCKER_FLAG" in 0 | 1) ;; *) die "VM_TEST_UPDATE_DOCKER must be 0 or 1" ;; esac
case "$HOST_FIXES_FLAG" in 0 | 1) ;; *) die "VM_TEST_HOST_FIXES must be 0 or 1" ;; esac
case "$CLEAN_DOCKER_FLAG" in 0 | 1) ;; *) die "VM_TEST_CLEAN_DOCKER must be 0 or 1" ;; esac
if [ -n "$EXAMPLE_ARCHIVE" ]; then
  [ "$TEMPLATE_FLAG" = "1" ] || die "VM_TEST_EXAMPLE_ARCHIVE requires VM_TEST_TEMPLATE=1"
  [ -f "$EXAMPLE_ARCHIVE" ] || die "VM_TEST_EXAMPLE_ARCHIVE is not a readable file: $EXAMPLE_ARCHIVE"
fi
OPTIONAL_PHASE=0
if [ "$TEMPLATE_FLAG" = "1" ] || [ "$DOCKER_FLAG" = "1" ] || [ "$UPDATE_DOCKER_FLAG" = "1" ] || [ "$HOST_FIXES_FLAG" = "1" ] || [ "$CLEAN_DOCKER_FLAG" = "1" ]; then
  OPTIONAL_PHASE=1
fi
if [ "$OPTIONAL_PHASE" = "1" ]; then
  if [ "$DOCKER_FLAG" = "1" ] || [ "$UPDATE_DOCKER_FLAG" = "1" ]; then
    [ "$VM_MEM_WAS_SET" = "1" ] || VM_MEM=4096
  else
    [ "$VM_MEM_WAS_SET" = "1" ] || VM_MEM=3072
  fi
  [ "$VM_CPUS_WAS_SET" = "1" ] || VM_CPUS=4
fi
DISK_GIB=0
if [ "$DOCKER_FLAG" = "1" ] || [ "$UPDATE_DOCKER_FLAG" = "1" ]; then
  DISK_GIB=12
fi
if [ -n "$EXAMPLE_ARCHIVE" ] && [ "$DISK_GIB" -lt 8 ]; then
  DISK_GIB=8
fi
if [ "$TEMPLATE_FLAG" = "1" ] && [ "$DISK_GIB" -lt 6 ]; then
  DISK_GIB=6
fi
if [ "$CLEAN_DOCKER_FLAG" = "1" ] && [ "$DISK_GIB" -lt 6 ]; then
  DISK_GIB=6
fi
[[ "$KILL_ITERATIONS" =~ ^[0-9]+$ ]] || die "VM_TEST_KILL_ITERATIONS must be a non-negative integer"
[[ "$VM_MEM" =~ ^[0-9]+$ ]] && [ "$VM_MEM" -ge 1024 ] || die "VM_TEST_MEM must be an integer >= 1024"
[[ "$VM_CPUS" =~ ^[0-9]+$ ]] && [ "$VM_CPUS" -ge 1 ] || die "VM_TEST_CPUS must be an integer >= 1"

require_tool() {
  local tool="$1"
  command -v "$tool" >/dev/null 2>&1 || die "required tool not found: $tool"
}
for tool in qemu-system-x86_64 qemu-img cloud-localds genisoimage ssh ssh-keygen curl sha256sum python3 awk sed tar; do
  require_tool "$tool"
done
if [ -z "$GO_BIN" ]; then
  if command -v go >/dev/null 2>&1; then
    GO_BIN="$(command -v go)"
  elif [ -x "$HOME/.local/go/bin/go" ]; then
    GO_BIN="$HOME/.local/go/bin/go"
  else
    die "Go toolchain not found (set GO=/path/to/go)"
  fi
fi

if [ -c /dev/kvm ] && [ -r /dev/kvm ] && [ -w /dev/kvm ]; then
  ACCEL="kvm"
  CPU_MODEL="host"
else
  if [ "$ALLOW_TCG" = "1" ]; then
    ACCEL="tcg"
    CPU_MODEL="max"
    log "KVM unavailable; using TCG emulation (slow)"
  else
    die "KVM is unavailable (/dev/kvm missing or not accessible); install KVM or set VM_TEST_ALLOW_TCG=1 to run under TCG"
  fi
fi

mkdir -p -- "$CACHE_DIR"
CACHE_IMAGE="$CACHE_DIR/debian-13-genericcloud-amd64-${IMAGE_SHA256}.qcow2"

verify_image() {
  local file="$1" actual
  [ -f "$file" ] || return 1
  actual="$(sha256sum "$file" | awk '{ print $1 }')"
  [ "$actual" = "$IMAGE_SHA256" ]
}

if verify_image "$CACHE_IMAGE"; then
  log "using cached Debian cloud image ${CACHE_IMAGE}"
else
  if [ -e "$CACHE_IMAGE" ]; then
    die "cached image ${CACHE_IMAGE} does not match pinned SHA-256 ${IMAGE_SHA256}; remove it or use another VM_TEST_CACHE"
  fi
  if [ "$SKIP_DOWNLOAD" = "1" ]; then
    die "VM_TEST_SKIP_DOWNLOAD=1 but no checksummed image is cached at ${CACHE_IMAGE}"
  fi
  log "downloading Debian 13 genericcloud amd64 image (326 MiB)"
  tmp_image="${CACHE_IMAGE}.part.$$"
  if ! curl -fSL --retry 3 -o "$tmp_image" "$IMAGE_URL"; then
    rm -f -- "$tmp_image"
    die "could not download ${IMAGE_URL}; the VM test needs this image and outbound network"
  fi
  actual="$(sha256sum "$tmp_image" | awk '{ print $1 }')"
  if [ "$actual" != "$IMAGE_SHA256" ]; then
    rm -f -- "$tmp_image"
    die "downloaded image SHA-256 ${actual} does not match pinned ${IMAGE_SHA256}"
  fi
  mv -f -- "$tmp_image" "$CACHE_IMAGE"
  log "image checksum verified: ${IMAGE_SHA256}"
fi

WORK="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-vm-test.XXXXXX")"
readonly WORK
SSH_KEY="$WORK/id_ed25519"
SEED_ISO="$WORK/seed.iso"
CLEAN_SEED_ISO="$WORK/clean-seed.iso"
PAYLOAD_ISO="$WORK/payload.iso"

stop_qemu() {
  if [ -n "$QEMU_PID" ]; then
    if kill -0 "$QEMU_PID" 2>/dev/null; then
      kill -9 "$QEMU_PID" 2>/dev/null || true
      for _ in $(seq 1 50); do
        kill -0 "$QEMU_PID" 2>/dev/null || break
        sleep 0.1
      done
    fi
    QEMU_PID=""
  fi
}

cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  set +e
  if [ -n "$SSH_PID" ] && kill -0 "$SSH_PID" 2>/dev/null; then
    kill -9 "$SSH_PID" 2>/dev/null
    wait "$SSH_PID" 2>/dev/null
  fi
  stop_qemu
  if [ "$rc" -ne 0 ] && [ -n "$WORK" ] && [ -d "$WORK" ]; then
    echo "[vm-test] ---- failure diagnostics ----" >&2
    for f in "$WORK/serial.log" "$WORK/serial-clean-docker-setup.log" "$WORK/guest-setup.log" "$WORK/clean-docker-setup.log" "$WORK/guest-tests.log" "$WORK/guest-journal.log" "$WORK/apply.log"; do
      if [ -f "$f" ]; then
        echo "[vm-test] --- $f (tail) ---" >&2
        tail -n 80 "$f" >&2 || true
      fi
    done
  fi
  if [ -n "$WORK" ] && [ -d "$WORK" ]; then
    if [ "$KEEP" = "1" ]; then
      echo "[vm-test] kept work directory: $WORK"
    else
      rm -rf -- "$WORK"
    fi
  fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

pick_port() {
  if [ -n "${VM_TEST_SSH_PORT:-}" ]; then
    printf '%s' "$VM_TEST_SSH_PORT"
    return 0
  fi
  python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()'
}

ssh_cmd() {
  ssh -i "$SSH_KEY" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
    -o LogLevel=ERROR -o ConnectTimeout=3 -o BatchMode=yes \
    -o ServerAliveInterval=5 -p "$SSH_PORT" root@127.0.0.1 "$@"
}

start_qemu() {
  local overlay="$1" serial_log="$2"
  stop_qemu
  SSH_PORT="$(pick_port)"
  rm -f -- "$WORK/qemu.pid"
  if ! qemu-system-x86_64 \
    -name peekaboo-vm-test \
    -machine q35 -accel "$ACCEL" -cpu "$CPU_MODEL" \
    -smp "$VM_CPUS" -m "$VM_MEM" \
    -drive "file=$overlay,if=virtio,format=qcow2" \
    -drive "file=$SEED_ISO,media=cdrom,readonly=on" \
    -drive "file=$PAYLOAD_ISO,media=cdrom,readonly=on" \
    -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:${SSH_PORT}-:22" \
    -device virtio-net-pci,netdev=net0 \
    -display none -serial "file:$serial_log" -monitor none \
    -daemonize -pidfile "$WORK/qemu.pid"; then
    die "qemu-system-x86_64 failed to start (accel=$ACCEL)"
  fi
  QEMU_PID="$(cat "$WORK/qemu.pid")"
  cp -f -- "$serial_log" "$WORK/serial-last.log" 2>/dev/null || true
}

wait_ssh() {
  local timeout="$1" remote="$2" desc="$3"
  local deadline=$((SECONDS + timeout))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if ! kill -0 "$QEMU_PID" 2>/dev/null; then
      echo "[vm-test] qemu exited before: $desc" >&2
      return 1
    fi
    if ssh_cmd "$remote" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  echo "[vm-test] timed out waiting for: $desc" >&2
  return 1
}

guest_logs() {
  local label="$1"
  ssh_cmd "cat /var/log/peekaboo-vm-tests.log 2>/dev/null || true" >"$WORK/guest-tests.log" 2>/dev/null || true
  if [ -s "$WORK/guest-tests.log" ]; then
    echo "[vm-test] --- guest tests log ($label) ---" >&2
    tail -n 120 "$WORK/guest-tests.log" >&2 || true
  fi
  ssh_cmd "journalctl -u 'peekaboo-release@*' -u 'peekaboo-ctl@*' -u peekaboo.service -u docker -n 60 --no-pager 2>/dev/null || true" >"$WORK/guest-journal.log" 2>/dev/null || true
  if [ -s "$WORK/guest-journal.log" ]; then
    echo "[vm-test] --- guest journal ($label) ---" >&2
    tail -n 80 "$WORK/guest-journal.log" >&2 || true
  fi
}

run_guest_script() {
  local name="$1" label="$2"
  if ! ssh_cmd "/opt/peekaboo-vm/guest-tests.sh $name"; then
    echo "[vm-test] FAIL: guest tests $label failed" >&2
    guest_logs "$label"
    return 1
  fi
}

run_template_script() {
  local name="$1" label="$2"
  if ! ssh_cmd "/opt/peekaboo-vm/template-tests.sh $name"; then
    echo "[vm-test] FAIL: guest template tests $label failed" >&2
    guest_logs "template-$label"
    return 1
  fi
}

run_script() {
  local path="$1" arg="$2" label="$3"
  if ! ssh_cmd "$path${arg:+ $arg}"; then
    echo "[vm-test] FAIL: guest script ${path##*/} ${arg} failed" >&2
    guest_logs "$label"
    return 1
  fi
}

clone_base_overlay() {
  local name="$1" out
  out="$WORK/phase-${name}.qcow2"
  rm -f -- "$out"
  qemu-img create -f qcow2 -F qcow2 -b "$WORK/overlay.qcow2" "$out" >/dev/null
  printf '%s' "$out"
}

reboot_guest() {
  local label="$1"
  log "rebooting the VM with the same overlay"
  local boot_before
  boot_before="$(ssh_cmd "cat /proc/sys/kernel/random/boot_id")"
  ssh_cmd "sync; systemctl reboot" >/dev/null 2>&1 || true
  for _ in $(seq 1 120); do
    if ssh_cmd "test \"\$(cat /proc/sys/kernel/random/boot_id)\" != '$boot_before' && systemctl is-active --quiet docker && systemctl is-active --quiet cloud-init.target && { [ ! -f /etc/systemd/system/peekaboo-vm-hostnames.service ] || systemctl is-active --quiet peekaboo-vm-hostnames.service; }" >/dev/null 2>&1; then
      log "VM rebooted ($label)"
      return 0
    fi
    sleep 1
  done
  echo "[vm-test] VM did not come back after reboot ($label)" >&2
  return 1
}

log "building host tools, test game and release fixtures"
mkdir -p "$WORK/build" "$WORK/payload/bin" "$WORK/payload/guest" "$WORK/payload/releases"
if [ ! -f "$REPO/web/dist/index.html" ]; then
  log "web/dist is missing; running the web build"
  (cd "$REPO/web" && { [ -d node_modules ] || npm ci --no-audit --no-fund; } && npm run typecheck && npm run build)
fi
(
  cd "$REPO"
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 "$GO_BIN" build -trimpath \
    -ldflags="-s -w -X main.version=vm-test -X main.commit=vmtest" \
    -o "$WORK/build/peekaboo" ./cmd/peekaboo
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 "$GO_BIN" build -trimpath \
    -ldflags="-s -w -X main.version=vm-test -X main.commit=vmtest" \
    -o "$WORK/build/peekaboo-ctl" ./cmd/peekaboo-ctl
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 "$GO_BIN" build -trimpath \
    -o "$WORK/build/testgame" ./scripts/vm/testgame
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 "$GO_BIN" build -trimpath \
    -o "$WORK/build/wsprobe" ./scripts/vm/wsprobe
)
cp "$WORK/build/peekaboo" "$WORK/build/peekaboo-ctl" "$WORK/payload/bin/"
cp "$WORK/build/wsprobe" "$WORK/payload/bin/wsprobe"
cp "$WORK/build/testgame" "$WORK/payload/testgame"
cp -R "$REPO/deploy/." "$WORK/payload/deploy/"
cp -R "$REPO/scripts/vm/guest/." "$WORK/payload/guest/"
chmod 0755 "$WORK/payload/guest/"*.sh "$WORK/payload/guest/"*.py
find "$WORK/payload/deploy" -type f -name '*.sh' -exec chmod 0755 {} +
if [ "$DOCKER_FLAG" = "1" ] || [ "$UPDATE_DOCKER_FLAG" = "1" ]; then
  log "copying the tracked Dockerfile source payload"
  mkdir -p "$WORK/payload/source"
  while IFS= read -r -d '' rel; do
    [ -f "$REPO/$rel" ] || continue
    mkdir -p "$WORK/payload/source/$(dirname -- "$rel")"
    cp -p -- "$REPO/$rel" "$WORK/payload/source/$rel"
  done < <(git -C "$REPO" ls-files -z -- Dockerfile .dockerignore go.mod go.sum cmd internal web scripts/test-update-docker.sh deploy/docker docker-compose.yml docker-compose.helper.yml docker-compose.shared-network.yml)
fi
if [ -n "$EXAMPLE_ARCHIVE" ]; then
  log "copying the real example archive and manifest into the payload"
  install -d -m 0755 "$WORK/payload/examples/minimal-game"
  cp -p "$REPO/examples/minimal-game/peekaboo.json" "$WORK/payload/examples/minimal-game/peekaboo.json"
  cp -p "$EXAMPLE_ARCHIVE" "$WORK/payload/releases/example.tar"
fi

make_release() {
  local letter="$1" letter_lower="$2" commit="$3"
  local dir="$WORK/release-$letter"
  mkdir -p "$dir/server" "$dir/web"
  cp "$WORK/build/testgame" "$dir/server/game"
  printf 'vm-%s\n' "$letter" >"$dir/server/build-id"
  printf '<!doctype html><title>vm test %s</title><p>release %s</p>\n' "$letter" "$letter" >"$dir/web/index.html"
  "$WORK/build/peekaboo-ctl" release pack \
    --server "$dir/server" --web "$dir/web" \
    --commit "$commit" --metadata "vm test release $letter" \
    --out "$WORK/payload/releases/$letter_lower.tar" >/dev/null
}
make_release A a 1000001
make_release B b 2000002
make_release C c 3000003
make_release D d 4000004
make_release E e 5000005
make_release F f 6000006
make_release G g 7000007
make_release H h 8000008
make_release I i 9000009
make_release J j a00000a
make_release K k b00000b
make_release L l c00000c
make_release M m d00000d

# Broken-server archive fixture for the template rollback test.
mkdir -p "$WORK/bad/server" "$WORK/bad/web"
printf '#!/bin/bash\nexit 1\n' >"$WORK/bad/server/game"
chmod 0755 "$WORK/bad/server/game"
printf 'vm-bad\n' >"$WORK/bad/server/build-id"
printf '<!doctype html><title>vm test bad</title><p>release bad</p>\n' >"$WORK/bad/web/index.html"
"$WORK/build/peekaboo-ctl" release pack \
  --server "$WORK/bad/server" --web "$WORK/bad/web" \
  --commit bad0001 --metadata "vm test broken release" \
  --out "$WORK/payload/releases/bad.tar" >/dev/null

# Bad archive fixtures: wrong manifest schema, checksum mismatch, path traversal.
for kind in bad-schema bad-checksum; do
  dir="$WORK/$kind"
  mkdir -p "$dir/server"
  cp "$WORK/build/testgame" "$dir/server/game"
  if [ "$kind" = "bad-schema" ]; then
    hash="$(sha256sum "$dir/server/game" | awk '{ print $1 }')"
    printf '{"schema":2,"commit":"unknown","metadata":"","files":{"server/game":"%s"}}\n' "$hash" >"$dir/release.json"
  else
    printf '{"schema":1,"commit":"unknown","metadata":"","files":{"server/game":"%064d"}}\n' 0 >"$dir/release.json"
  fi
  tar -cf "$WORK/payload/releases/$kind.tar" -C "$dir" release.json server
done
python3 - "$WORK/payload/releases/bad-traversal.tar" "$WORK/build/testgame" <<'PY'
import hashlib
import io
import json
import sys
import tarfile

out, game_path = sys.argv[1], sys.argv[2]
with open(game_path, "rb") as f:
    data = f.read()
manifest = json.dumps({
    "schema": 1,
    "commit": "unknown",
    "metadata": "",
    "files": {"server/game": hashlib.sha256(data).hexdigest()},
}).encode() + b"\n"


def add(tar, name, payload, mode=0o644):
    info = tarfile.TarInfo(name)
    info.size = len(payload)
    info.mode = mode
    info.mtime = 0
    tar.addfile(info, io.BytesIO(payload))


with tarfile.open(out, "w") as tar:
    add(tar, "release.json", manifest)
    add(tar, "server/game", data, 0o755)
    add(tar, "../escape", b"bad\n")
PY

ssh-keygen -q -t ed25519 -N '' -f "$SSH_KEY"
render_user_data() {
  local template="$1" target="$2"
  python3 - "$SSH_KEY.pub" "$template" "$target" <<'PY'
import pathlib
import sys

pubkey = pathlib.Path(sys.argv[1]).read_text(encoding="utf-8").strip()
template_path = pathlib.Path(sys.argv[2])
template = template_path.read_text(encoding="utf-8")
target = pathlib.Path(sys.argv[3])
if template.count("__SSH_PUBKEY__") != 1:
    raise SystemExit(f"{template_path.name} must contain exactly one __SSH_PUBKEY__ placeholder")
target.write_text(template.replace("__SSH_PUBKEY__", pubkey), encoding="utf-8")
PY
}
render_user_data "$REPO/scripts/vm/cloud-init/user-data.tmpl" "$WORK/user-data"
cp "$REPO/scripts/vm/cloud-init/meta-data" "$WORK/meta-data"
cloud-localds "$SEED_ISO" "$WORK/user-data" "$WORK/meta-data"
if [ "$CLEAN_DOCKER_FLAG" = "1" ]; then
  render_user_data "$REPO/scripts/vm/cloud-init/clean-user-data.tmpl" "$WORK/clean-user-data"
  cloud-localds "$CLEAN_SEED_ISO" "$WORK/clean-user-data" "$WORK/meta-data"
fi
genisoimage -quiet -R -J -V PEEKABOO_PAYLOAD -o "$PAYLOAD_ISO" "$WORK/payload"

qemu-img create -f qcow2 -F qcow2 -b "$CACHE_IMAGE" "$WORK/overlay.qcow2" >/dev/null
if [ "$DISK_GIB" -gt 0 ]; then
  virtual_bytes="$(qemu-img info --output=json "$WORK/overlay.qcow2" | python3 -c 'import json,sys; print(json.load(sys.stdin)["virtual-size"])')"
  wanted_bytes=$((DISK_GIB * 1024 * 1024 * 1024))
  if [ "$virtual_bytes" -lt "$wanted_bytes" ]; then
    log "growing the overlay virtual disk to ${DISK_GIB} GiB for optional-phase images"
    qemu-img resize "$WORK/overlay.qcow2" "${DISK_GIB}G" >/dev/null
  fi
fi

START_TIME=$SECONDS

log "booting the VM (accel=$ACCEL, ${VM_CPUS} vCPU, ${VM_MEM} MiB)"
start_qemu "$WORK/overlay.qcow2" "$WORK/serial.log"
if ! wait_ssh 300 "test -f /run/peekaboo-vm-ready" "cloud-init setup"; then
  die "guest setup did not finish; see serial log"
fi
ssh_cmd "cat /run/peekaboo-vm-setup.rc" >"$WORK/setup.rc" 2>/dev/null || true
if [ "$(cat "$WORK/setup.rc" 2>/dev/null || true)" != "0" ]; then
  ssh_cmd "cat /var/log/peekaboo-vm-setup.log 2>/dev/null || true" >"$WORK/guest-setup.log" 2>/dev/null || true
  cat "$WORK/guest-setup.log" >&2 2>/dev/null || true
  die "guest setup failed (exit $(cat "$WORK/setup.rc" 2>/dev/null || echo '?')); Docker's official Debian repository and the VM image download need outbound network"
fi
cp -f -- "$WORK/serial.log" "$WORK/serial-last.log"
log "guest setup complete"

log "running functional release tests"
run_guest_script phase1 "phase1" || exit 1

reboot_guest "default" || die "VM did not come back after reboot"
log "running post-reboot checks"
run_guest_script post-reboot "post-reboot" || exit 1

run_guest_script prepare-kill "prepare-kill" || exit 1

log "powering off cleanly to snapshot the kill-loop base overlay"
ssh_cmd "sync; systemctl poweroff" >/dev/null 2>&1 || true
for _ in $(seq 1 120); do
  if [ -n "$QEMU_PID" ] && ! kill -0 "$QEMU_PID" 2>/dev/null; then
    QEMU_PID=""
    break
  fi
  sleep 0.5
done
stop_qemu

if [ "$KILL_ITERATIONS" -gt 0 ]; then
  log "running ${KILL_ITERATIONS} kill-during-apply iterations"
  completed=0
  attempts=0
  max_attempts=$((KILL_ITERATIONS * 3))
  while [ "$completed" -lt "$KILL_ITERATIONS" ]; do
    attempts=$((attempts + 1))
    if [ "$attempts" -gt "$max_attempts" ]; then
      die "too many kill iterations finished before the kill (${attempts} attempts for ${KILL_ITERATIONS} kills)"
    fi
    i=$((completed + 1))
    echo "[vm-test] kill iteration $i/$KILL_ITERATIONS (attempt $attempts)"
    ITER_OVERLAY="$WORK/iter-${i}.qcow2"
    APPLY_LOG="$WORK/serial-${i}-a${attempts}-apply.log"
    rm -f -- "$ITER_OVERLAY"
    qemu-img create -f qcow2 -F qcow2 -b "$WORK/overlay.qcow2" "$ITER_OVERLAY" >/dev/null
    start_qemu "$ITER_OVERLAY" "$APPLY_LOG"
    if ! wait_ssh 120 "systemctl is-active --quiet docker && test -x /usr/local/bin/peekaboo-ctl" "kill iteration $i boot"; then
      die "kill iteration $i did not boot"
    fi
    ssh_cmd "/usr/local/bin/peekaboo-ctl release apply --game minimal-game --server prod-1 --force" >"$WORK/apply.log" 2>&1 &
    SSH_PID=$!
    delay="$(awk -v r="$RANDOM" 'BEGIN { printf "%.2f", 0.10 + (r % 790) / 100.0 }')"
    echo "[vm-test]   killing qemu after ${delay}s"
    sleep "$delay"
    if ! kill -0 "$SSH_PID" 2>/dev/null; then
      apply_rc=0
      wait "$SSH_PID" 2>/dev/null || apply_rc=$?
      echo "[vm-test]   apply exited (rc=${apply_rc}) before the kill; retrying with a new overlay"
      SSH_PID=""
      stop_qemu
      if [ "$KEEP" != "1" ]; then
        rm -f -- "$ITER_OVERLAY" "$APPLY_LOG"
      fi
      continue
    fi
    stop_qemu
    kill -9 "$SSH_PID" 2>/dev/null || true
    wait "$SSH_PID" 2>/dev/null || true
    SSH_PID=""
    cp -f -- "$APPLY_LOG" "$WORK/serial-last.log" 2>/dev/null || true

    start_qemu "$ITER_OVERLAY" "$WORK/serial-${i}-verify.log"
    if ! wait_ssh 120 "systemctl is-active --quiet docker && test -x /usr/local/bin/peekaboo-ctl" "kill iteration $i verify boot"; then
      die "kill iteration $i verify boot failed"
    fi
    if ! ssh_cmd "/opt/peekaboo-vm/verify-live.sh"; then
      echo "[vm-test] FAIL: kill iteration $i verification failed" >&2
      guest_logs "kill-$i"
      die "kill iteration $i left an inconsistent state"
    fi
    stop_qemu
    rm -f -- "$ITER_OVERLAY"
    if [ "$KEEP" != "1" ]; then
      rm -f -- "$APPLY_LOG" "$WORK/serial-${i}-verify.log"
    fi
    completed=$((completed + 1))
  done
  log "kill-during-apply iterations passed: ${KILL_ITERATIONS} (${attempts} attempts)"
fi

if [ "$TEMPLATE_FLAG" = "1" ]; then
  log "starting the host-template phase on a fresh overlay"
  PHASE_OVERLAY="$(clone_base_overlay template)"
  start_qemu "$PHASE_OVERLAY" "$WORK/serial-template-setup.log"
  if ! wait_ssh 180 "systemctl is-active --quiet docker && test -x /usr/local/bin/peekaboo-ctl" "template setup boot"; then
    die "template setup boot failed"
  fi
  if ! ssh_cmd "/opt/peekaboo-vm/template-setup.sh" >"$WORK/template-setup.log" 2>&1; then
    echo "[vm-test] FAIL: template setup failed" >&2
    tail -n 120 "$WORK/template-setup.log" >&2 || true
    guest_logs "template-setup"
    die "template setup failed"
  fi
  log "template setup complete; running template tests"
  run_template_script phase1 "phase1" || exit 1
  # Reboot during a match three times; each reboot must record the server run
  # as stopped/clean and the game and tick timer must bring it back.
  reboot_guest "template-reboot-1" || die "VM did not come back after template reboot 1"
  run_template_script post-reboot "post-reboot" || exit 1
  for reboot_i in 2 3; do
    run_template_script prepare-reboot "prepare-reboot-${reboot_i}" || exit 1
    reboot_guest "template-reboot-${reboot_i}" || die "VM did not come back after template reboot ${reboot_i}"
    run_template_script verify-reboot "verify-reboot-${reboot_i}" || exit 1
  done
  if [ -n "$EXAMPLE_ARCHIVE" ]; then
    log "running the real example archive checks after the template tests"
    run_script "/opt/peekaboo-vm/example-tests.sh" "" "example" || exit 1
    log "example archive phase passed"
  fi
  stop_qemu
  if [ "$KEEP" != "1" ]; then
    rm -f -- "$PHASE_OVERLAY"
  fi
  log "template phase passed"
fi

if [ "$DOCKER_FLAG" = "1" ]; then
  log "starting the Docker Peekaboo phase on a fresh overlay"
  PHASE_OVERLAY="$(clone_base_overlay docker)"
  start_qemu "$PHASE_OVERLAY" "$WORK/serial-docker-setup.log"
  if ! wait_ssh 180 "systemctl is-active --quiet docker && test -x /usr/local/bin/peekaboo-ctl" "Docker phase setup boot"; then
    die "Docker phase setup boot failed"
  fi
  if ! ssh_cmd "/opt/peekaboo-vm/docker-setup.sh" >"$WORK/docker-setup.log" 2>&1; then
    echo "[vm-test] FAIL: Docker phase setup failed" >&2
    tail -n 160 "$WORK/docker-setup.log" >&2 || true
    guest_logs "docker-setup"
    die "Docker phase setup failed"
  fi
  log "Docker phase setup complete; running Docker tests"
  run_script "/opt/peekaboo-vm/docker-tests.sh" "phase1" "docker-phase1" || exit 1
  reboot_guest "docker" || die "VM did not come back after Docker phase reboot"
  run_script "/opt/peekaboo-vm/docker-tests.sh" "post-reboot" "docker-post-reboot" || exit 1
  stop_qemu
  if [ "$KEEP" != "1" ]; then
    rm -f -- "$PHASE_OVERLAY"
  fi
  log "Docker Peekaboo phase passed"
fi

if [ "$UPDATE_DOCKER_FLAG" = "1" ]; then
  log "starting the updater Docker phase on a fresh overlay"
  PHASE_OVERLAY="$(clone_base_overlay update-docker)"
  start_qemu "$PHASE_OVERLAY" "$WORK/serial-update-docker-setup.log"
  if ! wait_ssh 180 "systemctl is-active --quiet docker && test -x /usr/local/bin/peekaboo-ctl" "updater Docker phase setup boot"; then
    die "updater Docker phase setup boot failed"
  fi
  if ! ssh_cmd "/opt/peekaboo-vm/update-docker-setup.sh" >"$WORK/update-docker-setup.log" 2>&1; then
    echo "[vm-test] FAIL: updater Docker setup failed" >&2
    tail -n 120 "$WORK/update-docker-setup.log" >&2 || true
    guest_logs "update-docker-setup"
    die "updater Docker setup failed"
  fi
  log "updater Docker setup complete; running scripts/test-update-docker.sh unchanged"
  run_script "/opt/peekaboo-vm/update-docker-tests.sh" "" "update-docker" || exit 1
  stop_qemu
  if [ "$KEEP" != "1" ]; then
    rm -f -- "$PHASE_OVERLAY"
  fi
  log "updater Docker phase passed"
fi

if [ "$HOST_FIXES_FLAG" = "1" ]; then
  log "starting the installer host-fixes phase on a fresh overlay"
  PHASE_OVERLAY="$(clone_base_overlay host-fixes)"
  start_qemu "$PHASE_OVERLAY" "$WORK/serial-host-fixes-setup.log"
  if ! wait_ssh 180 "systemctl is-active --quiet docker && test -x /usr/local/bin/peekaboo-ctl" "host-fixes setup boot"; then
    die "host-fixes setup boot failed"
  fi
  if ! ssh_cmd "/opt/peekaboo-vm/host-fixes-setup.sh" >"$WORK/host-fixes-setup.log" 2>&1; then
    echo "[vm-test] FAIL: host-fixes setup failed" >&2
    tail -n 120 "$WORK/host-fixes-setup.log" >&2 || true
    guest_logs "host-fixes-setup"
    die "host-fixes setup failed"
  fi
  log "host-fixes setup complete; running installer host-fixes tests"
  run_script "/opt/peekaboo-vm/host-fixes-tests.sh" "phase1" "host-fixes-phase1" || exit 1
  reboot_guest "host-fixes" || die "VM did not come back after host-fixes reboot"
  run_script "/opt/peekaboo-vm/host-fixes-tests.sh" "post-reboot" "host-fixes-post-reboot" || exit 1
  stop_qemu
  if [ "$KEEP" != "1" ]; then
    rm -f -- "$PHASE_OVERLAY"
  fi
  log "installer host-fixes phase passed"
fi

if [ "$CLEAN_DOCKER_FLAG" = "1" ]; then
  log "starting the clean Docker-only install phase on the pristine base image"
  CLEAN_OVERLAY="$WORK/clean-docker.qcow2"
  rm -f -- "$CLEAN_OVERLAY"
  qemu-img create -f qcow2 -F qcow2 -b "$CACHE_IMAGE" "$CLEAN_OVERLAY" >/dev/null
  if [ "$DISK_GIB" -gt 0 ]; then
    virtual_bytes="$(qemu-img info --output=json "$CLEAN_OVERLAY" | python3 -c 'import json,sys; print(json.load(sys.stdin)["virtual-size"])')"
    wanted_bytes=$((DISK_GIB * 1024 * 1024 * 1024))
    if [ "$virtual_bytes" -lt "$wanted_bytes" ]; then
      log "growing the clean overlay virtual disk to ${DISK_GIB} GiB"
      qemu-img resize "$CLEAN_OVERLAY" "${DISK_GIB}G" >/dev/null
    fi
  fi
  SEED_ISO="$CLEAN_SEED_ISO"
  start_qemu "$CLEAN_OVERLAY" "$WORK/serial-clean-docker-setup.log"
  if ! wait_ssh 300 "test -f /run/peekaboo-vm-ready" "clean Docker setup"; then
    die "clean Docker setup did not finish; see serial log"
  fi
  ssh_cmd "cat /run/peekaboo-vm-setup.rc" >"$WORK/clean-docker-setup.rc" 2>/dev/null || true
  if [ "$(cat "$WORK/clean-docker-setup.rc" 2>/dev/null || true)" != "0" ]; then
    ssh_cmd "cat /var/log/peekaboo-vm-setup.log 2>/dev/null || true" >"$WORK/clean-docker-setup.log" 2>/dev/null || true
    cat "$WORK/clean-docker-setup.log" >&2 2>/dev/null || true
    die "clean Docker setup failed (exit $(cat "$WORK/clean-docker-setup.rc" 2>/dev/null || echo '?')); Docker's official Debian repository needs outbound network"
  fi
  cp -f -- "$WORK/serial-clean-docker-setup.log" "$WORK/serial-last.log" || true
  log "clean Docker setup complete; running clean Docker tests"
  run_script "/opt/peekaboo-vm/clean-docker-tests.sh" "phase1" "clean-docker-phase1" || exit 1
  reboot_guest "clean-docker" || die "VM did not come back after clean Docker reboot"
  run_script "/opt/peekaboo-vm/clean-docker-tests.sh" "post-reboot" "clean-docker-post-reboot" || exit 1
  stop_qemu
  if [ "$KEEP" != "1" ]; then
    rm -f -- "$CLEAN_OVERLAY"
  fi
  log "clean Docker-only install phase passed"
fi

log "all VM tests passed in $((SECONDS - START_TIME))s"
