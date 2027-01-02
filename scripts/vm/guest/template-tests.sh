#!/usr/bin/env bash
# Functional tests for the deploy/host-template host in the VM.
# Usage: template-tests.sh phase1 | template-tests.sh post-reboot
set -euo pipefail

GAME="my-game"
SERVER="prod-1"
STAGING_SERVER="staging-1"
VM_DIR="/opt/peekaboo-vm"
TEMPLATE_SRC="$VM_DIR/deploy/host-template"
ARCHIVES="$VM_DIR/releases"
HOST="/opt/game-host"
STAGING_HOST="/opt/game-host-staging"
ROOT="/var/lib/peekaboo-releases/my-game.prod-1"
STAGING_ROOT="/var/lib/peekaboo-releases/my-game.staging-1"
RUN_DIR="/run/my-game"
STAGING_RUN_DIR="/run/my-game-staging"
STATUS="/run/my-game/status.json"
DRAIN="/run/my-game/drain"
MODE="/run/my-game/test-mode"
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
SSH_ERR="$VM_DIR/template-ssh.err"
GATE_RC=0
GATE_OUT=""

PASSED=0
FAILED=0
REL_RC=0
REL_OUT=""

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

gate() {
  GATE_RC=0
  GATE_OUT="$("${SSH_DEPLOY[@]}" "$1" 2>"$SSH_ERR")" || GATE_RC=$?
}
gate_stage() {
  local file="$1"
  GATE_RC=0
  GATE_OUT="$("${SSH_DEPLOY[@]}" "stage $GAME $SERVER" <"$file" 2>"$SSH_ERR")" || GATE_RC=$?
}
gate_expect() {
  local want="$1" desc="$2"
  if [ "$GATE_RC" -eq "$want" ]; then
    pass "$desc"
  else
    fail "$desc (rc=$GATE_RC want=$want, output: ${GATE_OUT:-<empty>}, stderr: $(cat "$SSH_ERR" 2>/dev/null || true))"
  fi
}
gate_json() {
  local expr="$1" desc="$2"
  if printf '%s\n' "$GATE_OUT" | jq -e "$expr" >/dev/null 2>&1; then
    pass "$desc"
  else
    fail "$desc (output: ${GATE_OUT:-<empty>})"
  fi
}
run_release_server() {
  local server="$1"
  shift
  REL_RC=0
  REL_OUT="$("$CTL" release "$@" --game "$GAME" --server "$server" 2>>"$LOG")" || REL_RC=$?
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

db_active_server_run_id() {
  python3 - "$DB_DIR/peekaboo.db" "$GAME" "$SERVER" <<'PY'
import sqlite3
import sys

path, game, server = sys.argv[1:4]
conn = sqlite3.connect(f"file:{path}?mode=ro", uri=True, timeout=10)
row = conn.execute(
    "SELECT run_id FROM runs WHERE game_id = ? AND server_id = ? AND kind = 'server' "
    "AND ended_at IS NULL ORDER BY started_at DESC, run_id DESC LIMIT 1",
    (game, server),
).fetchone()
print(row[0] if row else "")
conn.close()
PY
}

db_run_end_state() {
  python3 - "$DB_DIR/peekaboo.db" "$1" <<'PY'
import sqlite3
import sys

path, run_id = sys.argv[1:3]
if not run_id:
    raise SystemExit(0)
conn = sqlite3.connect(f"file:{path}?mode=ro", uri=True, timeout=10)
row = conn.execute(
    "SELECT end_reason, clean FROM runs WHERE run_id = ? AND kind = 'server' "
    "ORDER BY started_at DESC, run_id DESC LIMIT 1",
    (run_id,),
).fetchone()
if row:
    print(f"{row[0]} {row[1]}")
conn.close()
PY
}

record_reboot_run_id() {
  local desc="$1" deadline run_id
  deadline=$((SECONDS + 30))
  run_id=""
  while [ "$SECONDS" -lt "$deadline" ]; do
    run_id="$(db_active_server_run_id 2>/dev/null || true)"
    if [ -n "$run_id" ]; then
      break
    fi
    sleep 0.2
  done
  if [ -n "$run_id" ]; then
    pass "$desc: recorded running server run $run_id"
  else
    fail "$desc: no active server run in the database"
  fi
  printf '%s\n' "$run_id" >"$VM_DIR/template-reboot-run"
}

assert_reboot_run_clean() {
  local desc="$1" run_id deadline state reason clean
  run_id="$(cat "$VM_DIR/template-reboot-run" 2>/dev/null || true)"
  if [ -z "$run_id" ]; then
    fail "$desc: no pre-reboot run id recorded"
    return 0
  fi
  deadline=$((SECONDS + 30))
  state=""
  while [ "$SECONDS" -lt "$deadline" ]; do
    state="$(db_run_end_state "$run_id" 2>/dev/null || true)"
    if [ -n "$state" ]; then
      break
    fi
    sleep 0.2
  done
  if [ -n "$state" ]; then
    reason="${state%% *}"
    clean="${state#* }"
  else
    reason=""
    clean=""
  fi
  check_eq "$reason" "stopped" "$desc: server run recorded end_reason stopped"
  check_eq "$clean" "1" "$desc: server run recorded clean=1"
}

state_current() {
  jq -r '.current.id // empty' "$ROOT/state.json" 2>/dev/null || true
}
staging_state_current() {
  jq -r '.current.id // empty' "$STAGING_ROOT/state.json" 2>/dev/null || true
}
wait_current() {
  local server_root="$1" want="$2" seconds="$3" desc="$4"
  local deadline=$((SECONDS + seconds)) cur
  while [ "$SECONDS" -lt "$deadline" ]; do
    cur="$(jq -r '.current.id // empty' "$server_root/state.json" 2>/dev/null || true)"
    if [ "$cur" = "$want" ]; then
      pass "$desc"
      return 0
    fi
    sleep 0.3
  done
  fail "$desc (current=$(jq -r '.current.id // empty' "$server_root/state.json" 2>/dev/null || true), want=$want)"
  return 0
}
wait_status() {
  local path="$1" expr="$2" seconds="$3" desc="$4"
  local deadline=$((SECONDS + seconds))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if [ -f "$path" ] && jq -e "$expr" "$path" >/dev/null 2>&1; then
      pass "$desc"
      return 0
    fi
    sleep 0.2
  done
  fail "$desc (status: $(cat "$path" 2>/dev/null || echo missing))"
  return 0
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
page_contains() {
  local url="$1" text="$2" desc="$3"
  local body
  body="$(curl -skf --max-time 5 "$url" 2>/dev/null || true)"
  if grep -Fq "$text" <<<"$body"; then
    pass "$desc"
  else
    fail "$desc (body: ${body:-<empty>})"
  fi
}
wait_page_contains() {
  local url="$1" text="$2" seconds="$3" desc="$4"
  local deadline=$((SECONDS + seconds)) body
  while [ "$SECONDS" -lt "$deadline" ]; do
    body="$(curl -skf --max-time 5 "$url" 2>/dev/null || true)"
    if grep -Fq "$text" <<<"$body"; then
      pass "$desc"
      return 0
    fi
    sleep 0.5
  done
  fail "$desc (body: ${body:-<empty>})"
  return 0
}
wait_ws_build() {
  local url="$1" build="$2" seconds="$3" desc="$4"
  local deadline=$((SECONDS + seconds)) WS_RC=0
  while [ "$SECONDS" -lt "$deadline" ]; do
    WS_RC=0
    WS_OUT="$("$VM_DIR/wsprobe" --url "$url" --insecure --timeout 10s 2>"$VM_DIR/ws.err")" || WS_RC=$?
    if [ "$WS_RC" -eq 0 ] &&
      printf '%s\n' "$WS_OUT" | jq -e --arg b "$build" '.schema == 1 and .build_id == $b' >/dev/null 2>&1; then
      pass "$desc"
      return 0
    fi
    sleep 0.5
  done
  fail "$desc (output: ${WS_OUT:-<empty>}, err: $(cat "$VM_DIR/ws.err" 2>/dev/null || true))"
  return 0
}
wait_ws_fresh() {
  local url="$1" seconds="$2" desc="$3"
  local deadline=$((SECONDS + seconds)) rc=0
  while [ "$SECONDS" -lt "$deadline" ]; do
    rc=0
    WS_OUT="$("$VM_DIR/wsprobe" --url "$url" --insecure --timeout 10s 2>"$VM_DIR/ws.err")" || rc=$?
    if [ "$rc" -eq 0 ] && printf '%s\n' "$WS_OUT" | jq -e '.schema == 1 and (.build_id | length) > 0' >/dev/null 2>&1; then
      pass "$desc"
      return 0
    fi
    sleep 0.5
  done
  fail "$desc (output: ${WS_OUT:-<empty>}, err: $(cat "$VM_DIR/ws.err" 2>/dev/null || true))"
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
wait_game_connected() {
  local server="$1" build="$2" seconds="$3" desc="$4"
  local deadline=$((SECONDS + seconds)) servers
  while [ "$SECONDS" -lt "$deadline" ]; do
    servers="$(admin_get "/games/$GAME/servers" 2>/dev/null || true)"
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
prod_compose() {
  docker compose -p game-host --env-file "$HOST/.env" \
    --env-file "$ROOT/release.env" -f "$HOST/docker-compose.yml" "$@"
}
staging_compose() {
  docker compose -p game-staging --env-file "$STAGING_HOST/.env" \
    --env-file "$STAGING_ROOT/release.env" -f "$STAGING_HOST/docker-compose.yml" "$@"
}
container_id_for() {
  local root="$1" dir="$2" project="$3" cid
  [ -f "$root/release.env" ] || return 0
  cid="$(docker compose -p "$project" --env-file "$dir/.env" \
    --env-file "$root/release.env" -f "$dir/docker-compose.yml" \
    ps -q game 2>/dev/null | head -n 1 || true)"
  printf '%s' "$cid"
}
prod_container_id() { container_id_for "$ROOT" "$HOST" game-host; }
staging_container_id() { container_id_for "$STAGING_ROOT" "$STAGING_HOST" game-staging; }
container_release_from_root() {
  local cid="$1" root="$2" src
  [ -n "$cid" ] || return 0
  src="$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/game"}}{{.Source}}{{end}}{{end}}' "$cid" 2>/dev/null || true)"
  src="${src#"$root/releases/"}"
  src="${src%/server}"
  printf '%s' "$src"
}
prod_container_release() {
  container_release_from_root "$(prod_container_id)" "$ROOT"
}
staging_container_release() {
  container_release_from_root "$(staging_container_id)" "$STAGING_ROOT"
}
container_running() {
  local cid="$1"
  [ -n "$cid" ] && [ "$(docker inspect --format '{{.State.Running}}' "$cid" 2>/dev/null || true)" = "true" ]
}
container_healthy() {
  local cid="$1"
  [ -n "$cid" ] && [ "$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$cid" 2>/dev/null || true)" = "healthy" ]
}
wait_container_release() {
  local root="$1" dir="$2" project="$3" want="$4" seconds="$5" desc="$6"
  local deadline=$((SECONDS + seconds)) cid rel
  while [ "$SECONDS" -lt "$deadline" ]; do
    cid="$(container_id_for "$root" "$dir" "$project")"
    rel="$(container_release_from_root "$cid" "$root")"
    if [ "$rel" = "$want" ] && container_running "$cid" && container_healthy "$cid"; then
      pass "$desc"
      return 0
    fi
    sleep 0.5
  done
  fail "$desc (container=$(container_release_from_root "$(container_id_for "$root" "$dir" "$project")" "$root"), want=$want)"
  return 0
}
assert_release_files() {
  local root="$1" id="$2" label="$3"
  local cur live env
  cur="$(jq -r '.current.id // empty' "$root/state.json")"
  check_eq "$cur" "$id" "$label: state current"
  live="$(readlink "$root/live/web" 2>/dev/null || true)"
  check_eq "$live" "../releases/$id/web" "$label: live/web symlink"
  env="$(sed -n 's/^GAME_RELEASE_ID=//p' "$root/release.env" 2>/dev/null || true)"
  check_eq "$env" "$id" "$label: release.env"
  if python3 "$VM_DIR/verify-release.py" "$root/releases/$id" >/dev/null 2>"$VM_DIR/verify.err"; then
    pass "$label: release files match release.json"
  else
    fail "$label: release files match release.json ($(cat "$VM_DIR/verify.err" 2>/dev/null || true))"
  fi
}
caddy_cid() {
  docker ps -q --filter label=com.docker.compose.project=game-host \
    --filter label=com.docker.compose.service=caddy 2>/dev/null | head -n 1 || true
}
wait_caddy_ready() {
  local url="$1" seconds="$2" desc="$3"
  wait_https "$url" "$seconds" "$desc"
}

set_mode() {
  printf '%s\n' "$1" >"$MODE"
  chmod 0644 "$MODE"
}

phase1() {
  : >"$LOG"
  local RELEASE_A="" RELEASE_B="" RELEASE_C="" RELEASE_BAD=""
  local A_TEXT="release A" B_TEXT="release B" C_TEXT="release C"
  local cid started_at_1 started_at_2 current

  echo "== release gate as the unprivileged deploy user"
  check_true "deploy user exists" id deploy
  check_true "deploy user is not root" sh -c "[ \"\$(id -u deploy)\" -ne 0 ]"
  check_true "deploy user is not the game user" sh -c "[ \"\$(id -u deploy)\" -ne 10002 ]"
  check_true "deploy user has no docker or sudo group" sh -c \
    "! id -nG deploy | grep -Eq '(^| )(docker|sudo|root)( |$)'"
  gate "status $GAME $SERVER"
  gate_expect 0 "release gate status exits 0"
  gate_json '.schema == 1 and .result == "status"' "release gate status prints status JSON"
  gate "apply $GAME $SERVER"
  gate_expect 2 "release gate refuses apply verb"
  gate "discard $GAME $SERVER"
  gate_expect 2 "release gate refuses discard verb"
  gate "stage $GAME $SERVER extra"
  gate_expect 2 "release gate refuses extra argument"
  gate "id"
  gate_expect 2 "release gate refuses shell command"
  if grep -q 'uid=' <<<"$GATE_OUT"; then
    fail "release gate ran a shell command"
  else
    pass "release gate returned no shell output"
  fi
  "${SSH_DEPLOY[@]}" 2>"$SSH_ERR" >/dev/null && rc=0 || rc=$?
  check_eq "$rc" "2" "release gate refuses an empty command"

  echo "== a broken first release is rejected with nothing to roll back to"
  gate_stage "$ARCHIVES/bad.tar"
  gate_expect 0 "gate stage of a broken first release exits 0"
  deadline=$((SECONDS + 150))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if jq -e '.waiting == null and .transaction == null and .last_result.result == "failed_rolled_back"' \
      "$ROOT/state.json" >/dev/null 2>&1; then break; fi
    sleep 0.5
  done
  check_true "timer gives up on the broken first release" sh -c \
    "jq -e '.waiting == null and .transaction == null and .current == null and .last_result.result == \"failed_rolled_back\"' '$ROOT/state.json' >/dev/null"
  check_true "no release.env after a broken first release" test ! -e "$ROOT/release.env"
  check_eq "$(docker ps -q --filter label=com.docker.compose.project=game-host \
    --filter label=com.docker.compose.service=game)" "" "no game container runs after a broken first release"

  echo "== first deploy A over SSH through the release gate"
  gate_stage "$ARCHIVES/a.tar"
  gate_expect 0 "gate stage A exits 0"
  gate_json '.result == "staged" and .release.commit == "1000001"' "gate stage A returns staged"
  RELEASE_A="$(printf '%s\n' "$GATE_OUT" | jq -r '.release.id')"
  wait_current "$ROOT" "$RELEASE_A" 90 "tick timer applies first release A"
  wait_container_release "$ROOT" "$HOST" game-host "$RELEASE_A" 90 "game container A running and healthy"
  assert_release_files "$ROOT" "$RELEASE_A" "first deploy A"
  gate "status $GAME $SERVER"
  gate_expect 0 "gate status after first deploy exits 0"
  gate_json '.current.id == "'"$RELEASE_A"'"' "gate status reports current A"

  echo "== Caddy, page, WebSocket, telemetry and state.json"
  (cd "$HOST" && docker compose --env-file .env --env-file "$ROOT/release.env" \
    --profile caddy up -d --no-deps caddy) >/dev/null
  wait_https "https://game.example.com/" 45 "Caddy serves the game site over HTTPS"
  wait_page_contains "https://game.example.com/" "$A_TEXT" 15 "game page shows release A web content"
  wait_ws_build "wss://game.example.com/ws" "$RELEASE_A" 20 "WebSocket through Caddy gets status snapshot with build id A"
  SENT_AT="$(date +%s%3N)"
  code="$(curl -sk -o /dev/null -w '%{http_code}' -X POST https://game.example.com/telemetry \
    -H 'Content-Type: application/json' \
    --data "{\"schema\":1,\"game_id\":\"my-game\",\"sent_at\":${SENT_AT},\"records\":[]}")"
  check_eq "$code" "202" "POST /telemetry through Caddy is accepted"
  code="$(curl -sk -o /dev/null -w '%{http_code}' https://game.example.com/telemetry)"
  check_eq "$code" "405" "GET /telemetry through Caddy returns 405"
  code="$(curl -sk -o /dev/null -w '%{http_code}' https://game.example.com/state.json)"
  check_eq "$code" "404" "state.json is not served"

  echo "== healthcheck and Peekaboo connection"
  cid="$(prod_container_id)"
  check_true "game container healthcheck is healthy" container_healthy "$cid"
  sleep 1
  CONNS_BEFORE="$(jq -r '.connections_total // 0' "$STATUS")"
  sleep 11
  CONNS_AFTER="$(jq -r '.connections_total // 0' "$STATUS")"
  check_eq "$CONNS_AFTER" "$CONNS_BEFORE" "healthcheck creates no connection to the game"
  check_true "game container still healthy after healthcheck cycle" container_healthy "$cid"
  wait_game_connected "$SERVER" "$RELEASE_A" 30 "game connects to Peekaboo with build id A"

  echo "== deploy B during a match with the timer"
  cid="$(caddy_cid)"
  started_at_1="$(docker inspect --format '{{.State.StartedAt}}' "$cid")"
  rm -f "$MODE"
  wait_status "$STATUS" '.schema == 1 and .active_matches == 1 and .match_elapsed_ms < 3000' 30 "default mode runs a fresh match"
  MATCH_ID="$(jq -r '.match_id' "$STATUS")"
  MATCH_START="$(jq -r '.match_started_at_ms' "$STATUS")"
  MATCH_SECS="$(jq -r '.match_seconds' "$STATUS")"
  MATCH_MS="$(python3 -c "print(int(float('$MATCH_SECS') * 1000))")"
  gate_stage "$ARCHIVES/b.tar"
  gate_expect 0 "gate stage B during match exits 0"
  gate_json '.result == "staged"' "gate stage B returns staged"
  RELEASE_B="$(printf '%s\n' "$GATE_OUT" | jq -r '.release.id')"
  deadline=$((SECONDS + 25))
  while [ "$SECONDS" -lt "$deadline" ] && [ ! -e "$DRAIN" ]; do sleep 0.2; done
  check_true "tick timer creates drain file during match" test -e "$DRAIN"
  wait_status "$STATUS" '.schema == 1 and .draining == true and .active_matches == 1 and .match_id == "'"$MATCH_ID"'"' 10 "game reports draining while the match finishes"
  check_eq "$(jq -r '.match_id' "$STATUS")" "$MATCH_ID" "drain keeps the running match"
  check_eq "$(jq -r '.active_matches' "$STATUS")" "1" "drain reports active match while finishing"
  check_eq "$(jq -r '.draining' "$STATUS")" "true" "drain reports draining while finishing"
  deadline=$((SECONDS + MATCH_SECS + 45))
  BAD_EARLY=0
  while [ "$SECONDS" -lt "$deadline" ]; do
    current="$(state_current)"
    if [ "$current" = "$RELEASE_B" ]; then
      break
    fi
    if [ -f "$STATUS" ]; then
      # One read: a switch between reads would mix two releases.
      cur_status="$(cat "$STATUS" 2>/dev/null || true)"
      cur_build="$(jq -r '.build_id // empty' <<<"$cur_status" 2>/dev/null || true)"
      cur_active="$(jq -r '.active_matches // -1' <<<"$cur_status" 2>/dev/null || true)"
      cur_match="$(jq -r '.match_id // empty' <<<"$cur_status" 2>/dev/null || true)"
      if [ "$cur_build" = "$RELEASE_A" ] && [ "$cur_active" = "1" ] && [ "$cur_match" != "$MATCH_ID" ]; then
        BAD_EARLY=1
        fail "match changed before release switched ($cur_match)"
        break
      fi
    fi
    sleep 0.2
  done
  check_eq "$BAD_EARLY" "0" "match stayed the same until the switch"
  wait_current "$ROOT" "$RELEASE_B" 30 "timer applies B during match"
  wait_container_release "$ROOT" "$HOST" game-host "$RELEASE_B" 60 "game container B running and healthy"
  assert_release_files "$ROOT" "$RELEASE_B" "timer apply B"
  cid="$(prod_container_id)"
  NEW_STARTED="$(docker inspect --format '{{.State.StartedAt}}' "$cid")"
  NEW_STARTED_MS="$(date -d "$NEW_STARTED" +%s%3N)"
  check_true "running match kept its full length before switch" \
    test "$NEW_STARTED_MS" -ge "$((MATCH_START + MATCH_MS - 100))"
  check_true "drain file removed after timer apply B" test ! -e "$DRAIN"
  wait_page_contains "https://game.example.com/" "$B_TEXT" 15 "page switches to release B"
  wait_ws_build "wss://game.example.com/ws" "$RELEASE_B" 20 "WebSocket build id switches to B"
  check_eq "$(grep -c '^GAME_RELEASE_ID=' "$ROOT/release.env")" "1" "release.env has one release id line"
  cid="$(caddy_cid)"
  started_at_2="$(docker inspect --format '{{.State.StartedAt}}' "$cid")"
  check_eq "$started_at_2" "$started_at_1" "Caddy container was not restarted by the release switch"

  echo "== broken release rolls back"
  systemctl stop peekaboo-release-tick@my-game.prod-1.timer
  set_mode idle
  wait_status "$STATUS" '.schema == 1 and .active_matches == 0 and .draining == false' 15 "game is idle before broken release"
  gate_stage "$ARCHIVES/bad.tar"
  gate_expect 0 "gate stage broken release exits 0"
  gate_json '.result == "staged"' "gate stage broken release returns staged"
  RELEASE_BAD="$(printf '%s\n' "$GATE_OUT" | jq -r '.release.id')"
  check_true "broken release has an id" test -n "$RELEASE_BAD"
  run_release_server "$SERVER" apply
  rel_expect 5 "broken release apply exits 5"
  rel_json '.result == "failed_rolled_back"' "broken release result failed_rolled_back"
  check_eq "$(state_current)" "$RELEASE_B" "broken release leaves B current"
  check_true "broken release removes waiting release" sh -c \
    "jq -e '.waiting == null' '$ROOT/state.json' >/dev/null"
  wait_container_release "$ROOT" "$HOST" game-host "$RELEASE_B" 60 "healthy B restored after broken release"
  wait_page_contains "https://game.example.com/" "$B_TEXT" 15 "page stays release B after broken release"
  wait_ws_build "wss://game.example.com/ws" "$RELEASE_B" 20 "WebSocket build id stays B after broken release"
  check_true "broken release leaves no drain file" test ! -e "$DRAIN"
  systemctl start peekaboo-release-tick@my-game.prod-1.timer

  echo "== rollback through the release gate"
  set_mode idle
  wait_status "$STATUS" '.schema == 1 and .active_matches == 0 and .draining == false' 15 "game idle before rollback"
  gate "rollback $GAME $SERVER"
  gate_expect 0 "gate rollback exits 0"
  gate_json '.result == "rolled_back" and .changed == true' "gate rollback rolls back to A"
  check_eq "$(state_current)" "$RELEASE_A" "rollback switches current to A"
  check_true "rollback clears previous" sh -c "jq -e '.previous == null' '$ROOT/state.json' >/dev/null"
  wait_container_release "$ROOT" "$HOST" game-host "$RELEASE_A" 60 "game container A running after rollback"
  wait_page_contains "https://game.example.com/" "$A_TEXT" 15 "page switches back to release A"
  wait_ws_build "wss://game.example.com/ws" "$RELEASE_A" 20 "WebSocket build id switches back to A"

  echo "== docker stop and Peekaboo stopped"
  systemctl stop peekaboo-release-tick@my-game.prod-1.timer
  cid="$(prod_container_id)"
  prod_compose stop --timeout 25 game >/dev/null
  check_eq "$(docker inspect --format '{{.State.Status}} {{.State.ExitCode}}' "$cid")" "exited 0" "docker stop exits cleanly with code 0"
  systemctl stop peekaboo.service
  check_true "Peekaboo service is stopped" sh -c "! systemctl is-active --quiet peekaboo.service"
  check_true "admin listener refuses connections while Peekaboo is stopped" sh -c \
    "! curl -fsS --max-time 2 '$ADMIN_BASE/healthz' >/dev/null 2>&1"
  REL_RC=0
  REL_OUT="$("$CTL" release run "$GAME.$SERVER.tick" 2>>"$LOG")" || REL_RC=$?
  rel_expect 0 "release tick starts the game while Peekaboo is stopped"
  wait_container_release "$ROOT" "$HOST" game-host "$RELEASE_A" 60 "game container A starts while Peekaboo is stopped"
  old_updated="$(jq -r '.updated_at_ms' "$STATUS")"
  sleep 1.2
  new_updated="$(jq -r '.updated_at_ms' "$STATUS")"
  check_true "game keeps refreshing status while Peekaboo is stopped" test "$new_updated" -gt "$old_updated"
  check_true "game container keeps running while Peekaboo is stopped" \
    container_running "$(prod_container_id)"
  systemctl start peekaboo.service
  if wait_admin_health; then
    pass "Peekaboo service recovers"
  else
    fail "Peekaboo service recovers"
  fi
  wait_game_connected "$SERVER" "$RELEASE_A" 30 "game reconnects to Peekaboo after it returns"
  systemctl start peekaboo-release-tick@my-game.prod-1.timer

  echo "== staging on and off with a second project"
  rm -rf "$STAGING_HOST"
  install -d -m 0755 "$STAGING_HOST" /etc/peekaboo/releases.d
  cp -a "$TEMPLATE_SRC/." "$STAGING_HOST/"
  cp "$HOST/.env" "$STAGING_HOST/.env"
  python3 - "$STAGING_HOST/.env" <<'PY'
import pathlib
import sys

path = pathlib.Path(sys.argv[1])
values = {
    "COMPOSE_PROJECT_NAME": "game-staging",
    "SERVER_ID": "staging-1",
    "GAME_PUBLISH_PORT": "9081",
    "GAME_RELEASES_ROOT": "/var/lib/peekaboo-releases/my-game.staging-1",
    "GAME_RUN_DIR": "/run/my-game-staging",
    "GAME_STATUS_FILE": "/run/my-game-staging/status.json",
    "GAME_DRAIN_FILE": "/run/my-game-staging/drain",
    "GAME_STOP_FILE": "/run/my-game-staging/stop",
    "GAME_KEY_FILE": "/etc/peekaboo/keys/my-game.staging-1.json",
    "COMPOSE_PROFILES": "",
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
  chmod 0600 "$STAGING_HOST/.env"
  python3 - "$TEMPLATE_SRC/release.toml.example" \
    /etc/peekaboo/releases.d/my-game.staging-1.toml <<'PY'
import pathlib
import sys

text = pathlib.Path(sys.argv[1]).read_text(encoding="utf-8")
text = text.replace('server_id = "prod-1"', 'server_id = "staging-1"')
text = text.replace("/var/lib/peekaboo-releases/my-game.prod-1",
                    "/var/lib/peekaboo-releases/my-game.staging-1")
text = text.replace("/run/my-game/", "/run/my-game-staging/")
text = text.replace('project = "game-host"', 'project = "game-staging"')
text = text.replace('directory = "/opt/game-host"', 'directory = "/opt/game-host-staging"')
pathlib.Path(sys.argv[2]).write_text(text, encoding="utf-8")
PY
  chmod 0644 /etc/peekaboo/releases.d/my-game.staging-1.toml
  "$VM_DIR/deploy/install-docker-host.sh" --binary "$VM_DIR/bin/peekaboo-ctl" --yes \
    --helper-user 10001 --game-user 10002 --run-dir /run/my-game-staging >/dev/null
  if [ ! -d "$STAGING_RUN_DIR" ]; then
    systemd-tmpfiles --create /etc/tmpfiles.d/peekaboo-games.conf
  fi
  check_true "staging run folder created by tmpfiles" test -d "$STAGING_RUN_DIR"
  runuser -u peekaboo -- env HOME="$DB_DIR" "$PEEKABOO" \
    server add --game "$GAME" --id "$STAGING_SERVER" --kind dedicated \
    --key-out "$DB_DIR/my-game.staging-1.key.json" --config "$CONFIG" >/dev/null
  install -m 0640 -o root -g 10002 "$DB_DIR/my-game.staging-1.key.json" \
    /etc/peekaboo/keys/my-game.staging-1.json
  rm -f "$DB_DIR/my-game.staging-1.key.json"
  systemctl enable --now peekaboo-release-tick@my-game.staging-1.timer
  run_release_server "$STAGING_SERVER" stage --file "$ARCHIVES/c.tar"
  rel_expect 0 "staging release C stage exits 0"
  run_release_server "$STAGING_SERVER" apply
  rel_expect 0 "staging release C apply exits 0"
  RELEASE_C="$(staging_state_current)"
  wait_container_release "$STAGING_ROOT" "$STAGING_HOST" game-staging "$RELEASE_C" 60 "staging container C running and healthy"
  assert_release_files "$STAGING_ROOT" "$RELEASE_C" "staging deploy C"
  check_eq "$(prod_container_release)" "$RELEASE_A" "staging deploy does not change production container"
  check_true "production and staging containers use separate release roots" sh -c \
    "test '$(prod_container_release)' = '$RELEASE_A' && test '$(staging_container_release)' = '$RELEASE_C'"
  if ! grep -q '^STAGING_GAME_HOST=' "$HOST/.env"; then
    cat >>"$HOST/.env" <<'EOF'
STAGING_GAME_HOST=staging.example.com
STAGING_GAME_RELEASES_ROOT=/var/lib/peekaboo-releases/my-game.staging-1
STAGING_GAME_PUBLISH_PORT=9081
EOF
  fi
  (cd "$HOST" && docker compose --env-file .env --env-file "$ROOT/release.env" \
    -f docker-compose.yml -f docker-compose.staging.yml --profile caddy \
    up -d --no-deps caddy) >/dev/null
  wait_https "https://staging.example.com/" 45 "Caddy serves the staging site over HTTPS"
  wait_page_contains "https://staging.example.com/" "$C_TEXT" 15 "staging page shows release C content"
  wait_page_contains "https://game.example.com/" "$A_TEXT" 15 "production page still shows A while staging is on"
  cid="$(caddy_cid)"
  mounts="$(docker inspect --format '{{range .Mounts}}{{println .Source}}{{end}}' "$cid")"
  check_true "Caddy mounts the staging release root while staging is on" sh -c \
    "printf '%s\n' '$mounts' | grep -Fq '$STAGING_ROOT'"
  page_contains "https://staging.example.com/" "$C_TEXT" "staging page content is isolated from production"
  (cd "$HOST" && docker compose --env-file .env --env-file "$ROOT/release.env" \
    -f docker-compose.yml --profile caddy up -d --no-deps caddy --force-recreate) >/dev/null
  sleep 2
  staging_body="$(curl -sk --max-time 5 https://staging.example.com/ 2>/dev/null || true)"
  if grep -Fq "$C_TEXT" <<<"$staging_body"; then
    fail "staging site is off after removing the override"
  else
    pass "staging site is off after removing the override"
  fi
  wait_page_contains "https://game.example.com/" "$A_TEXT" 15 "production page still shows A after staging is off"
  cid="$(caddy_cid)"
  mounts="$(docker inspect --format '{{range .Mounts}}{{println .Source}}{{end}}' "$cid")"
  if grep -Fq "$STAGING_ROOT" <<<"$mounts"; then
    fail "Caddy still mounts the staging release root after staging is off"
  else
    pass "Caddy no longer mounts the staging release root"
  fi

  echo "== reboot preparation"
  rm -f "$MODE"
  systemctl start peekaboo-release-tick@my-game.prod-1.timer
  wait_status "$STATUS" '.schema == 1 and .active_matches == 1' 30 "game runs a match before reboot"
  wait_game_connected "$SERVER" "$RELEASE_A" 30 "game connected before reboot"
  record_reboot_run_id "before reboot"
  printf '%s\n' "$RELEASE_A" >"$VM_DIR/template-expected-current"
  printf '%s\n' "$RELEASE_C" >"$VM_DIR/template-expected-staging"
  sync
  echo "guest template tests phase1: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

post_reboot() {
  : >"$LOG"
  local expected_a expected_c
  expected_a="$(cat "$VM_DIR/template-expected-current" 2>/dev/null || true)"
  expected_c="$(cat "$VM_DIR/template-expected-staging" 2>/dev/null || true)"

  echo "== post-reboot template checks"
  check_true "/run/my-game recreated at boot" test -d "$RUN_DIR"
  check_eq "$(stat -c '%u %g %a' "$RUN_DIR" 2>/dev/null || true)" "10002 10002 755" "run folder owner and mode from tmpfiles"
  check_true "tmpfiles game entry installs /run/my-game" grep -q "/run/my-game" /etc/tmpfiles.d/peekaboo-games.conf
  if wait_admin_health; then
    pass "Peekaboo service returned after reboot"
  else
    fail "Peekaboo service returned after reboot"
  fi
  check_true "helper socket unit active after reboot" systemctl is-active --quiet peekaboo-ctl.socket
  check_true "Docker active after reboot" systemctl is-active --quiet docker
  check_true "agent relay active after reboot" systemctl is-active --quiet peekaboo-vm-agent-relay.service
  check_true "release tick timer active after reboot" systemctl is-active --quiet peekaboo-release-tick@my-game.prod-1.timer
  check_true "release shutdown unit active after reboot" systemctl is-active --quiet peekaboo-release-shutdown@my-game.prod-1.service
  check_true "shutdown flag removed at boot" test ! -e /run/peekaboo-release/my-game.prod-1.shutdown
  wait_container_release "$ROOT" "$HOST" game-host "$expected_a" 90 "production container A returns after reboot"
  wait_current "$ROOT" "$expected_a" 60 "production state returns to A after reboot"
  assert_release_files "$ROOT" "$expected_a" "post-reboot production release"
  wait_status "$STATUS" '.schema == 1 and .build_id == "'"$expected_a"'"' 20 "production status fresh with build id A after reboot"
  wait_https "https://game.example.com/" 60 "production page returns after reboot"
  wait_page_contains "https://game.example.com/" "release A" 15 "production page shows release A after reboot"
  wait_ws_build "wss://game.example.com/ws" "$expected_a" 30 "WebSocket build id A returns after reboot"
  wait_game_connected "$SERVER" "$expected_a" 40 "game reconnects to Peekaboo after reboot"
  assert_reboot_run_clean "reboot 1"
  wait_container_release "$STAGING_ROOT" "$STAGING_HOST" game-staging "$expected_c" 90 "staging container C returns after reboot"
  check_true "staging site stays off after reboot" sh -c \
    "! curl -sk --max-time 5 https://staging.example.com/ 2>/dev/null | grep -Fq 'release C'"
  echo "guest template tests post-reboot: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

prepare_reboot() {
  : >"$LOG"
  local expected_a
  expected_a="$(cat "$VM_DIR/template-expected-current" 2>/dev/null || true)"
  if [ -z "$expected_a" ]; then
    expected_a="$(state_current)"
  fi
  rm -f "$MODE"
  systemctl start peekaboo-release-tick@my-game.prod-1.timer
  wait_admin_health || fail "Peekaboo healthy before extra reboot"
  wait_container_release "$ROOT" "$HOST" game-host "$expected_a" 60 "production container running before extra reboot"
  wait_status "$STATUS" '.schema == 1 and .active_matches == 1 and .build_id == "'"$expected_a"'"' 30 "game runs a match before extra reboot"
  wait_game_connected "$SERVER" "$expected_a" 30 "game connected before extra reboot"
  record_reboot_run_id "before extra reboot"
  sync
  echo "guest template tests prepare-reboot: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

verify_reboot() {
  : >"$LOG"
  local expected_a
  expected_a="$(cat "$VM_DIR/template-expected-current" 2>/dev/null || true)"
  if [ -z "$expected_a" ]; then
    expected_a="$(state_current)"
  fi
  echo "== extra reboot clean-stop checks"
  if wait_admin_health; then
    pass "Peekaboo service returned after extra reboot"
  else
    fail "Peekaboo service returned after extra reboot"
  fi
  check_true "release tick timer active after extra reboot" systemctl is-active --quiet peekaboo-release-tick@my-game.prod-1.timer
  check_true "release shutdown unit active after extra reboot" systemctl is-active --quiet peekaboo-release-shutdown@my-game.prod-1.service
  check_true "shutdown flag removed at extra boot" test ! -e /run/peekaboo-release/my-game.prod-1.shutdown
  wait_container_release "$ROOT" "$HOST" game-host "$expected_a" 90 "production container returns after extra reboot"
  wait_status "$STATUS" '.schema == 1 and .build_id == "'"$expected_a"'"' 30 "production status fresh after extra reboot"
  wait_game_connected "$SERVER" "$expected_a" 40 "game reconnects after extra reboot"
  assert_reboot_run_clean "extra reboot"
  echo "guest template tests verify-reboot: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

case "${1:-}" in
  phase1) phase1 ;;
  post-reboot) post_reboot ;;
  prepare-reboot) prepare_reboot ;;
  verify-reboot) verify_reboot ;;
  *)
    echo "usage: template-tests.sh phase1|post-reboot|prepare-reboot|verify-reboot" >&2
    exit 2
    ;;
esac
