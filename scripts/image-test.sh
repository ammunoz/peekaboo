#!/usr/bin/env bash
# Smoke-test the built Peekaboo image without network access: start it with a
# minimal config, wait for /healthz, check version and backup/verify, and
# validate the Compose file with placeholder settings.
set -euo pipefail

docker=${DOCKER:-docker}
image=${IMAGE:-peekaboo:test}
version=${VERSION:-dev}
revision=${REVISION:-dev}

cd "$(dirname "$0")/.."

container="peekaboo-image-test-$$"
tmp=$(mktemp -d)
cleanup() {
  "$docker" rm -f "$container" >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT

mkdir -p "$tmp/etc"
cat > "$tmp/etc/peekaboo.toml" <<'TOML'
tailscale_host = "peekaboo.example.ts.net:8443"
TOML
# The image runs as an unprivileged user, so it must be able to read the mount.
chmod 755 "$tmp/etc"
chmod 644 "$tmp/etc/peekaboo.toml"
: > "$tmp/empty.env"

"$docker" build \
  --build-arg "VERSION=$version" \
  --build-arg "REVISION=$revision" \
  -t "$image" .

"$docker" run -d --name "$container" --network none \
  -v "$tmp/etc:/etc/peekaboo:ro,Z" \
  "$image"

attempt=0
until "$docker" exec "$container" wget -qO- http://127.0.0.1:8787/healthz >/dev/null 2>&1; do
  attempt=$((attempt + 1))
  if [ "$attempt" -ge 30 ]; then
    echo "error: container did not become healthy" >&2
    "$docker" logs "$container" >&2 || true
    exit 1
  fi
  sleep 1
done

got=$("$docker" exec "$container" peekaboo version)
if [ "$got" != "peekaboo $version" ]; then
  echo "error: peekaboo version = '$got', want 'peekaboo $version'" >&2
  exit 1
fi
echo "$got"

archive=$("$docker" exec "$container" peekaboo backup --config /etc/peekaboo/peekaboo.toml | tail -n 1)
"$docker" exec "$container" peekaboo backup verify --file "$archive" >/dev/null

export TAILSCALE_HOST=peekaboo.example.ts.net
export PEEKABOO_ADMIN=admin@example.com
"$docker" compose --env-file "$tmp/empty.env" config --quiet
"$docker" compose --env-file "$tmp/empty.env" \
  -f docker-compose.yml -f docker-compose.build.yml config --quiet
