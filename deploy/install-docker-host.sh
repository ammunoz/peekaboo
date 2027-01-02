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
readonly RUN_DIR="$PEEKABOO_CTL_RUN_DIR"
readonly UPDATE_CONF="/etc/peekaboo-update.conf"
readonly UPDATE_STATE="/var/lib/peekaboo-update"
readonly BACKUP_HOOK_BIN="/usr/local/sbin/peekaboo-backup-hook"
readonly BACKUP_HOOK_CONF="/etc/peekaboo-backup-hook.conf"
readonly BACKUP_HOOK_STATE="/var/lib/peekaboo-backup-hook"
readonly LIB_DIR="/usr/local/lib/peekaboo"
readonly INSTALLER_STATE_NAME="installer-state"
readonly EGRESS_SLICE_NAME="peekaboo-egress.slice"
readonly HELPER_GROUP_NAME="peekaboo-helper"
readonly OPERATOR_GROUP_DEFAULT="peekaboo-operators"
readonly COMPOSE_DEST="${LIB_DIR}/docker-compose.shared-network.yml"
readonly COMPOSE_HELPER_DEST="${LIB_DIR}/docker-compose.helper.yml"
readonly CTL_SOCKET_DROPIN="${UNIT_DIR}/peekaboo-ctl.socket.d/10-docker-host.conf"
readonly CTL_SERVICE_DROPIN="${UNIT_DIR}/peekaboo-ctl@.service.d/10-docker-host.conf"
readonly CTL_RW_DROPIN_DIR="${UNIT_DIR}/peekaboo-ctl@.service.d"
readonly CTL_RW_DROPIN="${CTL_RW_DROPIN_DIR}/10-readwrite-paths.conf"
readonly DEPLOY_LIB_DIR="${LIB_DIR}/deploy/lib"
readonly DEPLOY_LIB="${DEPLOY_LIB_DIR}/common.sh"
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
OPERATOR="${PEEKABOO_OPERATOR:-}"
EGRESS_BLOCK_FLAG="${PEEKABOO_EGRESS_BLOCK:-0}"
EGRESS_REQUESTED=0
OPERATOR_ACTIVE=0
OPERATOR_ACTIVE_GROUP=""
declare -A INSTALLER_STATE=()
NON_INTERACTIVE=0
YES=0
UNINSTALL=0
CHECK=0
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
       sudo deploy/install-docker-host.sh --check [--helper-user UID] [--root DIR]
       sudo deploy/install-docker-host.sh --uninstall [uninstall options]

Installs host tools for game servers running in Docker, without the native
Peekaboo service:
  /usr/local/bin/peekaboo-ctl
  peekaboo-ctl.socket and peekaboo-ctl@.service (numeric SocketGroup/allow-uid)
  peekaboo-release@.service, peekaboo-release-tick@.timer and
  peekaboo-release-shutdown@.service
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
  --operator USER        existing login allowed to read game run folders through
                         a peekaboo-operators group (env PEEKABOO_OPERATOR); persisted
  --egress-block         restrict game containers to loopback and the shared
                         Docker network subnets through peekaboo-egress.slice
                         (env PEEKABOO_EGRESS_BLOCK=1); persisted and refreshed
                         on later runs with the flag
  --network NAME         shared Docker network name (default peekaboo; env PEEKABOO_NETWORK)
  --run-dir PATH         game run folder for tmpfiles, repeatable (env PEEKABOO_RUN_DIRS)
  --project-dir DIR      Compose project directory for a new /etc/peekaboo-update.conf
                         (default /opt/peekaboo; env PEEKABOO_PROJECT_DIR)
  --with-updater         install and enable peekaboo-update (default; env PEEKABOO_UPDATER=1)
  --no-updater           do not install peekaboo-update or its timer/config (PEEKABOO_UPDATER=0)
  --yes                  never prompt
  --non-interactive      never prompt (implied when stdin is not a terminal)
  --root DIR             install into DIR instead of / (for tests; non-root allowed)
  --check                check an installed host and exit without changing anything
                         (errors: helper group missing, helper socket missing or
                         not 0660/group; warnings: release timer or shutdown unit
                         missing or not enabled, recorded egress slice missing)
  -h, --help             show this help

Uninstall options:
  --uninstall            stop/disable and remove the installed units, helper,
                         tmpfiles, binary and /usr/local/lib/peekaboo files
  --purge-update-state   also remove the updater files, its backup hook status
                         file and /var/lib/peekaboo-update when updates are
                         recorded (otherwise they are kept)
  --purge-releases       also remove /var/lib/peekaboo-releases and /etc/peekaboo/releases.d
  --purge-config         also remove /etc/peekaboo/adapters.d, releases.d,
                         /etc/peekaboo-update.conf, /etc/peekaboo-backup-hook.conf
                         and /var/lib/peekaboo-update/installer-state
  --remove-network       also remove the shared Docker network (--network NAME)
  --network NAME         network name to remove with --remove-network
  --yes / --non-interactive
  --root DIR

