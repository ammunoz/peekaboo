#!/usr/bin/env bash
# Test the Git hooks and private-name check in throwaway repositories.
set -u

# A hook may run this script with GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE and
# other GIT_* variables pointing at the real repository. Drop every inherited
# GIT_* variable before creating or touching any throwaway repository.
while IFS= read -r var; do
  case "$var" in
    GIT_*) unset "$var" ;;
  esac
done < <(compgen -e)

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORKROOT="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-hooks.XXXXXX")"
trap 'rm -rf -- "$WORKROOT"' EXIT

export GIT_CONFIG_GLOBAL=/dev/null
export GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME="Test Person"
export GIT_AUTHOR_EMAIL="test@example.test"
export GIT_COMMITTER_NAME="Test Person"
export GIT_COMMITTER_EMAIL="test@example.test"

pass_count=0
fail_count=0
ok() { pass_count=$((pass_count + 1)); echo "PASS: $1"; }
bad() { fail_count=$((fail_count + 1)); echo "FAIL: $1"; }

new_repo() {
  REPO="$WORKROOT/repo-$1"
  REMOTE="$WORKROOT/remote-$1.git"
  HOOKS="$WORKROOT/hooks-$1"
  XDG="$WORKROOT/xdg-$1"
  mkdir -p "$REPO" "$HOOKS" "$XDG/peekaboo"
  ln -s "$ROOT/.githooks/pre-push" "$HOOKS/pre-push"
  cat > "$XDG/peekaboo/private-names" <<'NAMES'
# made-up forbidden names
ZephyrQuartz
  bluefalcon77  
Acme.Corp
NAMES
  git init -q --bare "$REMOTE"
  git -C "$REPO" init -q -b main
  git -C "$REPO" config user.name "Test Person"
  git -C "$REPO" config user.email "test@example.test"
  git -C "$REPO" config core.hooksPath "$HOOKS"
  printf 'hello\n' > "$REPO/README.md"
  git -C "$REPO" add README.md
  git -C "$REPO" commit -q -m "initial"
  git -C "$REPO" remote add origin "$REMOTE"
  if ! env -u CI -u GITHUB_ACTIONS -u PEEKABOO_PRIVATE_NAMES XDG_CONFIG_HOME="$XDG" \
      git -C "$REPO" push -q -u origin main >"$WORKROOT/out" 2>&1; then
    bad "setup push failed for $REPO"
    cat "$WORKROOT/out"
  fi
}

# Run push with the default private list through XDG_CONFIG_HOME.
run_push() {
  if [[ -n "${PEEKABOO_PRIVATE_NAMES_OVERRIDE:-}" ]]; then
    env -u CI -u GITHUB_ACTIONS XDG_CONFIG_HOME="$XDG" \
      PEEKABOO_PRIVATE_NAMES="$PEEKABOO_PRIVATE_NAMES_OVERRIDE" \
      git -C "$REPO" push "$@" >"$WORKROOT/out" 2>&1
  else
    env -u CI -u GITHUB_ACTIONS -u PEEKABOO_PRIVATE_NAMES XDG_CONFIG_HOME="$XDG" \
      git -C "$REPO" push "$@" >"$WORKROOT/out" 2>&1
  fi
}

expect_pass() {
  local desc="$1"
  shift
  if run_push "$@"; then ok "$desc"; else bad "$desc"; sed 's/^/    /' "$WORKROOT/out"; fi
}

expect_block() {
  local desc="$1"
  shift
  if run_push "$@"; then bad "$desc (unexpected pass)"; else ok "$desc"; fi
}

# 1. Missing list warns and continues.
new_repo missing
rm -f "$XDG/peekaboo/private-names"
printf 'more\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "more"
if XDG_CONFIG_HOME="$XDG" env -u CI -u GITHUB_ACTIONS -u PEEKABOO_PRIVATE_NAMES \
    git -C "$REPO" push -q >"$WORKROOT/out" 2>&1; then
  if grep -q "skipping" "$WORKROOT/out"; then ok "missing list warns and continues"; else bad "missing list warning missing"; cat "$WORKROOT/out"; fi
else
  bad "missing list should allow push"
  cat "$WORKROOT/out"
fi

