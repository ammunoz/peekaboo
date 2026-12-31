#!/usr/bin/env bash
# Deploy the real exported minimal-game archive after the template checks and
# verify the game, page, WebSocket, Peekaboo connection and clean stop.
# Usage: example-tests.sh (archive at /opt/peekaboo-vm/releases/example.tar)
set -euo pipefail

GAME="my-game"
EXAMPLE_GAME="minimal-game"
SERVER="prod-1"
VM_DIR="/opt/peekaboo-vm"
ARCHIVE="$VM_DIR/releases/example.tar"
MANIFEST="$VM_DIR/examples/minimal-game/peekaboo.json"
HOST="/opt/game-host"
ROOT="/var/lib/peekaboo-releases/my-game.prod-1"
STATUS="/run/my-game/status.json"
DRAIN="/run/my-game/drain"
CTL="/usr/local/bin/peekaboo-ctl"
PEEKABOO="/opt/peekaboo/bin/peekaboo"
CONFIG="/etc/peekaboo/peekaboo-vm.toml"
DB_DIR="/var/lib/peekaboo"
ADMIN_BASE="http://127.0.0.1:8787"
LOG="/var/log/peekaboo-vm-tests.log"
CI_KEY="$VM_DIR/ci-release-key"
SSH_DEPLOY=(ssh -i "$CI_KEY" -o IdentitiesOnly=yes -o StrictHostKeyChecking=no \
  -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 \
  -o BatchMode=yes deploy@127.0.0.1)

PASSED=0
FAILED=0
REL_RC=0
REL_OUT=""
GATE_RC=0
GATE_OUT=""

