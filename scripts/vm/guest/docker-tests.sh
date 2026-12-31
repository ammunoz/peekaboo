#!/usr/bin/env bash
# Functional tests for Peekaboo running in Docker Compose with the host helper
# and shared network, driving the real host-template game.
# Usage: docker-tests.sh phase1 | docker-tests.sh post-reboot
set -euo pipefail

GAME="my-game"
SERVER="prod-1"
VM_DIR="/opt/peekaboo-vm"
PROJECT_DIR="/opt/peekaboo"
HOST="/opt/game-host"
ARCHIVES="$VM_DIR/releases"
ROOT="/var/lib/peekaboo-releases/my-game.prod-1"
RUN_DIR="/run/my-game"
STATUS="$RUN_DIR/status.json"
DRAIN="$RUN_DIR/drain"
MODE="$RUN_DIR/test-mode"
CTL="/usr/local/bin/peekaboo-ctl"
ADMIN_HOST="peekaboo.example.ts.net:8443"
ADMIN_LOGIN="admin@example.com"
ADMIN_ORIGIN="https://peekaboo.example.ts.net:8443"
LOG="/var/log/peekaboo-vm-tests.log"
BACKUP_HOOK_STATE="/var/lib/peekaboo-backup-hook/state.json"
BACKUP_HOOK_STATUS="/var/lib/peekaboo-update/backup-hook.json"
BACKUP_HOOK_CONF="/etc/peekaboo-backup-hook.conf"
BACKUP_COPIES="/root/backup-copies"

PASSED=0
FAILED=0
REL_RC=0
REL_OUT=""
POST_CODE="000"
POST_BODY=""
CSRF_VALUE=""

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
stage_archive() {
  local name="$1"
  run_release stage --file "$ARCHIVES/$name.tar"
  rel_expect 0 "stage release $name exits 0"
  rel_json '.result == "staged"' "stage release $name result staged"
  STAGED_ID="$(printf '%s\n' "$REL_OUT" | jq -r '.release.id')"
}
prod_compose() {
  (cd "$HOST" && docker compose -p game-host --env-file "$HOST/.env" \
    --env-file "$ROOT/release.env" -f "$HOST/docker-compose.yml" "$@")
}
peekaboo_compose() {
  (cd "$PROJECT_DIR" && docker compose "$@")
}
net_pid() {
  local cid
  cid="$(cd "$PROJECT_DIR" && docker compose ps -q net 2>/dev/null | head -n 1 || true)"
  [ -n "$cid" ] || return 0
  docker inspect --format '{{.State.Pid}}' "$cid" 2>/dev/null || true
}
admin_curl() {
  local pid
  pid="$(net_pid)"
  [ -n "$pid" ] || return 1
  nsenter -t "$pid" -n curl "$@"
}
admin_health() {
  admin_curl -fsS --max-time 3 -H "Host: $ADMIN_HOST" \
    -H "Tailscale-User-Login: $ADMIN_LOGIN" \
    http://127.0.0.1:8787/healthz >/dev/null 2>&1
}
wait_admin_health() {
  local deadline=$((SECONDS + 60))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if admin_health; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}
admin_get() {
  admin_curl -fsS --max-time 10 -H "Host: $ADMIN_HOST" \
    -H "Tailscale-User-Login: $ADMIN_LOGIN" \
    "http://127.0.0.1:8787/api/v1$1"
}
admin_csrf() {
  admin_get /me | jq -r '.csrf // empty'
}
admin_post() {
  local path="$1" body="$2" out
  POST_CODE="000"
  POST_BODY=""
  CSRF_VALUE="$(admin_csrf || true)"
  out="$(admin_curl -sS --max-time 45 -w '\n%{http_code}' -X POST \
    "http://127.0.0.1:8787/api/v1$path" \
    -H "Host: $ADMIN_HOST" \
    -H "Tailscale-User-Login: $ADMIN_LOGIN" \
    -H "Origin: $ADMIN_ORIGIN" \
    -H "X-Peekaboo-CSRF: $CSRF_VALUE" \
    -H "Content-Type: application/json" \
    --data "$body" 2>/dev/null || true)"
  POST_CODE="$(printf '%s\n' "$out" | tail -n 1)"
  POST_BODY="$(printf '%s\n' "$out" | sed '$d')"
}
wait_helper_available() {
  local deadline=$((SECONDS + 20))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if admin_get "/games/$GAME/ops?server=$SERVER" 2>/dev/null | jq -e '.helper_available == true' >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}
