#!/usr/bin/env bash
# Download, verify and unpack a published Peekaboo Godot addon artifact.
#
# Usage: fetch-addon.sh [--channel edge|latest|X.Y|X.Y.Z] --out DIR
#                        [--repo OWNER/REPO] [--registry URL]
#
# Channels: latest, X.Y, X.Y.Z and edge are OCI tags in
# ghcr.io/<owner>/peekaboo-addon. The script needs only curl, jq, unzip and
# sha256sum. It gets an anonymous pull token (the token service is the
# registry host), reads the manifest, downloads the application/zip layer by
# digest, verifies its SHA-256 and unpacks it into DIR (creating
# DIR/addons/peekaboo/). It prints one JSON object:
# {"version":"...","commit":"...","sha256":"..."}.
set -euo pipefail

channel="latest"
out=""
repo="ammunoz/peekaboo-addon"
registry="https://ghcr.io"

usage() {
  cat <<'EOF'
Usage: fetch-addon.sh [--channel edge|latest|X.Y|X.Y.Z] --out DIR [--repo OWNER/REPO] [--registry URL]

Downloads the addon zip from the OCI registry, verifies its SHA-256, unpacks it
into DIR and prints {"version","commit","sha256"}.
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --channel)
      [ $# -ge 2 ] || { echo "error: --channel needs a value" >&2; exit 2; }
      channel="$2"
      shift 2
      ;;
    --out)
      [ $# -ge 2 ] || { echo "error: --out needs a directory" >&2; exit 2; }
      out="$2"
      shift 2
      ;;
    --repo)
      [ $# -ge 2 ] || { echo "error: --repo needs OWNER/REPO" >&2; exit 2; }
      repo="$2"
      shift 2
      ;;
    --registry)
      [ $# -ge 2 ] || { echo "error: --registry needs a URL" >&2; exit 2; }
      registry="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "error: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [ -z "$out" ]; then
  echo "error: --out DIR is required" >&2
  usage >&2
  exit 2
fi
if [[ ! "$channel" =~ ^(edge|latest|[0-9]+\.[0-9]+|[0-9]+\.[0-9]+\.[0-9]+)$ ]]; then
  echo "error: --channel must be edge, latest, X.Y or X.Y.Z: $channel" >&2
  exit 2
fi
if [[ ! "$repo" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]]; then
  echo "error: --repo must be OWNER/REPO: $repo" >&2
  exit 2
fi
repo="$(printf '%s' "$repo" | tr '[:upper:]' '[:lower:]')"
registry="${registry%/}"
registry_host="${registry#*://}"
registry_host="${registry_host%%/*}"

for tool in curl jq unzip sha256sum; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "error: $tool not found" >&2
    exit 1
  fi
done

tmp="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-addon.XXXXXX")"
trap 'rm -rf -- "$tmp"' EXIT

token_url="${registry}/token?service=${registry_host}&scope=repository:${repo}:pull"
token_file="$tmp/token.json"
if ! curl -fsSL "$token_url" -o "$token_file"; then
  echo "error: could not get an anonymous pull token from ${registry}" >&2
  exit 1
fi
token="$(jq -r '.token // .access_token // empty' "$token_file")"
if [ -z "$token" ]; then
  echo "error: registry token response has no token" >&2
  exit 1
fi

manifest_url="${registry}/v2/${repo}/manifests/${channel}"
manifest_file="$tmp/manifest.json"
if ! curl -fsSL \
  -H "Authorization: Bearer ${token}" \
  -H "Accept: application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json" \
  "$manifest_url" -o "$manifest_file"; then
  echo "error: could not read manifest ${repo}:${channel}" >&2
  exit 1
fi

digest="$(jq -r '[.layers[]? | select(.mediaType == "application/zip") | .digest][0] // empty' "$manifest_file")"
if [[ ! "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "error: manifest ${repo}:${channel} has no application/zip layer with a sha256 digest" >&2
  exit 1
fi
expected="$(jq -r '(.annotations // {})["org.peekaboo.addon.sha256"] // empty' "$manifest_file")"
version="$(jq -r '(.annotations // {})["org.opencontainers.image.version"] // empty' "$manifest_file")"
commit="$(jq -r '(.annotations // {})["org.opencontainers.image.revision"] // empty' "$manifest_file")"
if [ -z "$version" ]; then
  echo "error: manifest ${repo}:${channel} is missing org.opencontainers.image.version" >&2
  exit 1
fi
if [ -z "$commit" ]; then
  echo "error: manifest ${repo}:${channel} is missing org.opencontainers.image.revision" >&2
  exit 1
fi

blob_url="${registry}/v2/${repo}/blobs/${digest}"
zip_file="$tmp/addon.zip"
if ! curl -fsSL -H "Authorization: Bearer ${token}" "$blob_url" -o "$zip_file"; then
  echo "error: could not download ${digest}" >&2
  exit 1
fi

actual="$(sha256sum "$zip_file" | awk '{print $1}')"
digest_hex="${digest#sha256:}"
if [ "$actual" != "$digest_hex" ]; then
  echo "error: downloaded addon digest mismatch: got ${actual}, manifest digest ${digest_hex}" >&2
  exit 1
fi
if [ -n "$expected" ]; then
  expected="${expected#sha256:}"
  expected="$(printf '%s' "$expected" | tr '[:upper:]' '[:lower:]')"
  if [[ ! "$expected" =~ ^[0-9a-f]{64}$ ]]; then
    echo "error: manifest org.peekaboo.addon.sha256 is not a SHA-256 hex digest" >&2
    exit 1
  fi
  if [ "$actual" != "$expected" ]; then
    echo "error: downloaded addon sha256 mismatch: got ${actual}, annotation ${expected}" >&2
    exit 1
  fi
fi

entries="$(unzip -Z1 "$zip_file")" || {
  echo "error: could not list addon archive" >&2
  exit 1
}
if printf '%s\n' "$entries" | grep -E '(^/|(^|/)\.\.(/|$))' >/dev/null; then
  echo "error: addon archive has unsafe member paths" >&2
  exit 1
fi
if unzip -Z -l "$zip_file" | grep -E '^[lhbcps]' >/dev/null; then
  echo "error: addon archive contains links or special files" >&2
  exit 1
fi
mkdir -p "$out"
if ! unzip -q -o "$zip_file" -d "$out"; then
  echo "error: could not unpack addon archive" >&2
  exit 1
fi
if [ ! -d "$out/addons/peekaboo" ]; then
  echo "error: addon archive did not create addons/peekaboo in $out" >&2
  exit 1
fi

jq -nc --arg version "$version" --arg commit "$commit" --arg sha256 "$actual" \
  '{version:$version,commit:$commit,sha256:$sha256}'
