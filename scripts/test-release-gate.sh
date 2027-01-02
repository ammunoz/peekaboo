#!/usr/bin/env bash
# Test the release channel gate, release tag check and release publishing flags
# with stubbed git and gh. Needs only bash and coreutils.
set -u

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORKROOT="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-release-gate.XXXXXX")"
trap 'rm -rf -- "$WORKROOT"' EXIT

real_git="$(command -v git)"
stub="$WORKROOT/bin"
mkdir -p "$stub"
cat > "$stub/git" <<EOF
#!/usr/bin/env bash
if [ "\${1:-}" = "ls-remote" ]; then
  if [ -n "\${STUB_GIT_FAIL:-}" ]; then
    exit 1
  fi
  cat "\${STUB_TAGS_FILE}"
  exit 0
fi
exec "$real_git" "\$@"
EOF
cat > "$stub/gh" <<'EOF'
#!/usr/bin/env bash
if [ -n "${GH_LOG:-}" ]; then
  printf '%s\n' "$*" >> "$GH_LOG"
fi
if [ "${1:-}" = "release" ] && [ "${2:-}" = "view" ]; then
  if [ "${STUB_GH_EXISTING:-0}" = "1" ]; then
    exit 0
  fi
  exit 1
fi
exit 0
EOF
cat > "$stub/docker" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
chmod +x "$stub/git" "$stub/gh" "$stub/docker"

pass_count=0
fail_count=0
ok() { pass_count=$((pass_count + 1)); echo "PASS: $1"; }
bad() { fail_count=$((fail_count + 1)); echo "FAIL: $1"; }

tags_file="$WORKROOT/tags"
cat > "$tags_file" <<'EOF'
1111111111111111111111111111111111111111	refs/tags/v1.0.0
2222222222222222222222222222222222222222	refs/tags/v2.0.0-rc1
3333333333333333333333333333333333333333	refs/tags/v2.0.0-rc1^{}
4444444444444444444444444444444444444444	refs/tags/v2.0.0
5555555555555555555555555555555555555555	refs/tags/v2.0.0^{}
6666666666666666666666666666666666666666	refs/tags/v9.0.0
7777777777777777777777777777777777777777	refs/tags/v10.0.0
8888888888888888888888888888888888888888	refs/tags/v10.0.0^{}
9999999999999999999999999999999999999999	refs/tags/not-a-version
EOF

gate() {
  local ref_type="$1" tag="$2" tags="$3" git_fail="$4" expected="$5" label="$6"
  local out rc=0
  : > "$WORKROOT/github-output"
  out="$(
    env GITHUB_REF_TYPE="$ref_type" GITHUB_REF_NAME="$tag" \
      GITHUB_OUTPUT="$WORKROOT/github-output" \
      PATH="$stub:$PATH" STUB_TAGS_FILE="$tags" STUB_GIT_FAIL="$git_fail" \
      "$ROOT/scripts/release-gate.sh" 2>/dev/null
  )" || rc=$?
  if [ "$rc" -eq 0 ] && [ "$out" = "is_latest=$expected" ] &&
    [ "$(cat "$WORKROOT/github-output")" = "is_latest=$expected" ]; then
    ok "release gate: $label"
  else
    bad "release gate: $label (rc=$rc, got '$out')"
  fi
}

gate tag v10.0.0 "$tags_file" "" true "highest full tag is latest"
gate tag v9.0.0 "$tags_file" "" false "older tag is not latest"
gate tag v2.0.0 "$tags_file" "" false "older line is not latest"
gate tag v2.0.0-rc1 "$tags_file" "" false "pre-release is never latest"
gate tag 2.0.0 "$tags_file" "" false "tag without v is rejected"
gate tag v2.0.0+build "$tags_file" "" false "build metadata tag is rejected"
gate branch main "$tags_file" "" false "branch run is not latest"
: > "$WORKROOT/empty-tags"
gate tag v10.0.0 "$WORKROOT/empty-tags" "" false "empty remote is not latest"
gate tag v10.0.0 "$tags_file" "1" false "remote failure fails closed"

cat > "$WORKROOT/rc-tags" <<'EOF'
1111111111111111111111111111111111111111	refs/tags/v1.9.0
2222222222222222222222222222222222222222	refs/tags/v2.0.0-rc1
EOF
gate tag v2.0.0 "$WORKROOT/rc-tags" "" true "base version ignores pre-release tags"
gate tag v2.0.0-rc1 "$WORKROOT/rc-tags" "" false "pre-release base alone is not latest"

