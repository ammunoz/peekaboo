#!/usr/bin/env bash
# Headless checks for the minimal example's server mode: status file, drain
# file (current match finishes in full), stop file and clean exit. Runs
# without a Peekaboo service.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
cd "$ROOT"

GODOT_BIN="${GODOT:-godot}"
if ! command -v "$GODOT_BIN" >/dev/null 2>&1; then
  echo "error: godot not found (set GODOT)" >&2
  exit 1
fi
for tool in jq timeout; do
  command -v "$tool" >/dev/null 2>&1 || { echo "error: $tool not found" >&2; exit 1; }
done

EXAMPLE_DIR="$ROOT/examples/minimal-game"
rm -rf "$EXAMPLE_DIR/addons/peekaboo"
mkdir -p "$EXAMPLE_DIR/addons"
cp -R "$ROOT/addons/peekaboo" "$EXAMPLE_DIR/addons/peekaboo"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-example-test.XXXXXX")"
SERVER_PID=""
cleanup() {
  local rc=$?
  set +e
  if [ -n "$SERVER_PID" ] && kill -0 "$SERVER_PID" 2>/dev/null; then
    kill -KILL "$SERVER_PID" 2>/dev/null
    wait "$SERVER_PID" 2>/dev/null
  fi
  if [ "$rc" -ne 0 ]; then
    echo "---- example log (tail) ----" >&2
    tail -n 40 "$TMP/example.log" 2>/dev/null >&2 || true
    echo "---- status ----" >&2
    cat "$TMP/status.json" 2>/dev/null >&2 || true
    echo >&2
  fi
  rm -rf "$TMP"
  exit "$rc"
}
trap cleanup EXIT

PASSED=0
pass() { PASSED=$((PASSED + 1)); echo "PASS: $1"; }
fail() { echo "FAIL: $1" >&2; exit 1; }

STATUS="$TMP/status.json"
DRAIN="$TMP/drain"
STOP="$TMP/stop"

timeout 60 "$GODOT_BIN" --headless --path "$EXAMPLE_DIR" --import >"$TMP/import.log" 2>&1 || {
  cat "$TMP/import.log" >&2
  fail "example project imports"
}

"$GODOT_BIN" --headless --path "$EXAMPLE_DIR" -- \
  --demo --serve --port 0 \
  --status-file "$STATUS" --drain-file "$DRAIN" --stop-file "$STOP" \
  --match-seconds 2 --rounds-per-match 2 --bots 2 \
  --build-id test-build-1 >"$TMP/example.log" 2>&1 &
SERVER_PID=$!

wait_status() {
  local expr="$1" desc="$2" deadline
  deadline=$(( $(date +%s) + 8 ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    if [ -f "$STATUS" ] && jq -e "$expr" "$STATUS" >/dev/null 2>&1; then
      return 0
    fi
    if ! kill -0 "$SERVER_PID" 2>/dev/null; then
      fail "$desc (server exited early)"
    fi
    sleep 0.05
  done
  fail "$desc (status: $(cat "$STATUS" 2>/dev/null || echo missing))"
}

wait_status '.schema == 1 and .build_id == "test-build-1" and (.active_matches == 0 or .active_matches == 1) and (.draining | type == "boolean")' \
  "status file has schema, build_id and drain fields"
pass "status file is written with schema, build_id and drain fields"

wait_status '.phase == "in_match" and .active_matches == 1 and .draining == false and .match_started_at_ms > 0 and .match_seconds == 2 and .match_remaining_ms > 1200' \
  "status reports an active timed match"
pass "status reports in_match with match timing"

MATCH_STARTED="$(jq -r '.match_started_at_ms' "$STATUS")"
touch "$DRAIN"
wait_status '.draining == true and .active_matches == 1 and .phase == "in_match"' \
  "drain file lets the current match finish while draining is reported"
pass "drain file reports draining while the current match is still active"

wait_status '.draining == true and .active_matches == 0 and .phase == "draining"' \
  "current match finishes and reports draining"
MATCH_FINISHED="$(jq -r '.updated_at_ms' "$STATUS")"
MATCH_ELAPSED=$((MATCH_FINISHED - MATCH_STARTED))
if [ "$MATCH_ELAPSED" -lt 1700 ]; then
  fail "drain file cut the current match short (${MATCH_ELAPSED}ms)"
fi
if ! grep -q "round 0 completed" "$TMP/example.log" || ! grep -q "round 1 completed" "$TMP/example.log"; then
  fail "drain file did not let both rounds finish"
fi
if ! grep -q "match 1 ended (rounds=2)" "$TMP/example.log"; then
  fail "drain file did not let the match finish all its rounds"
fi
if grep -q "early after" "$TMP/example.log"; then
  fail "drain file ended a round early"
fi
pass "drain file lets the match keep its full length and all its rounds"

UPDATED_BEFORE="$(jq -r '.updated_at_ms' "$STATUS")"
sleep 1.5
UPDATED_AFTER="$(jq -r '.updated_at_ms' "$STATUS")"
if [ "$UPDATED_AFTER" -le "$UPDATED_BEFORE" ]; then
  fail "status file is refreshed while draining"
fi
if jq -e '.active_matches == 0 and .draining == true' "$STATUS" >/dev/null 2>&1; then
  pass "status file is refreshed while draining and no new match starts"
else
  fail "status file is refreshed while draining and no new match starts"
fi

rm -f "$DRAIN"
wait_status '.draining == false and .phase == "in_match" and .active_matches == 1' \
  "removing the drain file accepts a new match"
pass "removing the drain file accepts a new match"

touch "$STOP"
EXITED=0
for _ in $(seq 1 60); do
  if ! kill -0 "$SERVER_PID" 2>/dev/null; then
    EXITED=1
    break
  fi
  sleep 0.1
done
if [ "$EXITED" -ne 1 ]; then
  fail "stop file makes the server exit"
fi
set +e
wait "$SERVER_PID"
RC=$?
set -e
SERVER_PID=""
if [ "$RC" -ne 0 ]; then
  fail "server exits cleanly on stop file (exit $RC)"
fi
if ! jq -e '.phase == "stopping" and .active_matches == 0' "$STATUS" >/dev/null 2>&1; then
  fail "status reports stopping before exit"
fi
if [ ! -f "$STOP" ]; then
  fail "game leaves the stop file alone"
fi
if ! grep -q "server stopping" "$TMP/example.log"; then
  fail "server log reports a clean stop"
fi
pass "stop file shuts down cleanly and leaves signal files alone"

echo "example server-mode tests: ${PASSED} passed"
