#!/usr/bin/env bash
# Publish or update the GitHub release for a version tag.
#
# Usage: publish-release.sh TAG IS_LATEST
# Pre-release tags (vX.Y.Z-suffix) are marked prerelease and never latest.
# Full releases are latest only when IS_LATEST is true.
set -euo pipefail

tag="${1:-}"
is_latest="${2:-}"
if [ -z "$tag" ] || [ -z "$is_latest" ]; then
  echo "error: usage: publish-release.sh TAG IS_LATEST" >&2
  exit 1
fi
case "$tag" in
  v*) ;;
  *)
    echo "error: TAG must start with v: $tag" >&2
    exit 1
    ;;
esac
if [ "$is_latest" != "true" ] && [ "$is_latest" != "false" ]; then
  echo "error: IS_LATEST must be true or false: $is_latest" >&2
  exit 1
fi

version="${tag#v}"
assets=(
  "dist/SHA256SUMS"
  "dist/peekaboo-${version}-linux-amd64.tar.gz"
  "dist/peekaboo-${version}-linux-arm64.tar.gz"
  "dist/peekaboo-addon-${version}.zip"
)

if [[ "$tag" == *-* ]]; then
  create_flags=(--prerelease --latest=false)
  edit_flags=(--prerelease=true --latest=false)
elif [ "$is_latest" = "true" ]; then
  create_flags=(--latest=true)
  edit_flags=(--prerelease=false --latest=true)
else
  create_flags=(--latest=false)
  edit_flags=(--prerelease=false --latest=false)
fi

if gh release view "$tag" >/dev/null 2>&1; then
  gh release upload "$tag" "${assets[@]}" --clobber
  gh release edit "$tag" "${edit_flags[@]}"
else
  gh release create "$tag" "${assets[@]}" --verify-tag --generate-notes "${create_flags[@]}"
fi
