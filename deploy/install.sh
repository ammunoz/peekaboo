#!/usr/bin/env bash
# Peekaboo installer for a single Ubuntu/Debian VPS (systemd, Caddy, nftables,
# Tailscale). Idempotent: safe to re-run with the same flags.
#
# Never run against a production host without reading docs/guides/deployment.md.
# Supports --dry-run, which only prints the actions it would take.
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
readonly SCRIPT_DIR

readonly PEEKABOO_USER="peekaboo"
readonly PREFIX="/opt/peekaboo"
readonly ETC_DIR="/etc/peekaboo"
readonly ADAPTERS_DIR="${ETC_DIR}/adapters.d"
readonly DATA_DIR="/var/lib/peekaboo"
readonly BACKUP_DIR="/var/backups/peekaboo"
readonly UNIT_DIR="/etc/systemd/system"
readonly CADDYFILE="/etc/caddy/Caddyfile"
readonly CADDY_FRAGMENT_DIR="/etc/caddy/conf.d"
readonly CADDY_FRAGMENT="${CADDY_FRAGMENT_DIR}/peekaboo.caddy"
readonly NFT_DEST="/etc/nftables.d/peekaboo.nft"
readonly TMPFILES_DEST="/usr/lib/tmpfiles.d/peekaboo.conf"
readonly CADDY_ENV_DROPIN="${UNIT_DIR}/caddy.service.d/10-peekaboo-telemetry-host.conf"
readonly CTL_RW_DROPIN_DIR="${UNIT_DIR}/peekaboo-ctl@.service.d"
readonly CTL_RW_DROPIN="${CTL_RW_DROPIN_DIR}/10-readwrite-paths.conf"

BINS_DIR=""
SHA256_FILE=""
TELEMETRY_HOST=""
TAILSCALE_HOST=""
TAILSCALE_AUTHKEY_FILE=""
SKIP_TAILSCALE=0
SKIP_CADDY=0
NON_INTERACTIVE=0
DRY_RUN=0

declare -a ADMIN_LOGINS=()
declare -a ADMIN_GAMES=()
declare -a ADMIN_ROLES=()

usage() {
	cat <<'EOF'
Usage: sudo deploy/install.sh --bins DIR [options]

Required:
  --bins DIR              directory containing the built 'peekaboo' and
                          'peekaboo-ctl' binaries
  --tailscale-host HOST   exact Host browsers use through Tailscale Serve,
                          e.g. vps.example.ts.net:8443 (required for a new
                          /etc/peekaboo/peekaboo.toml; reused when it exists)
  --telemetry-host HOST   public site address for the Caddy telemetry snippet,
                          e.g. telemetry.example.com (unless --skip-caddy)

Options:
  --sha256 FILE           sha256sum-style file with hashes for both binaries
  --admin SPEC            grant an admin (repeatable). SPEC is
                          LOGIN (owner on "*"), LOGIN:ROLE (owner) or
                          LOGIN:ROLE@GAME (viewer|moderator|operator|owner).
                          Rewrites /etc/peekaboo/roles.toml when given.
  --tailscale-authkey-file FILE
                          run 'tailscale up --auth-key=file:FILE' (the key is
                          never put on the command line) and then enable
                          'tailscale serve --bg --https=8443 http://127.0.0.1:8787'
  --skip-tailscale        do not check for or configure Tailscale
  --skip-caddy            do not install the Caddy telemetry snippet
  --non-interactive       never prompt for input
  --dry-run               print actions without changing the host
  -h, --help              show this help

The installer never installs a game, never rewrites an existing Caddyfile, and
never uses sudo from Peekaboo. Run tailscale setup separately when no auth key
file is given.
EOF
}

info() { printf '[peekaboo-install] %s\n' "$*"; }
warn() { printf '[peekaboo-install] WARNING: %s\n' "$*" >&2; }
die() {
	printf '[peekaboo-install] ERROR: %s\n' "$*" >&2
	exit 1
}

run() {
	printf '+'
	printf ' %q' "$@"
	printf '\n'
	if [ "$DRY_RUN" -eq 0 ]; then
		"$@"
	fi
}

