#!/usr/bin/env bash
# Update the Docker-host tools (peekaboo-ctl, release units, updater, installed
# deploy assets) from a published GitHub release.
#
# Usage: sudo deploy/update-host-tools.sh [options] VERSION
#
# Verifies the release tarball against the release's SHA256SUMS before changing
# anything. Config (/etc/peekaboo*, /etc/peekaboo-update.conf), release state
# (/var/lib/peekaboo-releases) and running games are never touched. The helper
# service may be restarted when peekaboo-ctl changes; an action in flight is
# interrupted and recovered by the release tick timer.
set -euo pipefail

readonly CTL_BIN="/usr/local/bin/peekaboo-ctl"
readonly UPDATE_BIN="/usr/local/sbin/peekaboo-update"
readonly UNIT_DIR="/etc/systemd/system"
readonly DEPLOY_DIR="/usr/local/lib/peekaboo/deploy"
readonly DEPLOY_LIB="/usr/local/lib/peekaboo/deploy/lib/common.sh"
readonly COMPOSE_DEST="/usr/local/lib/peekaboo/docker-compose.shared-network.yml"
readonly COMPOSE_HELPER_DEST="/usr/local/lib/peekaboo/docker-compose.helper.yml"
readonly SBIN_DIR="/usr/local/sbin"

ROOT_DIR=""
DRY_RUN=0
BASE_URL="${PEEKABOO_RELEASE_BASE_URL:-}"
REPO="${PEEKABOO_RELEASE_REPO:-ammunoz/peekaboo}"
ARCH="${PEEKABOO_RELEASE_ARCH:-}"
VERSION=""

usage() {
  cat <<'EOF'
Usage: sudo deploy/update-host-tools.sh [options] VERSION

Downloads peekaboo-VERSION-linux-ARCH.tar.gz and SHA256SUMS from the GitHub
release, verifies the checksum, and atomically updates peekaboo-ctl, the
release units, the Docker update tools when they are installed, the installed
deploy assets and /usr/local/sbin wrappers. Keeps configuration, releases and
holds, and never restarts a game.

Options:
  --base-url URL    override the download base URL (default GitHub releases;
                    env PEEKABOO_RELEASE_BASE_URL)
  --repo OWNER/REPO GitHub repository (default ammunoz/peekaboo; env
                    PEEKABOO_RELEASE_REPO)
  --dry-run         verify and print changes without writing to the host
  --root DIR        install into DIR instead of / (for tests; non-root allowed)
  -h, --help        show this help

Exit codes: 0 updated (or already current), 1 check or update failed,
2 wrong usage.
EOF
}

info() { printf '[peekaboo-update-host-tools] %s\n' "$*"; }
warn() { printf '[peekaboo-update-host-tools] WARNING: %s\n' "$*" >&2; }
die() {
  printf '[peekaboo-update-host-tools] ERROR: %s\n' "$*" >&2
  exit 1
}
usage_error() {
  printf '[peekaboo-update-host-tools] ERROR: %s\n' "$*" >&2
  usage >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --base-url)
      [ $# -ge 2 ] || usage_error "--base-url requires a value"
      BASE_URL="$2"
      shift 2
      ;;
    --base-url=*) BASE_URL="${1#*=}"; shift ;;
    --repo)
      [ $# -ge 2 ] || usage_error "--repo requires a value"
      REPO="$2"
      shift 2
      ;;
    --repo=*) REPO="${1#*=}"; shift ;;
    --root)
      [ $# -ge 2 ] || usage_error "--root requires a directory"
      ROOT_DIR="$2"
      shift 2
      ;;
    --root=*) ROOT_DIR="${1#*=}"; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h | --help)
      usage
      exit 0
      ;;
    --*) usage_error "unknown argument: $1" ;;
    *)
      [ -z "$VERSION" ] || usage_error "unexpected argument: $1"
      VERSION="$1"
      shift
      ;;
  esac
done

