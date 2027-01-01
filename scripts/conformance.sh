#!/usr/bin/env bash
# End-to-end conformance: start Peekaboo with a temp DB and dev auth, register
# the minimal game, run examples/minimal-game headless with bots against the
# agent socket, exercise one command, then assert on the admin HTTP API.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

export PATH="$HOME/.local/go/bin:$PATH"
GODOT_BIN="${GODOT:-godot}"

if [ ! -x bin/peekaboo ]; then
  mkdir -p bin
  go build -o bin/peekaboo ./cmd/peekaboo
fi

ADMIN_PORT=18787
AGENT_PORT=18788
INGEST_PORT=18789
BASE="http://127.0.0.1:${ADMIN_PORT}"
LOGIN="conformance"

TMP_ROOT="${TMPDIR:-/tmp}"
mkdir -p "$TMP_ROOT"
TMP="$(mktemp -d "$TMP_ROOT/peekaboo-conformance.XXXXXX")"
DB="$TMP/peekaboo.db"
KEY="$TMP/dev-key.json"
CONFIG="$TMP/peekaboo.toml"
SERVE_LOG="$TMP/serve.log"
IMPORT_LOG="$TMP/import.log"
EXAMPLE_LOG="$TMP/example.log"

SERVER_PID=""
EXAMPLE_PID=""
FAILED=0
PASSED=0

pass() { PASSED=$((PASSED + 1)); echo "PASS: $1"; }
fail() { FAILED=$((FAILED + 1)); echo "FAIL: $1"; }

cleanup() {
  local rc=$?
  set +e
  for pid in "$EXAMPLE_PID" "$SERVER_PID"; do
    [ -n "$pid" ] || continue
    if kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null
      for _ in $(seq 1 20); do
        kill -0 "$pid" 2>/dev/null || break
        sleep 0.1
      done
      kill -KILL "$pid" 2>/dev/null
      wait "$pid" 2>/dev/null
    fi
  done
  if [ "$FAILED" -ne 0 ]; then
    echo "---- example log (tail) ----"
    tail -n 40 "$EXAMPLE_LOG" 2>/dev/null || true
    echo "---- serve log (tail) ----"
    tail -n 40 "$SERVE_LOG" 2>/dev/null || true
  fi
  rm -rf "$TMP"
  exit "$rc"
}
trap cleanup EXIT

cat >"$CONFIG" <<EOF
dev = true

[listen]
admin = "127.0.0.1:${ADMIN_PORT}"
agent = "127.0.0.1:${AGENT_PORT}"
ingest = "127.0.0.1:${INGEST_PORT}"

[db]
path = "$DB"

[retention]
raw_days = 90
install_inactive_days = 0

[backup]
dir = "$TMP/backups"
keep_daily = 1

[games.minimal-game]
web_origins = []
EOF

echo "conformance: starting peekaboo on admin ${ADMIN_PORT}, agent ${AGENT_PORT}, ingest ${INGEST_PORT}"
./bin/peekaboo serve --dev --dev-auth "${LOGIN}:owner" --config "$CONFIG" >"$SERVE_LOG" 2>&1 &
SERVER_PID=$!

UP=0
for _ in $(seq 1 100); do
  if ! kill -0 "$SERVER_PID" 2>/dev/null; then
    break
  fi
  if curl -fsS "${BASE}/healthz" >/dev/null 2>&1; then
    UP=1
    break
  fi
  sleep 0.1
done
if [ "$UP" -ne 1 ]; then
  echo "FAIL: peekaboo service did not start"
  cat "$SERVE_LOG" 2>/dev/null || true
  exit 1
fi

# Register the game, its manifest and a dedicated server key.
./bin/peekaboo game add --id minimal-game --name "Minimal Game" --config "$CONFIG" >/dev/null
./bin/peekaboo manifest add --game minimal-game --config "$CONFIG" examples/minimal-game/peekaboo.json >/dev/null
./bin/peekaboo server add --game minimal-game --id dev --kind dedicated --key-out "$KEY" --config "$CONFIG" >/dev/null
echo "conformance: registered game manifest and server key"

# Sync the addon into the example project.
rm -rf examples/minimal-game/addons/peekaboo
mkdir -p examples/minimal-game/addons
cp -R addons/peekaboo examples/minimal-game/addons/peekaboo

# Import the Godot project headlessly so global classes and resources resolve.
timeout 60 "$GODOT_BIN" --headless --path examples/minimal-game --import >"$IMPORT_LOG" 2>&1 || { cat "$IMPORT_LOG" >&2; exit 1; }

echo "conformance: launching minimal-game example"
timeout --kill-after=5 90 "$GODOT_BIN" --headless --path examples/minimal-game -- \
  --liveops-url "ws://127.0.0.1:${AGENT_PORT}/v1/server" \
  --liveops-game-id minimal-game \
  --liveops-server-id dev \
  --liveops-key-file "$KEY" \
  --bots 4 --rounds 2 --fast >"$EXAMPLE_LOG" 2>&1 &
