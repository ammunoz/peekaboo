#!/usr/bin/env bash
# Real-Docker test for deploy/docker/peekaboo-update: build good and broken
# images, serve them from a local registry, and verify an update and a rollback
# against the Compose stack (without starting tailscale).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
docker=${DOCKER:-docker}
registry_image=${REGISTRY_IMAGE:-registry:2.8.3}
registry_name="peekaboo-update-registry-$$"
project_name="peekaboo-update-test-$$"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-update-docker.XXXXXX")
project="$tmp/project"

old_ref="localhost:5000/peekaboo-test:old"
good_ref="localhost:5000/peekaboo-test:good"
broken_ref="localhost:5000/peekaboo-test:broken"

cleanup() {
  if [ -d "$project" ]; then
    (cd "$project" && env -u PEEKABOO_IMAGE "$docker" compose down -v --remove-orphans >/dev/null 2>&1) || true
  fi
  "$docker" rm -f "$registry_name" >/dev/null 2>&1 || true
  "$docker" image rm -f "$old_ref" "$good_ref" "$broken_ref" >/dev/null 2>&1 || true
  rm -rf -- "$tmp"
}
trap cleanup EXIT

"$docker" info >/dev/null
"$docker" compose version >/dev/null

"$docker" run -d --name "$registry_name" -p 127.0.0.1:5000:5000 "$registry_image" >/dev/null
registry_ready=0
for _ in $(seq 1 30); do
  if curl -fsS http://127.0.0.1:5000/v2/ >/dev/null 2>&1; then
    registry_ready=1
    break
  fi
  sleep 1
done
if [ "$registry_ready" != "1" ]; then
  echo "error: local registry did not become ready" >&2
  "$docker" logs "$registry_name" >&2 || true
  exit 1
fi

"$docker" build --build-arg VERSION=0.1.0 --build-arg REVISION=old -t "$old_ref" "$ROOT" >/dev/null
"$docker" build --build-arg VERSION=0.2.0 --build-arg REVISION=good -t "$good_ref" "$ROOT" >/dev/null

mkdir -p "$tmp/broken" "$project"
cat > "$tmp/broken/Dockerfile" <<EOF
FROM $good_ref
ENTRYPOINT ["sh", "-c", "exit 1"]
EOF
"$docker" build -t "$broken_ref" "$tmp/broken" >/dev/null

for ref in "$old_ref" "$good_ref" "$broken_ref"; do
  "$docker" push "$ref" >/dev/null
done

sed "s/^name: peekaboo$/name: $project_name/" "$ROOT/docker-compose.yml" > "$project/docker-compose.yml"
cat > "$project/.env" <<EOF
TS_AUTHKEY=
TAILSCALE_HOST=peekaboo.example.ts.net
PEEKABOO_ADMIN=admin@example.com
PEEKABOO_CHANNEL=$good_ref
PEEKABOO_IMAGE=$old_ref
EOF

(
  cd "$project"
  env -u PEEKABOO_IMAGE "$docker" compose up -d --wait --wait-timeout 120 net peekaboo relay backup
)

good_version() {
  (
    cd "$project"
    env -u PEEKABOO_IMAGE "$docker" compose exec -T peekaboo peekaboo version
  )
}
assert_eq() {
  local desc="$1" want="$2" got="$3"
  if [ "$want" != "$got" ]; then
    echo "error: $desc: want '$want', got '$got'" >&2
    exit 1
  fi
}
status_field() {
  sed -n 's/.*"'"$1"'":"\([^"]*\)".*/\1/p' "$tmp/state/status.json"
}
pin_value() {
  awk '
    BEGIN { in_s = 0; in_d = 0; v = ""; sq = sprintf("%c", 39) }
    {
      line = $0
      if (!in_s && !in_d && index(line, "PEEKABOO_IMAGE=") == 1) {
        v = substr(line, length("PEEKABOO_IMAGE=") + 1)
      }
      n = length(line)
      i = 1
      while (i <= n) {
        c = substr(line, i, 1)
        if (in_s) {
          if (c == sq) in_s = 0
        } else if (in_d) {
          if (c == "\\") i++
          else if (c == "\"") in_d = 0
        } else {
          if (c == sq) in_s = 1
          else if (c == "\"") in_d = 1
          else if (c == "#") break
        }
        i++
      }
    }
    END { printf "%s", v }
  ' "$project/.env"
}

printf '%s\n' "$project" > "$tmp/update.conf"

rc=0
PEEKABOO_UPDATE_CONF="$tmp/update.conf" \
PEEKABOO_UPDATE_STATE_DIR="$tmp/state" \
PEEKABOO_UPDATE_SLEEP=2 \
PEEKABOO_UPDATE_WAIT_TIMEOUT=60 \
  "$ROOT/deploy/docker/peekaboo-update" || rc=$?
assert_eq "good update exit code" 0 "$rc"
assert_eq "good update status" updated "$(status_field result)"
assert_eq "good update running version" "peekaboo 0.2.0" "$(good_version)"
good_digest=$(pin_value)
case "$good_digest" in
  "localhost:5000/peekaboo-test@sha256:"*) ;;
  *) echo "error: PEEKABOO_IMAGE was not pinned by digest: $good_digest" >&2; exit 1 ;;
esac
assert_eq "good update status digest matches pin" "$good_digest" "$(status_field digest)"
good_id=$("$docker" image inspect --format '{{.Id}}' "$good_ref")
peekaboo_cid=$(cd "$project" && env -u PEEKABOO_IMAGE "$docker" compose ps -q peekaboo)
running_id=$(cd "$project" && env -u PEEKABOO_IMAGE "$docker" inspect --format '{{.Image}}' "$peekaboo_cid")
assert_eq "good update running image" "$good_id" "$running_id"
"$docker" image inspect peekaboo-update:previous >/dev/null

# Point the channel at the broken image; the updater must roll back.
sed -i "s|^PEEKABOO_CHANNEL=.*|PEEKABOO_CHANNEL=$broken_ref|" "$project/.env"
rc=0
PEEKABOO_UPDATE_CONF="$tmp/update.conf" \
PEEKABOO_UPDATE_STATE_DIR="$tmp/state" \
PEEKABOO_UPDATE_SLEEP=1 \
PEEKABOO_UPDATE_WAIT_TIMEOUT=20 \
  "$ROOT/deploy/docker/peekaboo-update" || rc=$?
assert_eq "broken update exit code" 1 "$rc"
assert_eq "broken update status" rolled_back "$(status_field result)"
assert_eq "broken update restored pin" "$good_digest" "$(pin_value)"
assert_eq "broken update running version" "peekaboo 0.2.0" "$(good_version)"
failed_digest=$(status_field failed_digest)
case "$failed_digest" in
  "localhost:5000/peekaboo-test@sha256:"*) ;;
  *) echo "error: failed_digest was not recorded: $failed_digest" >&2; exit 1 ;;
esac

echo "test-update-docker: ok"
