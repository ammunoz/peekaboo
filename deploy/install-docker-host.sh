#!/usr/bin/env bash
# Peekaboo Docker-host tools installer. Installs peekaboo-ctl, the root helper
# socket and service, game release units, tmpfiles entries, the shared Docker
# network, the off-site backup hook and (by default) the Docker image updater,
# without the native Peekaboo service. Safe to re-run; never overwrites
# /etc/peekaboo-update.conf or /etc/peekaboo-backup-hook.conf.
# Supports --from-release VERSION and an unattended --uninstall mode.
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "$(readlink -f -- "${BASH_SOURCE[0]}")")" && pwd -P)"
readonly SCRIPT_DIR
# shellcheck source=deploy/lib/common.sh
. "${SCRIPT_DIR}/lib/common.sh"

readonly CTL_BIN="/usr/local/bin/peekaboo-ctl"
readonly UPDATE_BIN="/usr/local/sbin/peekaboo-update"
readonly UNIT_DIR="/etc/systemd/system"
readonly ETC_DIR="/etc/peekaboo"
readonly ADAPTERS_DIR="/etc/peekaboo/adapters.d"
readonly RELEASES_DIR="/etc/peekaboo/releases.d"
readonly RELEASE_STATE="/var/lib/peekaboo-releases"
readonly TMPFILES_DEST="/usr/lib/tmpfiles.d/peekaboo-docker-host.conf"
readonly GAME_TMPFILES="/etc/tmpfiles.d/peekaboo-games.conf"
readonly RUN_DIR="/run/peekaboo-ctl"
readonly UPDATE_CONF="/etc/peekaboo-update.conf"
readonly UPDATE_STATE="/var/lib/peekaboo-update"
readonly BACKUP_HOOK_BIN="/usr/local/sbin/peekaboo-backup-hook"
readonly BACKUP_HOOK_CONF="/etc/peekaboo-backup-hook.conf"
readonly BACKUP_HOOK_STATE="/var/lib/peekaboo-backup-hook"
readonly LIB_DIR="/usr/local/lib/peekaboo"
readonly COMPOSE_DEST="${LIB_DIR}/docker-compose.shared-network.yml"
readonly COMPOSE_HELPER_DEST="${LIB_DIR}/docker-compose.helper.yml"
readonly CTL_SOCKET_DROPIN="${UNIT_DIR}/peekaboo-ctl.socket.d/10-docker-host.conf"
readonly CTL_SERVICE_DROPIN="${UNIT_DIR}/peekaboo-ctl@.service.d/10-docker-host.conf"
readonly CTL_RW_DROPIN_DIR="${UNIT_DIR}/peekaboo-ctl@.service.d"
readonly CTL_RW_DROPIN="${CTL_RW_DROPIN_DIR}/10-readwrite-paths.conf"
readonly SBIN_DIR="/usr/local/sbin"

HELPER_USER="${PEEKABOO_HELPER_USER:-10001}"
GAME_USER="${PEEKABOO_GAME_USER:-10002}"
GAME_USER_EXPLICIT=0
if [ -n "${PEEKABOO_GAME_USER:-}" ]; then
  GAME_USER_EXPLICIT=1
fi
NETWORK="${PEEKABOO_NETWORK:-peekaboo}"
PROJECT_DIR="${PEEKABOO_PROJECT_DIR:-/opt/peekaboo}"
BINARY="${PEEKABOO_BINARY:-}"
FROM_RELEASE="${PEEKABOO_FROM_RELEASE:-}"
WITH_UPDATER="${PEEKABOO_UPDATER:-1}"
NON_INTERACTIVE=0
YES=0
UNINSTALL=0
PURGE_UPDATE_STATE=0
PURGE_RELEASES=0
REMOVE_NETWORK=0
PURGE_CONFIG=0
ROOT_DIR=""
DRY_RUN=0
declare -a RUN_DIRS=()

if [ -n "${PEEKABOO_RUN_DIRS:-}" ]; then
  # Space- or newline-separated absolute /run/<name> paths.
  read -r -a RUN_DIRS <<<"${PEEKABOO_RUN_DIRS}"
fi
if [ "${PEEKABOO_NON_INTERACTIVE:-0}" = "1" ] || [ "${PEEKABOO_NON_INTERACTIVE:-0}" = "true" ]; then
  NON_INTERACTIVE=1
fi