Uninstall keeps configurations, game releases, the installer state file and the
shared network unless the matching --purge-* or --remove-network flag is given.
It removes only the helper/operator groups, operator membership and egress slice
recorded as created in /var/lib/peekaboo-update/installer-state. The updater and
its state are kept when the state file records an update unless
--purge-update-state is given (or you answer yes when interactive). The backup
hook binary, units and state directory are always removed;
/etc/peekaboo-backup-hook.conf is kept unless --purge-config is given. Its status
file in /var/lib/peekaboo-update is removed whenever the updater state is
removed.

Exit codes: 0 installed/uninstalled or check passed, 1 check or install step failed,
2 usage. Install runs the host check at the end as warnings only.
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
    --operator)
      [ $# -ge 2 ] || usage_error "--operator requires a user name"
      OPERATOR="$2"
      shift 2
      ;;
    --operator=*) OPERATOR="${1#*=}"; shift ;;
    --egress-block) EGRESS_BLOCK_FLAG=1; shift ;;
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
    --check) CHECK=1; shift ;;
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
if [ "$CHECK" -eq 1 ] && [ "$UNINSTALL" -eq 1 ]; then
  usage_error "--check cannot be combined with --uninstall"
fi
if [ "$CHECK" -eq 1 ] && { [ -n "$BINARY" ] || [ -n "$FROM_RELEASE" ]; }; then
  usage_error "--check cannot be combined with --binary or --from-release"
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
if [ -n "$OPERATOR" ]; then
  [[ "$OPERATOR" =~ ^[A-Za-z_][A-Za-z0-9._-]*$ ]] ||
    usage_error "invalid --operator: $OPERATOR (expected an existing login name)"
fi
case "$EGRESS_BLOCK_FLAG" in
  1 | true | TRUE | yes | YES) EGRESS_BLOCK_FLAG=1 ;;
  0 | false | FALSE | no | NO | "") EGRESS_BLOCK_FLAG=0 ;;
  *) usage_error "invalid PEEKABOO_EGRESS_BLOCK: $EGRESS_BLOCK_FLAG (use 1 or 0)" ;;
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

target_group_file() {
  if [ -n "$ROOT_DIR" ]; then
    printf '%s/etc/group' "$ROOT_DIR"
  else
    printf '/etc/group'
  fi
}

target_passwd_file() {
  if [ -n "$ROOT_DIR" ]; then
    printf '%s/etc/passwd' "$ROOT_DIR"
  else
    printf '/etc/passwd'
  fi
}

load_installer_state() {
  local file="${ROOT_DIR}${UPDATE_STATE}/${INSTALLER_STATE_NAME}"
  local line key value
  INSTALLER_STATE=()
  [ -f "$file" ] || return 0
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      '' | '#'*) continue ;;
    esac
    [[ "$line" == *=* ]] || continue
    key="${line%%=*}"
    value="${line#*=}"
    INSTALLER_STATE["$key"]="$value"
  done <"$file"
}

write_installer_state() {
  local -a order=(
    HELPER_GROUP_CREATED OPERATOR_GROUP_CREATED OPERATOR_MEMBERSHIP
    OPERATOR_USER OPERATOR_GROUP EGRESS_BLOCK
  )
  local -A written=()
  local content="" key extra line="" existing=""
  local -a keys=()
  local file="${ROOT_DIR}${UPDATE_STATE}/${INSTALLER_STATE_NAME}"
  for key in "${order[@]}"; do
    if [ -n "${INSTALLER_STATE[$key]:-}" ]; then
      keys+=("$key")
      written["$key"]=1
    fi
  done
  while IFS= read -r extra; do
    [ -n "$extra" ] || continue
    if [ -z "${written[$extra]:-}" ] && [ -n "${INSTALLER_STATE[$extra]:-}" ]; then
      keys+=("$extra")
    fi
  done < <(printf '%s
' "${!INSTALLER_STATE[@]}" | sort)
  for key in "${keys[@]}"; do
    line="${key}=${INSTALLER_STATE[$key]}"
    if [ -z "$content" ]; then
      content="$line"
    else
      content+=$'\n'"$line"
    fi
  done
  if [ -n "$content" ]; then
    content+=$'\n'
  fi
  if [ -f "$file" ]; then
    existing="$(<"$file")"
  fi
  if [ -f "$file" ] && [ "$existing" = "$content" ]; then
    return 0
  fi
  write_file "${UPDATE_STATE}/${INSTALLER_STATE_NAME}" 0644 root root "$content"
}

group_gid_by_name() {
  local name="$1" file
  file="$(target_group_file)"
  [ -f "$file" ] || return 0
  awk -F: -v name="$name" '$1 == name { print $3; exit }' "$file" 2>/dev/null || true
}

group_name_by_gid() {
  local gid="$1" file
  file="$(target_group_file)"
  [ -f "$file" ] || return 0
  awk -F: -v gid="$gid" '$3 == gid { print $1; exit }' "$file" 2>/dev/null || true
}

group_members_by_name() {
  local name="$1" file
  file="$(target_group_file)"
  [ -f "$file" ] || return 0
  awk -F: -v name="$name" '$1 == name { print $4; exit }' "$file" 2>/dev/null || true
}

passwd_ids() {
  local user="$1" file
  file="$(target_passwd_file)"
  [ -f "$file" ] || return 0
  awk -F: -v user="$user" '$1 == user { print $3 ":" $4; exit }' "$file" 2>/dev/null || true
}

group_member_present() {
  local group="$1" user="$2" members
  members="$(group_members_by_name "$group")"
  case ",${members}," in
    *",${user},"*) return 0 ;;
  esac
  return 1
}

