#!/usr/bin/env bash
# Peekaboo uninstaller. Stops and disables the units and removes installed
# programs, units, tmpfiles, nftables guard and Caddy telemetry fragment.
# Data and configuration are kept unless --purge is given.
set -euo pipefail

DRY_RUN=0
PURGE=0
PEEKABOO_USER="peekaboo"
PREFIX="/opt/peekaboo"
ETC_DIR="/etc/peekaboo"
DATA_DIR="/var/lib/peekaboo"
BACKUP_DIR="/var/backups/peekaboo"
BACKUP_HOOK_BIN="/usr/local/sbin/peekaboo-backup-hook"
BACKUP_HOOK_CONF="/etc/peekaboo-backup-hook.conf"
BACKUP_HOOK_STATE="/var/lib/peekaboo-backup-hook"
BACKUP_HOOK_STATUS="/var/lib/peekaboo-update/backup-hook.json"
UNIT_DIR="/etc/systemd/system"
CADDYFILE="/etc/caddy/Caddyfile"
CADDY_FRAGMENT="/etc/caddy/conf.d/peekaboo.caddy"
CADDY_ENV_DROPIN="${UNIT_DIR}/caddy.service.d/10-peekaboo-telemetry-host.conf"
NFT_DEST="/etc/nftables.d/peekaboo.nft"
TMPFILES_DEST="/usr/lib/tmpfiles.d/peekaboo.conf"
DEPLOY_LIB_DIR="/usr/local/lib/peekaboo/deploy/lib"

usage() {
	cat <<'EOF'
Usage: sudo deploy/uninstall.sh [--purge] [--dry-run]

  --purge    also delete /etc/peekaboo, /etc/peekaboo-backup-hook.conf,
             /var/lib/peekaboo, /var/backups/peekaboo, /run/peekaboo-ctl
             and the peekaboo system user/group
  --dry-run  print actions without changing the host
  -h, --help show this help

Tailscale Serve configuration is left untouched; remove it with
`tailscale serve reset` if Peekaboo is gone for good.
EOF
}

info() { printf '[peekaboo-uninstall] %s\n' "$*"; }
warn() { printf '[peekaboo-uninstall] WARNING: %s\n' "$*" >&2; }

run() {
	printf '+'
	printf ' %q' "$@"
	printf '\n'
	if [ "$DRY_RUN" -eq 0 ]; then
		"$@"
	fi
}

while [ $# -gt 0 ]; do
	case "$1" in
		--purge) PURGE=1; shift ;;
		--dry-run) DRY_RUN=1; shift ;;
		-h | --help)
			usage
			exit 0
			;;
		*) printf 'unknown argument: %s\n' "$1" >&2; usage >&2; exit 2 ;;
	esac
done

if [ "$DRY_RUN" -eq 0 ] && [ "$(id -u)" -ne 0 ]; then
	printf '[peekaboo-uninstall] ERROR: must be run as root (or use --dry-run)\n' >&2
	exit 1
fi

# Stop and disable units (ignore units that were never installed).
if [ "$DRY_RUN" -eq 1 ]; then
	printf '+ systemctl disable --now peekaboo.service peekaboo-firewall.service peekaboo-backup.timer peekaboo-backup-hook.timer peekaboo-ctl.socket\n'
	printf '+ systemctl stop peekaboo-ctl@main.service peekaboo-backup-hook.service\n'
else
	systemctl disable --now peekaboo.service peekaboo-firewall.service peekaboo-backup.timer peekaboo-backup-hook.timer peekaboo-ctl.socket 2>/dev/null || true
	systemctl stop 'peekaboo-ctl@main.service' peekaboo-backup-hook.service 2>/dev/null || true
fi

# Files installed by deploy/install.sh.
for f in \
	"${UNIT_DIR}/peekaboo.service" \
	"${UNIT_DIR}/peekaboo-firewall.service" \
	"${UNIT_DIR}/peekaboo-ctl.socket" \
	"${UNIT_DIR}/peekaboo-ctl@.service" \
	"${UNIT_DIR}/peekaboo-backup.service" \
	"${UNIT_DIR}/peekaboo-backup.timer" \
	"${UNIT_DIR}/peekaboo-backup-hook.service" \
	"${UNIT_DIR}/peekaboo-backup-hook.timer" \
	"${TMPFILES_DEST}" \
	"${NFT_DEST}" \
	"${CADDY_FRAGMENT}" \
	"${CADDY_ENV_DROPIN}"; do
	if [ -e "$f" ] || [ -L "$f" ]; then
		run rm -f "$f"
	fi
