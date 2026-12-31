#!/usr/bin/env bash
# Functional VM release tests and the post-reboot checks. Runs inside the VM.
# Usage: guest-tests.sh phase1 | guest-tests.sh post-reboot | guest-tests.sh prepare-kill
set -euo pipefail

GAME="minimal-game"
SERVER="prod-1"
VM_DIR="/opt/peekaboo-vm"
ARCHIVES="$VM_DIR/releases"
ROOT="/var/lib/peekaboo-releases/minimal-game.prod-1"
STATUS="/run/minimal-game/status.json"
DRAIN="/run/minimal-game/drain"
STOP="/run/minimal-game/stop"
MODE="/run/minimal-game/test-mode"
CTL="/usr/local/bin/peekaboo-ctl"
LOG="/var/log/peekaboo-vm-tests.log"
ADMIN_BASE="http://127.0.0.1:8787"
CONFIG="/etc/peekaboo/peekaboo-vm.toml"
BACKUP_HOOK_STATE="/var/lib/peekaboo-backup-hook/state.json"
BACKUP_HOOK_STATUS="/var/lib/peekaboo-update/backup-hook.json"
BACKUP_HOOK_CONF="/etc/peekaboo-backup-hook.conf"
BACKUP_COPIES="/root/backup-copies"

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

