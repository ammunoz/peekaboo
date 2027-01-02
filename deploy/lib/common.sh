#!/usr/bin/env bash
# Shared helpers for deploy/install.sh and deploy/install-docker-host.sh.
# Source this file after defining SCRIPT_DIR. Callers set DRY_RUN (0 or 1)
# and may set ROOT_DIR to install into a fake root for tests. Callers may
# define warn() to receive warnings; otherwise a plain stderr warning is used.

# The helper's runtime directory, shared by installers and peekaboo-ctl.
PEEKABOO_CTL_RUN_DIR="${PEEKABOO_CTL_RUN_DIR:-/run/peekaboo-ctl}"

peekaboo_target_path() {
  printf '%s%s' "${ROOT_DIR:-}" "$1"
}

peekaboo_can_chown() {
  [ -z "${ROOT_DIR:-}" ] && [ "$(id -u)" -eq 0 ]
}

peekaboo_write_text_file() {
  local dest="$1" mode="$2" owner="$3" group="$4" content="$5"
  local full tmp
  full="$(peekaboo_target_path "$dest")"
  if [ "${DRY_RUN:-0}" -eq 1 ]; then
    printf '[dry-run] write %s (mode %s, %s:%s)\n' "$dest" "$mode" "$owner" "$group"
    return 0
  fi
  mkdir -p -- "$(dirname -- "$full")"
  tmp="$(mktemp "${full}.XXXXXX")"
  printf '%s' "$content" >"$tmp"
  if peekaboo_can_chown; then
    chown "${owner}:${group}" "$tmp"
  fi
  chmod "$mode" "$tmp"
  mv -f -- "$tmp" "$full"
}

peekaboo_install_file() {
  local src="$1" dest="$2" mode="$3" owner="$4" group="$5"
  local full
  full="$(peekaboo_target_path "$dest")"
  printf '+ install -o %s -g %s -m %s %s %s\n' "$owner" "$group" "$mode" "$src" "$dest"
  if [ "${DRY_RUN:-0}" -eq 1 ]; then
    return 0
  fi
  mkdir -p -- "$(dirname -- "$full")"
  if peekaboo_can_chown; then
    install -o "$owner" -g "$group" -m "$mode" -- "$src" "$full"
  else
    install -m "$mode" -- "$src" "$full"
  fi
}

peekaboo_warn() {
  if declare -F warn >/dev/null 2>&1; then
    warn "$@"
  else
    printf 'WARNING: %s\n' "$*" >&2
  fi
}

# Print the directories an adapter config may write to: the directories of
# hold_file and native_lock entries, and writable_paths entries (including
# multi-line arrays). Reads adapters_dir/*.toml.
peekaboo_collect_adapter_paths() {
  local adapters_dir="$1"
  local f
  [ -d "$adapters_dir" ] || return 0
  for f in "$adapters_dir"/*.toml; do
    [ -e "$f" ] || continue
    awk '
      function dirname(p,   n, a, i, d) {
        n = split(p, a, "/")
        if (n <= 1) return "/"
        d = ""
        for (i = 1; i < n; i++) d = d (i > 1 ? "/" : "") a[i]
        if (d == "") d = "/"
        return d
      }
      function quoted(s) {
        while (match(s, /"[^"]+"/)) {
          print substr(s, RSTART + 1, RLENGTH - 2)
          s = substr(s, RSTART + RLENGTH)
        }
      }
      BEGIN { in_w = 0 }
      {
        line = $0
        sub(/\r$/, "", line)
        if (line ~ /^[[:space:]]*#/) next
        if (line ~ /^[[:space:]]*(hold_file|native_lock)[[:space:]]*=/) {
          v = line
          sub(/^[^=]*=[[:space:]]*"/, "", v)
          sub(/".*$/, "", v)
          if (v != "") print dirname(v)
          next
        }
        if (line ~ /^[[:space:]]*writable_paths[[:space:]]*=/) {
          rest = line
          sub(/^[^=]*=/, "", rest)
          quoted(rest)
          if (rest !~ /\]/) in_w = 1
          next
        }
        if (in_w) {
          quoted(line)
          if (line ~ /\]/) in_w = 0
        }
      }
    ' "$f"
  done
}

# Print the ReadWritePaths value for peekaboo-ctl@.service: base path first,
# then each absolute adapter path that does not contain whitespace, deduplicated.
# Existing paths are printed as-is; missing ones get the systemd "-" prefix.
# The optional third argument is a path prefix (ROOT_DIR) for testing.
peekaboo_readwrite_paths() {
  local adapters_dir="$1" base="${2:-$PEEKABOO_CTL_RUN_DIR}" prefix="${3:-}"
  local ctl_readwrite="$base" p rp
  if [ -d "${prefix}${adapters_dir}" ]; then
    while IFS= read -r p; do
      [ -n "$p" ] || continue
      case "$p" in
        /*) ;;
        *)
          peekaboo_warn "ignoring non-absolute adapter path: $p"
          continue
          ;;
      esac
      if [[ "$p" =~ [[:space:]] ]]; then
        peekaboo_warn "ignoring adapter path containing whitespace: $p"
        continue
      fi
      if [ -e "${prefix}${p}" ]; then
        rp="$p"
      else
        # "-" keeps systemd happy if the path does not exist yet.
        rp="-$p"
      fi
      case " ${ctl_readwrite} " in
        *" ${rp} "*) ;;
        *) ctl_readwrite="${ctl_readwrite} ${rp}" ;;
      esac
    done < <(peekaboo_collect_adapter_paths "${prefix}${adapters_dir}" | sort -u)
  fi
  printf '%s' "$ctl_readwrite"
}