usage() {
  cat <<'EOF'
Usage: sudo deploy/install-docker-host.sh [options]
       sudo deploy/install-docker-host.sh --uninstall [uninstall options]

Installs host tools for game servers running in Docker, without the native
Peekaboo service:
  /usr/local/bin/peekaboo-ctl
  peekaboo-ctl.socket and peekaboo-ctl@.service (numeric SocketGroup/allow-uid)
  peekaboo-release@.service and peekaboo-release-tick@.timer
  /usr/lib/tmpfiles.d/peekaboo-docker-host.conf and /etc/tmpfiles.d/peekaboo-games.conf
  /etc/peekaboo/{adapters.d,releases.d}, /var/lib/peekaboo-releases, /run/peekaboo-ctl
  the shared Docker network (default peekaboo)
  the off-site backup hook peekaboo-backup-hook.service/.timer (installed disabled)
  the Docker image updater peekaboo-update.service/.timer (unless --no-updater)
  /etc/peekaboo-update.conf and /etc/peekaboo-backup-hook.conf (only when missing)

Install options:
  --binary PATH          peekaboo-ctl binary to install (default: repo bin/peekaboo-ctl)
  --from-release VERSION install host tools from release VERSION (env PEEKABOO_FROM_RELEASE)
  --helper-user UID      numeric uid/gid for helper socket and --allow-uid
                         (default 10001; env PEEKABOO_HELPER_USER)
  --game-user UID        numeric uid/gid of game containers and run folders
                         (default 10002; env PEEKABOO_GAME_USER)
  --network NAME         shared Docker network name (default peekaboo; env PEEKABOO_NETWORK)
  --run-dir PATH         game run folder for tmpfiles, repeatable (env PEEKABOO_RUN_DIRS)
  --project-dir DIR      Compose project directory for a new /etc/peekaboo-update.conf
                         (default /opt/peekaboo; env PEEKABOO_PROJECT_DIR)
  --with-updater         install and enable peekaboo-update (default; env PEEKABOO_UPDATER=1)
  --no-updater           do not install peekaboo-update or its timer/config (PEEKABOO_UPDATER=0)
  --yes                  never prompt
  --non-interactive      never prompt (implied when stdin is not a terminal)
  --root DIR             install into DIR instead of / (for tests; non-root allowed)
  -h, --help             show this help

Uninstall options:
  --uninstall            stop/disable and remove the installed units, helper,
                         tmpfiles, binary and /usr/local/lib/peekaboo files
  --purge-update-state   also remove the updater files, its backup hook status
                         file and /var/lib/peekaboo-update when updates are
                         recorded (otherwise they are kept)
  --purge-releases       also remove /var/lib/peekaboo-releases and /etc/peekaboo/releases.d
  --purge-config         also remove /etc/peekaboo/adapters.d, releases.d,
                         /etc/peekaboo-update.conf and /etc/peekaboo-backup-hook.conf
  --remove-network       also remove the shared Docker network (--network NAME)
  --network NAME         network name to remove with --remove-network
  --yes / --non-interactive
  --root DIR

Uninstall keeps configurations, game releases and the shared network unless the
matching --purge-* or --remove-network flag is given. The updater and its state
are kept when the state file records an update unless --purge-update-state is
given (or you answer yes when interactive). The backup hook binary, units and
state directory are always removed; /etc/peekaboo-backup-hook.conf is kept
unless --purge-config is given. Its status file in /var/lib/peekaboo-update is
removed whenever the updater state is removed.

Exit codes: 0 installed/uninstalled, 1 check or install step failed, 2 usage.
EOF
}

info() { printf '[peekaboo-install-docker-host] %s\n' "$*"; }
warn() { printf '[peekaboo-install-docker-host] WARNING: %s\n' "$*" >&2; }
die() {
  printf '[peekaboo-install-docker-host] ERROR: %s\n' "$*" >&2
  exit 1
}
usage_error() {
  printf '[peekaboo-install-docker-host] ERROR: %s\n' "$*" >&2
  usage >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --binary)
      [ $# -ge 2 ] || usage_error "--binary requires a path"
      BINARY="$2"
      shift 2
      ;;
    --binary=*) BINARY="${1#*=}"; shift ;;
    --from-release)
      [ $# -ge 2 ] || usage_error "--from-release requires a version"
      FROM_RELEASE="$2"
      shift 2
      ;;
    --from-release=*) FROM_RELEASE="${1#*=}"; shift ;;
    --helper-user)
      [ $# -ge 2 ] || usage_error "--helper-user requires a numeric uid"
      HELPER_USER="$2"
      shift 2
      ;;
    --helper-user=*) HELPER_USER="${1#*=}"; shift ;;
    --game-user)
      [ $# -ge 2 ] || usage_error "--game-user requires a numeric uid"
      GAME_USER="$2"
      GAME_USER_EXPLICIT=1
      shift 2
      ;;
    --game-user=*) GAME_USER="${1#*=}"; GAME_USER_EXPLICIT=1; shift ;;
    --network)
      [ $# -ge 2 ] || usage_error "--network requires a name"
      NETWORK="$2"
      shift 2
      ;;
    --network=*) NETWORK="${1#*=}"; shift ;;
    --run-dir)
      [ $# -ge 2 ] || usage_error "--run-dir requires a path"
      RUN_DIRS+=("$2")
      shift 2
      ;;
    --run-dir=*) RUN_DIRS+=("${1#*=}"); shift ;;
    --project-dir)
      [ $# -ge 2 ] || usage_error "--project-dir requires a directory"
      PROJECT_DIR="$2"
      shift 2
      ;;
    --project-dir=*) PROJECT_DIR="${1#*=}"; shift ;;
    --with-updater) WITH_UPDATER=1; shift ;;
    --no-updater) WITH_UPDATER=0; shift ;;
    --yes)
      YES=1
      NON_INTERACTIVE=1
      shift
      ;;
    --non-interactive)
      NON_INTERACTIVE=1
      shift
      ;;
    --uninstall) UNINSTALL=1; shift ;;
    --purge-update-state) PURGE_UPDATE_STATE=1; shift ;;
    --purge-releases) PURGE_RELEASES=1; shift ;;
    --purge-config) PURGE_CONFIG=1; shift ;;
    --remove-network) REMOVE_NETWORK=1; shift ;;
    --root)
      [ $# -ge 2 ] || usage_error "--root requires a directory"
      ROOT_DIR="$2"
      shift 2
      ;;
    --root=*) ROOT_DIR="${1#*=}"; shift ;;
    -h | --help)
      usage
      exit 0
      ;;
    *) usage_error "unknown argument: $1" ;;
  esac