# 2. requirePrivateNames blocks a missing list.
git -C "$REPO" config peekaboo.requirePrivateNames true
printf 'again\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "again"
if XDG_CONFIG_HOME="$XDG" env -u CI -u GITHUB_ACTIONS -u PEEKABOO_PRIVATE_NAMES \
    git -C "$REPO" push -q >"$WORKROOT/out" 2>&1; then
  bad "requirePrivateNames blocks missing list"
  cat "$WORKROOT/out"
else
  ok "requirePrivateNames blocks missing list"
fi
git -C "$REPO" config --unset peekaboo.requirePrivateNames

# 3. git config override path.
new_repo cfgpath
printf 'override-name-42\n' > "$WORKROOT/custom-names"
git -C "$REPO" config peekaboo.privateNames "$WORKROOT/custom-names"
printf 'has OVERRIDE-NAME-42 here\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "cfg path"
if env -u CI -u GITHUB_ACTIONS -u XDG_CONFIG_HOME -u PEEKABOO_PRIVATE_NAMES \
    git -C "$REPO" push -q >"$WORKROOT/out" 2>&1; then
  bad "git config privateNames path"
else
  ok "git config privateNames path"
fi

# 4. Environment override path.
printf 'env-only-name-99\n' > "$WORKROOT/env-names"
git -C "$REPO" config peekaboo.privateNames "$WORKROOT/custom-names"
printf 'contains env-only-name-99\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "env path"
if env -u CI -u GITHUB_ACTIONS -u XDG_CONFIG_HOME PEEKABOO_PRIVATE_NAMES="$WORKROOT/env-names" \
    git -C "$REPO" push -q >"$WORKROOT/out" 2>&1; then
  bad "env privateNames override"
else
  ok "env privateNames override"
fi

# 5. Added line, case-insensitive; local output names the matched entry.
new_repo added
printf 'x zEpHyRqUaRtZ y\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "safe message"
expect_block "added line blocks (case-insensitive)"
if grep -q "ZephyrQuartz" "$WORKROOT/out"; then ok "local failure prints matched name"; else bad "local failure did not print matched name"; fi

# 6. Commit message.
new_repo msg
printf 'clean\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "mentions BLUEFALCON77 here"
expect_block "commit message blocks"

# 7. Author and committer names and emails.
new_repo author
printf 'clean\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q --author="ZephyrQuartz <safe@example.test>" -m "safe"
expect_block "author name blocks"
new_repo email
printf 'clean\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q --author="Safe <bluefalcon77@example.test>" -m "safe"
expect_block "author email blocks"

# 8. File name.
new_repo fname
mkdir -p "$REPO/src"
printf 'clean\n' > "$REPO/src/acme.corp.txt"
git -C "$REPO" add src && git -C "$REPO" commit -q -m "safe"
expect_block "file name blocks (case-insensitive)"

# 9. Dot in a forbidden name is literal.
new_repo literal
printf 'AcmeXCorp is not a match\n' > "$REPO/note.txt"
git -C "$REPO" add note.txt && git -C "$REPO" commit -q -m "safe"
expect_pass "dot in forbidden name is literal"

# 10. Annotated tag message and branch/tag names.
new_repo tagmsg
git -C "$REPO" tag -a v1 -m "tag mentions BlueFalcon77"
expect_block "annotated tag message blocks" origin v1
new_repo tagname
git -C "$REPO" tag -a zephyrquartz-release -m "safe"
expect_block "tag name blocks" origin zephyrquartz-release
new_repo branchname
git -C "$REPO" branch feature/BlueFalcon77-x
expect_block "branch name blocks" origin feature/BlueFalcon77-x

# 10b. Tag chains are peeled and every tag object is scanned.
new_repo tagchain
git -C "$REPO" tag -a inner-tag -m "inner mentions ZephyrQuartz"
git -C "$REPO" -c advice.nestedTag=false tag -a outer-tag -m "outer safe" inner-tag
expect_block "annotated tag chain scans every tag message" origin outer-tag

# 10c. Tags and refs pointing at blobs and trees scan their targets.
new_repo tagblob
blob="$(printf 'content ZephyrQuartz\n' | git -C "$REPO" hash-object -w --stdin)"
git -C "$REPO" tag -a blobtag -m "safe message" "$blob"
expect_block "annotated tag pointing at a blob scans the blob" origin blobtag

new_repo blobref
blob="$(printf 'content BlueFalcon77\n' | git -C "$REPO" hash-object -w --stdin)"
git -C "$REPO" tag blobref "$blob"
expect_block "ref pointing at a blob scans the blob" origin blobref

