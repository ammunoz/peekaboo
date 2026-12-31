#!/usr/bin/env bash
# Headless checks for the minimal example's view-only client: pure URL
# building, connecting, following a server restart with a new build id, and
# waiting through an absent server.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
cd "$ROOT"

GODOT_BIN="${GODOT:-godot}"
if ! command -v "$GODOT_BIN" >/dev/null 2>&1; then
  echo "error: godot not found (set GODOT)" >&2
  exit 1
fi
for tool in python3 jq timeout; do
  command -v "$tool" >/dev/null 2>&1 || { echo "error: $tool not found" >&2; exit 1; }
done

EXAMPLE_DIR="$ROOT/examples/minimal-game"
rm -rf "$EXAMPLE_DIR/addons/peekaboo"
mkdir -p "$EXAMPLE_DIR/addons"
cp -r "$ROOT/addons/peekaboo" "$EXAMPLE_DIR/addons/peekaboo"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-client-test.XXXXXX")"
SERVER_PID=""
CLIENT_PID=""
cleanup() {
  local rc=$?
  set +e
  for pid in "$CLIENT_PID" "$SERVER_PID"; do
    [ -n "$pid" ] || continue
    if kill -0 "$pid" 2>/dev/null; then
      kill -KILL "$pid" 2>/dev/null
    fi
  done
  if [ -n "$CLIENT_PID" ]; then wait "$CLIENT_PID" 2>/dev/null; fi
  if [ -n "$SERVER_PID" ]; then wait "$SERVER_PID" 2>/dev/null; fi
  if [ "$rc" -ne 0 ]; then
    echo "---- client log (tail) ----" >&2
    tail -n 40 "$TMP/client.log" 2>/dev/null >&2 || true
    echo "---- server log (tail) ----" >&2
    tail -n 40 "$TMP/server.log" 2>/dev/null >&2 || true
  fi
  rm -rf "$TMP"
  exit "$rc"
}
trap cleanup EXIT

PASSED=0
pass() { PASSED=$((PASSED + 1)); echo "PASS: $1"; }
fail() { echo "FAIL: $1" >&2; exit 1; }

stop_pid() {
  local pid="$1"
  [ -n "$pid" ] || return 0
  if kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    for _ in $(seq 1 30); do
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.1
    done
    if kill -0 "$pid" 2>/dev/null; then
      kill -KILL "$pid" 2>/dev/null || true
    fi
  fi
  wait "$pid" 2>/dev/null || true
  return 0
}

free_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}