done

[ "$NON_INTERACTIVE" -eq 1 ] || [ -t 0 ] || NON_INTERACTIVE=1

if [ -n "$ROOT_DIR" ]; then
  ROOT_DIR="${ROOT_DIR%/}"
  [ -n "$ROOT_DIR" ] || ROOT_DIR="/"
  [ "$ROOT_DIR" != "/" ] || ROOT_DIR=""
fi
if [ -n "$ROOT_DIR" ] && [ ! -d "$ROOT_DIR" ]; then
  die "--root directory not found: $ROOT_DIR"
fi

if [ "$UNINSTALL" -eq 0 ]; then
  if [ "$PURGE_UPDATE_STATE" -eq 1 ] || [ "$PURGE_RELEASES" -eq 1 ] ||
    [ "$PURGE_CONFIG" -eq 1 ] || [ "$REMOVE_NETWORK" -eq 1 ]; then
    usage_error "--purge-* and --remove-network require --uninstall"
  fi
fi

if [ -n "$BINARY" ] && [ -n "$FROM_RELEASE" ]; then
  usage_error "use --binary or --from-release, not both"
fi
FROM_RELEASE="${FROM_RELEASE#v}"
if [ -n "$FROM_RELEASE" ]; then
  [[ "$FROM_RELEASE" =~ ^[0-9A-Za-z][0-9A-Za-z._+-]*$ ]] ||
    usage_error "invalid release version: $FROM_RELEASE"
fi
[[ "$HELPER_USER" =~ ^[1-9][0-9]*$ ]] ||
  usage_error "invalid --helper-user: $HELPER_USER (expected a numeric uid)"
[[ "$GAME_USER" =~ ^[1-9][0-9]*$ ]] ||
  usage_error "invalid --game-user: $GAME_USER (expected a numeric uid)"
if [ "$HELPER_USER" = "$GAME_USER" ]; then
  usage_error "--helper-user and --game-user must differ (both are $HELPER_USER)"
fi
[[ "$NETWORK" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ ]] ||
  usage_error "invalid --network: $NETWORK"