passwd_primary_gid() {
  local user="$1" file
  file="$(target_passwd_file)"
  [ -f "$file" ] || return 0
  awk -F: -v user="$user" '$1 == user { print $4; exit }' "$file" 2>/dev/null || true
}

pick_free_system_gid() {
  local file="$1" gid
  for ((gid = 999; gid >= 100; gid--)); do
    if ! awk -F: -v gid="$gid" '$3 == gid { found = 1 } END { exit !found }' "$file" 2>/dev/null; then
      printf '%s' "$gid"
      return 0
    fi
  done
  for ((gid = 60000; gid < 65000; gid++)); do
    if ! awk -F: -v gid="$gid" '$3 == gid { found = 1 } END { exit !found }' "$file" 2>/dev/null; then
      printf '%s' "$gid"
      return 0
    fi
  done
  return 1
}

add_group_member() {
  local group="$1" user="$2" file tmp
  file="$(target_group_file)"
  if [ -n "$ROOT_DIR" ]; then
    tmp="$(mktemp "${file}.XXXXXX")"
    awk -F: -v OFS=: -v group="$group" -v user="$user" '
      $1 == group {
        n = split($4, a, ",")
        out = ""
        found = 0
        for (i = 1; i <= n; i++) {
          if (a[i] == "") continue
          if (a[i] == user) found = 1
          out = (out == "" ? a[i] : out "," a[i])
        }
        if (!found) out = (out == "" ? user : out "," user)
        $4 = out
      }
      { print }
    ' "$file" >"$tmp"
    chmod --reference="$file" "$tmp" 2>/dev/null || true
    mv -f -- "$tmp" "$file"
  else
    command -v usermod >/dev/null 2>&1 || die "usermod not found"
    usermod -a -G "$group" "$user" || die "could not add ${user} to group ${group}"
  fi
}

remove_group_member() {
  local group="$1" user="$2" file tmp
  file="$(target_group_file)"
  [ -f "$file" ] || return 0
  if ! group_member_present "$group" "$user"; then
    return 0
  fi
  if [ -n "$ROOT_DIR" ]; then
    tmp="$(mktemp "${file}.XXXXXX")"
    awk -F: -v OFS=: -v group="$group" -v user="$user" '
      $1 == group {
        n = split($4, a, ",")
        out = ""
        for (i = 1; i <= n; i++) {
          if (a[i] == "" || a[i] == user) continue
          out = (out == "" ? a[i] : out "," a[i])
        }
        $4 = out
      }
      { print }
    ' "$file" >"$tmp"
    chmod --reference="$file" "$tmp" 2>/dev/null || true
    mv -f -- "$tmp" "$file"
  else
    if ! command -v gpasswd >/dev/null 2>&1; then
      warn "gpasswd not found; could not remove ${user} from group ${group}"
      return 1
    fi
    if ! gpasswd -d "$user" "$group" >/dev/null 2>&1; then
      warn "could not remove ${user} from group ${group}"
      return 1
    fi
  fi
  return 0
}

remove_group_if_unused() {
  local group="$1" file passwd_file gid members tmp
  file="$(target_group_file)"
  [ -f "$file" ] || return 0
  gid="$(group_gid_by_name "$group")"
  if [ -z "$gid" ]; then
    return 0
  fi
  members="$(group_members_by_name "$group")"
  passwd_file="$(target_passwd_file)"
  if [ -n "$members" ]; then
    warn "group ${group} is still in use (members: ${members}); not removing it"
    return 1
  fi
  if [ -f "$passwd_file" ] &&
    awk -F: -v gid="$gid" '$4 == gid { found = 1 } END { exit !found }' "$passwd_file" 2>/dev/null; then
    warn "group ${group} is still in use as a primary group; not removing it"
    return 1
  fi
  if [ -n "$ROOT_DIR" ]; then
    tmp="$(mktemp "${file}.XXXXXX")"
    awk -F: -v group="$group" '$1 != group' "$file" >"$tmp"
    chmod --reference="$file" "$tmp" 2>/dev/null || true
    mv -f -- "$tmp" "$file"
  else
    if ! command -v groupdel >/dev/null 2>&1; then
      warn "groupdel not found; could not remove group ${group}"
      return 1
    fi
    if ! groupdel "$group" 2>/dev/null; then
      warn "groupdel refused to remove group ${group}; leaving it in place"
      return 1
    fi
  fi
  info "removed group ${group}"
  return 0
}

