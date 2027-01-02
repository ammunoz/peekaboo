#!/usr/bin/env bash
# Test scripts/addon-version-check.sh in a throwaway git repository.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORKROOT="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-addon-version.XXXXXX")"
trap 'rm -rf -- "$WORKROOT"' EXIT

pass_count=0
fail_count=0
ok() { pass_count=$((pass_count + 1)); echo "PASS: $1"; }
bad() { fail_count=$((fail_count + 1)); echo "FAIL: $1"; }

repo="$WORKROOT/repo"
mkdir -p "$repo/scripts" "$repo/addons/peekaboo/core"
cp "$ROOT/scripts/addon-version-check.sh" "$repo/scripts/"
cp "$ROOT/LICENSE" "$repo/LICENSE"
cp "$ROOT/LICENSE" "$repo/addons/peekaboo/LICENSE"
cp "$ROOT/addons/peekaboo/plugin.cfg" "$repo/addons/peekaboo/"
cp "$ROOT/addons/peekaboo/core/wire.gd" "$repo/addons/peekaboo/core/"
printf 'uid://test-wire\n' >"$repo/addons/peekaboo/core/wire.gd.uid"

git init -q "$repo"
git -C "$repo" config user.name test
git -C "$repo" config user.email test@example.com
git -C "$repo" add .
git -C "$repo" commit -q -m initial

check() {
  local expected="$1" label="$2" rc=0 out=""
  out="$("$repo/scripts/addon-version-check.sh" 2>&1)" || rc=$?
  if [ "$expected" = pass ] && [ "$rc" -eq 0 ]; then
    ok "$label"
  elif [ "$expected" = fail ] && [ "$rc" -ne 0 ]; then
    ok "$label"
  else
    bad "$label (rc=$rc, output: $out)"
  fi
}

version="$(sed -n 's/^version="\(.*\)"$/\1/p' "$repo/addons/peekaboo/plugin.cfg")"

# No tags: versions agree and licenses match.
check pass "passes with no tags"

# plugin.cfg and wire.gd must agree.
sed -i "s/^version=\".*\"/version=\"9.9.9\"/" "$repo/addons/peekaboo/plugin.cfg"
check fail "fails when plugin.cfg and wire.gd disagree"
cp "$ROOT/addons/peekaboo/plugin.cfg" "$repo/addons/peekaboo/plugin.cfg"
check pass "passes again when versions agree"

# License must match the root copy.
printf 'not the license\n' >> "$repo/addons/peekaboo/LICENSE"
check fail "fails when the addon LICENSE differs"
cp "$ROOT/LICENSE" "$repo/addons/peekaboo/LICENSE"
check pass "passes when the addon LICENSE matches"

# A script without its .uid file fails.
mv "$repo/addons/peekaboo/core/wire.gd.uid" "$repo/addons/peekaboo/core/wire.gd.uid.bak"
check fail "fails when a script has no .uid file"
mv "$repo/addons/peekaboo/core/wire.gd.uid.bak" "$repo/addons/peekaboo/core/wire.gd.uid"

# An orphaned .uid file fails.
printf 'uid://orphan\n' >"$repo/addons/peekaboo/core/orphan.gd.uid"
check fail "fails when a .uid file has no script"
rm -f "$repo/addons/peekaboo/core/orphan.gd.uid"

# A .uid file that is not tracked fails.
git -C "$repo" rm -q --cached addons/peekaboo/core/wire.gd.uid
check fail "fails when a .uid file is not tracked"
git -C "$repo" add addons/peekaboo/core/wire.gd.uid
check pass "passes when the .uid file is tracked"

# Tag the current tree: no diff, so the same version passes.
git -C "$repo" tag "v$version"
check pass "passes when addon matches the newest tag"

# Change the addon without bumping the version: fails against the newest tag.
printf '\n# change\n' >> "$repo/addons/peekaboo/core/wire.gd"
check fail "fails when addon changed since tag without a version bump"

# Pre-release tags compare their base version after stripping -suffix.
git -C "$repo" tag -d "v$version" >/dev/null
git -C "$repo" add addons/peekaboo/core/wire.gd
git -C "$repo" commit -q -m change
git -C "$repo" tag "v$version-rc1"
check pass "passes when addon matches a pre-release tag"

printf '\n# another change\n' >> "$repo/addons/peekaboo/core/wire.gd"
check fail "fails after a pre-release tag without a bump"

# Bumping the version allows changes since the newest tag.
sed -i 's/^version=".*"/version="9.9.9"/' "$repo/addons/peekaboo/plugin.cfg"
sed -i 's/^const ADDON_VERSION := ".*"/const ADDON_VERSION := "9.9.9"/' "$repo/addons/peekaboo/core/wire.gd"
check pass "passes after a version bump"

# The newest tag is selected by version order, not lexical order.
git -C "$repo" add -A
git -C "$repo" commit -q -m "bump"
git -C "$repo" tag v10.0.0
sed -i 's/^version=".*"/version="9.9.8"/' "$repo/addons/peekaboo/plugin.cfg"
sed -i 's/^const ADDON_VERSION := ".*"/const ADDON_VERSION := "9.9.8"/' "$repo/addons/peekaboo/core/wire.gd"
check pass "passes when version differs from newest v10 tag"

if [ "$fail_count" -ne 0 ]; then
  echo "$fail_count test(s) failed, $pass_count passed" >&2
  exit 1
fi
echo "$pass_count tests passed"