case "$PROJECT_DIR" in
  /*) ;;
  *) usage_error "invalid --project-dir: $PROJECT_DIR (expected an absolute path)" ;;
esac
if [[ "$PROJECT_DIR" =~ [[:space:][:cntrl:]] ]]; then
  usage_error "invalid --project-dir: $PROJECT_DIR (must not contain whitespace)"
fi
case "$WITH_UPDATER" in
  1 | 0) ;;
  *) usage_error "invalid PEEKABOO_UPDATER: $WITH_UPDATER (use 1 or 0)" ;;
esac

declare -a CLEAN_RUN_DIRS=()
for rd in "${RUN_DIRS[@]}"; do
  [[ "$rd" =~ ^/run/[A-Za-z0-9][A-Za-z0-9._-]*$ ]] ||
    usage_error "invalid --run-dir: $rd (expected /run/<name>)"
  if [ "$rd" = "$RUN_DIR" ]; then
    usage_error "invalid --run-dir: $rd is reserved for the helper"
  fi
  duplicate=0
  for seen in "${CLEAN_RUN_DIRS[@]}"; do
    if [ "$seen" = "$rd" ]; then
      duplicate=1
      break
    fi
  done
  [ "$duplicate" -eq 1 ] || CLEAN_RUN_DIRS+=("$rd")
done
RUN_DIRS=("${CLEAN_RUN_DIRS[@]}")

confirm() {
  local prompt="$1" answer=""
  if [ "$NON_INTERACTIVE" -eq 1 ] || [ "$YES" -eq 1 ] || [ ! -t 0 ]; then
    return 1
  fi
  read -r -p "${prompt} [y/N] " answer || true
  case "${answer,,}" in
    y | yes) return 0 ;;
    *) return 1 ;;
  esac
}

run() {
  printf '+'
  printf ' %q' "$@"
  printf '\n'
  "$@"
}

make_dir() {
  local logical="$1" mode="$2" owner="$3" group="$4"
  local full="${ROOT_DIR}${logical}"
  printf '+ install -d -m %s %s\n' "$mode" "$logical"
  if [ -z "$ROOT_DIR" ] && [ "$(id -u)" -eq 0 ]; then
    install -d -o "$owner" -g "$group" -m "$mode" -- "$full"
  else
    install -d -m "$mode" -- "$full"
  fi
}

install_asset() {
  peekaboo_install_file "$@"
}

write_file() {
  peekaboo_write_text_file "$@"
}

install_binary_atomic() {
  local src="$1" dest="$2"
  local full="${ROOT_DIR}${dest}"
  local tmp
  mkdir -p -- "$(dirname -- "$full")"
  tmp="$(mktemp "$(dirname -- "$full")/.peekaboo-ctl.XXXXXX")"
  printf '+ install -m 0755 %s %s\n' "$src" "$dest"
  if [ -z "$ROOT_DIR" ] && [ "$(id -u)" -eq 0 ]; then
    install -o root -g root -m 0755 -- "$src" "$tmp"
  else
    install -m 0755 -- "$src" "$tmp"
  fi
  mv -f -- "$tmp" "$full"
}

remove_file() {
  local logical="$1"
  local full="${ROOT_DIR}${logical}"
  if [ -e "$full" ] || [ -L "$full" ]; then
    printf '+ rm -f %s\n' "$logical"
    rm -f -- "$full"
  fi
}

remove_tree() {
  local logical="$1"
  local full="${ROOT_DIR}${logical}"
  if [ -e "$full" ] || [ -L "$full" ]; then
    printf '+ rm -rf %s\n' "$logical"
    rm -rf -- "$full"
  fi
}

rmdir_if_empty() {
  local logical="$1"
  local full="${ROOT_DIR}${logical}"
  if [ -d "$full" ]; then
    printf '+ rmdir --ignore-fail-on-non-empty %s\n' "$logical"
    rmdir --ignore-fail-on-non-empty -- "$full" 2>/dev/null || true
  fi
}

preflight_install() {
  if [ -z "$ROOT_DIR" ] && [ "$(id -u)" -ne 0 ]; then
    die "must be run as root (or use --root DIR for tests)"
  fi
  for tool in install mktemp awk sed grep find; do
    command -v "$tool" >/dev/null 2>&1 || die "required tool not found: $tool"
  done
  command -v systemctl >/dev/null 2>&1 ||
    die "systemctl is not available; this installer requires systemd"
  command -v systemd-tmpfiles >/dev/null 2>&1 ||
    die "systemd-tmpfiles is not available; this installer requires systemd"
  command -v docker >/dev/null 2>&1 ||
    die "docker is not installed; install Docker Engine and re-run"
  if ! docker info >/dev/null 2>&1; then
    die "Docker is not running or not usable (docker info failed)"
  fi

  local rel
  for rel in \
    systemd/peekaboo-ctl.socket \
    systemd/peekaboo-ctl@.service \
    systemd/peekaboo-release@.service \
    systemd/peekaboo-release-tick@.timer \
    tmpfiles/peekaboo-docker-host.conf \
    docker/peekaboo-update \
    docker/peekaboo-update.service \
    docker/peekaboo-update.timer \
    docker/peekaboo-backup-hook \
    docker/peekaboo-backup-hook.service \
    docker/peekaboo-backup-hook.timer \
    lib/common.sh \
    update-host-tools.sh \
    install-docker-host.sh; do
    [ -f "${SCRIPT_DIR}/${rel}" ] || die "missing installer asset: ${SCRIPT_DIR}/${rel}"
  done

  if [ -z "$FROM_RELEASE" ]; then
    if [ -z "$BINARY" ]; then
      BINARY="${SCRIPT_DIR}/../bin/peekaboo-ctl"
    fi
    [ -f "$BINARY" ] ||
      die "missing peekaboo-ctl binary: $BINARY (use --binary PATH or --from-release VERSION)"
  fi
}

preflight_uninstall() {
  if [ -z "$ROOT_DIR" ] && [ "$(id -u)" -ne 0 ]; then
    die "must be run as root (or use --root DIR for tests)"
  fi
  if [ "$REMOVE_NETWORK" -eq 1 ]; then
    command -v docker >/dev/null 2>&1 ||
      die "docker is not installed; cannot remove network ${NETWORK}"
  fi
}

do_install() {
  preflight_install

  make_dir /usr/local/bin 0755 root root
  make_dir "$SBIN_DIR" 0755 root root
  make_dir "$UNIT_DIR" 0755 root root
  make_dir "$(dirname -- "$CTL_SOCKET_DROPIN")" 0755 root root
  make_dir "$CTL_RW_DROPIN_DIR" 0755 root root
  make_dir "$ETC_DIR" 0755 root root
  make_dir "$ADAPTERS_DIR" 0755 root root
  make_dir "$RELEASES_DIR" 0755 root root
  make_dir "$RELEASE_STATE" 0755 root root
  make_dir /usr/lib/tmpfiles.d 0755 root root
  make_dir /etc/tmpfiles.d 0755 root root
  make_dir "$RUN_DIR" 0755 root root

  if [ -z "$FROM_RELEASE" ]; then
    install_binary_atomic "$BINARY" "$CTL_BIN"
  fi

  install_asset "${SCRIPT_DIR}/systemd/peekaboo-ctl.socket" \
    "${UNIT_DIR}/peekaboo-ctl.socket" 0644 root root
  local ctl_unit_content
  ctl_unit_content="$(sed "s/@PEEKABOO_UID@/${HELPER_USER}/g" "${SCRIPT_DIR}/systemd/peekaboo-ctl@.service")"$'\n'
  write_file "${UNIT_DIR}/peekaboo-ctl@.service" 0644 root root "$ctl_unit_content"
  install_asset "${SCRIPT_DIR}/systemd/peekaboo-release@.service" \
    "${UNIT_DIR}/peekaboo-release@.service" 0644 root root
  install_asset "${SCRIPT_DIR}/systemd/peekaboo-release-tick@.timer" \
    "${UNIT_DIR}/peekaboo-release-tick@.timer" 0644 root root

  # Drop-ins keep the base units unchanged for release updates: numeric group
  # for the socket, numeric --allow-uid and the /usr/local/bin helper path, and
  # the adapter writable paths shared with deploy/install.sh.
  local socket_content service_content rw_content
  socket_content=$'# Generated by deploy/install-docker-host.sh.\n[Socket]\nSocketGroup='"${HELPER_USER}"$'\n'
  write_file "$CTL_SOCKET_DROPIN" 0644 root root "$socket_content"
  service_content=$'# Generated by deploy/install-docker-host.sh.\n[Service]\nExecStart=\nExecStart=/usr/local/bin/peekaboo-ctl serve --socket /run/peekaboo-ctl/control.sock --adapters-dir /etc/peekaboo/adapters.d --allow-uid '"${HELPER_USER}"$'\n'
  write_file "$CTL_SERVICE_DROPIN" 0644 root root "$service_content"
  local ctl_readwrite
  ctl_readwrite="$(peekaboo_readwrite_paths "$ADAPTERS_DIR" "$RUN_DIR" "$ROOT_DIR")"
  rw_content=$'# Generated by deploy/install-docker-host.sh; rewritten from /etc/peekaboo/adapters.d/*.toml.\n[Service]\nReadWritePaths='"${ctl_readwrite}"$'\n'
  write_file "$CTL_RW_DROPIN" 0644 root root "$rw_content"
  info "peekaboo-ctl ReadWritePaths: ${ctl_readwrite}"

  # Keep /etc/peekaboo readable by the native service's group when a native
  # installation is present, while a Docker-only host uses root.
  local group_file="/etc/group" tmpfiles_content
  if [ -n "$ROOT_DIR" ]; then
    group_file="${ROOT_DIR}/etc/group"
  fi
  tmpfiles_content="$(<"${SCRIPT_DIR}/tmpfiles/peekaboo-docker-host.conf")"
  if awk -F: '$1 == "peekaboo" { found = 1 } END { exit !found }' "$group_file" 2>/dev/null; then
    tmpfiles_content="${tmpfiles_content/d \/etc\/peekaboo 0750 root root -/d \/etc\/peekaboo 0750 root peekaboo -}"
  fi
  write_file "$TMPFILES_DEST" 0644 root root "$tmpfiles_content"

  # Merge game run-dir entries: keep comments and other d entries, add new
  # --run-dir paths, and only rewrite existing owners when --game-user was
  # given explicitly (or for a new entry).
  local game_tmp_full="${ROOT_DIR}${GAME_TMPFILES}"
  local -a game_tmp_lines=()
  local -A entry_seen=() entry_mode=() entry_user=() entry_group=()
  local -A chown_paths=() run_dir_paths=()
  local line path mode old_user old_group rest indent new_user new_group
  if [ -f "$game_tmp_full" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
      if [[ "$line" =~ ^([[:space:]]*)d[[:space:]]+([^[:space:]]+)[[:space:]]+([^[:space:]]+)[[:space:]]+([^[:space:]]+)[[:space:]]+([^[:space:]]+)(.*)$ ]]; then
        indent="${BASH_REMATCH[1]}"
        path="${BASH_REMATCH[2]}"
        mode="${BASH_REMATCH[3]}"
        old_user="${BASH_REMATCH[4]}"
        old_group="${BASH_REMATCH[5]}"
        rest="${BASH_REMATCH[6]}"
        new_user="$old_user"
        new_group="$old_group"
        # Leave lines this script would not write itself (quoted paths, special
        # modes) untouched.
        if [ "$GAME_USER_EXPLICIT" -eq 1 ] &&
          [[ "$path" =~ ^/run/[A-Za-z0-9][A-Za-z0-9._-]*$ && "$mode" =~ ^0?[0-7]{3}$ ]] && { [ "$old_user" != "$GAME_USER" ] || [ "$old_group" != "$GAME_USER" ]; }; then
          new_user="$GAME_USER"
          new_group="$GAME_USER"
          chown_paths["$path"]="$mode"
        fi
        entry_seen["$path"]=1
        entry_mode["$path"]="$mode"
        entry_user["$path"]="$new_user"
        entry_group["$path"]="$new_group"
        if [ "$new_user" != "$old_user" ] || [ "$new_group" != "$old_group" ]; then
          game_tmp_lines+=("${indent}d ${path} ${mode} ${new_user} ${new_group}${rest}")
        else
          game_tmp_lines+=("$line")
        fi
      else
        game_tmp_lines+=("$line")
      fi
    done <"$game_tmp_full"
  elif [ "${#RUN_DIRS[@]}" -gt 0 ]; then
    game_tmp_lines+=("# Generated by deploy/install-docker-host.sh from --run-dir flags.")
  fi
  for rd in "${RUN_DIRS[@]}"; do
    run_dir_paths["$rd"]=1
    if [ -z "${entry_seen[$rd]:-}" ]; then
      game_tmp_lines+=("d ${rd} 0755 ${GAME_USER} ${GAME_USER} -")
      entry_seen["$rd"]=1
      entry_mode["$rd"]=0755
      entry_user["$rd"]="$GAME_USER"
      entry_group["$rd"]="$GAME_USER"
    fi
  done

  local run_mode
  for rd in "${RUN_DIRS[@]}"; do
    run_mode="${entry_mode[$rd]:-0755}"
    [[ "$run_mode" =~ ^0?[0-7]{3}$ ]] || run_mode=0755
    make_dir "$rd" "$run_mode" "${entry_user[$rd]}" "${entry_group[$rd]}"
  done
  for path in "${!chown_paths[@]}"; do
    [ -z "${run_dir_paths[$path]:-}" ] || continue
    [[ "$path" =~ ^/run/[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || continue
    [ "$path" != "$RUN_DIR" ] || continue
    run_mode="${chown_paths[$path]}"
    [[ "$run_mode" =~ ^0?[0-7]{3}$ ]] || run_mode=0755
    make_dir "$path" "$run_mode" "$GAME_USER" "$GAME_USER"
  done

  if [ -f "$game_tmp_full" ] || [ "${#RUN_DIRS[@]}" -gt 0 ]; then
    local game_tmp_content="" old_game_tmp="" new_game_tmp
    local first_line=1
    for line in "${game_tmp_lines[@]}"; do
      if [ "$first_line" -eq 1 ]; then
        game_tmp_content="$line"
        first_line=0
      else
        game_tmp_content+=$'\n'"$line"
      fi
    done
    if [ "${#game_tmp_lines[@]}" -gt 0 ]; then
      game_tmp_content+=$'\n'
    fi
    new_game_tmp="$(printf '%s' "$game_tmp_content")"
    if [ -f "$game_tmp_full" ]; then
      old_game_tmp="$(<"$game_tmp_full")"
    fi
    if [ ! -f "$game_tmp_full" ] || [ "$new_game_tmp" != "$old_game_tmp" ]; then
      write_file "$GAME_TMPFILES" 0644 root root "$game_tmp_content"
    fi
  fi
  local -a tf_args=(--create "$TMPFILES_DEST")
  if [ -f "${ROOT_DIR}${GAME_TMPFILES}" ]; then
    tf_args+=("$GAME_TMPFILES")
  fi
  if [ -n "$ROOT_DIR" ]; then
    run systemd-tmpfiles "--root=${ROOT_DIR}" "${tf_args[@]}"
  else
    run systemd-tmpfiles "${tf_args[@]}"
  fi

  # docker-compose.helper.yml mounts this folder and refuses to start without
  # it, also before the first updater run or with --no-updater.
  make_dir "$UPDATE_STATE" 0755 root root

  # Off-site backup hook: always installed, but the timer stays disabled until
  # the administrator configures HOOK and enables it.
  install_asset "${SCRIPT_DIR}/docker/peekaboo-backup-hook" "$BACKUP_HOOK_BIN" 0755 root root
  install_asset "${SCRIPT_DIR}/docker/peekaboo-backup-hook.service" \
    "${UNIT_DIR}/peekaboo-backup-hook.service" 0644 root root
  install_asset "${SCRIPT_DIR}/docker/peekaboo-backup-hook.timer" \
    "${UNIT_DIR}/peekaboo-backup-hook.timer" 0644 root root
  if [ ! -f "${ROOT_DIR}${BACKUP_HOOK_CONF}" ]; then
    local hook_conf
    hook_conf=$'# Off-site backup hook for deploy/docker/peekaboo-backup-hook.\n# Set HOOK to an absolute path of an executable root-owned script that\n# receives each new backup archive path as its first argument (the .sha256\n# sidecar is beside it). The hook and its parent directory must not be group-\n# or world-writable.\n# HOOK=/usr/local/sbin/copy-backups-offsite\n#\n# Uncomment PROJECT_DIR to read backups from the Compose backup container;\n# leave it unset on a native host (the peekaboo service user reads them).\n# PROJECT_DIR='"${PROJECT_DIR}"$'\n#\n# Directory inside the backup container (Docker) or on the host (native).\n# BACKUP_DIR=/var/backups/peekaboo\n# TIMEOUT=30m\n'
    write_file "$BACKUP_HOOK_CONF" 0644 root root "$hook_conf"
    info "created ${BACKUP_HOOK_CONF} (set HOOK to enable off-site backups)"
  else
    info "keeping existing ${BACKUP_HOOK_CONF}"
  fi

  if [ "$WITH_UPDATER" -eq 1 ]; then
    install_asset "${SCRIPT_DIR}/docker/peekaboo-update" "$UPDATE_BIN" 0755 root root
    install_asset "${SCRIPT_DIR}/docker/peekaboo-update.service" \
      "${UNIT_DIR}/peekaboo-update.service" 0644 root root
    install_asset "${SCRIPT_DIR}/docker/peekaboo-update.timer" \
      "${UNIT_DIR}/peekaboo-update.timer" 0644 root root
    if [ ! -f "${ROOT_DIR}${UPDATE_CONF}" ]; then
      local conf_content
      conf_content=$'# Compose project directory for deploy/docker/peekaboo-update.\n# Set PEEKABOO_CHANNEL in .env to enable automatic image updates.\n'"${PROJECT_DIR}"$'\n'
      write_file "$UPDATE_CONF" 0644 root root "$conf_content"
      info "created ${UPDATE_CONF} (project dir ${PROJECT_DIR})"
    else
      info "keeping existing ${UPDATE_CONF}"
    fi
  else
    info "skipping Docker image updater (--no-updater)"
  fi

  if [ -z "$FROM_RELEASE" ] && [ -f "${SCRIPT_DIR}/../docker-compose.shared-network.yml" ]; then
    install_asset "${SCRIPT_DIR}/../docker-compose.shared-network.yml" \
      "$COMPOSE_DEST" 0644 root root
  fi
  if [ -z "$FROM_RELEASE" ] && [ -f "${SCRIPT_DIR}/../docker-compose.helper.yml" ]; then
    install_asset "${SCRIPT_DIR}/../docker-compose.helper.yml" \
      "$COMPOSE_HELPER_DEST" 0644 root root
  fi

  if docker network inspect "$NETWORK" >/dev/null 2>&1; then
    info "Docker network ${NETWORK} already exists"
  else
    run docker network create "$NETWORK"
  fi

  if [ -n "$FROM_RELEASE" ]; then
    info "installing host tools from release v${FROM_RELEASE}"
    local -a ut_args=("$FROM_RELEASE")
    if [ -n "$ROOT_DIR" ]; then
      ut_args=(--root "$ROOT_DIR" "${ut_args[@]}")
    fi
    if [ -x "${SCRIPT_DIR}/update-host-tools.sh" ]; then
      "${SCRIPT_DIR}/update-host-tools.sh" "${ut_args[@]}" ||
        die "host tools update from release v${FROM_RELEASE} failed"
    else
      bash "${SCRIPT_DIR}/update-host-tools.sh" "${ut_args[@]}" ||
        die "host tools update from release v${FROM_RELEASE} failed"
    fi
  fi

  run systemctl daemon-reload
  run systemctl enable --now peekaboo-ctl.socket
  run systemctl try-restart peekaboo-ctl.socket
  systemctl try-restart 'peekaboo-ctl@main.service' 2>/dev/null || true
  if [ "$WITH_UPDATER" -eq 1 ]; then
    run systemctl enable --now peekaboo-update.timer
  fi

  info "installed Docker-host tools"
  cat <<EOF
[peekaboo-install-docker-host] Next steps:
  Helper socket: /run/peekaboo-ctl/control.sock (group ${HELPER_USER})
  Game containers and run folders: uid/gid ${GAME_USER}
  Shared Docker network: ${NETWORK}
  To run Peekaboo on the shared network, copy docker-compose.shared-network.yml
  beside docker-compose.yml and set in .env:
    COMPOSE_FILE=docker-compose.yml:docker-compose.shared-network.yml
  To enable dashboard controls and image update status, also copy
  docker-compose.helper.yml beside docker-compose.yml and add it to COMPOSE_FILE:
    COMPOSE_FILE=docker-compose.yml:docker-compose.helper.yml:docker-compose.shared-network.yml
    PEEKABOO_NETWORK=${NETWORK}
  Game run folders need a tmpfiles entry owned by the game user; pass
  --run-dir /run/<game> on install or add /etc/tmpfiles.d/peekaboo-games.conf.
  Enable release ticks per game server:
    systemctl enable --now peekaboo-release-tick@<game>.<server>.timer
  Configure the off-site backup hook in ${BACKUP_HOOK_CONF} and enable it:
    systemctl enable --now peekaboo-backup-hook.timer
EOF
  if [ "$WITH_UPDATER" -eq 1 ]; then
    info "peekaboo-update.timer enabled; set PEEKABOO_CHANNEL in ${PROJECT_DIR}/.env to enable image updates"
  fi
}

do_uninstall() {
  preflight_uninstall

  local state_full="${ROOT_DIR}${UPDATE_STATE}"
  local recorded=0
  if [ -f "${state_full}/state" ] &&
    grep -Eq '^(LAST_WRITTEN|NEW_DIGEST|OLD_IMAGE_ID)=.+' "${state_full}/state"; then
    recorded=1
  fi
  local remove_updater=1 purge_state=0
  if [ "$PURGE_UPDATE_STATE" -eq 1 ]; then
    remove_updater=1
    purge_state=1
  elif [ "$recorded" -eq 1 ]; then
    if confirm "Updater state records updates. Remove the updater and ${UPDATE_STATE}?"; then
      remove_updater=1
      purge_state=1
    else
      remove_updater=0
    fi
  fi

  if command -v systemctl >/dev/null 2>&1; then
    systemctl disable --now peekaboo-ctl.socket 2>/dev/null || true
    systemctl stop 'peekaboo-ctl@main.service' 2>/dev/null || true
    systemctl disable --now peekaboo-backup-hook.timer 2>/dev/null || true
    systemctl stop peekaboo-backup-hook.service 2>/dev/null || true
    if [ "$remove_updater" -eq 1 ]; then
      systemctl disable --now peekaboo-update.timer 2>/dev/null || true
      systemctl stop peekaboo-update.service 2>/dev/null || true
    fi
    local timers_dir="${ROOT_DIR}${UNIT_DIR}/timers.target.wants"
    local link name
    if [ -d "$timers_dir" ]; then
      for link in "$timers_dir"/peekaboo-release-tick@*.timer; do
        [ -L "$link" ] || [ -e "$link" ] || continue
        name="$(basename -- "$link")"
        name="${name%.timer}"
        name="${name#peekaboo-release-tick@}"
        systemctl disable --now "peekaboo-release-tick@${name}.timer" 2>/dev/null || true
      done
    fi
  else
    warn "systemctl not available; units were removed without stopping them"
  fi

  remove_file "${UNIT_DIR}/peekaboo-ctl.socket"
  remove_file "${UNIT_DIR}/peekaboo-ctl@.service"
  remove_file "${UNIT_DIR}/peekaboo-release@.service"
  remove_file "${UNIT_DIR}/peekaboo-release-tick@.timer"
  remove_file "$CTL_SOCKET_DROPIN"
  remove_file "$CTL_SERVICE_DROPIN"
  remove_file "$CTL_RW_DROPIN"
  rmdir_if_empty "${UNIT_DIR}/peekaboo-ctl.socket.d"
  rmdir_if_empty "$CTL_RW_DROPIN_DIR"
  remove_file "$TMPFILES_DEST"
  remove_file "$GAME_TMPFILES"
  remove_file "$CTL_BIN"
  remove_file "${SBIN_DIR}/peekaboo-install-docker-host"
  remove_file "${SBIN_DIR}/peekaboo-update-host-tools"
  remove_file "$BACKUP_HOOK_BIN"
  remove_file "${UNIT_DIR}/peekaboo-backup-hook.service"
  remove_file "${UNIT_DIR}/peekaboo-backup-hook.timer"
  remove_tree "$BACKUP_HOOK_STATE"
  remove_tree "$LIB_DIR"
  remove_tree "$RUN_DIR"

  local timers_dir="${ROOT_DIR}${UNIT_DIR}/timers.target.wants"
  if [ -d "$timers_dir" ]; then
    local link
    for link in "$timers_dir"/peekaboo-release-tick@*.timer; do
      [ -L "$link" ] || [ -e "$link" ] || continue
      rm -f -- "$link"
    done
  fi

  if [ "$remove_updater" -eq 1 ]; then
    remove_file "$UPDATE_BIN"
    remove_file "${UNIT_DIR}/peekaboo-update.service"
    remove_file "${UNIT_DIR}/peekaboo-update.timer"
    remove_file "${UPDATE_STATE}/backup-hook.json"
    if [ "$purge_state" -eq 1 ]; then
      remove_tree "$UPDATE_STATE"
    else
      rmdir_if_empty "$UPDATE_STATE"
    fi
  else
    info "kept peekaboo-update and ${UPDATE_STATE} (updates are recorded; use --purge-update-state to remove)"
  fi

  if [ "$PURGE_RELEASES" -eq 1 ]; then
    remove_tree "$RELEASE_STATE"
    remove_tree "$RELEASES_DIR"
    info "removed ${RELEASE_STATE} and ${RELEASES_DIR} (--purge-releases)"
  else
    info "kept ${RELEASE_STATE} and ${RELEASES_DIR} (use --purge-releases to remove)"
  fi
  if [ "$PURGE_CONFIG" -eq 1 ]; then
    remove_tree "$ADAPTERS_DIR"
    remove_tree "$RELEASES_DIR"
    remove_file "$UPDATE_CONF"
    remove_file "$BACKUP_HOOK_CONF"
    rmdir_if_empty "$ETC_DIR"
    info "removed adapter and release configs, ${UPDATE_CONF} and ${BACKUP_HOOK_CONF} (--purge-config)"
  else
    info "kept ${ADAPTERS_DIR} and ${RELEASES_DIR}, ${UPDATE_CONF} and ${BACKUP_HOOK_CONF} (use --purge-config to remove configs)"
  fi

  if [ "$REMOVE_NETWORK" -eq 1 ]; then
    if docker network inspect "$NETWORK" >/dev/null 2>&1; then
      if ! docker network rm "$NETWORK"; then
        warn "could not remove Docker network ${NETWORK} (in use?)"
      fi
    else
      info "Docker network ${NETWORK} not found"
    fi
  else
    info "kept Docker network ${NETWORK} (use --remove-network to remove it)"
  fi

  if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload 2>/dev/null || true
  fi
  info "uninstalled Docker-host tools"
}

if [ "$UNINSTALL" -eq 1 ]; then
  do_uninstall
else
  do_install
fi
