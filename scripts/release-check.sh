#!/usr/bin/env bash
# Check that a release tag matches the addon version.
#
# Accepts vX.Y.Z and vX.Y.Z-suffix; the base X.Y.Z must equal the version in
# addons/peekaboo/plugin.cfg exactly. Any other tag shape is rejected.
set -euo pipefail

tag="${1:-}"
if [ -z "$tag" ]; then
  echo "error: TAG is required (for example TAG=v0.2.0)" >&2
  exit 1
fi

if [[ ! "$tag" =~ ^v([0-9]+\.[0-9]+\.[0-9]+)(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "error: TAG $tag must be vX.Y.Z or vX.Y.Z-suffix" >&2
  exit 1
fi
base="${BASH_REMATCH[1]}"

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
version="$(sed -n 's/^version="\(.*\)"$/\1/p' "$root/addons/peekaboo/plugin.cfg")"
if [ -z "$version" ]; then
  echo "error: could not read version from addons/peekaboo/plugin.cfg" >&2
  exit 1
fi
if [ -z "$base" ] || [ "$base" != "$version" ]; then
  echo "error: TAG $tag base version ${base:-?} does not match addon version v$version" >&2
  exit 1
fi
