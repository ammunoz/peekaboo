#!/usr/bin/env bash
# Pre-push check: block pushes that contain names from a private list.
#
# The list comes from $PEEKABOO_PRIVATE_NAMES, then git config
# peekaboo.privateNames, then ${XDG_CONFIG_HOME:-$HOME/.config}/peekaboo/private-names.
# One name per line; blank lines and lines starting with # are ignored.
set -euo pipefail

if ((BASH_VERSINFO[0] < 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] < 4))); then
  echo "private-name check: error: bash 4.4 or newer is required" >&2
  exit 1
fi

die() {
  echo "private-name check: $*" >&2
  exit 1
}

tmpdir="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-push.XXXXXX")"
trap 'rm -rf -- "$tmpdir"' EXIT

remote="${1:-}"

list_path="${PEEKABOO_PRIVATE_NAMES:-}"
if [[ -z "$list_path" ]]; then
  cfg_rc=0
  cfg="$(git config --get peekaboo.privateNames)" || cfg_rc=$?
  if ((cfg_rc == 0)); then
    list_path="$cfg"
  elif ((cfg_rc != 1)); then
    die "failed to read git config peekaboo.privateNames"
  fi
fi
if [[ -z "$list_path" ]]; then
  list_path="${XDG_CONFIG_HOME:-${HOME:-}/.config}/peekaboo/private-names"
fi

require=""
require_rc=0
require="$(git config --bool --get peekaboo.requirePrivateNames)" || require_rc=$?
if ((require_rc != 0 && require_rc != 1)); then
  die "failed to read git config peekaboo.requirePrivateNames"
fi

if [[ ! -f "$list_path" || ! -r "$list_path" ]]; then
  if [[ "$require" == "true" ]]; then
    die "required private-name list is missing or unreadable: $list_path"
  fi
  echo "private-name check: list not found at $list_path; skipping (outside contributors can ignore this)" >&2
  exit 0
fi

names_file="$tmpdir/names"
: > "$names_file"
name_count=0
while IFS= read -r line || [[ -n "$line" ]]; do
  line="${line%$'\r'}"
  line="${line#"${line%%[![:space:]]*}"}"
  line="${line%"${line##*[![:space:]]}"}"
  [[ -z "$line" || "$line" == \#* ]] && continue
  printf '%s\n' "$line" >> "$names_file"
  name_count=$((name_count + 1))
done < "$list_path"

if ((name_count == 0)); then
  if [[ "$require" == "true" ]]; then
    die "required private-name list has no names: $list_path"
  fi
  echo "private-name check: no names configured in $list_path; skipping" >&2
  exit 0
fi

in_ci() {
  [[ -n "${CI:-}" || -n "${GITHUB_ACTIONS:-}" ]]
}

# Report a match in a file. $1 is the file to search, not raw text, so binary
# blobs are handled the same way as messages and diffs. grep -F -i folds ASCII
# letters only; non-ASCII case variants are matched literally.
fail_match() {
  local file="$1" category="$2" object="$3" detail="${4:-}"
  if in_ci; then
    echo "private-name check: blocked (a private name matched in $category; details suppressed in CI)" >&2
  else
    local matched="" canonical=""
    LC_ALL=C grep -a -i -F -o -m 1 -f "$names_file" -- "$file" > "$tmpdir/match" || true
    IFS= read -r matched < "$tmpdir/match" || true
    if [[ -n "$matched" ]]; then
      canonical="$(LC_ALL=C grep -i -F -x -m 1 -e "$matched" "$names_file" || true)"
    fi
    if [[ -z "$canonical" ]]; then
      canonical="$matched"
    fi
    echo "private-name check: blocked: private name '$canonical' matched in $category ($object)" >&2
    if [[ -n "$detail" ]]; then
      printf '  %s\n' "$detail" >&2
    fi
  fi
  exit 1
}

check_file() {
  local file="$1" category="$2" object="$3" detail="${4:-}"
  local rc=0
  LC_ALL=C grep -a -i -F -q -f "$names_file" -- "$file" || rc=$?
  if ((rc != 0 && rc != 1)); then
    die "error while scanning $category ($object)"
  fi
  if ((rc == 0)); then
    fail_match "$file" "$category" "$object" "$detail"
  fi
}

check_text() {
  local text="$1" category="$2" object="$3" detail="${4:-}"
  printf '%s\n' "$text" > "$tmpdir/text"
  check_file "$tmpdir/text" "$category" "$object" "$detail"
}

# Scan one tree recursively: every entry name, and the content of every blob.
# Gitlinks (submodules) are skipped for content because the commit they point
# at lives in another repository.
scan_tree() {
  local tree="$1" entry record p otype obj entries
  entries="$(mktemp "$tmpdir/tree.XXXXXX")"
  git ls-tree -z "$tree" > "$entries"
  while IFS= read -r -d '' entry; do
    record="${entry%%$'\t'*}"
    p="${entry#*$'\t'}"
    read -r _mode otype obj <<< "$record"
    check_text "$p" "tree entry name" "$tree" "path: $p"
    case "$otype" in
      blob)
        git cat-file blob "$obj" > "$tmpdir/tree-blob"
        check_file "$tmpdir/tree-blob" "blob content" "$tree:$p" "path: $p"
        ;;
      tree)
        scan_tree "$obj"
        ;;
      commit)
        ;;
      *)
        die "unexpected tree entry type $otype in $tree"
        ;;
    esac
  done < "$entries"
}