EXAMPLE_PID=$!

AUTH=(-H "Tailscale-User-Login: ${LOGIN}")
api() { curl -fsS "${AUTH[@]}" "${BASE}/api/v1$1"; }

CSRF="$(curl -fsS "${AUTH[@]}" "${BASE}/api/v1/me" | jq -r '.csrf // empty')"
if [ -z "$CSRF" ]; then
  fail "GET /me returns a CSRF token"
else
  pass "GET /me returns a CSRF token"
fi

LIVE_SEEN=0
OVERVIEW_OK_SEEN=0
COMMAND_TRIED=0
COMMAND_RESPONSE=""
LAST_COMMAND_ERROR=""

# Poll while the example is running: observe a live room, wait for the message
# handler to become available and send one message command.
for _ in $(seq 1 120); do
  if ! kill -0 "$EXAMPLE_PID" 2>/dev/null; then
    break
  fi
  if [ "$LIVE_SEEN" -eq 0 ]; then
    LIVE_JSON="$(api "/games/minimal-game/live" 2>/dev/null || true)"
    if [ -n "$LIVE_JSON" ] && printf '%s' "$LIVE_JSON" | jq -e '[.servers[].rooms[]?] | length > 0' >/dev/null 2>&1; then
      LIVE_SEEN=1
    fi
  fi
  if [ "$COMMAND_TRIED" -eq 0 ] && [ -n "$CSRF" ]; then
    OV_JSON="$(api "/games/minimal-game/overview" 2>/dev/null || true)"
    if [ -n "$OV_JSON" ] && printf '%s' "$OV_JSON" | jq -e '.servers | map(select(.server_id == "dev" and .health == "ok")) | length >= 1' >/dev/null 2>&1; then
      OVERVIEW_OK_SEEN=1
      CMD_JSON="$(api "/games/minimal-game/commands?server=dev" 2>/dev/null || true)"
      if [ -n "$CMD_JSON" ] && printf '%s' "$CMD_JSON" | jq -e '.commands | map(select(.name == "message" and .available == true)) | length >= 1' >/dev/null 2>&1; then
        POST_OUT="$(curl -sS -w '\n%{http_code}' -X POST "${BASE}/api/v1/games/minimal-game/commands" \
          -H "Tailscale-User-Login: ${LOGIN}" \
          -H "Origin: ${BASE}" \
          -H "X-Peekaboo-CSRF: ${CSRF}" \
          -H "Content-Type: application/json" \
          --data '{"server_id":"dev","name":"message","target":{},"args":{"text":"hello"},"idempotency_key":"conformance-msg-1"}' 2>/dev/null || true)"
        POST_CODE="$(printf '%s' "$POST_OUT" | tail -n 1)"
        POST_BODY="$(printf '%s' "$POST_OUT" | sed '$d')"
        if [ "$POST_CODE" = "200" ] && printf '%s' "$POST_BODY" | jq -e '.ok == true and (.command.command_id | length > 0)' >/dev/null 2>&1; then
          COMMAND_TRIED=1
          COMMAND_RESPONSE="$POST_BODY"
        else
          LAST_COMMAND_ERROR="HTTP ${POST_CODE}: ${POST_BODY}"
        fi
      fi
    fi
  fi
  if [ "$COMMAND_TRIED" -eq 1 ] && [ "$LIVE_SEEN" -eq 1 ]; then
    break
  fi
  sleep 0.1
done

set +e
wait "$EXAMPLE_PID"
EXAMPLE_RC=$?
set -e
EXAMPLE_PID=""
if [ "$EXAMPLE_RC" -eq 0 ]; then
  pass "example exited cleanly"
else
  fail "example exited cleanly (exit ${EXAMPLE_RC})"
fi

# --- Command check ---
if [ "$COMMAND_TRIED" -eq 1 ]; then
  COMMAND_ID="$(printf '%s' "$COMMAND_RESPONSE" | jq -r '.command.command_id')"
  COMMAND_STATE="$(printf '%s' "$COMMAND_RESPONSE" | jq -r '.command.state')"
  COMMAND_RESULT=""
  for _ in $(seq 1 30); do
    CMD_VIEW="$(api "/games/minimal-game/commands/${COMMAND_ID}" 2>/dev/null || true)"
    if [ -n "$CMD_VIEW" ]; then
      COMMAND_STATE="$(printf '%s' "$CMD_VIEW" | jq -r '.command.state // empty')"
      COMMAND_RESULT="$(printf '%s' "$CMD_VIEW" | jq -c '.command.result // {}')"
      if [ "$COMMAND_STATE" = "succeeded" ] || [ "$COMMAND_STATE" = "failed" ] || [ "$COMMAND_STATE" = "rejected" ] || [ "$COMMAND_STATE" = "unconfirmed" ]; then
        break
      fi
    fi
    sleep 0.2
  done
  if printf '%s' "$COMMAND_RESPONSE" | jq -e '.ok == true and .idempotent == false' >/dev/null 2>&1 \
     && [ "$COMMAND_STATE" = "succeeded" ] \
     && printf '%s' "$COMMAND_RESULT" | jq -e '.status == "ok" and .code == "sent"' >/dev/null 2>&1; then
    pass "message command delivered and succeeded (id ${COMMAND_ID})"
  else
    fail "message command delivered and succeeded (state=${COMMAND_STATE} result=${COMMAND_RESULT})"
  fi