[ -n "$VERSION" ] || usage_error "VERSION is required"
VERSION="${VERSION#v}"
[[ "$VERSION" =~ ^[0-9A-Za-z][0-9A-Za-z._+-]*$ ]] || usage_error "invalid VERSION: $VERSION"
[[ "$REPO" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || usage_error "invalid --repo: $REPO"

if [ -n "$ROOT_DIR" ]; then
  ROOT_DIR="${ROOT_DIR%/}"
  [ -n "$ROOT_DIR" ] || ROOT_DIR="/"
  [ "$ROOT_DIR" != "/" ] || ROOT_DIR=""
  if [ -n "$ROOT_DIR" ]; then
    [ -d "$ROOT_DIR" ] || die "--root directory not found: $ROOT_DIR"
  fi
fi

if [ -z "$ROOT_DIR" ] && [ "$(id -u)" -ne 0 ]; then
  die "must be run as root (or use --dry-run, or --root DIR for tests)"
fi
for tool in curl tar sha256sum systemctl install cmp find sed awk mktemp; do
  command -v "$tool" >/dev/null 2>&1 || die "required tool not found: $tool"
done

if [ -z "$ARCH" ]; then
  case "$(uname -m)" in
    x86_64 | amd64) ARCH="amd64" ;;
    aarch64 | arm64) ARCH="arm64" ;;
    *) die "unsupported architecture: $(uname -m) (set PEEKABOO_RELEASE_ARCH)" ;;
  esac
fi
case "$ARCH" in
  amd64 | arm64) ;;
  *) die "unsupported architecture: $ARCH" ;;
esac

if [ -z "$BASE_URL" ]; then
  BASE_URL="https://github.com/${REPO}/releases/download/v${VERSION}"
fi
BASE_URL="${BASE_URL%/}"

tarball_name="peekaboo-${VERSION}-linux-${ARCH}.tar.gz"
stage_name="peekaboo-${VERSION}-linux-${ARCH}"

TMP_WORK="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-host-tools.XXXXXX")"
cleanup() { rm -rf -- "$TMP_WORK"; }
trap cleanup EXIT

info "downloading release v${VERSION} (${ARCH})"
curl -fsSL --retry 2 -o "${TMP_WORK}/SHA256SUMS" "${BASE_URL}/SHA256SUMS" ||
  die "could not download ${BASE_URL}/SHA256SUMS"
curl -fsSL --retry 2 -o "${TMP_WORK}/${tarball_name}" "${BASE_URL}/${tarball_name}" ||
  die "could not download ${BASE_URL}/${tarball_name}"

want_hash="$(
  awk -v name="${tarball_name}" '
    {
      n = $2
      sub(/^\*/, "", n)
      sub(/^.*\//, "", n)
      if (n == name) { print $1; exit }
    }
  ' "${TMP_WORK}/SHA256SUMS"
)"
[[ "$want_hash" =~ ^[0-9a-fA-F]{64}$ ]] ||
  die "SHA256SUMS has no valid entry for ${tarball_name}"
want_hash="${want_hash,,}"
actual_hash="$(sha256sum "${TMP_WORK}/${tarball_name}" | awk '{ print $1 }')"
actual_hash="${actual_hash,,}"
if [ "$actual_hash" != "$want_hash" ]; then
  die "sha256 mismatch for ${tarball_name}: got ${actual_hash}, expected ${want_hash}"
fi
info "sha256 ok: ${tarball_name}"

# Reject archives with absolute or parent-relative paths, links or special files.
members="$(tar -tzf "${TMP_WORK}/${tarball_name}")" ||
  die "could not read ${tarball_name}"
if printf '%s\n' "$members" | grep -E '(^/|^\.\./|/\.\./|/\.\.$|^\.\.$)' >/dev/null; then
  die "release archive has unsafe member paths"
fi
if tar -tvzf "${TMP_WORK}/${tarball_name}" | grep -E '^[^d-]' >/dev/null; then
  die "release archive contains links or special files"
fi
mkdir -p "${TMP_WORK}/extract"
tar -xzf "${TMP_WORK}/${tarball_name}" -C "${TMP_WORK}/extract" \
  --no-same-owner --no-same-permissions ||
  die "could not extract ${tarball_name}"
STAGE="${TMP_WORK}/extract/${stage_name}"
[ -d "$STAGE" ] || die "release archive has no ${stage_name} directory"
[ -f "${STAGE}/bin/peekaboo-ctl" ] || die "release archive has no bin/peekaboo-ctl"
# peekaboo-release-shutdown@.service runs the boot and shutdown verbs, so the
# unit and peekaboo-ctl binary must come from the same release.
for unit in peekaboo-release@.service peekaboo-release-tick@.timer peekaboo-release-shutdown@.service; do
  [ -f "${STAGE}/deploy/systemd/${unit}" ] ||
    die "release archive has no deploy/systemd/${unit}"