# Peel tag objects one at a time, scanning each annotated tag; leave the final
# target in PEELED_OID and its type in PEELED_TYPE.
scan_tag_chain() {
  local oid="$1" target line
  while true; do
    PEELED_TYPE="$(git cat-file -t "$oid")"
    if [[ "$PEELED_TYPE" != "tag" ]]; then
      break
    fi
    git cat-file tag "$oid" > "$tmpdir/tag"
    check_file "$tmpdir/tag" "annotated tag message" "$oid" ""
    target=""
    while IFS= read -r line; do
      if [[ "$line" == "object "* ]]; then
        target="${line#object }"
        break
      fi
      if [[ -z "$line" ]]; then
        break
      fi
    done < "$tmpdir/tag"
    if [[ -z "$target" ]]; then
      die "malformed tag object $oid"
    fi
    oid="$target"
  done
  PEELED_OID="$oid"
}

scan_commit() {
  local commit="$1" p entry added deleted path
  local status tree_entry record otype obj

  git show -s --format='%an%n%ae%n%cn%n%ce%n%B' "$commit" > "$tmpdir/meta"
  check_file "$tmpdir/meta" "commit message/author" "$commit" ""

  git diff-tree --root -m --no-commit-id -r --name-status -z --no-renames "$commit" > "$tmpdir/statuses"
  while IFS= read -r -d '' status && IFS= read -r -d '' p; do
    case "$status" in
      D*) ;;
      *) check_text "$p" "file name" "$commit" "path: $p" ;;
    esac
  done < "$tmpdir/statuses"

  git diff-tree --root -m --no-commit-id -r --numstat -z --no-renames "$commit" > "$tmpdir/numstat"
  while IFS= read -r -d '' entry; do
    added="${entry%%$'\t'*}"
    local rest="${entry#*$'\t'}"
    deleted="${rest%%$'\t'*}"
    path="${rest#*$'\t'}"
    if [[ "$added" == "-" && "$deleted" == "-" ]]; then
      git ls-tree -z --full-tree "$commit" -- ":(literal)$path" > "$tmpdir/numstat-tree"
      tree_entry=""
      IFS= read -r -d '' tree_entry < "$tmpdir/numstat-tree" || true
      if [[ -z "$tree_entry" ]]; then
        continue
      fi
      record="${tree_entry%%$'\t'*}"
      read -r _mode otype obj <<< "$record"
      case "$otype" in
        blob)
          git cat-file blob "$obj" > "$tmpdir/blob"
          check_file "$tmpdir/blob" "binary file content" "$commit:$path" "binary file: $path"
          ;;
        commit)
          # A gitlink (submodule) has no blob content in this repository.
          ;;
        *)
          die "unexpected object type $otype for $commit:$path"
          ;;
      esac
    fi
  done < "$tmpdir/numstat"

  git diff-tree --root -m --no-commit-id -r -p -U0 --no-color --no-ext-diff --no-textconv --no-renames "$commit" > "$tmpdir/patch"
  : > "$tmpdir/added"
  local in_hunk=0 line
  while IFS= read -r line || [[ -n "$line" ]]; do
    case "$line" in
      'diff --git '*) in_hunk=0 ;;
      '@@'*) in_hunk=1 ;;
      '+'*)
        if ((in_hunk)); then
          printf '%s\n' "${line:1}" >> "$tmpdir/added"
        fi
        ;;
    esac
  done < "$tmpdir/patch"
  check_file "$tmpdir/added" "added line" "$commit" "commit: $commit"
}

declare -A seen_commits=()

while read -r local_ref local_oid remote_ref remote_oid; do
  [[ -n "${local_ref:-}" ]] || continue
  local_oid="${local_oid:-}"
  remote_oid="${remote_oid:-}"

  # Deleting a ref removes content; it does not publish a new name.
  if [[ "$local_oid" =~ ^0+$ ]]; then
    continue
  fi

  local_name="${local_ref#refs/heads/}"
  local_name="${local_name#refs/tags/}"
  remote_name="${remote_ref#refs/heads/}"
  remote_name="${remote_name#refs/tags/}"

  check_text "$local_name" "branch/tag name" "$local_name" ""
  if [[ -n "${remote_name:-}" && "$remote_name" != "$local_name" ]]; then
    check_text "$remote_name" "branch/tag name" "$remote_name" ""
  fi

  scan_tag_chain "$local_oid"

  case "$PEELED_TYPE" in
    commit)
      local_commit="$PEELED_OID"
      ;;
    blob)
      git cat-file blob "$PEELED_OID" > "$tmpdir/object-blob"
      check_file "$tmpdir/object-blob" "blob content" "$local_oid" "ref: $local_ref"
      continue
      ;;
    tree)
      scan_tree "$PEELED_OID"
      continue
      ;;
    *)
      die "unexpected object type $PEELED_TYPE for $local_oid"
      ;;
  esac

  if [[ "$remote_oid" =~ ^0+$ ]]; then
    # A new ref scans commits not already on the remote. Stale
    # remote-tracking refs can exclude commits from this scan; fetch first to
    # make the check cover them.
    if [[ -n "$remote" ]]; then
      git rev-list "$local_commit" --not "--remotes=$remote" > "$tmpdir/commits"
    else
      git rev-list "$local_commit" --not --remotes > "$tmpdir/commits"
    fi
  else
    remote_commit=""
    if git cat-file -e "$remote_oid^{commit}" 2>/dev/null; then
      remote_commit="$(git rev-parse --verify "$remote_oid^{commit}")"
    fi
    if [[ -n "$remote_commit" ]]; then
      git rev-list "$remote_commit..$local_commit" > "$tmpdir/commits"
    else
      git rev-list "$local_commit" > "$tmpdir/commits"
    fi
  fi

  while IFS= read -r commit; do
    [[ -n "$commit" ]] || continue
    if [[ -n "${seen_commits[$commit]:-}" ]]; then
      continue
    fi
    seen_commits[$commit]=1
    scan_commit "$commit"
  done < "$tmpdir/commits"
done