new_repo tagtree
blob="$(printf 'tree content ZephyrQuartz\n' | git -C "$REPO" hash-object -w --stdin)"
tree="$(printf '100644 blob %s\tnote.txt\n' "$blob" | git -C "$REPO" mktree)"
git -C "$REPO" tag -a treetag -m "safe message" "$tree"
expect_block "annotated tag pointing at a tree scans blob content" origin treetag

new_repo treename
blob="$(printf 'clean\n' | git -C "$REPO" hash-object -w --stdin)"
tree="$(printf '100644 blob %s\tZephyrQuartz.txt\n' "$blob" | git -C "$REPO" mktree)"
git -C "$REPO" tag treeentry "$tree"
expect_block "tree entry name blocks" origin treeentry

new_repo treenested
blob="$(printf 'deep BlueFalcon77\n' | git -C "$REPO" hash-object -w --stdin)"
sub="$(printf '100644 blob %s\tdeep.txt\n' "$blob" | git -C "$REPO" mktree)"
tree="$(printf '040000 tree %s\tsub\n' "$sub" | git -C "$REPO" mktree)"
git -C "$REPO" tag nestedtree "$tree"
expect_block "nested tree blob content blocks" origin nestedtree

# 11. A new branch scans its commits, not all history.
new_repo newbranch
git -C "$REPO" checkout -q -b feature/safe
printf 'new branch has zephyrquartz\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "safe"
expect_block "new branch scans its commits" -u origin feature/safe

new_repo newbranchrange
printf 'x ZephyrQuartz y\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "old private commit"
env -u CI -u GITHUB_ACTIONS -u PEEKABOO_PRIVATE_NAMES XDG_CONFIG_HOME="$XDG" \
  git -C "$REPO" push -q --no-verify origin main
git -C "$REPO" checkout -q -b feature/clean
printf 'clean change\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "clean"
expect_pass "new branch scans only commits not on the remote" -u origin feature/clean

# 12. Deleting a ref is allowed.
new_repo deletion
git -C "$REPO" checkout -q -b temp-clean
printf 'clean\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "safe"
env -u CI -u GITHUB_ACTIONS -u PEEKABOO_PRIVATE_NAMES XDG_CONFIG_HOME="$XDG" \
  git -C "$REPO" push -q -u origin temp-clean
expect_pass "deleting a remote branch is allowed" origin --delete temp-clean

# 13. Deleting a file is allowed.
new_repo filedelete
git -C "$REPO" rm -q README.md
git -C "$REPO" commit -q -m "remove readme"
expect_pass "file deletion is allowed"

# 14. Binary file content.
new_repo binary
printf '\000ZephyrQuartz\000' > "$REPO/data.bin"
git -C "$REPO" add data.bin && git -C "$REPO" commit -q -m "safe"
expect_block "binary file content blocks"
new_repo binarysafe
printf '\000hello\000' > "$REPO/data.bin"
git -C "$REPO" add data.bin && git -C "$REPO" commit -q -m "safe"
expect_pass "clean binary file passes"

# 14b. Submodule (gitlink) changes do not abort the scan, and their path names
# are checked even when the referenced commit object is not in this repository.
new_repo submodule
sb1="$(git -C "$REPO" rev-parse HEAD)"
git -C "$REPO" update-index --add --cacheinfo "160000,$sb1,vendor/sub"
git -C "$REPO" commit -q -m "add submodule"
sb2="$(git -C "$REPO" commit-tree "$(git -C "$REPO" rev-parse 'HEAD^{tree}')" -m "submodule commit")"
git -C "$REPO" update-index --cacheinfo "160000,$sb2,vendor/sub"
git -C "$REPO" commit -q -m "bump submodule"
expect_pass "submodule bump passes"

new_repo submodulemissing
git -C "$REPO" update-index --add --cacheinfo "160000,1111111111111111111111111111111111111111,vendor/sub"
git -C "$REPO" commit -q -m "add missing submodule"
expect_pass "submodule with absent commit object passes"

new_repo submodulepath
git -C "$REPO" update-index --add --cacheinfo "160000,1111111111111111111111111111111111111111,vendor/ZephyrQuartz-sub"
git -C "$REPO" commit -q -m "add named submodule"
expect_block "submodule path name blocks"
if grep -q "ZephyrQuartz" "$WORKROOT/out"; then ok "submodule path failure names the match"; else bad "submodule path failure did not name the match"; fi