else
  fail "message command delivered and succeeded (not sent: ${LAST_COMMAND_ERROR:-never became available})"
fi

# Retry helper for event-projected endpoints (a batch may settle just after exit).
wait_api_check() {
  local name="$1" path="$2" expr="$3" attempts="${4:-25}" body=""
  for _ in $(seq 1 "$attempts"); do
    body="$(api "$path" 2>/dev/null || true)"
    if [ -n "$body" ] && printf '%s' "$body" | jq -e "$expr" >/dev/null 2>&1; then
      pass "$name"
      return 0
    fi
    sleep 0.2
  done
  fail "$name"
  printf '%s\n' "${body:-<empty response>}" | head -c 800 >&2
  echo >&2
  return 1
}

# --- Admin API assertions ---
NAV="$(api "/nav" 2>/dev/null || true)"
if [ -n "$NAV" ] && printf '%s' "$NAV" | jq -e '.games[] | select(.game_id == "minimal-game") | ((["live","scores","participation","players","engagement","feedback"] - .screens) | length == 0)' >/dev/null 2>&1; then
  pass "/nav lists minimal-game with live/scores/participation/players/engagement/feedback screens"
else
  fail "/nav lists minimal-game with live/scores/participation/players/engagement/feedback screens"
fi

if [ "$OVERVIEW_OK_SEEN" -eq 1 ]; then
  pass "/overview showed server dev health ok while running"
else
  OV_AFTER="$(api "/games/minimal-game/overview" 2>/dev/null || true)"
  if [ -n "$OV_AFTER" ] && printf '%s' "$OV_AFTER" | jq -e '.servers | map(select(.server_id == "dev" and .last_seen_at > 0)) | length >= 1' >/dev/null 2>&1; then
    pass "/overview shows server dev recently seen"
  else
    fail "/overview shows server dev health ok or recently seen"
  fi
fi

if [ "$LIVE_SEEN" -eq 1 ]; then
  pass "/live returned rooms while the example was running"
else
  fail "/live returned rooms while the example was running"
fi

wait_api_check "/scores?range=7d has gather with n>=4 and p50" \
  "/games/minimal-game/scores?range=7d" \
  '.series | map(select(.activity == "gather" and .n >= 4 and .score != null and (.score | has("p50")))) | length >= 1'

wait_api_check "/participation has total>=4" \
  "/games/minimal-game/participation?range=7d" \
  '.total >= 4'

wait_api_check "/matches has at least one match" \
  "/games/minimal-game/matches?range=7d" \
  '(.matches | length) >= 1'

wait_api_check "/errors has no server crash group" \
  "/games/minimal-game/errors" \
  '(.errors | map(select((.title // "") | test("crash"; "i"))) | length == 0)'

wait_api_check "/audit has entries" \
  "/audit?game_id=minimal-game&limit=50" \
  '(.entries | length) > 0'

# Feedback travels only through the server path; client consent and anonymous
# forms are covered by the Go and Godot tests.
wait_api_check "/games/minimal-game/feedback/summary has responses and prompts" \
  "/games/minimal-game/feedback/summary?form=post_match&version=1&range=7d" \
  '.kpis.responses >= 1 and .kpis.prompts >= 1'

if [ -n "$CSRF" ]; then
  EXPLORE_OUT="$(curl -sS -w '\n%{http_code}' -X POST "${BASE}/api/v1/games/minimal-game/explore" \
    -H "Tailscale-User-Login: ${LOGIN}" \
    -H "Origin: ${BASE}" \
    -H "X-Peekaboo-CSRF: ${CSRF}" \
    -H "Content-Type: application/json" \
    --data '{"event":"feedback.submitted"}' 2>/dev/null || true)"
  EXPLORE_CODE="$(printf '%s' "$EXPLORE_OUT" | tail -n 1)"
  EXPLORE_BODY="$(printf '%s' "$EXPLORE_OUT" | sed '$d')"
  if [ "$EXPLORE_CODE" = "400" ]; then
    pass "/games/minimal-game/explore rejects feedback.submitted"
  else
    fail "/games/minimal-game/explore rejects feedback.submitted (HTTP ${EXPLORE_CODE}: ${EXPLORE_BODY})"
  fi
else
  fail "/games/minimal-game/explore rejects feedback.submitted (no CSRF token)"
fi

echo "conformance: ${PASSED} passed, ${FAILED} failed"
if [ "$FAILED" -ne 0 ]; then
  exit 1
fi
echo "conformance: PASS"
