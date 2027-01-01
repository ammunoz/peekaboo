#!/usr/bin/env bash
# Local demo: a throwaway Peekaboo service on ports 8797-8799 with 30 days of
# seeded sample data. Run with `make demo`. Ctrl-C stops everything and removes
# the temporary directory.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

export PATH="$HOME/.local/go/bin:$PATH"

if [ ! -x bin/peekaboo ]; then
  mkdir -p bin
  go build -o bin/peekaboo ./cmd/peekaboo
fi

ADMIN_PORT=8797
AGENT_PORT=8798
INGEST_PORT=8799
BASE="http://127.0.0.1:${ADMIN_PORT}"
LOGIN="demo"

TMP_ROOT="${TMPDIR:-/tmp}"
mkdir -p "$TMP_ROOT"
TMP="$(mktemp -d "$TMP_ROOT/peekaboo-demo.XXXXXX")"
DB="$TMP/peekaboo.db"
KEY="$TMP/dev-key.json"
CONFIG="$TMP/peekaboo.toml"
SERVE_LOG="$TMP/serve.log"
IMPORT_LOG="$TMP/import.log"
EXAMPLE_LOG="$TMP/example.log"
EXAMPLE_PID_FILE="$TMP/example.pid"
STOP_FILE="$TMP/stop"

SERVER_PID=""
EXAMPLE_LOOP_PID=""

stop_pid() {
  local pid=$1
  local tries=${2:-30}
  [ -n "$pid" ] || return 0
  if kill -0 "$pid" 2>/dev/null; then
    kill -TERM "$pid" 2>/dev/null
    for _ in $(seq 1 "$tries"); do
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.1
    done
    if kill -0 "$pid" 2>/dev/null; then
      kill -KILL "$pid" 2>/dev/null
    fi
  fi
  wait "$pid" 2>/dev/null
  return 0
}

cleanup() {
  local rc=$?
  set +e
  touch "$STOP_FILE" 2>/dev/null

  # Stop the Godot restart loop first so it cannot start another run, then any
  # running example process (re-reading the pid file in case of a race).
  if [ -n "$EXAMPLE_LOOP_PID" ]; then
    stop_pid "$EXAMPLE_LOOP_PID" 20
  fi
  local child=""
  for _ in 1 2; do
    child=""
    if [ -f "$EXAMPLE_PID_FILE" ]; then
      child="$(cat "$EXAMPLE_PID_FILE" 2>/dev/null || true)"
    fi
    [ -n "$child" ] || break
    stop_pid "$child" 30
    rm -f "$EXAMPLE_PID_FILE"
  done

  if [ -n "$SERVER_PID" ]; then
    stop_pid "$SERVER_PID" 30
  fi

  rm -rf "$TMP"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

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
feedback_days = 365
install_inactive_days = 0

[backup]
dir = "$TMP/backups"
keep_daily = 1

[games.minimal-game]
web_origins = []
EOF

echo "demo: building seeder"
go build -o "$TMP/peekaboo-demo" ./cmd/peekaboo-demo

echo "demo: registering minimal-game, its manifest and a server key"
./bin/peekaboo game add --id minimal-game --name "Minimal Game" --config "$CONFIG" >/dev/null
./bin/peekaboo manifest add --game minimal-game --config "$CONFIG" examples/minimal-game/peekaboo.json >/dev/null
./bin/peekaboo server add --game minimal-game --id dev --kind dedicated --key-out "$KEY" --config "$CONFIG" >/dev/null

echo "demo: seeding 30 days of sample data"
"$TMP/peekaboo-demo" --db "$DB" --manifest examples/minimal-game/peekaboo.json --game minimal-game --server dev

echo "demo: starting peekaboo on admin ${ADMIN_PORT}, agent ${AGENT_PORT}, ingest ${INGEST_PORT}"
./bin/peekaboo serve --dev --dev-auth "${LOGIN}:owner" --dev-login "$LOGIN" --config "$CONFIG" >"$SERVE_LOG" 2>&1 &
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
  echo "demo: service did not start" >&2
  tail -n 40 "$SERVE_LOG" 2>/dev/null || true
  exit 1
fi

GODOT_BIN="${GODOT:-godot}"
if command -v "$GODOT_BIN" >/dev/null 2>&1; then
  echo "demo: syncing addon and starting the example game (restarts when it exits)"
  rm -rf examples/minimal-game/addons/peekaboo
  mkdir -p examples/minimal-game/addons
  cp -r addons/peekaboo examples/minimal-game/addons/peekaboo
  timeout --kill-after=5 60 "$GODOT_BIN" --headless --path examples/minimal-game --import >"$IMPORT_LOG" 2>&1 || true

  (
    fast_failures=0
    while [ ! -f "$STOP_FILE" ]; do
      start=$SECONDS
      timeout --kill-after=5 400 "$GODOT_BIN" --headless --path examples/minimal-game -- \
        --liveops-url "ws://127.0.0.1:${AGENT_PORT}/v1/server" \
        --liveops-game-id minimal-game \
        --liveops-server-id dev \
        --liveops-key-file "$KEY" \
        --bots 4 --rounds 100 --fast >"$EXAMPLE_LOG" 2>&1 &
      child=$!
      echo "$child" >"$EXAMPLE_PID_FILE"
      wait "$child" || true
      rm -f "$EXAMPLE_PID_FILE"
      [ -f "$STOP_FILE" ] && break
      elapsed=$((SECONDS - start))
      if [ "$elapsed" -lt 5 ]; then
        fast_failures=$((fast_failures + 1))
      else
        fast_failures=0
      fi
      if [ "$fast_failures" -ge 3 ]; then
        echo "demo: example game failed 3 times in a row; not restarting it. See $EXAMPLE_LOG" >&2
        break
      fi
      sleep 1
    done
  ) &
  EXAMPLE_LOOP_PID=$!
else
  echo "demo: godot not found on PATH; the example game will not run, so Live rooms will be empty"
fi

cat <<EOF
demo: Peekaboo is running at ${BASE}/
demo: Use the browser directly; requests use dev login "${LOGIN}" with no header extension needed.
demo: Press Ctrl-C to stop.
EOF

set +e
wait "$SERVER_PID"
RC=$?
set -e
if [ "$RC" -ne 0 ]; then
  echo "demo: service exited with status ${RC}" >&2
  tail -n 40 "$SERVE_LOG" 2>/dev/null || true
  exit "$RC"
fi