is_valid_cidr() {
  local cidr="$1" addr prefix
  local -a octets=()
  local octet
  case "$cidr" in
    */*) ;;
    *) return 1 ;;
  esac
  addr="${cidr%/*}"
  prefix="${cidr#*/}"
  [[ "$prefix" =~ ^[0-9]{1,3}$ ]] || return 1
  if [[ "$addr" == *:* ]]; then
    ((10#$prefix <= 128)) || return 1
    [[ "$addr" != *.* ]] || return 1
    [[ "$addr" =~ ^[0-9A-Fa-f]{0,4}(:[0-9A-Fa-f]{0,4}){2,7}$ ]] || return 1
    [[ "$addr" != *:::* ]] || return 1
    local colons="${addr//[^:]/}"
    local hextets=$(( ${#colons} + 1 ))
    if [[ "$addr" != *::* ]] && [ "$hextets" -ne 8 ]; then
      return 1
    fi
    return 0
  fi
  ((10#$prefix <= 32)) || return 1
  [[ "$addr" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || return 1
  IFS=. read -r -a octets <<<"$addr"
  for octet in "${octets[@]}"; do
    ((10#$octet <= 255)) || return 1
  done
  return 0
}

prepare_egress_slice() {
  local driver output line subnet allow
  local -a subnets=()
  local -A seen=()
  driver="$(docker info --format '{{.CgroupDriver}}' 2>/dev/null)" ||
    die "docker info --format '{{.CgroupDriver}}' failed; --egress-block requires Docker"
  driver="${driver//$'\r'/}"
  driver="${driver//$'\n'/}"
  if [ "$driver" != "systemd" ]; then
    die "Docker CgroupDriver is '${driver:-unknown}'; --egress-block requires systemd"
  fi
  if ! output="$(docker network inspect "$NETWORK" --format '{{range .IPAM.Config}}{{.Subnet}}{{"\n"}}{{end}}' 2>/dev/null)"; then
    die "could not inspect Docker network ${NETWORK} for --egress-block"
  fi
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    line="${line#"${line%%[![:space:]]*}"}"
    line="${line%"${line##*[![:space:]]}"}"
    [ -n "$line" ] || continue
    if ! is_valid_cidr "$line"; then
      die "Docker network ${NETWORK} returned an invalid subnet: ${line}"
    fi
    if [ -z "${seen[$line]:-}" ]; then
      seen["$line"]=1
      subnets+=("$line")
    fi
  done <<<"$output"
  if [ "${#subnets[@]}" -eq 0 ]; then
    die "Docker network ${NETWORK} has no IPAM subnet; refusing to write ${EGRESS_SLICE_NAME}"
  fi
  allow="127.0.0.0/8 ::1/128"
  for subnet in "${subnets[@]}"; do
    allow+=" ${subnet}"
  done
  EGRESS_SLICE_CONTENT=$'[Unit]\nDescription=Peekaboo game egress restrictions\n\n[Slice]\nIPAddressDeny=any\nIPAddressAllow='"$allow"$'\n\n[Install]\nWantedBy=multi-user.target\n'
}

resolve_helper_group() {
  local file by_name by_gid gid="$HELPER_USER" name="$HELPER_GROUP_NAME"
  file="$(target_group_file)"
  if [ -n "$ROOT_DIR" ]; then
    mkdir -p -- "$(dirname -- "$file")"
    [ -f "$file" ] || : >"$file"
  fi
  by_name="$(group_gid_by_name "$name")"
  by_gid="$(group_name_by_gid "$gid")"
  if [ -n "$by_name" ] && [ "$by_name" != "$gid" ]; then
    die "group ${name} already exists with gid ${by_name}, not ${gid}; use a matching --helper-user or rename the group"
  fi
  if [ -n "$by_gid" ]; then
    if [ "$by_gid" = "$name" ] && [ -n "${INSTALLER_STATE[HELPER_GROUP_CREATED]:-}" ]; then
      return 0
    fi
    unset 'INSTALLER_STATE[HELPER_GROUP_CREATED]'
    return 0
  fi
  if [ -n "$ROOT_DIR" ]; then
    printf '%s:x:%s:\n' "$name" "$gid" >>"$file"
  else
    command -v groupadd >/dev/null 2>&1 || die "groupadd not found"
    groupadd --system --gid "$gid" "$name" ||
      die "could not create system group ${name} with gid ${gid}"
  fi
  INSTALLER_STATE[HELPER_GROUP_CREATED]="$name"
  info "created system group ${name} (gid ${gid})"
}

validate_operator_user() {
  local user="$1" ids uid gid
  ids="$(passwd_ids "$user")"
  if [ -z "$ids" ]; then
    die "operator user does not exist: ${user}"
  fi
  uid="${ids%%:*}"
  gid="${ids#*:}"
  if [ "$uid" = "$HELPER_USER" ] || [ "$uid" = "$GAME_USER" ] ||
    [ "$gid" = "$HELPER_USER" ] || [ "$gid" = "$GAME_USER" ]; then
    die "operator user ${user} has uid ${uid} or primary gid ${gid} equal to --helper-user ${HELPER_USER} or --game-user ${GAME_USER}"
  fi
}

configure_operator() {
  local user="$OPERATOR" previous_user group gid file newgid member
  previous_user="${INSTALLER_STATE[OPERATOR_USER]:-}"
  if [ -z "$user" ]; then
    user="$previous_user"
    [ -n "$user" ] || return 0
  fi
  validate_operator_user "$user"
  group="${INSTALLER_STATE[OPERATOR_GROUP]:-}"
  [ -n "$group" ] || group="$OPERATOR_GROUP_DEFAULT"
  file="$(target_group_file)"
  if [ -n "$ROOT_DIR" ]; then
    mkdir -p -- "$(dirname -- "$file")"
    [ -f "$file" ] || : >"$file"
  fi
  gid="$(group_gid_by_name "$group")"
  if [ -z "$gid" ]; then
    if [ -n "$ROOT_DIR" ]; then
      newgid="$(pick_free_system_gid "$file")" ||
        die "could not find a free system gid for group ${group}"
      printf '%s:x:%s:\n' "$group" "$newgid" >>"$file"
      gid="$newgid"
    else
      command -v groupadd >/dev/null 2>&1 || die "groupadd not found"
      groupadd --system "$group" || die "could not create group ${group}"
      gid="$(group_gid_by_name "$group")"
    fi
    INSTALLER_STATE[OPERATOR_GROUP_CREATED]="$group"
    info "created group ${group}"
  elif [ "${INSTALLER_STATE[OPERATOR_GROUP_CREATED]:-}" != "$group" ]; then
    unset 'INSTALLER_STATE[OPERATOR_GROUP_CREATED]'
  fi
  if [ -n "$previous_user" ] && [ "$previous_user" != "$user" ]; then
    if remove_group_member "$group" "$previous_user"; then
      unset 'INSTALLER_STATE[OPERATOR_MEMBERSHIP]'
    fi
  fi
  INSTALLER_STATE[OPERATOR_USER]="$user"
  INSTALLER_STATE[OPERATOR_GROUP]="$group"
  member="$(passwd_primary_gid "$user")"
  if [ "$member" = "$gid" ] || group_member_present "$group" "$user"; then
    :
  else
    add_group_member "$group" "$user"
    INSTALLER_STATE[OPERATOR_MEMBERSHIP]="1"
    info "added ${user} to group ${group}"
  fi
  OPERATOR_ACTIVE=1
  OPERATOR_ACTIVE_GROUP="$group"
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
    systemd/peekaboo-release-shutdown@.service \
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

CHECK_STRICT=0
CHECK_ERRORS=0

host_check_fail() {
  if [ "$CHECK_STRICT" -eq 1 ]; then
    printf '[peekaboo-install-docker-host] ERROR: host check: %s\n' "$*" >&2
    CHECK_ERRORS=$((CHECK_ERRORS + 1))
  else
    warn "host check: $*"
  fi
}

run_host_check() {
  CHECK_STRICT="${1:-1}"
  CHECK_ERRORS=0
  local group_file socket mode_and_gid mode gid file instance link
  local -a config_files=()

  # Errors: the helper group and the live helper socket.
  group_file="$(target_group_file)"
  if [ ! -f "$group_file" ] || [ -z "$(group_name_by_gid "$HELPER_USER")" ]; then
    host_check_fail "no group with gid ${HELPER_USER} in ${group_file} (run the installer or choose a matching --helper-user)"
  fi

  socket="${ROOT_DIR}${RUN_DIR}/control.sock"
  if ! mode_and_gid="$(stat -c '%a %g' -- "$socket" 2>/dev/null)"; then
    host_check_fail "helper socket ${socket} is missing (is peekaboo-ctl.socket active?)"
  else
    mode="${mode_and_gid%% *}"
    gid="${mode_and_gid##* }"
    [ "$mode" = "660" ] ||
      host_check_fail "helper socket ${socket} mode is ${mode}, not 660"
    [ "$gid" = "$HELPER_USER" ] ||
      host_check_fail "helper socket ${socket} group is ${gid}, not ${HELPER_USER}"
  fi

  # Warnings: for each release config, the timer and shutdown unit must exist
  # and be enabled. Missing unit files are reported once, not per config.
  for file in "${ROOT_DIR}${RELEASES_DIR}"/*.toml; do
    [ -f "$file" ] || continue
    config_files+=("$file")
  done
  if [ "${#config_files[@]}" -gt 0 ]; then
    if [ ! -f "${ROOT_DIR}${UNIT_DIR}/peekaboo-release-tick@.timer" ]; then
      warn "host check: release timer unit ${UNIT_DIR}/peekaboo-release-tick@.timer is missing"
    fi
    if [ ! -f "${ROOT_DIR}${UNIT_DIR}/peekaboo-release-shutdown@.service" ]; then
      warn "host check: shutdown unit ${UNIT_DIR}/peekaboo-release-shutdown@.service is missing"
    fi
  fi
  for file in "${config_files[@]}"; do
    instance="$(basename -- "$file")"
    instance="${instance%.toml}"
    link="${ROOT_DIR}${UNIT_DIR}/timers.target.wants/peekaboo-release-tick@${instance}.timer"
    if [ ! -L "$link" ] && [ ! -e "$link" ]; then
      warn "host check: release timer is not enabled for ${instance} (enable peekaboo-release-tick@${instance}.timer)"
    fi
    link="${ROOT_DIR}${UNIT_DIR}/multi-user.target.wants/peekaboo-release-shutdown@${instance}.service"
    if [ ! -L "$link" ] && [ ! -e "$link" ]; then
      warn "host check: shutdown unit is not enabled for ${instance} (enable peekaboo-release-shutdown@${instance}.service)"
    fi
  done

  # Warnings: recorder egress blocking without its slice.
  load_installer_state
  if [ "${INSTALLER_STATE[EGRESS_BLOCK]:-}" = "1" ] &&
    [ ! -f "${ROOT_DIR}${UNIT_DIR}/${EGRESS_SLICE_NAME}" ]; then
    warn "host check: egress blocking is recorded but ${UNIT_DIR}/${EGRESS_SLICE_NAME} is missing"
  fi

  if [ "$CHECK_STRICT" -eq 1 ]; then
    if [ "$CHECK_ERRORS" -gt 0 ]; then
      return 1
    fi
    info "host check passed"
  fi
  return 0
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
  make_dir "$DEPLOY_LIB_DIR" 0755 root root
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
  make_dir "$UPDATE_STATE" 0755 root root

  load_installer_state

  if docker network inspect "$NETWORK" >/dev/null 2>&1; then
    info "Docker network ${NETWORK} already exists"
  else
    run docker network create "$NETWORK"
  fi

  if [ "$EGRESS_BLOCK_FLAG" -eq 1 ]; then
    EGRESS_REQUESTED=1
    prepare_egress_slice
  fi

  local operator_to_validate="$OPERATOR"
  if [ -z "$operator_to_validate" ]; then
    operator_to_validate="${INSTALLER_STATE[OPERATOR_USER]:-}"
  fi
  if [ -n "$operator_to_validate" ]; then
    validate_operator_user "$operator_to_validate"
  fi

  resolve_helper_group
  configure_operator

  # Record created groups/operator before touching more files so a later
  # failure can still be cleaned up by uninstall.
  write_installer_state

  if [ -z "$FROM_RELEASE" ]; then
    install_binary_atomic "$BINARY" "$CTL_BIN"
  fi

  # Shared shell rules used by `peekaboo-ctl adapter add/remove` to refresh
  # the helper ReadWritePaths drop-in.
  install_asset "${SCRIPT_DIR}/lib/common.sh" "$DEPLOY_LIB" 0644 root root

  install_asset "${SCRIPT_DIR}/systemd/peekaboo-ctl.socket" \
    "${UNIT_DIR}/peekaboo-ctl.socket" 0644 root root
  local ctl_unit_content
  ctl_unit_content="$(sed "s/@PEEKABOO_UID@/${HELPER_USER}/g" "${SCRIPT_DIR}/systemd/peekaboo-ctl@.service")"$'\n'
  write_file "${UNIT_DIR}/peekaboo-ctl@.service" 0644 root root "$ctl_unit_content"
  install_asset "${SCRIPT_DIR}/systemd/peekaboo-release@.service" \
    "${UNIT_DIR}/peekaboo-release@.service" 0644 root root
  install_asset "${SCRIPT_DIR}/systemd/peekaboo-release-tick@.timer" \
    "${UNIT_DIR}/peekaboo-release-tick@.timer" 0644 root root
  install_asset "${SCRIPT_DIR}/systemd/peekaboo-release-shutdown@.service" \
    "${UNIT_DIR}/peekaboo-release-shutdown@.service" 0644 root root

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
  # given explicitly (or for a new entry). With an operator configured, all
  # eligible entries and live folders become 2750 <game user> <operator group>.
  local game_tmp_full="${ROOT_DIR}${GAME_TMPFILES}"
  local -a game_tmp_lines=()
  local -A entry_seen=() entry_mode=() entry_user=() entry_group=()
  local -A chown_paths=() run_dir_paths=() sync_paths=()
  local line path mode old_user old_group rest indent new_user new_group new_mode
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
        new_mode="$mode"
        # Leave lines this script would not write itself (quoted paths, special
        # modes) untouched.
        if [ "$OPERATOR_ACTIVE" -eq 1 ]; then
          if [[ "$path" =~ ^/run/[A-Za-z0-9][A-Za-z0-9._-]*$ && "$mode" =~ ^[0-7]{3,4}$ ]]; then
            new_mode="2750"
            new_user="$GAME_USER"
            new_group="$OPERATOR_ACTIVE_GROUP"
            sync_paths["$path"]="2750 ${GAME_USER} ${OPERATOR_ACTIVE_GROUP}"
          fi
        elif [ "$GAME_USER_EXPLICIT" -eq 1 ] &&
          [[ "$path" =~ ^/run/[A-Za-z0-9][A-Za-z0-9._-]*$ && "$mode" =~ ^[0-7]{3,4}$ ]] && { [ "$old_user" != "$GAME_USER" ] || [ "$old_group" != "$GAME_USER" ]; }; then
          new_user="$GAME_USER"
          new_group="$GAME_USER"
          chown_paths["$path"]="$mode"
        fi
        entry_seen["$path"]=1
        entry_mode["$path"]="$new_mode"
        entry_user["$path"]="$new_user"
        entry_group["$path"]="$new_group"
        if [ "$new_mode" != "$mode" ] || [ "$new_user" != "$old_user" ] || [ "$new_group" != "$old_group" ]; then
          game_tmp_lines+=("${indent}d ${path} ${new_mode} ${new_user} ${new_group}${rest}")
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
  local default_mode="0755" default_user="$GAME_USER" default_group="$GAME_USER"
  if [ "$OPERATOR_ACTIVE" -eq 1 ]; then
    default_mode="2750"
    default_group="$OPERATOR_ACTIVE_GROUP"
  fi
  for rd in "${RUN_DIRS[@]}"; do
    run_dir_paths["$rd"]=1
    if [ -z "${entry_seen[$rd]:-}" ]; then
      game_tmp_lines+=("d ${rd} ${default_mode} ${default_user} ${default_group} -")
      entry_seen["$rd"]=1
      entry_mode["$rd"]="$default_mode"
      entry_user["$rd"]="$default_user"
      entry_group["$rd"]="$default_group"
    fi
  done

  local run_mode
  for rd in "${RUN_DIRS[@]}"; do
    run_mode="${entry_mode[$rd]:-0755}"
    [[ "$run_mode" =~ ^[0-7]{3,4}$ ]] || run_mode=0755
    make_dir "$rd" "$run_mode" "${entry_user[$rd]}" "${entry_group[$rd]}"
  done
  for path in "${!chown_paths[@]}"; do
    [ -z "${run_dir_paths[$path]:-}" ] || continue
    [[ "$path" =~ ^/run/[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || continue
    [ "$path" != "$RUN_DIR" ] || continue
    run_mode="${chown_paths[$path]}"
    [[ "$run_mode" =~ ^[0-7]{3,4}$ ]] || run_mode=0755
    make_dir "$path" "$run_mode" "$GAME_USER" "$GAME_USER"
  done
  local sync_mode sync_user sync_group
  for path in "${!sync_paths[@]}"; do
    [ -z "${run_dir_paths[$path]:-}" ] || continue
    [[ "$path" =~ ^/run/[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || continue
    [ "$path" != "$RUN_DIR" ] || continue
    read -r sync_mode sync_user sync_group <<<"${sync_paths[$path]}"
    [[ "$sync_mode" =~ ^[0-7]{3,4}$ ]] || sync_mode=2750
    make_dir "$path" "$sync_mode" "$sync_user" "$sync_group"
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
  # it, also before the first updater run or with --no-updater. It was created
  # above so the installer state can be recorded early.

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

  if [ "$EGRESS_REQUESTED" -eq 1 ]; then
    local slice_full="${ROOT_DIR}${UNIT_DIR}/${EGRESS_SLICE_NAME}"
    local existing_slice=""
    if [ -f "$slice_full" ]; then
      existing_slice="$(<"$slice_full")"
    fi
    if [ ! -f "$slice_full" ] || [ "$existing_slice" != "$EGRESS_SLICE_CONTENT" ]; then
      write_file "${UNIT_DIR}/${EGRESS_SLICE_NAME}" 0644 root root "$EGRESS_SLICE_CONTENT"
    fi
    INSTALLER_STATE[EGRESS_BLOCK]=1
    write_installer_state
  fi

  run systemctl daemon-reload
  run systemctl enable --now peekaboo-ctl.socket
  run systemctl try-restart peekaboo-ctl.socket
  systemctl try-restart 'peekaboo-ctl@main.service' 2>/dev/null || true
  if [ "$EGRESS_REQUESTED" -eq 1 ]; then
    run systemctl enable --now "$EGRESS_SLICE_NAME"
  fi
  if [ "$WITH_UPDATER" -eq 1 ]; then
    run systemctl enable --now peekaboo-update.timer
  fi
  write_installer_state
  run_host_check 0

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
  Also enable clean stops at shutdown and reboot (the timer is still required
  to start the game again after boot):
    systemctl enable peekaboo-release-shutdown@<game>.<server>.service
  Configure the off-site backup hook in ${BACKUP_HOOK_CONF} and enable it:
    systemctl enable --now peekaboo-backup-hook.timer
EOF
  if [ "$OPERATOR_ACTIVE" -eq 1 ]; then
    cat <<EOF
  Operator ${INSTALLER_STATE[OPERATOR_USER]} reads game run folders through group
  ${OPERATOR_ACTIVE_GROUP} (mode 2750). That group never gets the server key,
  helper socket or Peekaboo data; make the game write its status file 0640.
EOF
  fi
  if [ "${INSTALLER_STATE[EGRESS_BLOCK]:-}" = "1" ]; then
    cat <<EOF
  Egress blocking is enabled (${EGRESS_SLICE_NAME}). Add to the game host's
  .env (for example /opt/game-host/.env), without editing it with this script:
    GAME_CGROUP_PARENT=${EGRESS_SLICE_NAME}
  Recreate the game container after setting it.
EOF
  fi
  if [ "$WITH_UPDATER" -eq 1 ]; then
    info "peekaboo-update.timer enabled; set PEEKABOO_CHANNEL in ${PROJECT_DIR}/.env to enable image updates"
  fi
}

do_uninstall() {
  preflight_uninstall

  local state_full="${ROOT_DIR}${UPDATE_STATE}"
  local installer_state_file="${state_full}/${INSTALLER_STATE_NAME}"
  local installer_state_existed=0
  if [ -f "$installer_state_file" ]; then
    installer_state_existed=1
  fi
  load_installer_state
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
    local shutdown_links_dir="${ROOT_DIR}${UNIT_DIR}/multi-user.target.wants"
    if [ -d "$shutdown_links_dir" ]; then
      for link in "$shutdown_links_dir"/peekaboo-release-shutdown@*.service; do
        [ -L "$link" ] || [ -e "$link" ] || continue
        name="$(basename -- "$link")"
        name="${name%.service}"
        name="${name#peekaboo-release-shutdown@}"
        systemctl disable --now "peekaboo-release-shutdown@${name}.service" 2>/dev/null || true
      done
    fi
  else
    warn "systemctl not available; units were removed without stopping them"
  fi

  # Remove only the groups and memberships recorded as created by the installer.
  local operator_group operator_user
  operator_group="${INSTALLER_STATE[OPERATOR_GROUP]:-}"
  operator_user="${INSTALLER_STATE[OPERATOR_USER]:-}"
  if [ -n "$operator_group" ] && [ -n "$operator_user" ] &&
    [ "${INSTALLER_STATE[OPERATOR_MEMBERSHIP]:-}" = "1" ]; then
    if remove_group_member "$operator_group" "$operator_user"; then
      unset 'INSTALLER_STATE[OPERATOR_MEMBERSHIP]'
    fi
  fi
  if [ -n "${INSTALLER_STATE[OPERATOR_GROUP_CREATED]:-}" ]; then
    operator_group="${INSTALLER_STATE[OPERATOR_GROUP_CREATED]}"
    if remove_group_if_unused "$operator_group"; then
      unset 'INSTALLER_STATE[OPERATOR_GROUP_CREATED]'
      if [ "${INSTALLER_STATE[OPERATOR_GROUP]:-}" = "$operator_group" ]; then
        unset 'INSTALLER_STATE[OPERATOR_GROUP]'
      fi
    fi
  fi
  # After uninstall the operator setting is not reapplied on a later install.
  unset 'INSTALLER_STATE[OPERATOR_USER]'
  if [ -z "${INSTALLER_STATE[OPERATOR_GROUP_CREATED]:-}" ]; then
    unset 'INSTALLER_STATE[OPERATOR_GROUP]'
  fi
  if [ -n "${INSTALLER_STATE[HELPER_GROUP_CREATED]:-}" ]; then
    if remove_group_if_unused "${INSTALLER_STATE[HELPER_GROUP_CREATED]}"; then
      unset 'INSTALLER_STATE[HELPER_GROUP_CREATED]'
    fi
  fi
  if [ "${INSTALLER_STATE[EGRESS_BLOCK]:-}" = "1" ]; then
    if command -v systemctl >/dev/null 2>&1; then
      systemctl disable "$EGRESS_SLICE_NAME" 2>/dev/null || true
    fi
    remove_file "${UNIT_DIR}/${EGRESS_SLICE_NAME}"
    remove_file "${UNIT_DIR}/multi-user.target.wants/${EGRESS_SLICE_NAME}"
    warn "removed ${EGRESS_SLICE_NAME}; clear GAME_CGROUP_PARENT in the game host's .env (for example /opt/game-host/.env) and recreate the game container"
    unset 'INSTALLER_STATE[EGRESS_BLOCK]'
  fi

  remove_file "${UNIT_DIR}/peekaboo-ctl.socket"
  remove_file "${UNIT_DIR}/peekaboo-ctl@.service"
  remove_file "${UNIT_DIR}/peekaboo-release@.service"
  remove_file "${UNIT_DIR}/peekaboo-release-tick@.timer"
  remove_file "${UNIT_DIR}/peekaboo-release-shutdown@.service"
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
  remove_file "$DEPLOY_LIB"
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
  local shutdown_links_dir="${ROOT_DIR}${UNIT_DIR}/multi-user.target.wants"
  if [ -d "$shutdown_links_dir" ]; then
    local link
    for link in "$shutdown_links_dir"/peekaboo-release-shutdown@*.service; do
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
    remove_file "${UPDATE_STATE}/${INSTALLER_STATE_NAME}"
    rmdir_if_empty "$ETC_DIR"
    info "removed adapter and release configs, ${UPDATE_CONF}, ${BACKUP_HOOK_CONF} and ${UPDATE_STATE}/${INSTALLER_STATE_NAME} (--purge-config)"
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

  if [ "$installer_state_existed" -eq 1 ] && [ "$PURGE_CONFIG" -eq 0 ] &&
    ! { [ "$remove_updater" -eq 1 ] && [ "$purge_state" -eq 1 ]; }; then
    write_installer_state
  fi

  if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload 2>/dev/null || true
  fi
  info "uninstalled Docker-host tools"
}

if [ "$CHECK" -eq 1 ]; then
  if run_host_check 1; then
    exit 0
  else
    exit 1
  fi
fi
if [ "$UNINSTALL" -eq 1 ]; then
  do_uninstall
else
  do_install
fi
