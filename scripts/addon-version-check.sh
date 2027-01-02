#!/usr/bin/env bash
# Check that the addon version, license copy and version bumps are consistent.
#
# - plugin.cfg and core/wire.gd must declare the same version.
# - addons/peekaboo/LICENSE must be identical to the root LICENSE.
# - Every addon .gd script must have a tracked sibling .uid file.
# - If addons/peekaboo differs from the newest v* tag, the addon version must
#   differ from that tag's base version (the tag without a leading v and
#   without a -suffix). With no tags the version check passes.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

plugin="$root/addons/peekaboo/plugin.cfg"
wire="$root/addons/peekaboo/core/wire.gd"
license="$root/addons/peekaboo/LICENSE"
root_license="$root/LICENSE"

plugin_version="$(sed -n 's/^version="\(.*\)"$/\1/p' "$plugin")"
wire_version="$(sed -n 's/^const ADDON_VERSION := "\(.*\)"$/\1/p' "$wire")"
if [ -z "$plugin_version" ]; then
  echo "error: could not read version from addons/peekaboo/plugin.cfg" >&2
  exit 1
fi
if [ -z "$wire_version" ]; then
  echo "error: could not read ADDON_VERSION from addons/peekaboo/core/wire.gd" >&2
  exit 1
fi
if [ "$plugin_version" != "$wire_version" ]; then
  echo "error: addon version mismatch: plugin.cfg is $plugin_version, wire.gd is $wire_version" >&2
  exit 1
fi

if [ ! -f "$license" ]; then
  echo "error: addons/peekaboo/LICENSE is missing" >&2
  exit 1
fi
if ! cmp -s "$root_license" "$license"; then
  echo "error: addons/peekaboo/LICENSE differs from the root LICENSE" >&2
  exit 1
fi

# Every addon script ships with its Godot .uid file so projects keep stable ids.
while IFS= read -r -d '' gd; do
  uid="${gd}.uid"
  rel="${uid#"$root/"}"
  if [ ! -f "$uid" ]; then
    echo "error: $rel is missing; generate it with Godot and commit it" >&2
    exit 1
  fi
  if ! git -C "$root" ls-files --error-unmatch -- "$rel" >/dev/null 2>&1; then
    echo "error: $rel is not tracked by git" >&2
    exit 1
  fi
done < <(find "$root/addons/peekaboo" -type f -name '*.gd' -print0)

# And no .uid may be left behind without its script.
while IFS= read -r -d '' uid; do
  [ -f "${uid%.uid}" ] && continue
  echo "error: ${uid#"$root/"} has no matching .gd script" >&2
  exit 1
done < <(find "$root/addons/peekaboo" -type f -name '*.uid' -print0)

tag="$(git -C "$root" tag --list 'v*' --sort=-v:refname 2>/dev/null |
  grep -E '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$' |
  sed -n '1p' || true)"
if [ -z "$tag" ]; then
  echo "addon-version-check: ok (addon $plugin_version, no tags)"
  exit 0
fi

if git -C "$root" diff --quiet "$tag" -- addons/peekaboo 2>/dev/null; then
  echo "addon-version-check: ok (addon $plugin_version matches $tag)"
  exit 0
fi

tag_version="${tag#v}"
tag_version="${tag_version%%-*}"
if [ "$plugin_version" = "$tag_version" ]; then
  echo "error: addons/peekaboo changed since $tag without bumping the version (still $plugin_version)" >&2
  exit 1
fi
echo "addon-version-check: ok (addon $plugin_version differs from $tag)"