run_release() {
  REL_RC=0
  REL_OUT="$("$CTL" release "$@" 2>>"$LOG")" || REL_RC=$?
}
expect_rc() {
  local want="$1" desc="$2"
  if [ "$REL_RC" -eq "$want" ]; then
    pass "$desc"
  else
    fail "$desc (rc=$REL_RC want=$want, output: ${REL_OUT:-<empty>})"
  fi
}
expect_json() {
  local expr="$1" desc="$2"
  if printf '%s\n' "$REL_OUT" | jq -e "$expr" >/dev/null 2>&1; then
    pass "$desc"
  else
    fail "$desc (output: ${REL_OUT:-<empty>})"
  fi
}
state_expr() {
  local expr="$1"
  jq -e "$expr" "$ROOT/state.json" >/dev/null 2>&1
}
current_id() {
  jq -r '.current.id // empty' "$ROOT/state.json"
}
waiting_id() {
  jq -r '.waiting.id // empty' "$ROOT/state.json"
}
container_id() {
  docker compose -p game-host --env-file /opt/game-host/.env \
    --env-file "$ROOT/release.env" -f /opt/game-host/docker-compose.yml \
    ps -q game 2>/dev/null | head -n 1 || true
}
container_release() {
  local cid
  cid="$(container_id)"
  [ -n "$cid" ] || return 0
  local src
  src="$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/release"}}{{.Source}}{{end}}{{end}}' "$cid" 2>/dev/null || true)"
  src="${src#"$ROOT/releases/"}"
  src="${src%/server}"
  printf '%s' "$src"
}
container_running() {
  local cid
  cid="$(container_id)"
  [ -n "$cid" ] || return 1
  [ "$(docker inspect --format '{{.State.Running}}' "$cid" 2>/dev/null || true)" = "true" ]
}
set_mode() {
  printf '%s\n' "$1" >"$MODE"
  chmod 0644 "$MODE"
}
clear_hold() {
  rm -f "$ROOT/hold"
}
assert_complete() {
  local id="$1" desc="$2"
  if [ -n "$id" ] && python3 "$VM_DIR/verify-release.py" "$ROOT/releases/$id" >/dev/null 2>"$VM_DIR/verify.err"; then
    pass "$desc"
  else
    fail "$desc (${id:-no release}: $(cat "$VM_DIR/verify.err" 2>/dev/null || true))"
  fi
}
assert_live_release() {
  local id="$1" label="$2"
  local cur live env rid build
  cur="$(current_id)"
  check_eq "$cur" "$id" "$label: state current"
  live="$(readlink "$ROOT/live/web" 2>/dev/null || true)"
  check_eq "$live" "../releases/$id/web" "$label: live/web symlink"
  env="$(sed -n 's/^GAME_RELEASE_ID=//p' "$ROOT/release.env" 2>/dev/null || true)"
  check_eq "$env" "$id" "$label: release.env"
  assert_complete "$id" "$label: release files match release.json"
  rid="$(container_release)"
  check_eq "$rid" "$id" "$label: container runs release"
  build="$(cat "$ROOT/releases/$id/server/build-id" 2>/dev/null || true)"
  wait_status '.schema == 1 and .build_id == "'"$build"'"' "$label: status reports build id $build"
}
wait_status() {
  local expr="$1" desc="$2" timeout="${3:-20}"
  local deadline=$((SECONDS + timeout))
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
wait_file_state() {
  local want="$1" desc="$2"
  local deadline=$((SECONDS + 15))
  while [ "$SECONDS" -lt "$deadline" ]; do
    local cur
    cur="$(current_id)"
    if [ "$cur" = "$want" ]; then
      pass "$desc"
      return 0
    fi
    sleep 0.2
  done
  fail "$desc (current=$(current_id), want=$want)"
  return 0
}
wait_container_release() {
  local want="$1" desc="$2"
  local deadline=$((SECONDS + 30))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if [ "$(container_release)" = "$want" ] && container_running; then
      pass "$desc"
      return 0
    fi
    sleep 0.3
  done
  fail "$desc (container=$(container_release), want=$want, running=$(if container_running; then echo yes; else echo no; fi))"
  return 0
}
stage_archive() {
  local name="$1"
  run_release stage --game "$GAME" --server "$SERVER" --file "$ARCHIVES/$name.tar"
  expect_rc 0 "stage release $name exits 0"
  expect_json '.result == "staged"' "stage release $name result staged"
  STAGED_ID="$(printf '%s\n' "$REL_OUT" | jq -r '.release.id')"
}
apply_release() {
  local desc="$1"
  run_release apply --game "$GAME" --server "$SERVER"
  expect_rc 0 "$desc exits 0"
  expect_json '.result == "applied" and .changed == true' "$desc result applied"
}
admin_get() {
  curl -fsS --max-time 10 -H "Tailscale-User-Login: vm" "$ADMIN_BASE/api/v1$1"
}
admin_csrf() {
  admin_get /me | jq -r '.csrf // empty'
}
admin_post() {
  local path="$1" body="$2"
  POST_CODE="000"
  POST_BODY=""
  local out
  out="$(curl -sS --max-time 45 -w '\n%{http_code}' -X POST "$ADMIN_BASE/api/v1$path" \
    -H "Tailscale-User-Login: vm" \
    -H "Origin: $ADMIN_BASE" \
    -H "X-Peekaboo-CSRF: $CSRF" \
    -H "Content-Type: application/json" \
    --data "$body" 2>/dev/null || true)"
  POST_CODE="$(printf '%s\n' "$out" | tail -n 1)"
  POST_BODY="$(printf '%s\n' "$out" | sed '$d')"
}
wait_admin_health() {
  local deadline=$((SECONDS + 20))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if curl -fsS --max-time 2 "$ADMIN_BASE/healthz" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.3
  done
  return 1
}
wait_helper_available() {
  local deadline=$((SECONDS + 15))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if admin_get "/games/$GAME/ops?server=$SERVER" 2>/dev/null | jq -e '.helper_available == true' >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}
SRV_RC=0
SRV_OUT=""
run_server_status() {
  SRV_RC=0
  SRV_OUT="$(runuser -u peekaboo -- env HOME=/var/lib/peekaboo \
    /opt/peekaboo/bin/peekaboo server status "$@" --config "$CONFIG" 2>>"$LOG")" || SRV_RC=$?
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
wait_server_connected() {
  local game="$1" id="$2" timeout="${3:-20}"
  local deadline=$((SECONDS + timeout))
  while [ "$SECONDS" -lt "$deadline" ]; do
    run_server_status --game "$game" --id "$id" --json
    if [ "$SRV_RC" -eq 0 ] &&
      printf '%s\n' "$SRV_OUT" | jq -e '.status == "connected"' >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.3
  done
  return 1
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
install_failing_backup_helper() {
  local tmp
  tmp="$(mktemp /root/.vm-backup-hook.XXXXXX)"
  printf '#!/bin/sh\nexit 1\n' >"$tmp"
  chown root:root "$tmp"
  chmod 0755 "$tmp"
  mv -f "$tmp" /root/vm-backup-hook.sh
}
phase1() {
  : >"$LOG"
  echo "== first deploy"
  clear_hold
  rm -f "$MODE" "$DRAIN" "$STOP"
  set_mode idle
  stage_archive a
  expect_json '.release.commit == "1000001"' "release A commit"
  RELEASE_A="$STAGED_ID"
  apply_release "first deploy A"
  assert_live_release "$RELEASE_A" "first deploy A"
  check_true "first deploy A has no previous" test "$(jq -r '.previous.id // empty' "$ROOT/state.json")" = ""

  echo "== server status"
  if wait_server_connected "$GAME" "$SERVER" 30; then
    pass "game connects to the native Peekaboo service"
  else
    fail "game connects to the native Peekaboo service (status: ${SRV_OUT:-<empty>})"
  fi
  BUILD_A="$(cat "$ROOT/releases/$RELEASE_A/server/build-id" 2>/dev/null || true)"
  run_server_status --game "$GAME" --id "$SERVER" --json
  srv_expect_rc 0 "server status connected exits 0"
  srv_expect_json '.status == "connected" and .connected == true and .registered == true and .build_id == "'"$BUILD_A"'" and (.health == "starting" or .health == "ok" or .health == "degraded") and ((.game_version // "") | length > 0)' \
    "server status reports connected build, health and game version"
  run_server_status --game "$GAME" --id "$SERVER"
  srv_expect_rc 0 "server status text exits 0"
  TEXT_LINES="$(printf '%s\n' "$SRV_OUT" | wc -l)"
  check_true "server status text is one non-empty line" test -n "$SRV_OUT" -a "$TEXT_LINES" -eq 1

  run_server_status --game "$GAME" --id nope --json
  srv_expect_rc 3 "server status unknown id exits 3"
  srv_expect_json '.status == "not_connected" and .registered == false' \
    "server status unknown id is not connected and not registered"

  run_server_status --game "$GAME" --id "$SERVER" --json --bogus
  srv_expect_rc 2 "server status unknown flag exits 2"
  check_eq "$SRV_OUT" "" "server status unknown flag prints no JSON"
  run_server_status --id "$SERVER" --json
  srv_expect_rc 2 "server status missing --game exits 2"
  check_eq "$SRV_OUT" "" "server status missing --game prints no JSON"

  echo "== deploy waits for a match and drain"
  set_mode match
  wait_status '.active_matches == 1 and .draining == false' "game runs a match"
  stage_archive b
  RELEASE_B="$STAGED_ID"
  run_release apply --game "$GAME" --server "$SERVER"
  expect_rc 4 "apply while a match runs returns waiting 4"
  expect_json '.result == "waiting" and .reason == "game_running" and .waiting.id == "'"$RELEASE_B"'"' \
    "apply while a match runs keeps B waiting"
  check_true "waiting apply did not switch container" test "$(container_release)" = "$RELEASE_A"
  check_eq "$(current_id)" "$RELEASE_A" "current remains A while match runs"
  check_true "drain file stays present while release waits during match" test -e "$DRAIN"
  set_mode idle
  wait_status '.active_matches == 0 and .draining == true' "game reports idle and draining while release waits"
  apply_release "apply B after game drains"
  assert_live_release "$RELEASE_B" "apply B"
  expect_json '.result == "applied"' "apply B reported applied"
  check_true "drain file removed after apply B" test ! -e "$DRAIN"

  echo "== game starts a match mid-drain"
  stage_archive c
  RELEASE_C="$STAGED_ID"
  set_mode mid-drain
  wait_status '.active_matches == 0 and .draining == false' "mid-drain game starts idle"
  run_release apply --game "$GAME" --server "$SERVER"
  expect_rc 4 "apply with a match starting mid-drain returns waiting 4"
  expect_json '.result == "waiting" and .reason == "game_running" and .waiting.id == "'"$RELEASE_C"'"' \
    "mid-drain new match keeps C waiting"
  check_eq "$(current_id)" "$RELEASE_B" "mid-drain new match keeps B current"
  check_true "mid-drain waiting release keeps drain file" test -e "$DRAIN"
  check_true "mid-drain leaves no transaction" state_expr '.transaction == null'
  check_eq "$(container_release)" "$RELEASE_B" "mid-drain container still runs B"
  wait_status '.active_matches == 1' "mid-drain status shows the new match"
  set_mode idle
  wait_status '.active_matches == 0 and .draining == true' "game returns to idle while release still waits"
  apply_release "apply C after mid-drain match ends"
  assert_live_release "$RELEASE_C" "apply C"
  check_true "drain file removed after apply C" test ! -e "$DRAIN"

  echo "== broken game status is unknown and never switches"
  stage_archive d
  RELEASE_D="$STAGED_ID"
  set_mode missing
  for _ in $(seq 1 50); do [ -e "$STATUS" ] || break; sleep 0.1; done
  check_true "missing status file removed" test ! -e "$STATUS"
  run_release apply --game "$GAME" --server "$SERVER"
  expect_rc 4 "apply with missing status returns waiting 4"
  expect_json '.result == "waiting" and .reason == "unknown_state"' "missing status reports unknown_state"
  run_release probe --game "$GAME" --server "$SERVER"
  expect_rc 0 "probe with missing status exits 0"
  expect_json '.unit == "unknown" and (.detail | contains("status"))' "probe reports unknown with missing status"
  check_eq "$(container_release)" "$RELEASE_C" "missing status does not switch container"
  check_eq "$(waiting_id)" "$RELEASE_D" "missing status keeps D waiting"
  set_mode invalid
  for _ in $(seq 1 50); do
    if [ -f "$STATUS" ] && ! jq -e . "$STATUS" >/dev/null 2>&1; then break; fi
    sleep 0.1
  done
  check_true "invalid status file written" sh -c "! jq -e . '$STATUS' >/dev/null 2>&1"
  run_release apply --game "$GAME" --server "$SERVER"
  expect_rc 4 "apply with invalid status returns waiting 4"
  expect_json '.result == "waiting" and .reason == "unknown_state"' "invalid status reports unknown_state"
  run_release probe --game "$GAME" --server "$SERVER"
  expect_rc 0 "probe with invalid status exits 0"
  expect_json '.unit == "unknown" and (.detail | contains("status"))' "probe reports unknown with invalid status"
  check_eq "$(current_id)" "$RELEASE_C" "invalid status keeps C current"
  set_mode idle
  wait_status '.schema == 1 and .active_matches == 0 and .draining == true' "game status valid again while D waits"
  set_mode stale
  sleep 1
  touch -d '2 minutes ago' "$STATUS"
  run_release apply --game "$GAME" --server "$SERVER"
  expect_rc 4 "apply with stale status returns waiting 4"
  expect_json '.result == "waiting" and .reason == "unknown_state"' "stale status reports unknown_state"
  run_release probe --game "$GAME" --server "$SERVER"
  expect_rc 0 "probe with stale status exits 0"
  expect_json '.unit == "unknown" and (.detail | contains("status"))' "probe reports unknown with stale status"
  check_eq "$(container_release)" "$RELEASE_C" "stale status does not switch container"
  set_mode idle
  wait_status '.schema == 1 and .active_matches == 0' "game status fresh after stale"
  sleep 1
  apply_release "apply D after status recovers"
  assert_live_release "$RELEASE_D" "apply D"
  check_true "drain file removed after apply D" test ! -e "$DRAIN"

  echo "== bad archives are rejected and change nothing"
  stage_archive e
  RELEASE_E="$STAGED_ID"
  BEFORE_COUNT="$(find "$ROOT/releases" -mindepth 1 -maxdepth 1 -type d | wc -l)"
  for bad in bad-schema bad-checksum bad-traversal; do
    run_release stage --game "$GAME" --server "$SERVER" --file "$ARCHIVES/$bad.tar"
    expect_rc 7 "stage $bad archive returns rejected 7"
    expect_json '.result == "rejected" and .changed == false' "stage $bad archive result rejected"
    check_eq "$(waiting_id)" "$RELEASE_E" "$bad archive leaves waiting E"
    check_eq "$(current_id)" "$RELEASE_D" "$bad archive leaves current D"
  done
  ZERO_SHA="$(printf '%064d' 0)"
  run_release stage --game "$GAME" --server "$SERVER" --file "$ARCHIVES/f.tar" --sha256 "$ZERO_SHA"
  expect_rc 7 "stage with wrong --sha256 returns rejected 7"
  check_eq "$(waiting_id)" "$RELEASE_E" "wrong --sha256 leaves waiting E"
  AFTER_COUNT="$(find "$ROOT/releases" -mindepth 1 -maxdepth 1 -type d | wc -l)"
  check_eq "$AFTER_COUNT" "$BEFORE_COUNT" "bad archives leave release folders unchanged"
  assert_complete "$RELEASE_E" "waiting release E is complete"

  echo "== newest staged release wins"
  stage_archive f
  RELEASE_F="$STAGED_ID"
  expect_json '.release.commit == "6000006"' "release F commit"
  check_eq "$(waiting_id)" "$RELEASE_F" "staging F replaces waiting E"
  check_true "replaced waiting release E is removed" test ! -d "$ROOT/releases/$RELEASE_E"
  apply_release "apply newest staged release F"
  assert_live_release "$RELEASE_F" "newest wins F"
  check_eq "$(jq -r '.previous.id // empty' "$ROOT/state.json")" "$RELEASE_D" "F previous is D"

  echo "== rollback"
  run_release rollback --game "$GAME" --server "$SERVER"
  expect_rc 0 "rollback exits 0"
  expect_json '.result == "rolled_back" and .changed == true' "rollback result rolled_back"
  assert_live_release "$RELEASE_D" "rollback to D"
  check_true "rollback clears previous" state_expr '.previous == null'
  run_release rollback --game "$GAME" --server "$SERVER"
  expect_rc 0 "repeat rollback exits 0"
  expect_json '.result == "rolled_back" and .changed == false' "repeat rollback changes nothing"
  assert_live_release "$RELEASE_D" "repeat rollback keeps D"

  echo "== discard and hold"
  set_mode match
  wait_status '.schema == 1 and .active_matches == 1 and .draining == false' "game runs a match for discard test"
  stage_archive g
  RELEASE_G="$STAGED_ID"
  run_release apply --game "$GAME" --server "$SERVER"
  expect_rc 4 "apply before discard returns waiting 4"
  expect_json '.result == "waiting" and .reason == "game_running"' "apply before discard waits for match"
  check_true "waiting release has drain file before discard" test -e "$DRAIN"
  run_release discard --game "$GAME" --server "$SERVER"
  expect_rc 0 "discard exits 0"
  expect_json '.result == "discarded"' "discard result discarded"
  check_eq "$(waiting_id)" "" "discard removes waiting release"
  check_true "discard removes wait folder and drain file" sh -c "test ! -d '$ROOT/releases/$RELEASE_G' && test ! -e '$DRAIN'"
  stage_archive g
  RELEASE_G="$STAGED_ID"
  run_release apply --game "$GAME" --server "$SERVER"
  expect_rc 4 "second apply before hold returns waiting 4"
  expect_json '.result == "waiting" and .reason == "game_running"' "second apply waits for match"
  check_true "waiting release has drain file before hold" test -e "$DRAIN"
  run_release hold set --game "$GAME" --server "$SERVER"
  expect_rc 0 "hold set exits 0"
  expect_json '.result == "idle" and .changed == true' "hold set changed"
  check_true "hold file exists" test -f "$ROOT/hold"
  run_release apply --game "$GAME" --server "$SERVER"
  expect_rc 4 "apply while held returns waiting 4"
  expect_json '.result == "waiting" and .reason == "held"' "apply while held reason held"
  check_eq "$(waiting_id)" "$RELEASE_G" "held apply keeps G waiting"
  check_eq "$(container_release)" "$RELEASE_D" "held apply does not switch"
  check_true "hold removes drain file" test ! -e "$DRAIN"
  run_release restart --game "$GAME" --server "$SERVER"
  expect_rc 3 "restart while held refused 3"
  expect_json '.result == "refused" and .reason == "held"' "restart while held reason held"
  run_release rollback --game "$GAME" --server "$SERVER"
  expect_rc 3 "rollback while held refused 3"
  expect_json '.result == "refused" and .reason == "held"' "rollback while held reason held"
  run_release discard --game "$GAME" --server "$SERVER"
  expect_rc 0 "discard while held allowed"
  expect_json '.result == "discarded"' "discard while held result discarded"
  check_true "hold discard removes waiting release and leaves no drain file" sh -c "test ! -d '$ROOT/releases/$RELEASE_G' && test ! -e '$DRAIN'"
  run_release hold clear --game "$GAME" --server "$SERVER"
  expect_rc 0 "hold clear exits 0"
  expect_json '.result == "idle" and .changed == true' "hold clear changed"
  check_true "hold file removed" test ! -e "$ROOT/hold"
  set_mode idle
  wait_status '.schema == 1 and .active_matches == 0 and .draining == false' "game idle for release H"
  stage_archive h
  RELEASE_H="$STAGED_ID"
  apply_release "apply H after hold cleared"
  assert_live_release "$RELEASE_H" "apply H"
  check_true "drain file removed after apply H" test ! -e "$DRAIN"

  echo "== dashboard operations through the helper socket"
  CSRF="$(admin_csrf)"
  check_true "admin API returns a CSRF token" test -n "$CSRF"
  OPS_JSON="$(admin_get "/games/$GAME/ops?server=$SERVER" || true)"
  json_expr "$OPS_JSON" '.helper_available == true' "service reaches the helper socket"
  json_expr "$OPS_JSON" '.capabilities.apply_pending == true and .capabilities.rollback == true and .capabilities.discard_pending == true and .capabilities.restart == true' "ops overview lists release capabilities"
  check_eq "$(printf '%s\n' "$OPS_JSON" | jq -r '.last_probe.unit // empty')" "active" "ops probe is active through helper"
  set_mode idle
  wait_status '.schema == 1 and .active_matches == 0 and .draining == false' "game idle before ops apply"
  stage_archive i
  RELEASE_I="$STAGED_ID"
  CSRF="$(admin_csrf)"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"apply_pending","reason":"vm test apply","confirm_phrase":"APPLY_PENDING"}'
  check_eq "$POST_CODE" "200" "ops apply_pending HTTP status"
  json_expr "$POST_BODY" '.ok == true and .job.state == "succeeded"' "ops apply_pending succeeded"
  wait_file_state_with_deadline "$RELEASE_I" 30 "ops apply_pending switches to I"
  assert_live_release "$RELEASE_I" "ops apply_pending I"
  MEM_MAX="$(systemctl show -p MemoryMax --value peekaboo-ctl@main.service)"
  MEM_PEAK="$(systemctl show -p MemoryPeak --value peekaboo-ctl@main.service)"
  check_eq "$MEM_MAX" "33554432" "helper unit has 32 MB MemoryMax"
  check_true "helper MemoryPeak is within 32 MB after systemctl action" \
    sh -c "case '$MEM_PEAK' in ''|*[!0-9]*) exit 1;; esac; [ '$MEM_PEAK' -gt 0 ] && [ '$MEM_PEAK' -le 33554432 ]"
  check_true "helper is still active after memory-measured action" systemctl is-active --quiet peekaboo-ctl@main.service

  systemctl restart peekaboo-ctl@main.service
  if ! wait_helper_available; then
    fail "service reaches helper again after restarting helper"
  else
    pass "service reaches helper again after restarting helper"
  fi
  stage_archive j
  RELEASE_J="$STAGED_ID"
  CSRF="$(admin_csrf)"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"discard_pending","reason":"vm test discard","confirm_phrase":"DISCARD_PENDING"}'
  check_eq "$POST_CODE" "200" "ops discard_pending HTTP status"
  json_expr "$POST_BODY" '.ok == true and .job.state == "succeeded"' "ops discard_pending succeeded"
  check_eq "$(waiting_id)" "" "ops discard_pending removes waiting J"
  check_true "waiting J folder removed" test ! -d "$ROOT/releases/$RELEASE_J"
  MEM_PEAK2="$(systemctl show -p MemoryPeak --value peekaboo-ctl@main.service)"
  check_true "helper MemoryPeak stays within 32 MB after second action" \
    sh -c "case '$MEM_PEAK2' in ''|*[!0-9]*) exit 1;; esac; [ '$MEM_PEAK2' -gt 0 ] && [ '$MEM_PEAK2' -le 33554432 ]"
  check_eq "$(stat -c '%a %g' /run/peekaboo-ctl/control.sock)" "660 10001" "helper socket mode and group"

  echo "== Peekaboo stopped and missing"
  systemctl stop peekaboo.service
  check_true "Peekaboo service stopped" sh -c "! systemctl is-active --quiet peekaboo.service"
  check_true "admin listener refuses connections when Peekaboo is stopped" sh -c "! curl -fsS --max-time 2 '$ADMIN_BASE/healthz' >/dev/null 2>&1"
  OLD_UPDATED="$(jq -r '.updated_at_ms' "$STATUS")"
  sleep 1.2
  NEW_UPDATED="$(jq -r '.updated_at_ms' "$STATUS")"
  check_true "game keeps refreshing status while Peekaboo is stopped" test "$NEW_UPDATED" -gt "$OLD_UPDATED"
  check_true "game container keeps running while Peekaboo is stopped" test "$(container_release)" = "$RELEASE_I"
  set_mode idle
  wait_status '.schema == 1 and .active_matches == 0' "game idle while Peekaboo is stopped"
  stage_archive k
  RELEASE_K="$STAGED_ID"
  apply_release "deploy K while Peekaboo is stopped"
  assert_live_release "$RELEASE_K" "apply K with Peekaboo stopped"

  mv /opt/peekaboo/bin/peekaboo /opt/peekaboo/bin/peekaboo.absent
  check_true "Peekaboo binary is absent" test ! -e /opt/peekaboo/bin/peekaboo
  docker compose -p game-host --env-file /opt/game-host/.env \
    --env-file "$ROOT/release.env" -f /opt/game-host/docker-compose.yml \
    stop game >/dev/null
  if container_running; then
    fail "game stopped with Peekaboo absent"
  else
    pass "game stopped with Peekaboo absent"
  fi
  run_release run "$GAME.$SERVER.tick"
  expect_rc 0 "release tick brings current release up with Peekaboo absent"
  wait_container_release "$RELEASE_K" "game starts with Peekaboo absent"
  assert_live_release "$RELEASE_K" "started K with Peekaboo absent"
  mv /opt/peekaboo/bin/peekaboo.absent /opt/peekaboo/bin/peekaboo
  systemctl start peekaboo.service
  if wait_admin_health; then
    pass "Peekaboo service recovers after binary is restored"
  else
    fail "Peekaboo service recovers after binary is restored"
    journalctl -u peekaboo.service -n 30 --no-pager >&2 || true
  fi
  if wait_helper_available; then
    pass "Peekaboo reaches helper after recovery"
  else
    fail "Peekaboo reaches helper after recovery"
  fi

  echo "== helper socket down and recovery"
  systemctl stop peekaboo-ctl@main.service peekaboo-ctl.socket
  OPS_DOWN="$(admin_get "/games/$GAME/ops?server=$SERVER" || true)"
  json_expr "$OPS_DOWN" '.helper_available == false' "ops overview reports helper unavailable when socket is down"
  CSRF="$(admin_csrf)"
  admin_post "/games/$GAME/ops/preview" '{"server_id":"prod-1","action":"apply_pending"}'
  check_eq "$POST_CODE" "503" "ops preview with helper down returns 503"
  json_expr "$POST_BODY" '.error == "helper_unavailable"' "ops preview helper-down error is clear"
  admin_post "/games/$GAME/ops" '{"server_id":"prod-1","action":"restart","reason":"vm helper down","confirm_phrase":"RESTART"}'
  check_eq "$POST_CODE" "503" "ops action with helper down returns 503"
  json_expr "$POST_BODY" '.error == "helper_unavailable"' "ops action helper-down error is clear"
  systemctl start peekaboo-ctl.socket
  if wait_helper_available; then
    pass "helper socket recovers after restart"
  else
    fail "helper socket recovers after restart"
  fi

  echo "== back-to-back matches and tick timer apply"
  rm -f "$MODE"
  systemctl enable --now peekaboo-release-tick@minimal-game.prod-1.timer
  pass "release tick timer enabled for timer apply test"
  wait_status '.schema == 1 and .active_matches == 1 and .draining == false and .match_elapsed_ms < 3000' "default mode runs a fresh match" 40
  MATCH_ONE="$(jq -r '.match_id' "$STATUS")"
  DEADLINE=$((SECONDS + 40))
  MATCH_TWO=""
  while [ "$SECONDS" -lt "$DEADLINE" ]; do
    if [ -f "$STATUS" ] &&
      jq -e '.schema == 1 and .active_matches == 1 and .draining == false and .match_elapsed_ms < 3000 and .match_id != "'"$MATCH_ONE"'"' \
        "$STATUS" >/dev/null 2>&1; then
      MATCH_TWO="$(jq -r '.match_id' "$STATUS")"
      break
    fi
    sleep 0.2
  done
  if [ -n "$MATCH_TWO" ]; then
    pass "default mode starts back-to-back matches"
  else
    fail "default mode starts back-to-back matches (status: $(cat "$STATUS" 2>/dev/null || echo missing))"
  fi
  MATCH_START_MS="$(jq -r '.match_started_at_ms' "$STATUS")"
  MATCH_SECONDS="$(jq -r '.match_seconds' "$STATUS")"
  MATCH_MS="$(python3 -c "print(int(float('$MATCH_SECONDS') * 1000))")"
  MATCH_WAIT=$(((MATCH_MS + 999) / 1000))
  K_BUILD="$(cat "$ROOT/releases/$RELEASE_K/server/build-id")"
  check_true "back-to-back match id changed" test -n "$MATCH_TWO" -a "$MATCH_TWO" != "$MATCH_ONE"
  stage_archive m
  RELEASE_M="$STAGED_ID"
  DEADLINE=$((SECONDS + 25))
  while [ "$SECONDS" -lt "$DEADLINE" ] && [ ! -e "$DRAIN" ]; do sleep 0.2; done
  check_true "tick timer creates drain file for waiting release" test -e "$DRAIN"
  wait_status '.schema == 1 and .draining == true and .active_matches == 1 and .match_id == "'"$MATCH_TWO"'"' "game reports draining while the match finishes" 5
  check_eq "$(jq -r '.match_id' "$STATUS")" "$MATCH_TWO" "drain keeps the running match"
  check_eq "$(jq -r '.active_matches' "$STATUS")" "1" "drain reports active match while it finishes"
  check_eq "$(jq -r '.draining' "$STATUS")" "true" "drain reports draining while match finishes"
  DEADLINE=$((SECONDS + MATCH_WAIT + 20))
  FULL_MATCH=0
  while [ "$SECONDS" -lt "$DEADLINE" ]; do
    if [ -f "$STATUS" ]; then
      # One read: a switch between reads would mix two releases.
      CUR="$(cat "$STATUS" 2>/dev/null || true)"
      CUR_BUILD="$(jq -r '.build_id // empty' <<<"$CUR" 2>/dev/null || true)"
      CUR_ACTIVE="$(jq -r '.active_matches // -1' <<<"$CUR" 2>/dev/null || true)"
      CUR_MATCH="$(jq -r '.match_id // empty' <<<"$CUR" 2>/dev/null || true)"
      CUR_UPDATED="$(jq -r '.updated_at_ms // 0' <<<"$CUR" 2>/dev/null || true)"
      if [ "$CUR_BUILD" != "$K_BUILD" ]; then
        break
      fi
      if [ "$CUR_ACTIVE" = "0" ] && [ -z "$CUR_MATCH" ]; then
        END_MS="$CUR_UPDATED"
        if [ "$((END_MS - MATCH_START_MS))" -ge "$((MATCH_MS - 100))" ]; then
          FULL_MATCH=1
        fi
      elif [ -e "$DRAIN" ] && [ "$CUR_ACTIVE" = "1" ] && [ -n "$MATCH_TWO" ] && [ "$CUR_MATCH" != "$MATCH_TWO" ]; then
        fail "match changed before drain finished ($CUR_MATCH)"
        break
      fi
    fi
    sleep 0.1
  done
  check_eq "$FULL_MATCH" "1" "running match kept its full length ($MATCH_SECONDS s)"
  wait_file_state_with_deadline "$RELEASE_M" 45 "tick timer deploys staged release without manual apply"
  wait_container_release "$RELEASE_M" "timer deployed release M container"
  assert_live_release "$RELEASE_M" "timer apply M"
  check_true "drain file removed after timer apply" test ! -e "$DRAIN"
  NEW_CID="$(container_id)"
  NEW_STARTED="$(docker inspect --format '{{.State.StartedAt}}' "$NEW_CID" 2>/dev/null || true)"
  NEW_STARTED_MS="$(date -d "$NEW_STARTED" +%s%3N 2>/dev/null || echo 0)"
  check_true "new release started after the match finished" \
    test "$NEW_STARTED_MS" -ge "$((MATCH_START_MS + MATCH_MS - 100))"
  systemctl disable --now peekaboo-release-tick@minimal-game.prod-1.timer
  pass "release tick timer disabled after timer apply test"

  echo "== off-site backup hook (native)"
  rm -f "$BACKUP_HOOK_STATE" "$BACKUP_HOOK_STATUS"
  check_true "backup hook timer is disabled after install" \
    sh -c '! systemctl is-enabled peekaboo-backup-hook.timer >/dev/null 2>&1'
  rm -rf "$BACKUP_COPIES"
  install -d -m 0755 -o root -g root "$BACKUP_COPIES"
  install_working_backup_helper
  printf 'HOOK=/root/vm-backup-hook.sh\n' >"$BACKUP_HOOK_CONF"
  chown root:root "$BACKUP_HOOK_CONF"
  chmod 0644 "$BACKUP_HOOK_CONF"
  BACKUP_RC=0
  ARCHIVE1="$(runuser -u peekaboo -- env HOME=/var/lib/peekaboo \
    /opt/peekaboo/bin/peekaboo backup --config "$CONFIG" 2>>"$LOG")" || BACKUP_RC=$?
  check_eq "$BACKUP_RC" "0" "first native backup exits 0"
  check_true "first native backup archive exists" test -f "$ARCHIVE1"
  NAME1="$(basename "$ARCHIVE1")"
  HOOK_RC=0
  systemctl start peekaboo-backup-hook.service 2>>"$LOG" || HOOK_RC=$?
  check_eq "$HOOK_RC" "0" "backup hook service delivers first native archive"
  check_true "first archive copied to /root/backup-copies" test -f "$BACKUP_COPIES/$NAME1"
  check_true "first archive sidecar copied and checksum matches" \
    sh -c "cd '$BACKUP_COPIES' && sha256sum -c '$NAME1.sha256' >/dev/null 2>&1"
  STATUS_JSON="$(cat "$BACKUP_HOOK_STATUS")"
  json_expr "$STATUS_JSON" '.schema == 1 and .result == "delivered" and .archive == "'"$NAME1"'" and ((.last_success_at // "") | length > 0) and ((.finished_at // "") | length > 0)' \
    "backup hook status reports delivered first archive"
  check_eq "$(stat -c '%a' "$BACKUP_HOOK_STATUS")" "644" "backup hook status file mode 0644"
  check_eq "$(stat -c '%a' "$BACKUP_HOOK_STATE")" "600" "backup hook state file mode 0600"
  json_expr "$(cat "$BACKUP_HOOK_STATE")" '.schema == 1 and (.delivered | index("'"$NAME1"'") != null)' \
    "backup hook state lists first archive"
  LAST1="$(jq -r '.last_success_at' "$BACKUP_HOOK_STATUS")"
  json_expr "$(admin_get /update-status || true)" \
    '.backup_hook.status == "ok" and .backup_hook.result == "delivered" and .backup_hook.stale == false' \
    "admin update-status shows backup hook delivered"
  HOOK_RC=0
  systemctl start peekaboo-backup-hook.service 2>>"$LOG" || HOOK_RC=$?
  check_eq "$HOOK_RC" "0" "second backup hook run exits 0"
  json_expr "$(cat "$BACKUP_HOOK_STATUS")" \
    '.result == "unchanged" and .last_success_at == "'"$LAST1"'"' \
    "second backup hook run is unchanged with the same last_success_at"
  check_eq "$(find "$BACKUP_COPIES" -maxdepth 1 -type f | wc -l)" "2" \
    "second backup hook run creates no second copy"
  sleep 1.2
  BACKUP_RC=0
  ARCHIVE2="$(runuser -u peekaboo -- env HOME=/var/lib/peekaboo \
    /opt/peekaboo/bin/peekaboo backup --config "$CONFIG" 2>>"$LOG")" || BACKUP_RC=$?
  check_eq "$BACKUP_RC" "0" "second native backup exits 0"
  NAME2="$(basename "$ARCHIVE2")"
  check_true "second native backup has a new name" test -n "$NAME2" -a "$NAME2" != "$NAME1"
  install_failing_backup_helper
  HOOK_RC=0
  systemctl start peekaboo-backup-hook.service 2>>"$LOG" || HOOK_RC=$?
  check_true "backup hook service exits nonzero when helper fails" test "$HOOK_RC" -ne 0
  json_expr "$(cat "$BACKUP_HOOK_STATUS")" \
    '.result == "failed" and .archive == "'"$NAME2"'" and ((.message // "") | length > 0)' \
    "backup hook status reports failed archive with message"
  json_expr "$(cat "$BACKUP_HOOK_STATE")" '(.delivered | index("'"$NAME2"'")) == null' \
    "failed archive is not listed as delivered in state"
  json_expr "$(admin_get /update-status || true)" '.backup_hook.result == "failed"' \
    "admin update-status shows backup hook failed"
  install_working_backup_helper
  HOOK_RC=0
  systemctl start peekaboo-backup-hook.service 2>>"$LOG" || HOOK_RC=$?
  check_eq "$HOOK_RC" "0" "backup hook service delivers failed archive after helper restored"
  json_expr "$(cat "$BACKUP_HOOK_STATUS")" \
    '.result == "delivered" and .archive == "'"$NAME2"'"' \
    "backup hook status reports retry delivered"
  json_expr "$(cat "$BACKUP_HOOK_STATE")" \
    '.schema == 1 and (.delivered | index("'"$NAME2"'") != null)' \
    "backup hook state lists the retry-delivered archive"

  echo "== server status while the service is stopped"
  systemctl stop peekaboo.service
  run_server_status --game "$GAME" --id "$SERVER" --json
  srv_expect_rc 4 "server status with service stopped exits 4"
  srv_expect_json '.status == "service_not_running" and (.last_seen_at | type) == "number"' \
    "server status with service stopped is service_not_running with last_seen_at"
  systemctl start peekaboo.service
  if wait_admin_health; then
    pass "Peekaboo service restarts after status check"
  else
    fail "Peekaboo service restarts after status check"
  fi
  if wait_server_connected "$GAME" "$SERVER" 45; then
    pass "game reconnects after service restart"
  else
    fail "game reconnects after service restart (status: ${SRV_OUT:-<empty>})"
  fi
  run_server_status --game "$GAME" --id "$SERVER" --json
  srv_expect_rc 0 "server status exits 0 again after service restart"
  srv_expect_json '.status == "connected"' "server status reports connected after service restart"
  check_true "Peekaboo service active before reboot preparation" \
    systemctl is-active --quiet peekaboo.service

  echo "== reboot preparation"
  set_mode match
  wait_status '.schema == 1 and .active_matches == 1' "game running a match before reboot"
  systemctl enable --now peekaboo-release-tick@minimal-game.prod-1.timer
  pass "release tick timer enabled for reboot"
  printf '%s\n' "$RELEASE_M" >"$VM_DIR/expected-current"
  printf '%s\n' "$RELEASE_K" >"$VM_DIR/expected-previous"
  sync
  echo "guest tests phase1: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

wait_file_state_with_deadline() {
  local want="$1" seconds="$2" desc="$3"
  local deadline=$((SECONDS + seconds))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if [ "$(current_id)" = "$want" ]; then
      pass "$desc"
      return 0
    fi
    sleep 0.3
  done
  fail "$desc (current=$(current_id), want=$want)"
  return 0
}

post_reboot() {
  : >"$LOG"
  echo "== post-reboot checks"
  local expected_k expected_i
  expected_k="$(cat "$VM_DIR/expected-current" 2>/dev/null || true)"
  expected_i="$(cat "$VM_DIR/expected-previous" 2>/dev/null || true)"
  check_true "/run/minimal-game recreated at boot" test -d /run/minimal-game
  check_eq "$(stat -c '%u %g %a' /run/minimal-game 2>/dev/null || true)" "10002 10002 755" "run folder owner and mode from tmpfiles"
  check_true "tmpfiles game entry installed" test -f /etc/tmpfiles.d/peekaboo-games.conf
  if wait_admin_health; then
    pass "Peekaboo service returned after reboot"
  else
    fail "Peekaboo service returned after reboot"
  fi
  check_true "helper socket unit active after reboot" systemctl is-active --quiet peekaboo-ctl.socket
  check_true "Docker active after reboot" systemctl is-active --quiet docker
  check_true "release tick timer active after reboot" systemctl is-active --quiet peekaboo-release-tick@minimal-game.prod-1.timer
  wait_container_release "$expected_k" "container running K after reboot"
  wait_status '.schema == 1' "status file fresh after reboot"
  assert_live_release "$expected_k" "post-reboot state"
  check_eq "$(jq -r '.previous.id // empty' "$ROOT/state.json")" "$expected_i" "post-reboot previous release preserved"
  if wait_helper_available; then
    pass "service reaches helper after reboot"
  else
    fail "service reaches helper after reboot"
  fi
  check_true "hold file absent and consistent" test ! -e "$ROOT/hold"
  check_true "backup hook state survives reboot" test -f "$BACKUP_HOOK_STATE"
  check_true "backup hook timer still disabled after reboot" \
    sh -c '! systemctl is-enabled peekaboo-backup-hook.timer >/dev/null 2>&1'
  echo "guest tests post-reboot: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

prepare_kill() {
  : >"$LOG"
  echo "== prepare kill-loop base"
  set_mode match
  wait_status '.schema == 1 and .active_matches == 1' "game running before kill-loop base"
  systemctl disable --now peekaboo-release-tick@minimal-game.prod-1.timer
  pass "release tick timer disabled for explicit kill-loop ticks"
  stage_archive l
  expect_rc 0 "stage release L for kill loop"
  expect_json '.result == "staged"' "release L staged"
  sync
  echo "guest tests prepare-kill: ${PASSED} passed, ${FAILED} failed"
  [ "$FAILED" -eq 0 ]
}

case "${1:-}" in
  phase1) phase1 ;;
  post-reboot) post_reboot ;;
  prepare-kill) prepare_kill ;;
  *)
    echo "usage: guest-tests.sh phase1|post-reboot|prepare-kill" >&2
    exit 2
    ;;
esac