pass() {
  PASSED=$((PASSED + 1))
  printf 'PASS: %s\n' "$1"
}
fail() {
  FAILED=$((FAILED + 1))
  printf 'FAIL: %s\n' "$1" >&2
}
check_eq() {
  local actual="$1" expected="$2" desc="$3"
  if [ "$actual" = "$expected" ]; then
    pass "$desc"
  else
    fail "$desc (got '$actual', want '$expected')"
  fi
}
check_true() {
  local desc="$1"
  shift
  if "$@"; then
    pass "$desc"
  else
    fail "$desc"
  fi
}
json_expr() {
  local data="$1" expr="$2" desc="$3"
  if printf '%s\n' "$data" | jq -e "$expr" >/dev/null 2>&1; then
    pass "$desc"
  else
    fail "$desc (body: ${data:-<empty>})"
  fi
}
state_current() {
  jq -r '.current.id // empty' "$ROOT/state.json" 2>/dev/null || true
}
wait_current() {
  local want="$1" seconds="$2" desc="$3"
  local deadline=$((SECONDS + seconds)) cur
  while [ "$SECONDS" -lt "$deadline" ]; do
    cur="$(state_current)"
    if [ "$cur" = "$want" ]; then
      pass "$desc"
      return 0
    fi
    sleep 0.3
  done
  fail "$desc (current=$cur want=$want)"
  return 0
}
wait_status() {
  local expr="$1" seconds="$2" desc="$3"
  local deadline=$((SECONDS + seconds))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if [ -f "$STATUS" ] && jq -e "$expr" "$STATUS" >/dev/null 2>&1; then
      pass "$desc"
      return 0
    fi
    sleep 0.2
  done
  fail "$desc (status: $(cat "$STATUS" 2>/dev/null || echo missing))"
  return 0
}
admin_get() {
  curl -fsS --max-time 10 -H "Tailscale-User-Login: vm" "$ADMIN_BASE/api/v1$1"
}
wait_admin_health() {
  local deadline=$((SECONDS + 30))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if curl -fsS --max-time 2 "$ADMIN_BASE/healthz" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.3
  done
  return 1
}
prod_compose() {
  (cd "$HOST" && docker compose -p game-host --env-file "$HOST/.env" \
    --env-file "$ROOT/release.env" -f "$HOST/docker-compose.yml" "$@")
}
prod_container_id() {
  [ -f "$ROOT/release.env" ] || return 0
  prod_compose ps -q game 2>/dev/null | head -n 1 || true
}
container_running() {
  local cid="$1"
  [ -n "$cid" ] && [ "$(docker inspect --format '{{.State.Running}}' "$cid" 2>/dev/null || true)" = "true" ]
}
container_healthy() {
  local cid="$1"
  [ -n "$cid" ] && [ "$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$cid" 2>/dev/null || true)" = "healthy" ]
}
wait_container_healthy() {
  local want="$1" seconds="$2" desc="$3"
  local deadline=$((SECONDS + seconds)) cid src
  while [ "$SECONDS" -lt "$deadline" ]; do
    cid="$(prod_container_id)"
    src="$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/game"}}{{.Source}}{{end}}{{end}}' "$cid" 2>/dev/null || true)"
    src="${src#"$ROOT/releases/"}"
    src="${src%/server}"
    if [ "$src" = "$want" ] && container_running "$cid" && container_healthy "$cid"; then
      pass "$desc"
      return 0
    fi
    sleep 0.5
  done
  fail "$desc (container=$(prod_container_id), healthy=$(if container_healthy "$(prod_container_id)"; then echo yes; else echo no; fi))"
  return 0
}
wait_game_connected() {
  local game="$1" server="$2" build="$3" seconds="$4" desc="$5"
  local deadline=$((SECONDS + seconds)) servers
  while [ "$SECONDS" -lt "$deadline" ]; do
    servers="$(admin_get "/games/$game/servers" 2>/dev/null || true)"
    if printf '%s\n' "$servers" | jq -e --arg s "$server" --arg b "$build" \
      '.servers | any(.server_id == $s and .connected == true and .declared == true and .build_id == $b)' \
      >/dev/null 2>&1; then
      pass "$desc"
      return 0
    fi
    sleep 0.5
  done
  fail "$desc (servers: ${servers:-<empty>})"
  return 0
}
run_release() {
  REL_RC=0
  REL_OUT="$("$CTL" release "$@" --game "$GAME" --server "$SERVER" 2>>"$LOG")" || REL_RC=$?
}
rel_expect() {
  local want="$1" desc="$2"
  if [ "$REL_RC" -eq "$want" ]; then
    pass "$desc"
  else
    fail "$desc (rc=$REL_RC want=$want, output: ${REL_OUT:-<empty>})"
  fi
}
rel_json() {
  local expr="$1" desc="$2"
  if printf '%s\n' "$REL_OUT" | jq -e "$expr" >/dev/null 2>&1; then
    pass "$desc"
  else
    fail "$desc (output: ${REL_OUT:-<empty>})"
  fi
}
wait_https() {
  local url="$1" seconds="$2" desc="$3"
  local deadline=$((SECONDS + seconds))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if curl -skf --max-time 3 "$url" >/dev/null 2>&1; then
      pass "$desc"
      return 0
    fi
    sleep 0.5
  done
  fail "$desc"
  return 0
}
check_web_file() {
  local filename="$1" desc="$2"
  local code size
  code="$(curl -sk -o /dev/null -w '%{http_code}' "https://game.example.com/$filename" 2>/dev/null || true)"
  size="$(curl -sk -o /dev/null -w '%{size_download}' "https://game.example.com/$filename" 2>/dev/null || true)"
  if [ "$code" = "200" ] && [ "${size:-0}" -gt 0 ]; then
    pass "$desc"
  else
    fail "$desc (code=$code size=$size)"
  fi
}

if [ ! -f "$ARCHIVE" ]; then
  echo "example-tests: missing $ARCHIVE" >&2
  exit 1
fi
if [ ! -f "$MANIFEST" ]; then
  echo "example-tests: missing $MANIFEST" >&2
  exit 1
fi
: >>"$LOG"

echo "== register the example game and manifest in Peekaboo"
if ! grep -q '^\[games\.minimal-game\]' "$CONFIG"; then
  cat >>"$CONFIG" <<'TOML'

[games.minimal-game]
containerized = true
web_origins = []
TOML
fi
systemctl restart peekaboo.service
if wait_admin_health; then
  pass "Peekaboo restarted after adding minimal-game"
else
  fail "Peekaboo restarted after adding minimal-game"
fi
runuser -u peekaboo -- env HOME="$DB_DIR" "$PEEKABOO" \
  game add --id "$EXAMPLE_GAME" --name "Minimal Game" --config "$CONFIG" >/dev/null
runuser -u peekaboo -- env HOME="$DB_DIR" "$PEEKABOO" \
  manifest add --game "$EXAMPLE_GAME" --config "$CONFIG" "$MANIFEST" >/dev/null