done
rm -f "${UNIT_DIR}/peekaboo-ctl@.service.d/10-readwrite-paths.conf" 2>/dev/null || true
for d in "${UNIT_DIR}/peekaboo-ctl@.service.d" "${UNIT_DIR}/caddy.service.d"; do
	if [ -d "$d" ]; then
		if [ "$DRY_RUN" -eq 1 ]; then
			printf '+ rmdir --ignore-fail-on-non-empty %q\n' "$d"
		else
			rmdir --ignore-fail-on-non-empty "$d" 2>/dev/null || true
		fi
	fi
done

run rm -f "${PREFIX}/bin/peekaboo" "${PREFIX}/bin/peekaboo-ctl" "$BACKUP_HOOK_BIN"
run rm -f "${DEPLOY_LIB_DIR}/common.sh"
for d in "$DEPLOY_LIB_DIR" "/usr/local/lib/peekaboo/deploy" "/usr/local/lib/peekaboo"; do
	if [ -d "$d" ]; then
		if [ "$DRY_RUN" -eq 1 ]; then
			printf '+ rmdir --ignore-fail-on-non-empty %q\n' "$d"
		else
			rmdir --ignore-fail-on-non-empty "$d" 2>/dev/null || true
		fi
	fi
done
run rm -rf "$BACKUP_HOOK_STATE"
run rm -f "$BACKUP_HOOK_STATUS"
if [ -d "$(dirname "$BACKUP_HOOK_STATUS")" ]; then
	if [ "$DRY_RUN" -eq 1 ]; then
		printf '+ rmdir --ignore-fail-on-non-empty %q\n' "$(dirname "$BACKUP_HOOK_STATUS")"
	else
		rmdir --ignore-fail-on-non-empty "$(dirname "$BACKUP_HOOK_STATUS")" 2>/dev/null || true
	fi
fi
if [ -d "${PREFIX}/bin" ]; then
	if [ "$DRY_RUN" -eq 1 ]; then
		printf '+ rmdir --ignore-fail-on-non-empty %q\n' "${PREFIX}/bin"
	else
		rmdir --ignore-fail-on-non-empty "${PREFIX}/bin" 2>/dev/null || true
	fi
fi
if [ "$PURGE" -eq 1 ]; then
	run rm -rf "${PREFIX}"
else
	if [ -d "$PREFIX" ]; then
		if [ "$DRY_RUN" -eq 1 ]; then
			printf '+ rmdir --ignore-fail-on-non-empty %q\n' "$PREFIX"
		else
			rmdir --ignore-fail-on-non-empty "$PREFIX" 2>/dev/null || true
		fi
	fi
fi

# nftables table.
if command -v nft >/dev/null 2>&1; then
	run nft delete table inet peekaboo || true
else
	warn "nft not found; remove the inet peekaboo table manually if it was loaded"
fi

# Caddyfile created from scratch by the installer is marked; leave user files alone.
if [ -f "$CADDYFILE" ] && grep -q '^# Managed by the Peekaboo installer' "$CADDYFILE"; then
	run rm -f "$CADDYFILE"
else
	if [ -f "$CADDYFILE" ]; then
		warn "kept ${CADDYFILE} (not created by the installer); remove the '/etc/caddy/conf.d/*.caddy' import yourself if unused"
	fi
fi

if [ "$PURGE" -eq 1 ]; then
	run rm -rf "${ETC_DIR}" "${DATA_DIR}" "${BACKUP_DIR}" /run/peekaboo-ctl
	run rm -f "$BACKUP_HOOK_CONF"
	if id "$PEEKABOO_USER" >/dev/null 2>&1; then
		run userdel "$PEEKABOO_USER"
	fi
	if getent group "$PEEKABOO_USER" >/dev/null 2>&1; then
		run groupdel "$PEEKABOO_USER"
	fi
else
	info "kept ${ETC_DIR}, ${DATA_DIR} and ${BACKUP_DIR} (use --purge to remove them)"
fi

if [ "$DRY_RUN" -eq 1 ]; then
	printf '+ systemctl daemon-reload\n'
	printf '+ systemctl reload-or-restart caddy (if active)\n'
else
	systemctl daemon-reload
	if systemctl is-active --quiet caddy 2>/dev/null && [ -f "$CADDYFILE" ]; then
		systemctl reload caddy || warn "caddy reload failed; check systemctl status caddy"
	fi
fi

info "done. Tailscale Serve was not touched; use 'tailscale serve reset' to remove it."
