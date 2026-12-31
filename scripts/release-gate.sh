#!/usr/bin/env bash
# Decide whether a tag may move the latest release channel.
#
# is_latest is true only for a full tag vX.Y.Z that is not a pre-release and
# whose base version is the highest among the remote tags. Any error or
# unexpected input fails closed (is_latest=false). The result is printed as
# is_latest=true|false and, when GITHUB_OUTPUT is set, written there too.
set -euo pipefail

ref_type="${GITHUB_REF_TYPE:-}"
tag="${GITHUB_REF_NAME:-}"
is_latest=false

if [ "$ref_type" = "tag" ] && [[ "$tag" =~ ^v([0-9]+\.[0-9]+\.[0-9]+)$ ]]; then
  base="${BASH_REMATCH[1]}"
  if remote="$(git ls-remote --tags origin 2>/dev/null)"; then
    if highest="$(
      printf '%s\n' "$remote" |
        awk '{print $2}' |
        sed -e 's#^refs/tags/##' -e 's/\^{}$//' |
        grep '^v' |
        sed -e 's/^v//' -e 's/-.*$//' |
        grep -E '^[0-9]+\.[0-9]+\.[0-9]+$' |
        sort -V |
        tail -n 1
    )"; then
      if [ -n "$highest" ] && [ "$highest" = "$base" ]; then
        is_latest=true
      fi
    fi
  fi
fi

echo "is_latest=${is_latest}"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  echo "is_latest=${is_latest}" >> "$GITHUB_OUTPUT"
fi