version="$(sed -n 's/^version="\(.*\)"$/\1/p' "$ROOT/addons/peekaboo/plugin.cfg")"
if [ -z "$version" ]; then
  bad "could not read addon version"
else
  check_release() {
    local tag="$1" expected_rc="$2" label="$3" rc=0
    env PATH="$stub:$PATH" make -s --no-print-directory -C "$ROOT" \
      release-check TAG="$tag" >/dev/null 2>&1 || rc=$?
    if [ "$expected_rc" = "pass" ] && [ "$rc" -eq 0 ]; then
      ok "release-check: $label"
    elif [ "$expected_rc" = "fail" ] && [ "$rc" -ne 0 ]; then
      ok "release-check: $label"
    else
      bad "release-check: $label (rc=$rc)"
    fi
  }
  check_release "v$version" pass "full tag matches addon version"
  check_release "v$version-rc1" pass "pre-release tag matches base version"
  check_release "v$version-rc1.2" pass "pre-release suffix with dots passes"
  check_release "v$version-" fail "empty pre-release suffix fails"
  check_release "v$version+build" fail "build metadata suffix fails"
  check_release "$version" fail "tag without v fails"
  check_release "v99.99.99" fail "different base version fails"
  check_release "v99.99.99-rc1" fail "different base pre-release fails"
  rc=0
  env PATH="$stub:$PATH" make -s --no-print-directory -C "$ROOT" \
    release-check >/dev/null 2>&1 || rc=$?
  if [ "$rc" -ne 0 ]; then
    ok "release-check: missing TAG fails"
  else
    bad "release-check: missing TAG should fail"
  fi
fi

tags_without_v="$WORKROOT/tags-nov"
cat > "$tags_without_v" <<'EOF'
1111111111111111111111111111111111111111	refs/tags/99.0.0
2222222222222222222222222222222222222222	refs/tags/v10.0.0
EOF
gate tag v10.0.0 "$tags_without_v" "" true "tags without a leading v are ignored"

publish() {
  local tag="$1" latest="$2" existing="$3" expected="$4" label="$5"
  local log="$WORKROOT/gh-log" rc=0
  : > "$log"
  env PATH="$stub:$PATH" GH_LOG="$log" STUB_GH_EXISTING="$existing" \
    "$ROOT/scripts/publish-release.sh" "$tag" "$latest" 2>/dev/null || rc=$?
  local got
  got="$(cat "$log")"
  if [ "$rc" -eq 0 ] && printf '%s\n' "$got" | grep -qF -- "$expected"; then
    ok "publish release: $label"
  else
    bad "publish release: $label (rc=$rc, got '$got')"
  fi
}

publish v1.0.0-rc1 false 0 "release create v1.0.0-rc1" "pre-release is marked prerelease"
if env PATH="$stub:$PATH" GH_LOG="$WORKROOT/gh-log" STUB_GH_EXISTING=0 \
  "$ROOT/scripts/publish-release.sh" v1.0.0-rc1 false 2>/dev/null; then
  line="$(grep -F 'release create v1.0.0-rc1' "$WORKROOT/gh-log" | head -n 1)"
  if [[ "$line" == *"--prerelease"* && "$line" == *"--latest=false"* ]]; then
    ok "publish release: pre-release never latest"
  else
    bad "publish release: pre-release flags missing ($line)"
  fi
else
  bad "publish release: pre-release create failed"
fi
publish v1.0.0 false 0 "--latest=false" "create marks older release not latest"
publish v1.0.0 true 0 "--verify-tag --generate-notes --latest=true" "create notes flags"

: > "$WORKROOT/gh-log"
if env PATH="$stub:$PATH" GH_LOG="$WORKROOT/gh-log" STUB_GH_EXISTING=1 \
  "$ROOT/scripts/publish-release.sh" v1.0.0-rc1 false 2>/dev/null &&
  grep -qF "release upload v1.0.0-rc1" "$WORKROOT/gh-log" &&
  grep -qF "release edit v1.0.0-rc1 --prerelease=true --latest=false" "$WORKROOT/gh-log"; then
  ok "publish release: existing pre-release updates flags"
else
  bad "publish release: existing pre-release (got '$(cat "$WORKROOT/gh-log")')"
fi
if env PATH="$stub:$PATH" GH_LOG="$WORKROOT/gh-log" STUB_GH_EXISTING=1 \
  "$ROOT/scripts/publish-release.sh" v1.0.0 false 2>/dev/null &&
  grep -qF "release edit v1.0.0 --prerelease=false --latest=false" "$WORKROOT/gh-log"; then
  ok "publish release: existing older release clears latest"