# The default suite already registers minimal-game/prod-1, so rotate its key
# instead of adding a second server (the primary key is game_id, server_id).
runuser -u peekaboo -- env HOME="$DB_DIR" "$PEEKABOO" \
  server rotate-key --game "$EXAMPLE_GAME" --id "$SERVER" \
  --key-out "$DB_DIR/minimal-game.prod-1.key.json" --config "$CONFIG" >/dev/null
install -d -m 0700 -o root -g root /etc/peekaboo/keys
install -m 0640 -o root -g 10002 "$DB_DIR/minimal-game.prod-1.key.json" \
  /etc/peekaboo/keys/minimal-game.prod-1.json
rm -f "$DB_DIR/minimal-game.prod-1.key.json"
pass "registered the example manifest and server key"

echo "== switch the host template to the real exported binary"
python3 - "$HOST/.env" <<'PY'
import pathlib
import sys

path = pathlib.Path(sys.argv[1])
values = {
    "GAME_ID": "minimal-game",
    "GAME_BINARY": "minimal-game.x86_64",
    "GAME_KEY_FILE": "/etc/peekaboo/keys/minimal-game.prod-1.json",
}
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
for key, value in values.items():
    if key not in seen:
        out.append(f"{key}={value}")
path.write_text("\n".join(out) + "\n", encoding="utf-8")
PY
chmod 0600 "$HOST/.env"
check_true ".env uses the exported binary" sh -c "grep -qx 'GAME_BINARY=minimal-game.x86_64' '$HOST/.env'"
check_true ".env uses the example game id" sh -c "grep -qx 'GAME_ID=minimal-game' '$HOST/.env'"
check_true ".env uses the example key file" sh -c "grep -qx 'GAME_KEY_FILE=/etc/peekaboo/keys/minimal-game.prod-1.json' '$HOST/.env'"

echo "== stage the real archive through the gate during a match"
systemctl stop peekaboo-release-tick@my-game.prod-1.timer
OLD_CURRENT="$(state_current)"
DEADLINE=$((SECONDS + 45))
MATCH_ID=""
while [ "$SECONDS" -lt "$DEADLINE" ]; do
  if [ -f "$STATUS" ] && jq -e '.schema == 1 and .active_matches == 1 and .draining == false and .match_elapsed_ms < 3000' "$STATUS" >/dev/null 2>&1; then
    MATCH_ID="$(jq -r '.match_id' "$STATUS")"
    MATCH_START_MS="$(jq -r '.match_started_at_ms' "$STATUS")"
    MATCH_SECONDS="$(jq -r '.match_seconds' "$STATUS")"
    break
  fi
  sleep 0.2
done
if [ -n "$MATCH_ID" ]; then
  pass "game runs a fresh match before the example deploy"
else
  fail "game runs a fresh match before the example deploy"
  MATCH_START_MS=0
  MATCH_SECONDS=20
fi
MATCH_MS="$(python3 -c "print(int(float('$MATCH_SECONDS') * 1000))")"
GATE_RC=0
GATE_OUT="$("${SSH_DEPLOY[@]}" "stage $GAME $SERVER" <"$ARCHIVE" 2>"$VM_DIR/example-ssh.err")" || GATE_RC=$?
check_eq "$GATE_RC" "0" "gate stage example archive exits 0"
json_expr "$GATE_OUT" '.result == "staged" and (.release.id | length) > 0' "gate stage example archive returns staged"
RELEASE_EX="$(printf '%s\n' "$GATE_OUT" | jq -r '.release.id')"
run_release apply
rel_expect 4 "apply example during match returns waiting 4"
rel_json '.result == "waiting" and .reason == "game_running"' "apply example waits for the match"
check_eq "$(state_current)" "$OLD_CURRENT" "example apply keeps the old release current while the match runs"
check_true "example apply leaves the drain file" test -e "$DRAIN"

