#!/usr/bin/env bash
# Container entrypoint that turns SIGTERM/SIGINT into the game's stop file.
# The game gets GAME_STOP_TIMEOUT seconds to exit cleanly. With a stop file
# configured the game ignores SIGTERM/SIGINT itself, so the timeout and a
# second signal go straight to SIGKILL; without one the entrypoint forwards
# SIGTERM after the timeout. The game's exit code is passed through.
set -u

STOP_FILE="${GAME_STOP_FILE:-}"
STOP_TIMEOUT="${GAME_STOP_TIMEOUT:-8}"
case "$STOP_TIMEOUT" in
  '' | *[!0-9]*) STOP_TIMEOUT=8 ;;
esac

child_pid=""
stopping=0
protected=0
[ -n "$STOP_FILE" ] && protected=1

touch_stop_file() {
  [ -n "$STOP_FILE" ] || return 0
  [ -e "$STOP_FILE" ] && return 0
  : >"$STOP_FILE" 2>/dev/null || true
}

forward_term() {
  [ -n "$child_pid" ] || return 0
  kill -TERM "$child_pid" 2>/dev/null || true
}

kill_game() {
  [ -n "$child_pid" ] || return 0
  kill -KILL "$child_pid" 2>/dev/null || true
}

# shellcheck disable=SC2329 # called by trap
on_signal() {
  if [ "$stopping" -eq 1 ]; then
    # A second signal asks for the SIGTERM path now, or SIGKILL when protected.
    if [ "$protected" -eq 1 ]; then
      kill_game
    else
      forward_term
    fi
    return 0
  fi
  stopping=1
  touch_stop_file
}

if [ "$#" -eq 0 ]; then
  echo "stop-entrypoint: missing game command" >&2
  exit 2
fi

# A stop file left by a previous stop must not stop the new container.
if [ -n "$STOP_FILE" ]; then
  rm -f -- "$STOP_FILE" 2>/dev/null || true
fi

trap on_signal TERM INT
if [ "$protected" -eq 1 ]; then
  # Ignore terminal signals in the game so only the stop file stops it.
  ( trap '' TERM INT; exec "$@" ) &
else
  "$@" &
fi
child_pid=$!
if [ "$stopping" -eq 1 ]; then
  touch_stop_file
fi

rc=0
while :; do
  if [ "$stopping" -eq 0 ]; then
    rc=0
    wait "$child_pid" || rc=$?
    # Still alive: a trapped signal interrupted wait. Check whether it asked
    # for a stop; otherwise wait again.
    if kill -0 "$child_pid" 2>/dev/null; then
      continue
    fi
    break
  fi

  waited=0
  limit=$((STOP_TIMEOUT * 5))
  while kill -0 "$child_pid" 2>/dev/null && [ "$waited" -lt "$limit" ]; do
    sleep 0.2
    waited=$((waited + 1))
  done
  if kill -0 "$child_pid" 2>/dev/null; then
    if [ "$protected" -eq 1 ]; then
      echo "stop-entrypoint: game did not exit within ${STOP_TIMEOUT}s; killing it" >&2
      kill_game
    else
      forward_term
      post_timeout="$STOP_TIMEOUT"
      [ "$post_timeout" -le 5 ] || post_timeout=5
      post_limit=$((post_timeout * 5))
      post=0
      while kill -0 "$child_pid" 2>/dev/null && [ "$post" -lt "$post_limit" ]; do
        sleep 0.2
        post=$((post + 1))
      done
      if kill -0 "$child_pid" 2>/dev/null; then
        echo "stop-entrypoint: game did not exit after SIGTERM; killing it" >&2
        kill_game
      fi
    fi
  fi
  # Reap the child and keep its real exit code (137 after SIGKILL).
  rc=0
  wait "$child_pid" || rc=$?
  break
done
exit "$rc"