write_text_file() {
	local dest="$1" mode="$2" owner="$3" group="$4" content="$5"
	if [ "$DRY_RUN" -eq 1 ]; then
		printf '[dry-run] write %s (mode %s, %s:%s)\n' "$dest" "$mode" "$owner" "$group"
		return 0
	fi
	local tmp
	tmp="$(mktemp "${TMPDIR:-/tmp}/peekaboo-install.XXXXXX")"
	printf '%s' "$content" >"$tmp"
	chown "${owner}:${group}" "$tmp"
	chmod "$mode" "$tmp"
	mv -f "$tmp" "$dest"
}

install_file() {
	local src="$1" dest="$2" mode="$3" owner="$4" group="$5"
	run install -o "$owner" -g "$group" -m "$mode" "$src" "$dest"
}

valid_host() {
	local h="$1"
	[[ "$h" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$ ]]
}

parse_admin_spec() {
	local spec="$1"
	local login role game
	if [[ "$spec" == *:* ]]; then
		login="${spec%:*}"
		local rest="${spec##*:}"
		if [[ "$rest" == *@* ]]; then
			role="${rest%@*}"
			game="${rest##*@}"
		else
			role="$rest"
			game="*"
		fi
	else
		login="$spec"
		role="owner"
		game="*"
	fi
	[ -n "$login" ] || die "invalid --admin '$spec': empty login"
	if [[ ! "$login" =~ ^[^\"\\[:space:]]+$ ]]; then
		die "invalid --admin '$spec': login must not contain whitespace, quotes or backslashes"
	fi
	case "$role" in
		viewer | moderator | operator | owner) ;;
		*) die "invalid --admin '$spec': role must be viewer|moderator|operator|owner" ;;
	esac
	if [ "$game" = "*" ]; then
		[ "$role" = "owner" ] || die "invalid --admin '$spec': game \"*\" requires role owner; use LOGIN:${role}@GAME"
	else
		[[ "$game" =~ ^[a-z][a-z0-9-]{1,31}$ ]] || die "invalid --admin '$spec': invalid game id '$game'"
	fi
	ADMIN_LOGINS+=("$login")
	ADMIN_GAMES+=("$game")
	ADMIN_ROLES+=("$role")
}

while [ $# -gt 0 ]; do
	case "$1" in
		--bins)
			[ $# -ge 2 ] || die "--bins requires a directory"
			BINS_DIR="$2"
			shift 2
			;;
		--bins=*) BINS_DIR="${1#*=}"; shift ;;
		--sha256)
			[ $# -ge 2 ] || die "--sha256 requires a file"
			SHA256_FILE="$2"
			shift 2
			;;
		--sha256=*) SHA256_FILE="${1#*=}"; shift ;;
		--telemetry-host)
			[ $# -ge 2 ] || die "--telemetry-host requires a value"
			TELEMETRY_HOST="$2"
			shift 2
			;;
		--telemetry-host=*) TELEMETRY_HOST="${1#*=}"; shift ;;
		--tailscale-host)
			[ $# -ge 2 ] || die "--tailscale-host requires a value"
			TAILSCALE_HOST="$2"
			shift 2
			;;
		--tailscale-host=*) TAILSCALE_HOST="${1#*=}"; shift ;;
		--admin)
			[ $# -ge 2 ] || die "--admin requires a value"
			parse_admin_spec "$2"
			shift 2
			;;
		--admin=*) parse_admin_spec "${1#*=}"; shift ;;
		--tailscale-authkey-file)
			[ $# -ge 2 ] || die "--tailscale-authkey-file requires a path"
			TAILSCALE_AUTHKEY_FILE="$2"
			shift 2
			;;
		--tailscale-authkey-file=*) TAILSCALE_AUTHKEY_FILE="${1#*=}"; shift ;;
		--skip-tailscale) SKIP_TAILSCALE=1; shift ;;
		--skip-caddy) SKIP_CADDY=1; shift ;;
		--non-interactive) NON_INTERACTIVE=1; shift ;;
		--dry-run) DRY_RUN=1; shift ;;
		-h | --help)
			usage
			exit 0
			;;
		*) die "unknown argument: $1 (see --help)" ;;
	esac