echo "== the running match finishes before the switch"
DEADLINE=$((SECONDS + MATCH_SECONDS + 30))
FULL_MATCH=0
while [ "$SECONDS" -lt "$DEADLINE" ]; do
  if [ -f "$STATUS" ]; then
    CUR="$(cat "$STATUS" 2>/dev/null || true)"
    CUR_ACTIVE="$(jq -r '.active_matches // -1' <<<"$CUR" 2>/dev/null || true)"
    CUR_MATCH="$(jq -r '.match_id // empty' <<<"$CUR" 2>/dev/null || true)"
    CUR_UPDATED="$(jq -r '.updated_at_ms // 0' <<<"$CUR" 2>/dev/null || true)"
    if [ "$CUR_ACTIVE" = "0" ] && [ -z "$CUR_MATCH" ]; then
      END_MS="$CUR_UPDATED"
      if [ "$((END_MS - MATCH_START_MS))" -ge "$((MATCH_MS - 100))" ]; then
        FULL_MATCH=1
      fi
      break
    fi
  fi
  sleep 0.1
done
check_eq "$FULL_MATCH" "1" "running match kept its full length before the example deploy"
run_release apply
rel_expect 0 "apply example after the match drains exits 0"
rel_json '.result == "applied" and .changed == true' "apply example result applied"
wait_current "$RELEASE_EX" 60 "example release is current"
wait_container_healthy "$RELEASE_EX" 90 "example game container is healthy"
NEW_CID="$(prod_container_id)"
NEW_STARTED="$(docker inspect --format '{{.State.StartedAt}}' "$NEW_CID")"
NEW_STARTED="$(date -d "$NEW_STARTED" +%s%3N)"
check_true "example container started after the match finished" \
  test "$NEW_STARTED" -ge "$((MATCH_START_MS + MATCH_MS - 100))"
check_true "drain file removed after example deploy" test ! -e "$DRAIN"
if python3 "$VM_DIR/verify-release.py" "$ROOT/releases/$RELEASE_EX" >/dev/null 2>"$VM_DIR/verify.err"; then
  pass "example release files match release.json"
else
  fail "example release files match release.json ($(cat "$VM_DIR/verify.err" 2>/dev/null || true))"
fi
wait_status '.schema == 1 and .build_id == "'"$RELEASE_EX"'"' 45 "example status reports release build id"

echo "== example page, WebSocket and Peekaboo connection"
wait_https "https://game.example.com/" 30 "Caddy serves the example page"
PAGE_BODY="$(curl -skf --max-time 5 https://game.example.com/ 2>/dev/null || true)"
if printf '%s' "$PAGE_BODY" | grep -Fq '<title>Minimal Game</title>'; then
  pass "example page contains index.html"
else
  fail "example page contains index.html (body: ${PAGE_BODY:-<empty>})"
fi
check_web_file "index.html" "index.html is served with 200"
check_web_file "index.wasm" "index.wasm is served with 200"
check_web_file "index.pck" "index.pck is served with 200"
WS_RC=0
WS_OUT=""
DEADLINE=$((SECONDS + 30))
while [ "$SECONDS" -lt "$DEADLINE" ]; do
  WS_RC=0
  WS_OUT="$("$VM_DIR/wsprobe" --url "wss://game.example.com/ws" --insecure --timeout 10s 2>"$VM_DIR/ws.err")" || WS_RC=$?
  if [ "$WS_RC" -eq 0 ] && printf '%s\n' "$WS_OUT" | jq -e --arg b "$RELEASE_EX" '.schema == 1 and .build_id == $b' >/dev/null 2>&1; then
    pass "WebSocket snapshot reports example build id"
    break
  fi
  sleep 0.5
done
if [ "$WS_RC" -ne 0 ] || ! printf '%s\n' "$WS_OUT" | jq -e --arg b "$RELEASE_EX" '.schema == 1 and .build_id == $b' >/dev/null 2>&1; then
  fail "WebSocket snapshot reports example build id (output: ${WS_OUT:-<empty>}, err: $(cat "$VM_DIR/ws.err" 2>/dev/null || true))"
fi
wait_game_connected "$EXAMPLE_GAME" "$SERVER" "$RELEASE_EX" 45 "example game connects to Peekaboo with build id"

echo "== clean stop of the example container"
STOP_CID="$(prod_container_id)"
prod_compose stop --timeout 25 game >/dev/null
check_eq "$(docker inspect --format '{{.State.Status}} {{.State.ExitCode}}' "$STOP_CID")" "exited 0" "docker stop of example exits cleanly with code 0"
echo "guest example tests: ${PASSED} passed, ${FAILED} failed"
[ "$FAILED" -eq 0 ]