done

install_if_changed() {
  local src="$1" dest="$2" mode="$3" full tmp
  full="${ROOT_DIR}${dest}"
  if [ -f "$full" ] && cmp -s -- "$src" "$full"; then
    return 1
  fi
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '[dry-run] install %s -> %s (mode %s)\n' "$src" "$dest" "$mode"
    return 0
  fi
  mkdir -p -- "$(dirname -- "$full")"
  tmp="$(mktemp "${full}.XXXXXX")"
  if [ -z "$ROOT_DIR" ] && [ "$(id -u)" -eq 0 ]; then
    install -o root -g root -m "$mode" -- "$src" "$tmp" || {
      rm -f "$tmp"
      die "could not install ${dest}"
    }
  else
    install -m "$mode" -- "$src" "$tmp" || {
      rm -f "$tmp"
      die "could not install ${dest}"
    }
  fi
  mv -f -- "$tmp" "$full"
  info "updated ${dest}"
  return 0
}

install_symlink() {
  local target="$1" link="$2" full tmp
  full="${ROOT_DIR}${link}"
  if [ -L "$full" ] && [ "$(readlink -- "$full")" = "$target" ]; then
    return 1
  fi
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '[dry-run] symlink %s -> %s\n' "$link" "$target"
    return 0
  fi
  mkdir -p -- "$(dirname -- "$full")"
  tmp="${full}.peekaboo-new.$$"
  ln -sfn -- "$target" "$tmp"
  mv -Tf -- "$tmp" "$full"
  info "linked ${link} -> ${target}"
  return 0
}

changed_units=0
binary_changed=0

# peekaboo-ctl binary: install beside the target and rename atomically.
if install_if_changed "${STAGE}/bin/peekaboo-ctl" "$CTL_BIN" 0755; then
  binary_changed=1
fi

# Release units (required) and helper units (only when already installed).
# The shutdown unit needs the matching peekaboo-ctl boot/shutdown verbs; the
# archive delivers both together.
for unit in peekaboo-release@.service peekaboo-release-tick@.timer peekaboo-release-shutdown@.service; do
  if install_if_changed "${STAGE}/deploy/systemd/${unit}" "${UNIT_DIR}/${unit}" 0644; then
    changed_units=1
  fi
done
for unit in peekaboo-ctl.socket peekaboo-ctl@.service; do
  src="${STAGE}/deploy/systemd/${unit}"
  [ -f "$src" ] || continue
  full="${ROOT_DIR}${UNIT_DIR}/${unit}"
  if [ ! -f "$full" ]; then
    info "skipping ${unit} (not installed on this host)"
    continue
  fi
  if [ "$unit" = "peekaboo-ctl@.service" ]; then
    # Keep the numeric uid rendered by the native installer, if any.
    existing_uid="$(sed -n 's/.*--allow-uid[[:space:]]\{1,\}\([0-9][0-9]*\).*/\1/p' "$full" | head -n 1 || true)"
    if [ -n "$existing_uid" ] && grep -q '@PEEKABOO_UID@' "$src"; then
      rendered="${TMP_WORK}/rendered-${unit}"
      sed "s/@PEEKABOO_UID@/${existing_uid}/g" "$src" >"$rendered"
      src="$rendered"
    fi
  fi
  if install_if_changed "$src" "${UNIT_DIR}/${unit}" 0644; then
    changed_units=1
  fi
done

# Backup hook files: only update them when the host already has the backup
# hook and the release archive ships them. Never enable or restart its timer.
backup_hook_installed=0
if [ -f "${ROOT_DIR}${UNIT_DIR}/peekaboo-backup-hook.service" ] ||
  [ -f "${ROOT_DIR}${SBIN_DIR}/peekaboo-backup-hook" ]; then
  backup_hook_installed=1
fi
if [ "$backup_hook_installed" -eq 0 ]; then
  info "peekaboo-backup-hook is not installed on this host; skipping backup hook files"
elif [ ! -f "${STAGE}/deploy/docker/peekaboo-backup-hook" ] ||
  [ ! -f "${STAGE}/deploy/docker/peekaboo-backup-hook.service" ] ||
  [ ! -f "${STAGE}/deploy/docker/peekaboo-backup-hook.timer" ]; then
  warn "release archive has no backup hook files; skipping backup hook update"