wait_log() {
  local file="$1" pattern="$2" desc="$3" deadline
  deadline=$(( $(date +%s) + 20 ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    if grep -q -- "$pattern" "$file" 2>/dev/null; then
      return 0
    fi
    sleep 0.05
  done
  fail "$desc (log: $(tail -n 10 "$file" 2>/dev/null || true))"
}

wait_pid_exit() {
  local pid="$1" desc="$2" deadline
  deadline=$(( $(date +%s) + 20 ))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    if ! kill -0 "$pid" 2>/dev/null; then
      return 0
    fi
    sleep 0.05
  done
  fail "$desc"
}

wait_exit_zero() {
  local pid="$1" desc="$2"
  wait_pid_exit "$pid" "$desc"
  set +e
  wait "$pid"
  local rc=$?
  set -e
  if [ "$rc" -ne 0 ]; then
    fail "$desc (exit $rc)"
  fi
}

timeout 60 "$GODOT_BIN" --headless --path "$EXAMPLE_DIR" --import >"$TMP/import.log" 2>&1 || {
  cat "$TMP/import.log" >&2
  fail "example project imports"
}

cat >"$TMP/url-test.gd" <<'GD'
extends SceneTree
func _init() -> void:
	var script = load("res://client.gd")
	if script == null:
		push_error("client.gd did not load")
		quit(1)
		return
	var cases := [
		["http://example.com/play/index.html", "ws://example.com/ws"],
		["https://example.com:8443/some/path?x=1#frag", "wss://example.com:8443/ws"],
		["http://127.0.0.1:9080/", "ws://127.0.0.1:9080/ws"],
		["https://example.com", "wss://example.com/ws"],
		["HTTP://Host:1234/a", "ws://Host:1234/ws"],
		["ftp://example.com/", ""],
		["not a url", ""],
		["https:///no-host", ""],
	]
	for c in cases:
		var got: String = script.ws_url_from_page(str(c[0]))
		if got != str(c[1]):
			push_error("ws_url_from_page(%s) = %s, want %s" % [c[0], got, c[1]])
			quit(1)
			return
	var client = script.new()
	client._handle_packet(PackedByteArray())
	client._handle_packet("not json".to_utf8_buffer())
	client._handle_packet("[]".to_utf8_buffer())
	client._handle_packet(("{\"build_id\":\"" + "a".repeat(70000) + "\"}").to_utf8_buffer())
	client._handle_packet("{\"build_id\":123,\"phase\":{},\"match_remaining_ms\":\"x\"}".to_utf8_buffer())
	client._handle_packet("{}".to_utf8_buffer())
	if client._build_id != "" or client._phase != "" or client._remaining_ms != 0 or client._had_snapshot:
		push_error("malformed snapshot changed client state")
		client.free()
		quit(1)
		return
	client._handle_packet("{\"build_id\":\"ok\",\"phase\":\"in_match\",\"match_remaining_ms\":1500}".to_utf8_buffer())
	if client._build_id != "ok" or client._phase != "in_match" or client._remaining_ms != 1500:
		push_error("valid snapshot was not read")
		client.free()
		quit(1)
		return
	client.free()
	print("url test passed")
	quit(0)
GD

if ! timeout 30 "$GODOT_BIN" --headless --path "$EXAMPLE_DIR" -s "$TMP/url-test.gd" >"$TMP/url-test.log" 2>&1; then
  cat "$TMP/url-test.log" >&2
  fail "URL builder handles http/https pages and host with port"
fi
pass "URL builder handles http/https pages and host with port"

# Scenario 1: connect to build A, then follow a restart with build B.
PORT="$(free_port)"
URL="ws://127.0.0.1:${PORT}/ws"

"$GODOT_BIN" --headless --path "$EXAMPLE_DIR" -- \
  --demo --serve --port "$PORT" --match-seconds 4 --rounds-per-match 1 --bots 1 \
  --build-id build-A >"$TMP/server-a.log" 2>&1 &
SERVER_PID=$!
wait_log "$TMP/server-a.log" "listening on" "server A starts listening"

"$GODOT_BIN" --headless --path "$EXAMPLE_DIR" -- \
  --connect "$URL" --exit-after 12 >"$TMP/client.log" 2>&1 &
CLIENT_PID=$!
wait_log "$TMP/client.log" "state=connected build_id=build-A" "client prints build id A"
if grep -q "minimal-game: starting" "$TMP/client.log"; then
  fail "client mode does not run the server simulation"
fi
pass "client connects and prints build id A"

stop_pid "$SERVER_PID"
SERVER_PID=""
"$GODOT_BIN" --headless --path "$EXAMPLE_DIR" -- \
  --demo --serve --port "$PORT" --match-seconds 4 --rounds-per-match 1 --bots 1 \
  --build-id build-B >"$TMP/server.log" 2>&1 &
SERVER_PID=$!
wait_log "$TMP/server.log" "listening on" "server B starts listening on the same port"
wait_log "$TMP/client.log" "state=connected build_id=build-B" "client reconnects and prints build id B"
pass "client survives a server restart and prints build id B"

wait_exit_zero "$CLIENT_PID" "client exits after --exit-after"
CLIENT_PID=""
stop_pid "$SERVER_PID"
SERVER_PID=""
pass "client exits cleanly after --exit-after"

# Scenario 2: no server at first; client keeps retrying until one appears.
PORT="$(free_port)"
URL="ws://127.0.0.1:${PORT}/ws"
: >"$TMP/client.log"

"$GODOT_BIN" --headless --path "$EXAMPLE_DIR" -- \
  --connect "$URL" --exit-after 12 >"$TMP/client.log" 2>&1 &
CLIENT_PID=$!
wait_log "$TMP/client.log" "state=reconnecting" "client retries while the server is absent"
if ! kill -0 "$CLIENT_PID" 2>/dev/null; then
  fail "client stays alive while the server is absent"
fi
pass "client survives a server that is absent at first"

"$GODOT_BIN" --headless --path "$EXAMPLE_DIR" -- \
  --demo --serve --port "$PORT" --match-seconds 4 --rounds-per-match 1 --bots 1 \
  --build-id build-C >"$TMP/server.log" 2>&1 &
SERVER_PID=$!
wait_log "$TMP/server.log" "listening on" "server C starts listening"
wait_log "$TMP/client.log" "state=connected build_id=build-C" "client prints build id C after waiting"
pass "client connects once the server appears"

wait_exit_zero "$CLIENT_PID" "client exits after --exit-after"
CLIENT_PID=""
stop_pid "$SERVER_PID"
SERVER_PID=""

echo "example client tests: ${PASSED} passed"