else
  bad "publish release: existing older release"
fi
if env PATH="$stub:$PATH" GH_LOG="$WORKROOT/gh-log" STUB_GH_EXISTING=1 \
  "$ROOT/scripts/publish-release.sh" v1.0.0 true 2>/dev/null &&
  grep -qF "release edit v1.0.0 --prerelease=false --latest=true" "$WORKROOT/gh-log"; then
  ok "publish release: existing highest release sets latest"
else
  bad "publish release: existing highest release"
fi

# ---------------------------------------------------------------------------
# Host template release gate deploy verb (one-command stage --apply).
# ---------------------------------------------------------------------------
gate_bin="$WORKROOT/gate-bin"
mkdir -p "$gate_bin"
cat > "$gate_bin/sudo" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$SUDO_LOG"
if [ -n "${STUB_CAPTURE_STDIN:-}" ]; then
  cat > "$STUB_CAPTURE_STDIN"
fi
if [ -n "${STUB_SUDO_OUT:-}" ]; then
  printf '%s\n' "$STUB_SUDO_OUT"
fi
exit "${STUB_SUDO_RC:-0}"
EOF
chmod +x "$gate_bin/sudo"
SUDO_LOG="$WORKROOT/gate-sudo.log"

run_template_gate() {
  local cmd="$1"
  shift
  env -u SSH_ORIGINAL_COMMAND PATH="$gate_bin:$PATH" SUDO_LOG="$SUDO_LOG" \
    SSH_ORIGINAL_COMMAND="$cmd" "$@" bash "$ROOT/deploy/host-template/release-gate"
}

deploy_case() {
  local desc="$1" rc_expected="$2" out_expected="$3"
  local rc=0 out
  : > "$SUDO_LOG"
  out="$(STUB_SUDO_RC="$rc_expected" STUB_SUDO_OUT="$out_expected" \
    run_template_gate "deploy my-game prod-1" 2>/dev/null)" || rc=$?
  if [ "$rc" -eq "$rc_expected" ] && [ "$out" = "$out_expected" ] &&
    [ "$(cat "$SUDO_LOG")" = "-n /usr/local/bin/peekaboo-ctl release stage --game my-game --server prod-1 --apply" ]; then
    ok "release gate deploy: $desc"
  else
    bad "release gate deploy: $desc (rc=$rc out='$out' call='$(cat "$SUDO_LOG")')"
  fi
}

deploy_case applied 0 '{"schema":1,"result":"applied"}'
deploy_case waiting 4 '{"schema":1,"result":"waiting","reason":"game_running"}'
deploy_case failed 5 '{"schema":1,"result":"failed_rolled_back"}'
deploy_case rejected 7 '{"schema":1,"result":"rejected"}'

printf 'deploy-archive-bytes\n' > "$WORKROOT/deploy-archive"
rc=0
: > "$SUDO_LOG"
STUB_CAPTURE_STDIN="$WORKROOT/deploy-stdin.captured" \
  run_template_gate "deploy my-game prod-1" < "$WORKROOT/deploy-archive" > "$WORKROOT/deploy.out" 2>/dev/null || rc=$?
if [ "$rc" -eq 0 ] && cmp -s "$WORKROOT/deploy-archive" "$WORKROOT/deploy-stdin.captured"; then
  ok "release gate deploy forwards archive stdin unchanged"
else
  bad "release gate deploy did not forward stdin (rc=$rc)"
fi

for bad_cmd in "deploy my-game" "deploy my-game prod-1 extra" "deploy my-game prod-1 --apply" "deploy My-Game prod-1"; do
  rc=0
  : > "$SUDO_LOG"
  run_template_gate "$bad_cmd" >/dev/null 2>&1 || rc=$?
  if [ "$rc" -eq 2 ] && [ ! -s "$SUDO_LOG" ]; then
    ok "release gate deploy rejects: $bad_cmd"
  else
    bad "release gate deploy rejects: $bad_cmd (rc=$rc sudo=$(cat "$SUDO_LOG"))"
  fi
done

if grep -qxF 'deploy ALL=(root) NOPASSWD: /usr/local/bin/peekaboo-ctl release stage --game my-game --server prod-1 --apply' \
  "$ROOT/deploy/host-template/release-gate.sudoers"; then
  ok "release gate sudoers has the exact deploy command"
else
  bad "release gate sudoers is missing the exact deploy command"
fi

if [ "$fail_count" -ne 0 ]; then
  echo "$fail_count test(s) failed, $pass_count passed" >&2
  exit 1
fi
echo "$pass_count tests passed"
