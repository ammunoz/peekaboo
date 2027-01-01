#!/usr/bin/env bash
# Build exported Linux server and web builds of the minimal example and pack
# them into a Peekaboo release archive under dist/example.
#
# Needs Godot with export templates for its version installed, and
# bin/peekaboo-ctl (built with `make build` when missing).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

GODOT_BIN="${GODOT:-godot}"
OUT_DIR="$ROOT/dist/example"
OUT_FILE="$OUT_DIR/minimal-game-example.tar"
INCLUDE_WEB=1

usage() {
  cat <<'USAGE'
usage: examples/minimal-game/release.sh [--no-web]

Exports the Linux Server preset (and the Web preset unless --no-web) and packs
the result with `peekaboo-ctl release pack` into dist/example.
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --no-web) INCLUDE_WEB=0 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "example-release: unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

if ! command -v "$GODOT_BIN" >/dev/null 2>&1; then
  echo "example-release: godot not found (set GODOT to the Godot 4.5+ binary)" >&2
  exit 1
fi
if [ ! -x bin/peekaboo-ctl ]; then
  echo "example-release: bin/peekaboo-ctl missing; running make build"
  make build
fi

EXAMPLE_DIR="$ROOT/examples/minimal-game"
rm -rf "$EXAMPLE_DIR/addons/peekaboo"
mkdir -p "$EXAMPLE_DIR/addons"
cp -R "$ROOT/addons/peekaboo" "$EXAMPLE_DIR/addons/peekaboo"

WORK="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-example-release.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT
SERVER_DIR="$WORK/server"
WEB_DIR="$WORK/web"
mkdir -p "$SERVER_DIR"

GODOT_VERSION="$("$GODOT_BIN" --version 2>/dev/null | head -n 1 || true)"
IMPORT_LOG="$WORK/import.log"
if ! timeout 120 "$GODOT_BIN" --headless --path "$EXAMPLE_DIR" --import >"$IMPORT_LOG" 2>&1; then
  cat "$IMPORT_LOG" >&2
  echo "example-release: Godot project import failed" >&2
  exit 1
fi

export_preset() {
  local preset="$1" out="$2" log="$WORK/export.log"
  local rc=0
  timeout 300 "$GODOT_BIN" --headless --path "$EXAMPLE_DIR" --export-release "$preset" "$out" >"$log" 2>&1 || rc=$?
  if grep -q "No export template found" "$log"; then
    cat "$log" >&2
    echo "example-release: $preset export needs Godot export templates for $GODOT_VERSION." >&2
    echo "example-release: install them in the Godot editor (Editor > Manage Export Templates) and retry." >&2
    exit 1
  fi
  if [ "$rc" -ne 0 ] || [ ! -e "$out" ]; then
    cat "$log" >&2
    echo "example-release: $preset export failed (Godot $GODOT_VERSION)" >&2
    exit 1
  fi
}

export_preset "Linux Server" "$SERVER_DIR/minimal-game.x86_64"
PACK_ARGS=(--server "$SERVER_DIR" --metadata "minimal-game example")
if [ "$INCLUDE_WEB" -eq 1 ]; then
  mkdir -p "$WEB_DIR"
  export_preset "Web" "$WEB_DIR/index.html"
  if [ ! -f "$WEB_DIR/index.html" ]; then
    echo "example-release: Web export did not produce index.html" >&2
    exit 1
  fi
  cp "$ROOT/addons/peekaboo/web/peekaboo-web.js" "$WEB_DIR/peekaboo-web.js"
  PACK_ARGS+=(--web "$WEB_DIR")
fi

COMMIT="$(git rev-parse HEAD 2>/dev/null || echo unknown)"
case "$COMMIT" in
  *[!0-9a-f]*|"") COMMIT="unknown" ;;
esac
if [ "${#COMMIT}" -lt 7 ] || [ "${#COMMIT}" -gt 64 ]; then
  COMMIT="unknown"
fi
PACK_ARGS+=(--commit "$COMMIT")

mkdir -p "$OUT_DIR"
./bin/peekaboo-ctl release pack "${PACK_ARGS[@]}" --out "$OUT_FILE"
(cd "$OUT_DIR" && sha256sum "$(basename "$OUT_FILE")" > "$(basename "$OUT_FILE").sha256")
echo "example-release: wrote dist/example/$(basename "$OUT_FILE") (commit ${COMMIT})"