else
  if install_if_changed "${STAGE}/deploy/docker/peekaboo-backup-hook" "${SBIN_DIR}/peekaboo-backup-hook" 0755; then
    :
  fi
  for unit in peekaboo-backup-hook.service peekaboo-backup-hook.timer; do
    if install_if_changed "${STAGE}/deploy/docker/${unit}" "${UNIT_DIR}/${unit}" 0644; then
      changed_units=1
    fi
  done
fi

# Updater files: only update them when the host already has the updater and
# the release archive ships them. Never create or overwrite its config.
updater_installed=0
if [ -f "${ROOT_DIR}${UNIT_DIR}/peekaboo-update.service" ] ||
  [ -f "${ROOT_DIR}${UPDATE_BIN}" ]; then
  updater_installed=1
fi
if [ "$updater_installed" -eq 0 ]; then
  info "peekaboo-update is not installed on this host; skipping updater files"
elif [ ! -f "${STAGE}/deploy/docker/peekaboo-update" ] ||
  [ ! -f "${STAGE}/deploy/docker/peekaboo-update.service" ] ||
  [ ! -f "${STAGE}/deploy/docker/peekaboo-update.timer" ]; then
  warn "release archive has no updater files; skipping updater update"
else
  if install_if_changed "${STAGE}/deploy/docker/peekaboo-update" "$UPDATE_BIN" 0755; then
    :
  fi
  for unit in peekaboo-update.service peekaboo-update.timer; do
    if install_if_changed "${STAGE}/deploy/docker/${unit}" "${UNIT_DIR}/${unit}" 0644; then
      changed_units=1
    fi
  done
fi

# Installed deploy assets (used by the /usr/local/sbin wrappers and for later
# installs). Only files that differ are replaced.
deploy_src="${STAGE}/deploy"
if [ -d "$deploy_src" ]; then
  while IFS= read -r src; do
    [ -n "$src" ] || continue
    rel="${src#"$deploy_src"/}"
    if [ -x "$src" ]; then
      mode=0755
    else
      mode=0644
    fi
    install_if_changed "$src" "${DEPLOY_DIR}/${rel}" "$mode" || true
  done < <(find "$deploy_src" -type f | sort)
  for script in install-docker-host.sh update-host-tools.sh; do
    if [ -f "${deploy_src}/${script}" ]; then
      if [ "$script" = "install-docker-host.sh" ]; then
        link_name="peekaboo-install-docker-host"
      else
        link_name="peekaboo-update-host-tools"
      fi
      install_symlink "${DEPLOY_DIR}/${script}" "${SBIN_DIR}/${link_name}" || true
    fi
  done
  if [ -f "${deploy_src}/lib/common.sh" ]; then
    install_if_changed "${deploy_src}/lib/common.sh" "$DEPLOY_LIB" 0644 || true
  else
    warn "release archive has no deploy/lib/common.sh; adapter add/remove cannot refresh helper paths"
  fi
else
  warn "release archive has no deploy/ tree; skipping deploy assets"
fi

install_compose_override() {
  local name="$1" dest="$2" src="" candidate
  for candidate in "${STAGE}/${name}" "${STAGE}/deploy/${name}"; do
    if [ -f "$candidate" ]; then
      src="$candidate"
      break
    fi
  done
  if [ -n "$src" ]; then
    install_if_changed "$src" "$dest" 0644 || true
  else
    info "release archive has no ${name}; keeping installed copy"
  fi
}
install_compose_override docker-compose.shared-network.yml "$COMPOSE_DEST"
install_compose_override docker-compose.helper.yml "$COMPOSE_HELPER_DEST"

if [ "$DRY_RUN" -eq 1 ]; then
  if [ "$changed_units" -eq 1 ]; then
    printf '+ systemctl daemon-reload\n'
  fi
  if [ "$binary_changed" -eq 1 ]; then
    printf '+ systemctl try-restart peekaboo-ctl@main.service\n'
  fi
  info "dry-run complete; nothing was written"
  exit 0
fi

if [ "$changed_units" -eq 1 ]; then
  systemctl daemon-reload
fi
if [ "$binary_changed" -eq 1 ]; then
  info "peekaboo-ctl changed; restarting peekaboo-ctl@main.service if active (an action in flight is interrupted and recovered by the release tick)"
  systemctl try-restart 'peekaboo-ctl@main.service' ||
    warn "could not restart peekaboo-ctl@main.service; check systemctl status peekaboo-ctl@main.service"
fi
info "done"