# 15. CI output does not print the matched name.
new_repo ciredact
printf 'x ZephyrQuartz y\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "safe"
if env CI=true XDG_CONFIG_HOME="$XDG" env -u GITHUB_ACTIONS -u PEEKABOO_PRIVATE_NAMES \
    git -C "$REPO" push origin main >"$WORKROOT/out" 2>&1; then
  bad "CI run should block"
  cat "$WORKROOT/out"
else
  if grep -qi "zephyrquartz" "$WORKROOT/out"; then bad "CI output leaks matched name"; cat "$WORKROOT/out"; else ok "CI output does not print matched name"; fi
fi

# 16. A clean push passes.
new_repo clean
printf 'just normal text\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "normal change"
expect_pass "clean push passes"

# 17. Deleting a private-named branch or file is allowed.
new_repo deletelocal
git -C "$REPO" checkout -q -b feature/ZephyrQuartz-old
printf 'clean\n' >> "$REPO/README.md"
git -C "$REPO" add README.md && git -C "$REPO" commit -q -m "safe"
env -u CI -u GITHUB_ACTIONS -u PEEKABOO_PRIVATE_NAMES XDG_CONFIG_HOME="$XDG" \
  git -C "$REPO" push -q --no-verify -u origin feature/ZephyrQuartz-old
git -C "$REPO" checkout -q main
expect_pass "deleting a private-named remote branch is allowed" origin --delete feature/ZephyrQuartz-old

new_repo deletefile
git -C "$REPO" rm -q README.md
git -C "$REPO" commit -q -m "safe"
printf 'x\n' > "$REPO/ZephyrQuartz.txt"
git -C "$REPO" add ZephyrQuartz.txt
git -C "$REPO" commit -q -m "safe"
env -u CI -u GITHUB_ACTIONS -u PEEKABOO_PRIVATE_NAMES XDG_CONFIG_HOME="$XDG" \
  git -C "$REPO" push -q --no-verify origin main
git -C "$REPO" rm -q ZephyrQuartz.txt
git -C "$REPO" commit -q -m "remove private-named file"
expect_pass "deleting a private-named file is allowed"

# 18. A Git error fails closed.
new_repo failclosed
fake_oid="1111111111111111111111111111111111111111"
zero_oid="0000000000000000000000000000000000000000"
if (cd "$REPO" && printf 'refs/heads/main %s refs/heads/main %s\n' "$fake_oid" "$zero_oid" \
    | env -u CI -u GITHUB_ACTIONS -u PEEKABOO_PRIVATE_NAMES XDG_CONFIG_HOME="$XDG" \
        "$ROOT/scripts/private-names.sh" origin) >"$WORKROOT/out" 2>&1; then
  bad "git error fails closed"
else
  ok "git error fails closed"
fi

# 19. pre-commit runs make check from the repository root without inherited
# GIT_* variables, warns about unstaged changes, and blocks on make failure.
new_precommit_repo() {
  PC_REPO="$WORKROOT/precommit-$1"
  PC_HOOKS="$WORKROOT/precommit-hooks-$1"
  PC_BIN="$WORKROOT/precommit-bin-$1"
  PC_LOG="$WORKROOT/precommit-log-$1"
  mkdir -p "$PC_REPO" "$PC_HOOKS" "$PC_BIN"
  : > "$PC_LOG"
  ln -s "$ROOT/.githooks/pre-commit" "$PC_HOOKS/pre-commit"
  cat > "$PC_BIN/make" <<'STUB'
#!/usr/bin/env bash
{
  printf 'pwd=%s\n' "$PWD"
  printf 'git_dir=%s\n' "${GIT_DIR-}"
  printf 'git_index_file=%s\n' "${GIT_INDEX_FILE-}"
  printf 'top=%s\n' "$(git rev-parse --show-toplevel 2>/dev/null || true)"
  printf 'args=%s\n' "$*"
} >> "$MAKE_LOG"
exit "${FAKE_MAKE_EXIT:-0}"
STUB
  chmod +x "$PC_BIN/make"
  git -C "$PC_REPO" init -q -b main
  git -C "$PC_REPO" config user.name "Test Person"
  git -C "$PC_REPO" config user.email "test@example.test"
  git -C "$PC_REPO" config core.hooksPath "$PC_HOOKS"
}

