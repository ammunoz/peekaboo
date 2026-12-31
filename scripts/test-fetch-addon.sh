#!/usr/bin/env bash
# Test scripts/fetch-addon.sh against a stub curl and fixture registry files.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORKROOT="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-fetch-addon.XXXXXX")"
trap 'rm -rf -- "$WORKROOT"' EXIT

stub="$WORKROOT/bin"
fixtures="$WORKROOT/fixtures"
mkdir -p "$stub" "$fixtures"

cat > "$stub/curl" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
url=""
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o)
      out="${2:-}"
      shift 2
      ;;
    -H)
      shift 2
      ;;
    -*)
      shift
      ;;
    *)
      url="$1"
      shift
      ;;
  esac
done
printf '%s\n' "$url" >> "${STUB_DIR}/urls.log"
write_file() {
  if [ -n "$out" ]; then
    cp "$1" "$out"
  else
    cat "$1"
  fi
}
case "$url" in
  */token\?*)
    write_file "${STUB_DIR}/token.json"
    ;;
  */manifests/*)
    if [ -n "${STUB_FAIL_MANIFEST:-}" ]; then
      exit 22
    fi
    write_file "${STUB_DIR}/manifest.json"
    ;;
  */blobs/*)
    if [ -n "${STUB_FAIL_BLOB:-}" ]; then
      exit 22
    fi
    write_file "${STUB_DIR}/addon.zip"
    ;;
  *)
    echo "unexpected URL: $url" >&2
    exit 22
    ;;
esac
STUB
chmod +x "$stub/curl"

zip_file="$fixtures/addon.zip"
python3 - "$zip_file" <<'PY'
import sys
import zipfile

with zipfile.ZipFile(sys.argv[1], "w") as z:
    z.writestr("addons/peekaboo/core/build_info.gd", 'const COMMIT := "0123456789abcdef"\n')
    z.writestr("addons/peekaboo/LICENSE", "MIT\n")
    z.writestr("addons/peekaboo/README.md", "readme\n")
PY
sha="$(sha256sum "$zip_file" | awk '{print $1}')"
cp "$zip_file" "$WORKROOT/addon.zip"

cat > "$fixtures/token.json" <<'JSON'
{"token":"anonymous-test-token"}
JSON

write_manifest() {
  local digest="$1" annotation="$2"
  jq -n \
    --arg digest "$digest" \
    --arg sha "$annotation" \
    --argjson with_sha "$([ -n "$annotation" ] && echo true || echo false)" \
    '{
      schemaVersion: 2,
      mediaType: "application/vnd.oci.image.manifest.v1+json",
      artifactType: "application/vnd.peekaboo.addon.zip",
      config: {
        mediaType: "application/vnd.oci.empty.v1+json",
        digest: "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
        size: 2
      },
      layers: [
        {mediaType: "application/zip", digest: $digest, size: 100},
        {mediaType: "application/vnd.peekaboo.addon.sha256", digest: $digest, size: 80}
      ],
      annotations: ({
        "org.opencontainers.image.title": "peekaboo-addon-0.2.0.zip",
        "org.opencontainers.image.version": "0.2.0",
        "org.opencontainers.image.revision": "0123456789abcdef0123456789abcdef01234567"
      } + (if $with_sha then {"org.peekaboo.addon.sha256": $sha} else {} end))
    }' > "$WORKROOT/manifest.json"
}

reset_fixture() {
  cp "$zip_file" "$WORKROOT/addon.zip"
  cp "$fixtures/token.json" "$WORKROOT/token.json"
  write_manifest "sha256:${sha}" "$sha"
  : > "$WORKROOT/urls.log"
}

pass_count=0
fail_count=0
ok() { pass_count=$((pass_count + 1)); echo "PASS: $1"; }
bad() { fail_count=$((fail_count + 1)); echo "FAIL: $1"; }

run_fetch() {
  env PATH="$stub:$PATH" STUB_DIR="$WORKROOT" "$ROOT/scripts/fetch-addon.sh" "$@"
}

reset_fixture
out="$WORKROOT/project"
if result="$(run_fetch --out "$out" 2>"$WORKROOT/err")"; then
  if [ "$(printf '%s' "$result" | jq -r '.version')" = "0.2.0" ] &&
    [ "$(printf '%s' "$result" | jq -r '.commit')" = "0123456789abcdef0123456789abcdef01234567" ] &&
    [ "$(printf '%s' "$result" | jq -r '.sha256')" = "$sha" ]; then
    ok "latest channel prints version, commit and sha256"
  else
    bad "latest channel JSON output: $result"
  fi
  if [ -f "$out/addons/peekaboo/core/build_info.gd" ] && [ -f "$out/addons/peekaboo/LICENSE" ]; then
    ok "latest channel unpacks addons/peekaboo"
  else
    bad "latest channel did not unpack addons/peekaboo"
  fi
  if grep -qF 'scope=repository:ammunoz/peekaboo-addon:pull' "$WORKROOT/urls.log" &&
    grep -qF 'https://ghcr.io/v2/ammunoz/peekaboo-addon/manifests/latest' "$WORKROOT/urls.log" &&
    grep -qF "https://ghcr.io/v2/ammunoz/peekaboo-addon/blobs/sha256:${sha}" "$WORKROOT/urls.log"; then
    ok "latest channel requests token, manifest and blob URLs"
  else
    bad "latest channel URLs: $(tr '\n' ' ' < "$WORKROOT/urls.log")"
  fi
else
  bad "latest channel failed: $(cat "$WORKROOT/err")"
fi

# Channel and repo/registry overrides.
for channel in edge 0.2 0.2.0; do
  reset_fixture
  out="$WORKROOT/out-$channel"
  if run_fetch --channel "$channel" --repo Example/Peekaboo-Addon \
    --registry http://registry.example/ --out "$out" >/dev/null 2>"$WORKROOT/err"; then
    if grep -qF "http://registry.example/token?service=registry.example&scope=repository:example/peekaboo-addon:pull" "$WORKROOT/urls.log" &&
      grep -qF "http://registry.example/v2/example/peekaboo-addon/manifests/${channel}" "$WORKROOT/urls.log" &&
      [ -f "$out/addons/peekaboo/README.md" ]; then
      ok "channel $channel uses tag and overrides repo/registry"
    else
      bad "channel $channel URLs: $(tr '\n' ' ' < "$WORKROOT/urls.log")"
    fi
  else
    bad "channel $channel failed: $(cat "$WORKROOT/err")"
  fi
done

# Missing annotation falls back to the digest check.
reset_fixture
write_manifest "sha256:${sha}" ""
if run_fetch --out "$WORKROOT/no-annotation" >/dev/null 2>"$WORKROOT/err"; then
  ok "verifies by digest when the sha256 annotation is absent"
else
  bad "no-annotation fallback failed: $(cat "$WORKROOT/err")"
fi

# Wrong annotation checksum fails before unpacking.
reset_fixture
zeros="$(printf '%064d' 0 | tr ' ' '0')"
write_manifest "sha256:${sha}" "$zeros"
if run_fetch --out "$WORKROOT/bad-annotation" >/dev/null 2>"$WORKROOT/err"; then
  bad "wrong annotation checksum was accepted"
else
  if [ ! -e "$WORKROOT/bad-annotation/addons/peekaboo" ]; then
    ok "wrong annotation checksum fails without unpacking"
  else
    bad "wrong annotation checksum still unpacked files"
  fi
fi

# Digest mismatch (tampered blob) fails.
reset_fixture
ones="$(printf '%064d' 0 | tr '0' 'f')"
write_manifest "sha256:${ones}" ""
if run_fetch --out "$WORKROOT/bad-digest" >/dev/null 2>"$WORKROOT/err"; then
  bad "tampered blob digest was accepted"
else
  ok "tampered blob fails the digest check"
fi

# Archives with unsafe member paths or symlinks fail before unpacking.
for kind in traversal symlink; do
  reset_fixture
  python3 - "$WORKROOT/addon.zip" "$kind" <<'PY'
import stat, sys, zipfile
path, kind = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(path, "w") as z:
    if kind == "traversal":
        z.writestr("../escape.txt", "x")
    else:
        zi = zipfile.ZipInfo("addons/peekaboo/link")
        zi.create_system = 3
        zi.external_attr = (stat.S_IFLNK | 0o777) << 16
        z.writestr(zi, "/etc/passwd")
    z.writestr("addons/peekaboo/README.md", "readme\n")
PY
  bad_sha="$(sha256sum "$WORKROOT/addon.zip" | awk '{print $1}')"
  write_manifest "sha256:${bad_sha}" "$bad_sha"
  out="$WORKROOT/unsafe-$kind"
  if run_fetch --out "$out" >/dev/null 2>"$WORKROOT/err"; then
    bad "unsafe archive ($kind) was accepted"
  elif [ -e "$out" ]; then
    bad "unsafe archive ($kind) still unpacked"
  elif grep -q "unsafe member paths\|links or special files" "$WORKROOT/err"; then
    ok "unsafe archive ($kind) is rejected before unpacking"
  else
    bad "unsafe archive ($kind) error: $(cat "$WORKROOT/err")"
  fi
done

# Invalid channels and missing --out are usage errors.
reset_fixture
if run_fetch --channel 0.2.0-rc1 --out "$WORKROOT/rc" >/dev/null 2>&1; then
  bad "pre-release channel was accepted"
else
  ok "pre-release channel is rejected"
fi
if run_fetch --channel main --out "$WORKROOT/main" >/dev/null 2>&1; then
  bad "branch channel was accepted"
else
  ok "branch channel is rejected"
fi
if run_fetch --channel latest >/dev/null 2>&1; then
  bad "missing --out was accepted"
else
  ok "missing --out is rejected"
fi

if [ "$fail_count" -ne 0 ]; then
  echo "$fail_count test(s) failed, $pass_count passed" >&2
  exit 1
fi
echo "$pass_count tests passed"
