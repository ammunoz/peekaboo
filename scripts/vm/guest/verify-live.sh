#!/usr/bin/env bash
# Runs inside the VM after a killed apply. Let the release tick recover the
# interrupted transaction, then verify that exactly one complete release is
# live and state, link, env, hold and container agree.
set -euo pipefail

GAME="minimal-game"
SERVER="prod-1"
VM_DIR="/opt/peekaboo-vm"
ROOT="/var/lib/peekaboo-releases/minimal-game.prod-1"
STATUS="/run/minimal-game/status.json"
DRAIN="/run/minimal-game/drain"
STOP="/run/minimal-game/stop"

fail() {
  echo "VERIFY-LIVE FAIL: $*" >&2
  echo "--- state.json ---" >&2
  cat "$ROOT/state.json" 2>/dev/null >&2 || true
  echo "--- docker ps ---" >&2
  docker compose -p game-host --env-file /opt/game-host/.env \
    --env-file "$ROOT/release.env" -f /opt/game-host/docker-compose.yml \
    ps -a >&2 2>&1 || true
  echo "--- status.json ---" >&2
  cat "$STATUS" 2>/dev/null >&2 || true
  exit 1
}

deadline=$((SECONDS + 60))
while [ "$SECONDS" -lt "$deadline" ]; do
  if docker info >/dev/null 2>&1 && [ -d /run/minimal-game ]; then
    break
  fi
  sleep 0.5
done
docker info >/dev/null 2>&1 || fail "Docker did not become ready"
[ -d /run/minimal-game ] || fail "/run/minimal-game was not recreated"

if ! timeout 120 systemctl start "peekaboo-release@$GAME.$SERVER.tick.service"; then
  fail "release tick recovery unit failed"
fi

jq -e '.schema == 1 and .current != null and .transaction == null' \
  "$ROOT/state.json" >/dev/null || fail "state has no current release or still has a transaction"
cur="$(jq -r '.current.id' "$ROOT/state.json")"
waiting="$(jq -r '.waiting.id // empty' "$ROOT/state.json")"
previous="$(jq -r '.previous.id // empty' "$ROOT/state.json")"
[ -n "$cur" ] || fail "empty current release"

python3 "$VM_DIR/verify-release.py" "$ROOT/releases/$cur" >/dev/null ||
  fail "current release $cur is incomplete"
if [ -n "$waiting" ]; then
  python3 "$VM_DIR/verify-release.py" "$ROOT/releases/$waiting" >/dev/null ||
    fail "waiting release $waiting is incomplete"
fi
if [ -n "$previous" ]; then
  python3 "$VM_DIR/verify-release.py" "$ROOT/releases/$previous" >/dev/null ||
    fail "previous release $previous is incomplete"
fi

[ -L "$ROOT/live/web" ] || fail "live/web is missing"
live="$(readlink "$ROOT/live/web")"
[ "$live" = "../releases/$cur/web" ] || fail "live/web points at $live, want $cur"
env_id="$(sed -n 's/^GAME_RELEASE_ID=//p' "$ROOT/release.env" 2>/dev/null || true)"
[ "$env_id" = "$cur" ] || fail "release.env names ${env_id:-nothing}, want $cur"

ids="$(docker compose -p game-host --env-file /opt/game-host/.env \
  --env-file "$ROOT/release.env" -f /opt/game-host/docker-compose.yml \
  ps -a -q game 2>/dev/null || true)"
count="$(printf '%s\n' "$ids" | awk 'NF { n++ } END { print n+0 }')"
[ "$count" -eq 1 ] || fail "expected exactly one container for the game service, got $count"
cid="$(printf '%s\n' "$ids" | head -n 1)"
running="$(docker inspect --format '{{.State.Running}}' "$cid")"
[ "$running" = "true" ] || fail "game container is not running"
mount_src="$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/release"}}{{.Source}}{{end}}{{end}}' "$cid")"
[ "$mount_src" = "$ROOT/releases/$cur/server" ] ||
  fail "container runs $mount_src, want $cur"

build="$(cat "$ROOT/releases/$cur/server/build-id")"
deadline=$((SECONDS + 20))
status_ok=0
while [ "$SECONDS" -lt "$deadline" ]; do
  if [ -f "$STATUS" ] && jq -e --arg build "$build" \
    '.schema == 1 and .active_matches >= 0 and .build_id == $build' \
    "$STATUS" >/dev/null 2>&1; then
    age=$(( $(date +%s) - $(stat -c '%Y' "$STATUS") ))
    if [ "$age" -le 10 ]; then
      status_ok=1
      break
    fi
  fi
  sleep 0.25
done
[ "$status_ok" -eq 1 ] || fail "status file is not fresh or does not report build id $build"

if [ -e "$ROOT/hold" ]; then
  jq -e 'type == "object" and (.actor | type == "string") and (.reason | type == "string")' \
    "$ROOT/hold" >/dev/null || fail "hold file is not valid JSON"
fi
# A waiting release with no hold keeps its pending drain request.
if [ -n "$waiting" ] && [ ! -e "$ROOT/hold" ]; then
  :
else
  [ ! -e "$DRAIN" ] || fail "leftover drain file"
fi
[ ! -e "$STOP" ] || fail "leftover stop file"

commit="$(jq -r '.commit' "$ROOT/releases/$cur/release.json")"
echo "VERIFY-LIVE OK current=$cur commit=$commit waiting=${waiting:-none} previous=${previous:-none}"