done

# ---------------------------------------------------------------------------
# Preflight: check everything possible before touching the host.
# ---------------------------------------------------------------------------

if [ "$DRY_RUN" -eq 0 ] && [ "$(id -u)" -ne 0 ]; then
	die "must be run as root (or use --dry-run)"
fi

[ -n "$BINS_DIR" ] || die "--bins DIR is required"
[ -d "$BINS_DIR" ] || die "--bins directory not found: $BINS_DIR"
for bin in peekaboo peekaboo-ctl; do
	[ -f "${BINS_DIR}/${bin}" ] || die "missing binary: ${BINS_DIR}/${bin}"
done

if [ -n "$SHA256_FILE" ]; then
	[ -r "$SHA256_FILE" ] || die "--sha256 file not readable: $SHA256_FILE"
	declare -A want_hash=()
	while IFS= read -r line || [ -n "$line" ]; do
		line="${line%$'\r'}"
		[[ -z "$line" || "$line" == \#* ]] && continue
		read -r hash name _ <<<"$line" || true
		[ -n "$hash" ] && [ -n "$name" ] || die "malformed line in $SHA256_FILE: $line"
		[[ "$hash" =~ ^[0-9a-fA-F]{64}$ ]] || die "malformed sha256 in $SHA256_FILE: $hash"
		base="${name##*/}"
		base="${base#\*}"
		want_hash["$base"]="${hash,,}"
	done <"$SHA256_FILE"
	for bin in peekaboo peekaboo-ctl; do
		want="${want_hash[$bin]:-}"
		[ -n "$want" ] || die "$SHA256_FILE has no entry for $bin"
		actual="$(sha256sum "${BINS_DIR}/${bin}" | awk '{print $1}')"
		actual="${actual,,}"
		[ "$actual" = "$want" ] || die "sha256 mismatch for ${bin}: got ${actual}, expected ${want}"
		info "sha256 ok: ${bin}"
	done
	unset want_hash
fi

if [ -z "$TAILSCALE_HOST" ]; then
	if [ -f "${ETC_DIR}/peekaboo.toml" ]; then
		TAILSCALE_HOST="$(sed -n 's/^[[:space:]]*tailscale_host[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' "${ETC_DIR}/peekaboo.toml" | head -n 1 || true)"
	fi
	[ -n "$TAILSCALE_HOST" ] || die "--tailscale-host is required for a new install (for example vps.example.ts.net:8443)"
fi
valid_host "$TAILSCALE_HOST" || die "invalid --tailscale-host '$TAILSCALE_HOST' (expected host[:port], no scheme or path)"

if [ "$SKIP_TAILSCALE" -eq 0 ] && ! command -v tailscale >/dev/null 2>&1; then
	cat >&2 <<'EOF'
[peekaboo-install] ERROR: 'tailscale' is not installed.

Install it from Tailscale's official, version-pinned Ubuntu repository (do not
pipe curl into a shell):

  . /etc/os-release
  curl -fsSL "https://pkgs.tailscale.com/stable/ubuntu/${VERSION_CODENAME}.noarmor.gpg" \
    | sudo tee /usr/share/keyrings/tailscale-archive-keyring.gpg >/dev/null
  curl -fsSL "https://pkgs.tailscale.com/stable/ubuntu/${VERSION_CODENAME}.tailscale-keyring.list" \
    | sudo tee /etc/apt/sources.list.d/tailscale.list >/dev/null
  sudo apt-get update && sudo apt-get install -y tailscale

Then re-run this installer. Pass --skip-tailscale to install Peekaboo without
configuring Tailscale now.
EOF
	exit 1
fi

if [ "$SKIP_CADDY" -eq 0 ]; then
	command -v caddy >/dev/null 2>&1 || die "caddy is not installed; install Caddy 2 or pass --skip-caddy"
	[ -n "$TELEMETRY_HOST" ] || die "--telemetry-host is required unless --skip-caddy is given"
	valid_host "$TELEMETRY_HOST" || die "invalid --telemetry-host '$TELEMETRY_HOST' (expected host[:port], no scheme or path)"
	if [ -f "$CADDYFILE" ]; then
		if ! grep -Eq '^[[:space:]]*import[[:space:]]+/etc/caddy/conf\.d/\*\.caddy([[:space:]]*(#.*)?)?$' "$CADDYFILE"; then
			die "existing ${CADDYFILE} does not import /etc/caddy/conf.d/*.caddy. Add that line to your Caddyfile yourself (this installer never rewrites an existing Caddyfile) and re-run."
		fi
	fi
fi

command -v nft >/dev/null 2>&1 || die "nft is not installed; install nftables and re-run"
command -v systemctl >/dev/null 2>&1 || die "systemctl is not available; this installer requires systemd"

for f in \
	"${SCRIPT_DIR}/systemd/peekaboo.service" \
	"${SCRIPT_DIR}/systemd/peekaboo-firewall.service" \
	"${SCRIPT_DIR}/systemd/peekaboo-ctl@.service" \
	"${SCRIPT_DIR}/systemd/peekaboo-ctl.socket" \
	"${SCRIPT_DIR}/systemd/peekaboo-backup.service" \
	"${SCRIPT_DIR}/systemd/peekaboo-backup.timer" \
	"${SCRIPT_DIR}/tmpfiles/peekaboo.conf" \
	"${SCRIPT_DIR}/nftables/peekaboo.nft" \
	"${SCRIPT_DIR}/caddy/peekaboo.caddy" \
	"${SCRIPT_DIR}/peekaboo.toml.example" \
	"${SCRIPT_DIR}/roles.toml.example"; do
	[ -f "$f" ] || die "missing installer asset: $f"
done

if [ -n "$TAILSCALE_AUTHKEY_FILE" ] && [ "$SKIP_TAILSCALE" -eq 0 ]; then
	[ -r "$TAILSCALE_AUTHKEY_FILE" ] || die "tailscale auth key file not readable: $TAILSCALE_AUTHKEY_FILE"
	if [ "$DRY_RUN" -eq 0 ]; then
		key_mode="$(stat -c '%a' "$TAILSCALE_AUTHKEY_FILE")"
		if [ "$key_mode" != "600" ] && [ "$key_mode" != "400" ]; then
			warn "auth key file ${TAILSCALE_AUTHKEY_FILE} has mode ${key_mode}; chmod 600 is recommended"
		fi
	fi
fi

if [ "$SKIP_CADDY" -eq 0 ] && [ "$NON_INTERACTIVE" -eq 0 ] && [ "$DRY_RUN" -eq 0 ] && [ -t 0 ] && [ ! -f "${ETC_DIR}/roles.toml" ] && [ "${#ADMIN_LOGINS[@]}" -eq 0 ]; then
	read -r -p "Admin Tailscale login (blank to keep default deny): " admin_answer || true
	if [ -n "${admin_answer:-}" ]; then
		parse_admin_spec "$admin_answer"
	fi
fi

# ---------------------------------------------------------------------------
# System user and group
# ---------------------------------------------------------------------------

if ! getent group "$PEEKABOO_USER" >/dev/null 2>&1; then
	run groupadd --system "$PEEKABOO_USER"
fi
if ! id "$PEEKABOO_USER" >/dev/null 2>&1; then
	run useradd --system --gid "$PEEKABOO_USER" --home-dir "$DATA_DIR" \
		--no-create-home --shell /usr/sbin/nologin --comment "Peekaboo LiveOps" "$PEEKABOO_USER"
fi
PEEKABOO_UID="$(id -u "$PEEKABOO_USER" 2>/dev/null || true)"
PEEKABOO_GID="$(id -g "$PEEKABOO_USER" 2>/dev/null || true)"
if [ -z "$PEEKABOO_UID" ]; then
	PEEKABOO_UID="<${PEEKABOO_USER}-uid>"
	PEEKABOO_GID="<${PEEKABOO_USER}-gid>"
fi
info "peekaboo uid=${PEEKABOO_UID} gid=${PEEKABOO_GID}"

# ---------------------------------------------------------------------------
# Directories
# ---------------------------------------------------------------------------

run install -d -o root -g root -m 0755 "${PREFIX}/bin"
run install -d -o root -g "$PEEKABOO_USER" -m 0750 "$ETC_DIR"
run install -d -o root -g root -m 0755 "$ADAPTERS_DIR"
run install -d -o "$PEEKABOO_USER" -g "$PEEKABOO_USER" -m 0700 "$DATA_DIR"
run install -d -o "$PEEKABOO_USER" -g "$PEEKABOO_USER" -m 0700 "$BACKUP_DIR"

# tmpfiles owns /run/peekaboo-ctl and keeps directory modes consistent at boot.
install_file "${SCRIPT_DIR}/tmpfiles/peekaboo.conf" "$TMPFILES_DEST" 0644 root root
if [ "$DRY_RUN" -eq 1 ]; then
	printf '+ systemd-tmpfiles --create %s\n' "$TMPFILES_DEST"
else
	systemd-tmpfiles --create "$TMPFILES_DEST"
fi

# ---------------------------------------------------------------------------
# Binaries (atomic replace inside /opt/peekaboo/bin)
# ---------------------------------------------------------------------------

for bin in peekaboo peekaboo-ctl; do
	if [ "$DRY_RUN" -eq 1 ]; then
		printf '+ install -o root -g root -m 0755 %q %q\n' "${BINS_DIR}/${bin}" "${PREFIX}/bin/${bin}"
	else
		tmp_bin="${PREFIX}/bin/.${bin}.new"
		install -o root -g root -m 0755 "${BINS_DIR}/${bin}" "$tmp_bin"
		mv -f "$tmp_bin" "${PREFIX}/bin/${bin}"
	fi
done

# ---------------------------------------------------------------------------
# Configuration, roles, adapters directory
# ---------------------------------------------------------------------------

if [ ! -f "${ETC_DIR}/peekaboo.toml" ]; then
	config_content="$(cat "${SCRIPT_DIR}/peekaboo.toml.example")"
	config_content="${config_content//vps.example.ts.net:8443/${TAILSCALE_HOST}}"
	write_text_file "${ETC_DIR}/peekaboo.toml" 0640 root "$PEEKABOO_USER" "${config_content}"$'\n'
	info "created ${ETC_DIR}/peekaboo.toml"
else
	info "keeping existing ${ETC_DIR}/peekaboo.toml"
	run chown "root:${PEEKABOO_USER}" "${ETC_DIR}/peekaboo.toml"
	run chmod 0640 "${ETC_DIR}/peekaboo.toml"
fi

if [ "${#ADMIN_LOGINS[@]}" -gt 0 ]; then
	roles_content=$'# Peekaboo role grants. Written by deploy/install.sh --admin.\n# Root-edited; default deny. See deploy/roles.toml.example for the format.\n'
	for i in "${!ADMIN_LOGINS[@]}"; do
		roles_content+=$'\n[[grant]]\n'
		roles_content+="login = \"${ADMIN_LOGINS[$i]}\""$'\n'
		roles_content+="game = \"${ADMIN_GAMES[$i]}\""$'\n'
		roles_content+="role = \"${ADMIN_ROLES[$i]}\""$'\n'
	done
	write_text_file "${ETC_DIR}/roles.toml" 0640 root "$PEEKABOO_USER" "$roles_content"
	info "wrote ${ETC_DIR}/roles.toml (${#ADMIN_LOGINS[@]} grant(s))"
elif [ -f "${ETC_DIR}/roles.toml" ]; then
	info "keeping existing ${ETC_DIR}/roles.toml"
	run chown "root:${PEEKABOO_USER}" "${ETC_DIR}/roles.toml"
	run chmod 0640 "${ETC_DIR}/roles.toml"
else
	roles_content=$'# Peekaboo role grants. Default deny: add [[grant]] entries like\n# deploy/roles.toml.example, or re-run deploy/install.sh --admin LOGIN[:ROLE].\n'
	write_text_file "${ETC_DIR}/roles.toml" 0640 root "$PEEKABOO_USER" "$roles_content"
	warn "no --admin given: wrote ${ETC_DIR}/roles.toml with default deny (nobody can sign in yet)"
fi

# The roles and main config files are root:peekaboo 0640: root edits them, the
# peekaboo user can read them, and no other local user can.

# ---------------------------------------------------------------------------
# systemd units
# ---------------------------------------------------------------------------

install_file "${SCRIPT_DIR}/systemd/peekaboo.service" "${UNIT_DIR}/peekaboo.service" 0644 root root
install_file "${SCRIPT_DIR}/systemd/peekaboo-firewall.service" "${UNIT_DIR}/peekaboo-firewall.service" 0644 root root
install_file "${SCRIPT_DIR}/systemd/peekaboo-ctl.socket" "${UNIT_DIR}/peekaboo-ctl.socket" 0644 root root
install_file "${SCRIPT_DIR}/systemd/peekaboo-backup.service" "${UNIT_DIR}/peekaboo-backup.service" 0644 root root
install_file "${SCRIPT_DIR}/systemd/peekaboo-backup.timer" "${UNIT_DIR}/peekaboo-backup.timer" 0644 root root

ctl_unit_content="$(sed "s/@PEEKABOO_UID@/${PEEKABOO_UID}/g" "${SCRIPT_DIR}/systemd/peekaboo-ctl@.service")"$'\n'
write_text_file "${UNIT_DIR}/peekaboo-ctl@.service" 0644 root root "$ctl_unit_content"

# Collect adapter paths: hold_file/native_lock directories (the helper creates
# and removes the files there) and writable_paths entries.
collect_adapter_paths() {
	local f
	[ -d "$ADAPTERS_DIR" ] || return 0
	for f in "$ADAPTERS_DIR"/*.toml; do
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

ctl_readwrite="/run/peekaboo-ctl"
if [ -d "$ADAPTERS_DIR" ]; then
	while IFS= read -r p; do
		[ -n "$p" ] || continue
		case "$p" in
			/*) ;;
			*)
				warn "ignoring non-absolute adapter path: $p"
				continue
				;;
		esac
		if [[ "$p" =~ [[:space:]] ]]; then
			warn "ignoring adapter path containing whitespace: $p"
			continue
		fi
		if [ -e "$p" ]; then
			rp="$p"
		else
			# "-" keeps systemd happy if the path does not exist yet.
			rp="-$p"
		fi
		case " ${ctl_readwrite} " in
			*" ${rp} "*) ;;
			*) ctl_readwrite="${ctl_readwrite} ${rp}" ;;
		esac
	done < <(collect_adapter_paths | sort -u)
fi
rw_content=$'# Generated by deploy/install.sh; rewritten from /etc/peekaboo/adapters.d/*.toml.\n[Service]\nReadWritePaths='"${ctl_readwrite}"$'\n'
run install -d -o root -g root -m 0755 "$CTL_RW_DROPIN_DIR"
write_text_file "$CTL_RW_DROPIN" 0644 root root "$rw_content"
info "peekaboo-ctl ReadWritePaths: ${ctl_readwrite}"

# ---------------------------------------------------------------------------
# nftables guard for the admin listener
# ---------------------------------------------------------------------------

run install -d -o root -g root -m 0755 /etc/nftables.d
install_file "${SCRIPT_DIR}/nftables/peekaboo.nft" "$NFT_DEST" 0644 root root
if [ "$DRY_RUN" -eq 1 ]; then
	printf '+ nft -c -f %s\n' "$NFT_DEST"
	printf '+ systemctl daemon-reload\n'
	printf '+ systemctl enable peekaboo-firewall.service\n'
	printf '+ systemctl restart peekaboo-firewall.service\n'
else
	nft -c -f "$NFT_DEST"
	systemctl daemon-reload
	systemctl enable peekaboo-firewall.service
	systemctl restart peekaboo-firewall.service
fi
if systemctl is-enabled --quiet nftables.service 2>/dev/null; then
	warn "nftables.service is enabled: reloading it, or running 'nft -f /etc/nftables.conf', removes the Peekaboo guard until 'systemctl restart peekaboo-firewall.service'"
fi

# ---------------------------------------------------------------------------
# Caddy telemetry snippet
# ---------------------------------------------------------------------------

if [ "$SKIP_CADDY" -eq 1 ]; then
	info "skipping Caddy telemetry fragment (--skip-caddy)"
else
	run install -d -o root -g root -m 0755 /etc/caddy "$CADDY_FRAGMENT_DIR"
	if [ ! -f "$CADDYFILE" ]; then
		caddyfile_content=$'# Managed by the Peekaboo installer (deploy/install.sh).\n# Site blocks live in /etc/caddy/conf.d/*.caddy; do not duplicate imports.\nimport /etc/caddy/conf.d/*.caddy\n'
		write_text_file "$CADDYFILE" 0644 root root "$caddyfile_content"
		info "created ${CADDYFILE}"
	else
		info "keeping existing ${CADDYFILE} (verified it imports /etc/caddy/conf.d/*.caddy)"
	fi

	caddy_backup=""
	if [ -f "$CADDY_FRAGMENT" ] && [ "$DRY_RUN" -eq 0 ]; then
		caddy_backup="$(mktemp "${TMPDIR:-/tmp}/peekaboo-caddy.XXXXXX")"
		cp -p "$CADDY_FRAGMENT" "$caddy_backup"
	fi
	install_file "${SCRIPT_DIR}/caddy/peekaboo.caddy" "$CADDY_FRAGMENT" 0644 root root

	run install -d -o root -g root -m 0755 "${UNIT_DIR}/caddy.service.d"
	env_content=$'# Set by deploy/install.sh for /etc/caddy/conf.d/peekaboo.caddy.\n[Service]\nEnvironment=PEEKABOO_TELEMETRY_HOST='"${TELEMETRY_HOST}"$'\n'
	write_text_file "$CADDY_ENV_DROPIN" 0644 root root "$env_content"

	if [ "$DRY_RUN" -eq 1 ]; then
		printf '+ PEEKABOO_TELEMETRY_HOST=%q caddy validate --config %q --adapter caddyfile\n' "$TELEMETRY_HOST" "$CADDYFILE"
	else
		if ! PEEKABOO_TELEMETRY_HOST="$TELEMETRY_HOST" caddy validate --config "$CADDYFILE" --adapter caddyfile >/dev/null; then
			if [ -n "$caddy_backup" ]; then
				mv -f "$caddy_backup" "$CADDY_FRAGMENT"
				caddy_backup=""
			else
				rm -f "$CADDY_FRAGMENT"
			fi
			die "caddy validate failed; the Peekaboo fragment was rolled back. Check ${CADDYFILE}."
		fi
		info "caddy validate ok"
	fi
	[ -z "$caddy_backup" ] || rm -f "$caddy_backup"
fi

# ---------------------------------------------------------------------------
# Tailscale (never curl | sh; auth key passed only as file:)
# ---------------------------------------------------------------------------

if [ "$SKIP_TAILSCALE" -eq 1 ]; then
	info "skipping Tailscale configuration (--skip-tailscale)"
else
	if [ -n "$TAILSCALE_AUTHKEY_FILE" ]; then
		run tailscale up "--auth-key=file:${TAILSCALE_AUTHKEY_FILE}"
		run tailscale serve --bg --https=8443 http://127.0.0.1:8787
	else
		cat <<'EOF'
[peekaboo-install] Tailscale was found but not configured. Finish it now with:
  sudo tailscale up --auth-key=file:/root/tailscale-authkey   # or interactive 'tailscale up'
  sudo tailscale serve --bg --https=8443 http://127.0.0.1:8787
Never enable Tailscale Funnel: the admin UI must stay tailnet-only.
EOF
	fi
fi

# ---------------------------------------------------------------------------
# Enable and start
# ---------------------------------------------------------------------------

if [ "$DRY_RUN" -eq 1 ]; then
	printf '+ systemctl daemon-reload\n'
	printf '+ systemctl enable peekaboo.service\n'
	printf '+ systemctl restart peekaboo.service\n'
	printf '+ systemctl enable --now peekaboo-ctl.socket\n'
	printf '+ systemctl try-restart peekaboo-ctl@main.service\n'
	printf '+ systemctl enable --now peekaboo-backup.timer\n'
	if [ "$SKIP_CADDY" -eq 0 ]; then
		printf '+ systemctl enable caddy && systemctl reload-or-restart caddy\n'
	fi
else
	systemctl daemon-reload
	systemctl enable peekaboo.service
	systemctl restart peekaboo.service
	systemctl enable --now peekaboo-ctl.socket
	systemctl try-restart 'peekaboo-ctl@main.service' || true
	systemctl enable --now peekaboo-backup.timer
	if [ "$SKIP_CADDY" -eq 0 ]; then
		systemctl enable caddy
		if systemctl is-active --quiet caddy; then
			systemctl reload caddy
		else
			systemctl start caddy
		fi
	fi
fi

# ---------------------------------------------------------------------------
# Verification: root (Tailscale Serve) can connect; other local uids cannot.
# ---------------------------------------------------------------------------

if [ "$DRY_RUN" -eq 1 ]; then
	cat <<'EOF'
[dry-run] After a real install, verify the admin listener guard:
  # root may connect (Tailscale Serve runs as root):
  timeout 2 bash -c 'exec 3<>/dev/tcp/127.0.0.1/8787' && echo root-ok
  # a non-root uid must be rejected by the nftables rule:
  setpriv --reuid=65534 --regid=65534 --clear-groups timeout 2 bash -c 'exec 3<>/dev/tcp/127.0.0.1/8787' && echo UNEXPECTED || echo blocked-as-expected
  # tailscaled must run as root so Serve traffic is uid 0:
  ps -o uid= -C tailscaled
EOF
	exit 0
fi

for _ in $(seq 1 40); do
	if timeout 2 bash -c 'exec 3<>/dev/tcp/127.0.0.1/8787' 2>/dev/null; then
		break
	fi
	sleep 0.25
done

if ! timeout 2 bash -c 'exec 3<>/dev/tcp/127.0.0.1/8787' 2>/dev/null; then
	warn "root cannot connect to 127.0.0.1:8787; check: systemctl status peekaboo.service; journalctl -u peekaboo.service -n 50"
	exit 1
fi
info "admin guard: root connection to 127.0.0.1:8787 allowed"

if command -v setpriv >/dev/null 2>&1; then
	if setpriv --reuid=65534 --regid=65534 --clear-groups timeout 2 bash -c 'exec 3<>/dev/tcp/127.0.0.1/8787' 2>/dev/null; then
		systemctl disable --now peekaboo.service || true
		die "non-root connection to 127.0.0.1:8787 succeeded; the nftables guard is not active. peekaboo.service was stopped and disabled; check 'systemctl status peekaboo-firewall.service' and 'journalctl -u peekaboo-firewall.service'"
	fi
	info "admin guard: non-root connection to 127.0.0.1:8787 blocked"
elif command -v runuser >/dev/null 2>&1; then
	if runuser -u nobody -- timeout 2 bash -c 'exec 3<>/dev/tcp/127.0.0.1/8787' 2>/dev/null; then
		systemctl disable --now peekaboo.service || true
		die "non-root connection to 127.0.0.1:8787 succeeded; the nftables guard is not active. peekaboo.service was stopped and disabled; check 'systemctl status peekaboo-firewall.service' and 'journalctl -u peekaboo-firewall.service'"
	fi
	info "admin guard: non-root connection to 127.0.0.1:8787 blocked"
else
	warn "neither setpriv nor runuser found; verify the non-root block manually"
fi

ts_uid="$(ps -C tailscaled -o uid= 2>/dev/null | tr -d ' ' | sort -u | tr '\n' ',' | sed 's/,$//' || true)"
if [ -z "$ts_uid" ]; then
	warn "tailscaled is not running; start Tailscale and confirm tailscaled runs as uid 0 before trusting Serve identity headers"
elif [ "$ts_uid" != "0" ]; then
	warn "tailscaled runs as uid ${ts_uid}, not 0; Tailscale Serve traffic will not be uid 0. Do not trust the identity header; stop and investigate."
else
	info "admin guard: tailscaled runs as uid 0"
fi

info "done. Next: tailscale serve --status, then register games (see docs/guides/deployment.md)."