state_current() {
  jq -r '.current.id // empty' "$ROOT/state.json" 2>/dev/null || true
}
waiting_id() {
  jq -r '.waiting.id // empty' "$ROOT/state.json" 2>/dev/null || true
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
prod_container_id() {
  [ -f "$ROOT/release.env" ] || return 0
  (cd "$HOST" && docker compose -p game-host --env-file "$HOST/.env" \
    --env-file "$ROOT/release.env" -f "$HOST/docker-compose.yml" \
    ps -q game 2>/dev/null | head -n 1 || true)
}
container_release() {
  local cid="$1" src
  [ -n "$cid" ] || return 0
  src="$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/game"}}{{.Source}}{{end}}{{end}}' "$cid" 2>/dev/null || true)"
  src="${src#"$ROOT/releases/"}"
  src="${src%/server}"
  printf '%s' "$src"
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
  local want="$1" seconds="$2" desc="$3"
  local deadline=$((SECONDS + seconds)) cid rel
  while [ "$SECONDS" -lt "$deadline" ]; do
    cid="$(prod_container_id)"
    rel="$(container_release "$cid")"
    if [ "$rel" = "$want" ] && container_running "$cid" && container_healthy "$cid"; then
      pass "$desc"
      return 0
    fi
    sleep 0.5
  done
  fail "$desc (container=$(container_release "$(prod_container_id)") want=$want)"
  return 0
}
assert_release_files() {
  local id="$1" label="$2"
  local cur live env
  cur="$(state_current)"
  check_eq "$cur" "$id" "$label: state current"
  live="$(readlink "$ROOT/live/web" 2>/dev/null || true)"
  check_eq "$live" "../releases/$id/web" "$label: live/web symlink"
  env="$(sed -n 's/^GAME_RELEASE_ID=//p' "$ROOT/release.env" 2>/dev/null || true)"
  check_eq "$env" "$id" "$label: release.env"
  if python3 "$VM_DIR/verify-release.py" "$ROOT/releases/$id" >/dev/null 2>"$VM_DIR/verify.err"; then
    pass "$label: release files match release.json"
  else
    fail "$label: release files match release.json ($(cat "$VM_DIR/verify.err" 2>/dev/null || true))"
  fi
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
set_mode() {
  printf '%s\n' "$1" >"$MODE"
  chmod 0644 "$MODE"
}
check_compose_min_version() {
  local version
  version="$(docker compose version --short 2>/dev/null || true)"
  version="${version#v}"
  python3 - "$version" <<'PY'
import sys

def parts(v):
    return [int("".join(ch for ch in piece if ch.isdigit()) or 0) for piece in v.split(".")] + [0, 0]

raise SystemExit(0 if parts(sys.argv[1]) >= parts("2.24.4") else 1)
PY
}
api_job_ok() {
  local desc="$1"
  check_eq "$POST_CODE" "200" "$desc HTTP status"
  json_expr "$POST_BODY" '.ok == true and .job.state == "succeeded"' "$desc succeeded"
}
SRV_RC=0
SRV_OUT=""
run_server_status() {
  SRV_RC=0
  SRV_OUT="$(cd "$PROJECT_DIR" && docker compose exec -T peekaboo \
    peekaboo server status "$@" 2>>"$LOG")" || SRV_RC=$?
}
run_server_status_detached() {
  SRV_RC=0
  SRV_OUT="$(cd "$PROJECT_DIR" && docker compose run --rm --no-deps \
    --entrypoint peekaboo peekaboo server status "$@" 2>>"$LOG")" || SRV_RC=$?
}
srv_expect_rc() {
  local want="$1" desc="$2"
  if [ "$SRV_RC" -eq "$want" ]; then
    pass "$desc"
  else
    fail "$desc (rc=$SRV_RC want=$want, output: ${SRV_OUT:-<empty>})"
  fi
}
srv_expect_json() {
  local expr="$1" desc="$2"
  if printf '%s\n' "$SRV_OUT" | jq -e "$expr" >/dev/null 2>&1; then
    pass "$desc"
  else
    fail "$desc (output: ${SRV_OUT:-<empty>})"
  fi
}
install_working_backup_helper() {
  local tmp
  tmp="$(mktemp /root/.vm-backup-hook.XXXXXX)"
  cat >"$tmp" <<'HOOK'
#!/usr/bin/env bash
set -euo pipefail
mkdir -p /root/backup-copies
exec cp -p "$1" "$1.sha256" /root/backup-copies/
HOOK
  chown root:root "$tmp"
  chmod 0755 "$tmp"
  mv -f "$tmp" /root/vm-backup-hook.sh
}

phase1() {
  : >"$LOG"
  local RELEASE_A="" RELEASE_B="" RELEASE_C="" RELEASE_D="" RELEASE_E="" RELEASE_F=""
  local cid old_cid new_cid new_started
  local MATCH_ID MATCH_START_MS MATCH_SECONDS MATCH_MS DEADLINE CUR CUR_ACTIVE CUR_MATCH CUR_UPDATED FULL_MATCH END_MS
  local OPS_JSON servers

  echo "== Docker host setup and isolation"
  check_true "Docker Compose is 2.24.4 or newer" check_compose_min_version
  check_true "native Peekaboo service is stopped" sh -c '! systemctl is-active --quiet peekaboo.service'
  check_true "helper socket unit active" systemctl is-active --quiet peekaboo-ctl.socket
  check_eq "$(stat -c '%a %g' /run/peekaboo-ctl/control.sock 2>/dev/null || true)" "660 10001" "helper socket mode and group"
  check_true "helper ReadWritePaths includes the release root" sh -c \
    "grep -q '/var/lib/peekaboo-releases/my-game.prod-1' /etc/systemd/system/peekaboo-ctl@.service.d/10-readwrite-paths.conf"
  check_true "/var/lib/peekaboo-update exists for the helper override mount" test -d /var/lib/peekaboo-update
  check_true "host-template .env keeps the default PEEKABOO_URL" sh -c \
    "grep -qx 'PEEKABOO_URL=ws://peekaboo:18788/v1/server' '$HOST/.env'"
  check_true "Docker Peekaboo stack is healthy" wait_admin_health

  cid="$(cd "$PROJECT_DIR" && docker compose ps -q peekaboo)"
  check_eq "$(docker inspect --format '{{.Config.User}}' "$cid")" "10001:10001" "Peekaboo container runs as uid 10001"
  check_eq "$(docker inspect --format '{{.State.Health.Status}}' "$cid")" "healthy" "Peekaboo container healthcheck is healthy"
  check_eq "$(cd "$PROJECT_DIR" && docker compose exec -T peekaboo id -u | tr -d '\r')" "10001" "Peekaboo process uid is 10001"
  if (cd "$PROJECT_DIR" && docker compose exec -T peekaboo test ! -e /var/run/docker.sock); then
    pass "Peekaboo container cannot see the Docker socket"
  else
    fail "Peekaboo container can see the Docker socket"
  fi
  mounts="$(docker inspect --format '{{range .Mounts}}{{println .Source}}{{end}}' "$cid")"
  if printf '%s\n' "$mounts" | grep -q 'docker.sock'; then
    fail "Peekaboo container mounts the Docker socket"
  else
    pass "Peekaboo container has no Docker socket mount"
  fi
  RUNTIME_IMAGE="$(sed -n 's/^GAME_RUNTIME_IMAGE=//p' "$HOST/.env")"
  SOCKET_RC=0
  SOCKET_ERR="$(docker run --rm --user 10002:10002 --network none \
    -v /run/peekaboo-ctl:/run/peekaboo-ctl:ro "$RUNTIME_IMAGE" \
    bash -c 'exec 3<>/run/peekaboo-ctl/control.sock' 2>&1)" || SOCKET_RC=$?
  check_true "game uid 10002 cannot use the helper socket" test "$SOCKET_RC" -ne 0
  if printf '%s\n' "$SOCKET_ERR" | grep -qi 'permission denied'; then
    pass "helper socket refusal is permission denied"
  else
    fail "helper socket refusal is not permission denied (output: $SOCKET_ERR)"
  fi

  echo "== first deploy A and helper overview"
  systemctl stop peekaboo-release-tick@my-game.prod-1.timer
  pass "tick timer paused for controlled API checks"
  stage_archive a
  RELEASE_A="$STAGED_ID"
  run_release apply
  rel_expect 0 "first deploy A exits 0"
  rel_json '.result == "applied" and .changed == true' "first deploy A result applied"
  wait_container_release "$RELEASE_A" 90 "game container A running and healthy"
  assert_release_files "$RELEASE_A" "first deploy A"
  wait_status '.schema == 1 and .build_id == "'"$RELEASE_A"'"' 30 "status reports build id A"
  wait_game_connected "$GAME" "$SERVER" "$RELEASE_A" 40 "game connects to Docker Peekaboo with build id A"
  OPS_JSON="$(admin_get "/games/$GAME/ops?server=$SERVER" || true)"
  json_expr "$OPS_JSON" '.helper_available == true' "Docker Peekaboo reaches the helper socket"
  json_expr "$OPS_JSON" '.capabilities.restart == true and .capabilities.apply_pending == true and .capabilities.rollback == true and .capabilities.discard_pending == true and .capabilities.hold == true' "ops overview lists release and hold capabilities"
  check_eq "$(printf '%s\n' "$OPS_JSON" | jq -r '.last_probe.unit // empty')" "active" "ops probe is active through helper"

  echo "== dashboard restart"
  set_mode idle
  wait_status '.schema == 1 and .active_matches == 0 and .draining == false' 15 "game idle before dashboard restart"
  old_cid="$(prod_container_id)"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"restart","reason":"vm docker restart","confirm_phrase":"RESTART"}'
  api_job_ok "dashboard restart"
  wait_container_release "$RELEASE_A" 60 "restarted container runs release A"
  new_cid="$(prod_container_id)"
  check_true "dashboard restart replaced the game container" test -n "$new_cid" -a "$new_cid" != "$old_cid"
  assert_release_files "$RELEASE_A" "dashboard restart"
  wait_status '.schema == 1 and .build_id == "'"$RELEASE_A"'"' 20 "status build id A after dashboard restart"
  wait_game_connected "$GAME" "$SERVER" "$RELEASE_A" 30 "game reconnects after dashboard restart"

  echo "== dashboard apply_pending and rollback"
  stage_archive b
  RELEASE_B="$STAGED_ID"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"apply_pending","reason":"vm docker apply B","confirm_phrase":"APPLY_PENDING"}'
  api_job_ok "dashboard apply_pending B"
  wait_current "$RELEASE_B" 60 "dashboard apply_pending switches current to B"
  wait_container_release "$RELEASE_B" 90 "dashboard apply_pending container B running and healthy"
  assert_release_files "$RELEASE_B" "dashboard apply_pending B"
  check_eq "$(jq -r '.previous.id // empty' "$ROOT/state.json")" "$RELEASE_A" "apply_pending B keeps A as previous"
  wait_status '.schema == 1 and .build_id == "'"$RELEASE_B"'"' 30 "status build id B"
  wait_game_connected "$GAME" "$SERVER" "$RELEASE_B" 40 "game connects with build id B"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"rollback","reason":"vm docker rollback","confirm_phrase":"ROLLBACK"}'
  api_job_ok "dashboard rollback"
  wait_current "$RELEASE_A" 60 "dashboard rollback switches current to A"
  wait_container_release "$RELEASE_A" 90 "dashboard rollback container A running and healthy"
  assert_release_files "$RELEASE_A" "dashboard rollback to A"
  check_eq "$(jq -r '.previous.id // empty' "$ROOT/state.json")" "" "dashboard rollback clears previous"
  wait_status '.schema == 1 and .build_id == "'"$RELEASE_A"'"' 30 "status build id A after rollback"
  wait_game_connected "$GAME" "$SERVER" "$RELEASE_A" 40 "game reconnects with build id A after rollback"

  echo "== dashboard apply_pending during a match waits and the match completes"
  stage_archive c
  RELEASE_C="$STAGED_ID"
  set_mode match
  wait_status '.schema == 1 and .active_matches == 1 and .draining == false and .match_elapsed_ms < 3000' 40 "game runs a fresh match"
  MATCH_ID="$(jq -r '.match_id' "$STATUS")"
  MATCH_START_MS="$(jq -r '.match_started_at_ms' "$STATUS")"
  MATCH_SECONDS="$(jq -r '.match_seconds' "$STATUS")"
  MATCH_MS="$(python3 -c "print(int(float('$MATCH_SECONDS') * 1000))")"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"apply_pending","reason":"vm docker match apply","confirm_phrase":"APPLY_PENDING"}'
  api_job_ok "dashboard apply_pending during match"
  check_eq "$(waiting_id)" "$RELEASE_C" "apply_pending during match leaves C waiting"
  check_true "drain file appears while C waits" test -e "$DRAIN"
  sleep 2
  check_eq "$(state_current)" "$RELEASE_A" "apply_pending during match keeps A current"
  check_eq "$(container_release "$(prod_container_id)")" "$RELEASE_A" "apply_pending during match keeps container A"
  wait_status '.schema == 1 and .draining == true and .active_matches == 1 and .match_id == "'"$MATCH_ID"'"' 10 "game reports draining while finishing the match"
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
  check_eq "$FULL_MATCH" "1" "running match keeps its full length ($MATCH_SECONDS s)"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"apply_pending","reason":"vm docker apply C after match","confirm_phrase":"APPLY_PENDING"}'
  api_job_ok "dashboard apply_pending after match completed"
  wait_current "$RELEASE_C" 60 "apply_pending after match switches current to C"
  wait_container_release "$RELEASE_C" 90 "container C running and healthy"
  assert_release_files "$RELEASE_C" "apply_pending during match C"
  new_cid="$(prod_container_id)"
  new_started="$(docker inspect --format '{{.State.StartedAt}}' "$new_cid")"
  new_started="$(date -d "$new_started" +%s%3N)"
  check_true "new release started after the match finished" \
    test "$new_started" -ge "$((MATCH_START_MS + MATCH_MS - 100))"
  check_true "drain file removed after apply C" test ! -e "$DRAIN"
  wait_status '.schema == 1 and .build_id == "'"$RELEASE_C"'"' 30 "status build id C"
  wait_game_connected "$GAME" "$SERVER" "$RELEASE_C" 40 "game connects with build id C"

  echo "== dashboard discard_pending"
  set_mode idle
  wait_status '.schema == 1 and .active_matches == 0 and .draining == false' 15 "game idle before discard"
  stage_archive d
  RELEASE_D="$STAGED_ID"
  check_eq "$(waiting_id)" "$RELEASE_D" "staged D is waiting"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"discard_pending","reason":"vm docker discard","confirm_phrase":"DISCARD_PENDING"}'
  api_job_ok "dashboard discard_pending"
  check_eq "$(waiting_id)" "" "dashboard discard_pending removes waiting D"
  check_true "discarded D folder is removed" test ! -d "$ROOT/releases/$RELEASE_D"
  check_eq "$(state_current)" "$RELEASE_C" "discard_pending keeps C current"
  check_eq "$(container_release "$(prod_container_id)")" "$RELEASE_C" "discard_pending keeps container C"
  check_true "discard_pending leaves no drain file" test ! -e "$DRAIN"

  echo "== dashboard hold set and clear"
  stage_archive e
  RELEASE_E="$STAGED_ID"
  check_eq "$(waiting_id)" "$RELEASE_E" "staged E is waiting"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"hold_set","reason":"vm docker hold"}'
  api_job_ok "dashboard hold_set"
  check_true "dashboard hold_set creates the hold file" test -f "$ROOT/hold"
  json_expr "$(cat "$ROOT/hold")" '.actor == "'"$ADMIN_LOGIN"'" and .reason == "vm docker hold"' "hold file names actor and reason"
  check_eq "$(state_current)" "$RELEASE_C" "hold_set keeps C current"
  check_eq "$(container_release "$(prod_container_id)")" "$RELEASE_C" "hold_set keeps container C"
  check_eq "$(waiting_id)" "$RELEASE_E" "hold_set keeps E waiting"
  check_true "hold_set removes drain file" test ! -e "$DRAIN"
  OPS_JSON="$(admin_get "/games/$GAME/ops?server=$SERVER" || true)"
  json_expr "$OPS_JSON" '.hold == true' "ops overview reports hold set"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"hold_clear","reason":"vm docker clear hold"}'
  api_job_ok "dashboard hold_clear"
  check_true "dashboard hold_clear removes the hold file" test ! -e "$ROOT/hold"
  check_eq "$(state_current)" "$RELEASE_C" "hold_clear keeps C current"
  check_eq "$(container_release "$(prod_container_id)")" "$RELEASE_C" "hold_clear keeps container C"
  check_eq "$(waiting_id)" "$RELEASE_E" "hold_clear keeps E waiting"
  OPS_JSON="$(admin_get "/games/$GAME/ops?server=$SERVER" || true)"
  json_expr "$OPS_JSON" '.hold == false' "ops overview reports hold clear"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"apply_pending","reason":"vm docker apply E after hold","confirm_phrase":"APPLY_PENDING"}'
  api_job_ok "dashboard apply_pending E after hold clear"
  wait_current "$RELEASE_E" 60 "apply_pending switches current to E after hold clear"
  wait_container_release "$RELEASE_E" 90 "container E running and healthy"
  assert_release_files "$RELEASE_E" "apply_pending after hold clear E"
  check_eq "$(jq -r '.previous.id // empty' "$ROOT/state.json")" "$RELEASE_C" "E keeps C as previous"
  wait_status '.schema == 1 and .build_id == "'"$RELEASE_E"'"' 30 "status build id E"
  wait_game_connected "$GAME" "$SERVER" "$RELEASE_E" 40 "game connects with build id E"

  echo "== helper restart and helper unavailable"
  systemctl restart peekaboo-ctl@main.service
  if wait_helper_available; then
    pass "Docker Peekaboo reaches helper again after helper restart"
  else
    fail "Docker Peekaboo reaches helper again after helper restart"
  fi
  systemctl stop peekaboo-ctl@main.service peekaboo-ctl.socket
  OPS_JSON="$(admin_get "/games/$GAME/ops?server=$SERVER" || true)"
  json_expr "$OPS_JSON" '.helper_available == false' "ops overview reports helper unavailable when socket is down"
  admin_post "/games/$GAME/ops/preview" '{"server_id":"prod-1","action":"restart"}'
  check_eq "$POST_CODE" "503" "ops preview with helper down returns 503"
  json_expr "$POST_BODY" '.error == "helper_unavailable"' "ops preview helper-down error is helper_unavailable"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"restart","reason":"vm helper down","confirm_phrase":"RESTART"}'
  check_eq "$POST_CODE" "503" "ops action with helper down returns 503"
  json_expr "$POST_BODY" '.error == "helper_unavailable"' "ops action helper-down error is helper_unavailable"
  systemctl start peekaboo-ctl.socket
  if wait_helper_available; then
    pass "helper socket recovers after restarting the socket"
  else
    fail "helper socket recovers after restarting the socket"
  fi

  echo "== dashboard apply overlapping with a CLI apply"
  stage_archive f
  RELEASE_F="$STAGED_ID"
  set_mode idle
  wait_status '.schema == 1 and .active_matches == 0 and .draining == false' 15 "game idle before overlapping applies"
  rm -f "$VM_DIR/overlap-api.out" "$VM_DIR/overlap-cli.out" "$VM_DIR/overlap-cli.rc"
  CSRF_VALUE="$(admin_csrf)"
  (
    out="$(admin_curl -sS --max-time 45 -w '\n%{http_code}' -X POST \
      "http://127.0.0.1:8787/api/v1/games/$GAME/ops" \
      -H "Host: $ADMIN_HOST" \
      -H "Tailscale-User-Login: $ADMIN_LOGIN" \
      -H "Origin: $ADMIN_ORIGIN" \
      -H "X-Peekaboo-CSRF: $CSRF_VALUE" \
      -H "Content-Type: application/json" \
      --data '{"server_id":"prod-1","action":"apply_pending","reason":"vm overlap api","confirm_phrase":"APPLY_PENDING"}' \
      2>/dev/null || true)"
    printf '%s\n' "$out" >"$VM_DIR/overlap-api.out"
  ) &
  API_PID=$!
  (
    rc=0
    "$CTL" release apply --game "$GAME" --server "$SERVER" \
      >"$VM_DIR/overlap-cli.out" 2>>"$LOG" || rc=$?
    printf '%s\n' "$rc" >"$VM_DIR/overlap-cli.rc"
  ) &
  CLI_PID=$!
  wait "$API_PID"
  wait "$CLI_PID"
  wait_current "$RELEASE_F" 90 "overlapping applies leave F current"
  wait_container_release "$RELEASE_F" 90 "overlapping applies leave container F running and healthy"
  assert_release_files "$RELEASE_F" "overlapping applies F"
  check_eq "$(jq -r '.waiting == null and .transaction == null' "$ROOT/state.json")" "true" "overlapping applies leave no waiting release or transaction"
  check_eq "$(grep -c '^GAME_RELEASE_ID=' "$ROOT/release.env" 2>/dev/null || true)" "1" "overlapping applies leave one release.env id line"
  wait_status '.schema == 1 and .build_id == "'"$RELEASE_F"'"' 30 "status build id F after overlapping applies"
  wait_game_connected "$GAME" "$SERVER" "$RELEASE_F" 40 "game connects with build id F"
  if grep -Fq 'applied' "$VM_DIR/overlap-api.out" 2>/dev/null ||
    grep -Fq 'applied' "$VM_DIR/overlap-cli.out" 2>/dev/null; then
    pass "at least one overlapping apply reported applied"
  else
    fail "no overlapping apply reported applied (api: $(cat "$VM_DIR/overlap-api.out" 2>/dev/null || true), cli: $(cat "$VM_DIR/overlap-cli.out" 2>/dev/null || true))"
  fi

  echo "== server status in Docker"
  run_server_status --game "$GAME" --id "$SERVER" --json
  srv_expect_rc 0 "Docker server status connected exits 0"
  srv_expect_json '.status == "connected" and .connected == true and .registered == true and .build_id == "'"$RELEASE_F"'"' \
    "Docker server status reports connected build id F"
  run_server_status --game "$GAME" --id nope --json
  srv_expect_rc 3 "Docker server status unknown id exits 3"
  srv_expect_json '.status == "not_connected" and .registered == false' \
    "Docker server status unknown id is not connected and not registered"

  echo "== Peekaboo container removed and recreated while the game runs"
  old_cid="$(cd "$PROJECT_DIR" && docker compose ps -q peekaboo)"
  GAME_CID_BEFORE="$(prod_container_id)"
  UPDATED_BEFORE="$(jq -r '.updated_at_ms' "$STATUS")"
  (cd "$PROJECT_DIR" && docker compose rm -sf peekaboo >/dev/null)
  sleep 1.5
  check_true "game container keeps running while Peekaboo is removed" \
    sh -c "test '$(prod_container_id)' = '$GAME_CID_BEFORE' && test \"\$(docker inspect --format '{{.State.Running}}' '$GAME_CID_BEFORE')\" = true"
  check_eq "$(container_release "$GAME_CID_BEFORE")" "$RELEASE_F" "game container keeps release F while Peekaboo is removed"
  UPDATED_AFTER="$(jq -r '.updated_at_ms' "$STATUS")"
  check_true "game keeps refreshing status while Peekaboo is removed" test "$UPDATED_AFTER" -gt "$UPDATED_BEFORE"
  run_server_status_detached --game "$GAME" --id "$SERVER" --json
  srv_expect_rc 4 "Docker server status with service removed exits 4"
  srv_expect_json '.status == "service_not_running" and .build_id == null' \
    "Docker server status with service removed reports service_not_running and null build id"
  (cd "$PROJECT_DIR" && docker compose up -d --no-deps --force-recreate peekaboo >/dev/null)
  if wait_admin_health; then
    pass "recreated Peekaboo becomes healthy"
  else
    fail "recreated Peekaboo becomes healthy"
  fi
  new_cid="$(cd "$PROJECT_DIR" && docker compose ps -q peekaboo)"
  check_true "Peekaboo container was recreated" test -n "$new_cid" -a "$new_cid" != "$old_cid"
  check_eq "$(docker inspect --format '{{.Config.User}}' "$new_cid")" "10001:10001" "recreated Peekaboo runs as uid 10001"
  check_eq "$(prod_container_id)" "$GAME_CID_BEFORE" "game container is unchanged after Peekaboo recreation"
  wait_game_connected "$GAME" "$SERVER" "$RELEASE_F" 40 "game reconnects after Peekaboo is recreated"
  check_eq "$(state_current)" "$RELEASE_F" "release state still current F after Peekaboo recreation"
  run_server_status --game "$GAME" --id "$SERVER" --json
  srv_expect_rc 0 "Docker server status exits 0 after Peekaboo recreation"
  srv_expect_json '.status == "connected" and .build_id == "'"$RELEASE_F"'"' \
    "Docker server status connected with build id F after recreation"

  echo "== off-site backup hook (Docker)"
  check_true "Docker backup hook timer is disabled after install" \
    sh -c '! systemctl is-enabled peekaboo-backup-hook.timer >/dev/null 2>&1'
  rm -rf "$BACKUP_COPIES"
  rm -f "$BACKUP_HOOK_STATE" "$BACKUP_HOOK_STATUS"
  install -d -m 0755 -o root -g root "$BACKUP_COPIES"
  install_working_backup_helper
  printf 'HOOK=/root/vm-backup-hook.sh\nPROJECT_DIR=%s\n' "$PROJECT_DIR" >"$BACKUP_HOOK_CONF"
  chown root:root "$BACKUP_HOOK_CONF"
  chmod 0644 "$BACKUP_HOOK_CONF"
  BACKUP_RC=0
  ARCHIVE="$(cd "$PROJECT_DIR" && docker compose exec -T peekaboo \
    peekaboo backup --config /etc/peekaboo/peekaboo.toml 2>>"$LOG")" || BACKUP_RC=$?
  check_eq "$BACKUP_RC" "0" "Docker backup exits 0"
  NAME="$(basename "$ARCHIVE")"
  check_true "Docker backup archive exists in the backup container" \
    sh -c "cd '$PROJECT_DIR' && docker compose exec -T backup sh -c 'test -f /var/backups/peekaboo/$NAME'"
  HOOK_RC=0
  systemctl start peekaboo-backup-hook.service 2>>"$LOG" || HOOK_RC=$?
  check_eq "$HOOK_RC" "0" "Docker backup hook service delivers archive"
  check_true "Docker archive copied to /root/backup-copies" test -f "$BACKUP_COPIES/$NAME"
  check_true "Docker archive sidecar copied and checksum matches" \
    sh -c "cd '$BACKUP_COPIES' && sha256sum -c '$NAME.sha256' >/dev/null 2>&1"
  json_expr "$(cat "$BACKUP_HOOK_STATUS")" \
    '.schema == 1 and .result == "delivered" and .archive == "'"$NAME"'"' \
    "Docker backup hook status reports delivered archive"
  check_eq "$(stat -c '%a' "$BACKUP_HOOK_STATUS")" "644" "Docker backup hook status file mode 0644"
  check_eq "$(stat -c '%a' "$BACKUP_HOOK_STATE")" "600" "Docker backup hook state file mode 0600"
  json_expr "$(cat "$BACKUP_HOOK_STATE")" '.schema == 1 and (.delivered | index("'"$NAME"'") != null)' \
    "Docker backup hook state lists archive"
  json_expr "$(admin_get /update-status || true)" \
    '.backup_hook.status == "ok" and .backup_hook.result == "delivered"' \
    "Docker admin update-status shows backup hook ok and delivered"
  LAST1="$(jq -r '.last_success_at' "$BACKUP_HOOK_STATUS")"
  HOOK_RC=0
  systemctl start peekaboo-backup-hook.service 2>>"$LOG" || HOOK_RC=$?
  check_eq "$HOOK_RC" "0" "second Docker backup hook run exits 0"
  json_expr "$(cat "$BACKUP_HOOK_STATUS")" \
    '.result == "unchanged" and .last_success_at == "'"$LAST1"'"' \
    "second Docker backup hook run is unchanged with the same last_success_at"
  check_eq "$(find "$BACKUP_COPIES" -maxdepth 1 -type f | wc -l)" "2" \
    "second Docker backup hook run creates no second copy"

  echo "== reboot preparation"
  systemctl enable --now peekaboo-release-tick@my-game.prod-1.timer
  printf '%s\n' "$RELEASE_F" >"$VM_DIR/docker-expected-current"
  sync
  echo "guest docker tests phase1: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