new_precommit_repo sanitize
printf 'one\n' > "$PC_REPO/a.txt"
git -C "$PC_REPO" add a.txt
printf 'two\n' > "$PC_REPO/a.txt"
if env PATH="$PC_BIN:$PATH" MAKE_LOG="$PC_LOG" \
    git -C "$PC_REPO" commit -q -m "with unstaged change" >"$WORKROOT/out" 2>&1; then
  if grep -q "unstaged changes" "$WORKROOT/out"; then ok "pre-commit warns about unstaged changes"; else bad "pre-commit did not warn about unstaged changes"; fi
else
  bad "pre-commit blocked a passing make check"
  cat "$WORKROOT/out"
fi
if [[ -s "$PC_LOG" ]] \
    && grep -qx "pwd=$PC_REPO" "$PC_LOG" \
    && grep -qx "top=$PC_REPO" "$PC_LOG" \
    && grep -qx "args=check" "$PC_LOG"; then
  ok "pre-commit runs make check from the repository root"
else
  bad "pre-commit did not run make check from the repository root"
  cat "$PC_LOG"
fi

: > "$PC_LOG"
printf 'three\n' > "$PC_REPO/a.txt"
git -C "$PC_REPO" add a.txt
if env GIT_DIR="$PC_REPO/.git" GIT_WORK_TREE="$PC_REPO" \
    GIT_INDEX_FILE="$PC_REPO/.git/index" \
    PATH="$PC_BIN:$PATH" MAKE_LOG="$PC_LOG" \
    git -C "$PC_REPO" commit -q -m "clean" >"$WORKROOT/out" 2>&1; then
  if grep -qx "git_dir=" "$PC_LOG" && grep -qx "git_index_file=" "$PC_LOG" \
      && grep -qx "top=$PC_REPO" "$PC_LOG"; then
    ok "pre-commit drops inherited GIT_* variables"
  else
    bad "pre-commit leaked inherited GIT_* variables"
    cat "$PC_LOG"
  fi
  if grep -q "unstaged changes" "$WORKROOT/out"; then bad "clean pre-commit warned about unstaged changes"; else ok "clean pre-commit has no unstaged warning"; fi
else
  bad "pre-commit failed under inherited GIT_* variables"
  cat "$WORKROOT/out"
fi

printf 'four\n' > "$PC_REPO/a.txt"
git -C "$PC_REPO" add a.txt
if env PATH="$PC_BIN:$PATH" MAKE_LOG="$PC_LOG" FAKE_MAKE_EXIT=1 \
    git -C "$PC_REPO" commit -q -m "should fail" >"$WORKROOT/out" 2>&1; then
  bad "pre-commit allows commit when make check fails"
else
  ok "pre-commit blocks commit when make check fails"
fi

# 20. The throwaway-repo tests ignore GIT_* variables inherited from a hook.
if [[ -z "${PEEKABOO_TEST_HOOKS_NO_NEST:-}" ]]; then
  sentinel="$WORKROOT/sentinel"
  mkdir -p "$sentinel"
  git -C "$sentinel" init -q -b main
  git -C "$sentinel" config user.name "Test Person"
  git -C "$sentinel" config user.email "test@example.test"
  printf 'keep\n' > "$sentinel/keep.txt"
  git -C "$sentinel" add keep.txt
  git -C "$sentinel" commit -q -m "sentinel"
  head_before="$(git -C "$sentinel" rev-parse HEAD)"
  status_before="$(git -C "$sentinel" status --porcelain=v1 --untracked-files=all)"
  if (cd "$sentinel" && env GIT_DIR="$sentinel/.git" GIT_WORK_TREE="$sentinel" \
      GIT_INDEX_FILE="$sentinel/.git/index" PEEKABOO_TEST_HOOKS_NO_NEST=1 \
      bash "$ROOT/scripts/test-hooks.sh") >"$WORKROOT/nested.out" 2>&1 \
      && [[ "$(git -C "$sentinel" rev-parse HEAD)" == "$head_before" ]] \
      && [[ "$(git -C "$sentinel" status --porcelain=v1 --untracked-files=all)" == "$status_before" ]] \
      && [[ ! -e "$sentinel/.git/index.lock" ]]; then
    ok "throwaway tests ignore inherited GIT_* variables"
  else
    bad "throwaway tests ignore inherited GIT_* variables"
    tail -20 "$WORKROOT/nested.out"
  fi
fi

echo "results: $pass_count passed, $fail_count failed"
[[ "$fail_count" -eq 0 ]]