post_reboot() {
  : >"$LOG"
  local expected cid new_cid deadline
  expected="$(cat "$VM_DIR/docker-expected-current" 2>/dev/null || true)"

  echo "== post-reboot Docker stack"
  if wait_admin_health; then
    pass "Docker Peekaboo is healthy after reboot"
  else
    fail "Docker Peekaboo is healthy after reboot"
  fi
  check_true "native Peekaboo stays inactive after reboot" sh -c '! systemctl is-active --quiet peekaboo.service'
  check_true "Docker active after reboot" systemctl is-active --quiet docker
  check_true "helper socket unit active after reboot" systemctl is-active --quiet peekaboo-ctl.socket
  check_true "helper socket mode and group after reboot" sh -c \
    "test \"\$(stat -c '%a %g' /run/peekaboo-ctl/control.sock 2>/dev/null || true)\" = '660 10001'"
  check_true "release tick timer active after reboot" systemctl is-active --quiet peekaboo-release-tick@my-game.prod-1.timer
  check_true "/run/my-game recreated at boot" test -d "$RUN_DIR"
  check_eq "$(stat -c '%u %g %a' "$RUN_DIR" 2>/dev/null || true)" "10002 10002 755" "run folder owner and mode from tmpfiles"
  for svc in net peekaboo relay backup; do
    cid="$(cd "$PROJECT_DIR" && docker compose ps -q "$svc" 2>/dev/null | head -n 1 || true)"
    if [ -n "$cid" ] && [ "$(docker inspect --format '{{.State.Running}}' "$cid" 2>/dev/null || true)" = "true" ]; then
      pass "Peekaboo Compose service $svc is running after reboot"
    else
      fail "Peekaboo Compose service $svc is running after reboot"
    fi
  done
  cid="$(cd "$PROJECT_DIR" && docker compose ps -q peekaboo)"
  check_eq "$(docker inspect --format '{{.Config.User}}' "$cid")" "10001:10001" "Peekaboo runs as uid 10001 after reboot"
  deadline=$((SECONDS + 90))
  while [ "$SECONDS" -lt "$deadline" ] && [ "$(docker inspect --format '{{.State.Health.Status}}' "$cid" 2>/dev/null || true)" != "healthy" ]; do
    sleep 1
  done
  check_eq "$(docker inspect --format '{{.State.Health.Status}}' "$cid")" "healthy" "Peekaboo container is healthy after reboot"
  wait_container_release "$expected" 90 "game container F returns healthy after reboot"
  wait_current "$expected" 60 "release state returns to F after reboot"
  assert_release_files "$expected" "post-reboot Docker release"
  wait_status '.schema == 1 and .build_id == "'"$expected"'"' 20 "game status fresh with build id F after reboot"
  wait_game_connected "$GAME" "$SERVER" "$expected" 45 "game reconnects to Docker Peekaboo after reboot"
  if wait_helper_available; then
    pass "Docker Peekaboo reaches helper after reboot"
  else
    fail "Docker Peekaboo reaches helper after reboot"
  fi
  check_true "backup hook state file exists after reboot" test -f "$BACKUP_HOOK_STATE"
  check_true "backup hook timer stays disabled after reboot" \
    sh -c '! systemctl is-enabled peekaboo-backup-hook.timer >/dev/null 2>&1'
  echo "guest docker tests post-reboot: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

case "${1:-}" in
  phase1) phase1 ;;
  post-reboot) post_reboot ;;
  *)
    echo "usage: docker-tests.sh phase1|post-reboot" >&2
    exit 2
    ;;
esac
