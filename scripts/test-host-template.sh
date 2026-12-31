#!/usr/bin/env bash
# Test deploy/host-template without Docker or a real host: parse the Compose,
# env, TOML and Caddy files, exercise the SSH release gate with a stub sudo,
# and run the stop entrypoint against fake game scripts.
set -u

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TEMPLATE="$ROOT/deploy/host-template"
WORKROOT="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-host-template.XXXXXX")"
trap 'rm -rf -- "$WORKROOT"' EXIT

pass_count=0
fail_count=0
ok() {
  pass_count=$((pass_count + 1))
  echo "PASS: $1"
}
bad() {
  fail_count=$((fail_count + 1))
  echo "FAIL: $1"
}
assert_eq() {
  local actual="$1" expected="$2" desc="$3"
  if [ "$expected" = "$actual" ]; then
    ok "$desc"
  else
    bad "$desc (got '$actual', expected '$expected')"
  fi
}
assert_file() {
  if [ -f "$1" ]; then ok "$2"; else bad "$2 (missing $1)"; fi
}
assert_not_exists() {
  if [ -e "$1" ]; then bad "$2 ($1 exists)"; else ok "$2"; fi
}

# ---------------------------------------------------------------------------
# 1. Template files and static configuration checks.
# ---------------------------------------------------------------------------
for f in docker-compose.yml docker-compose.staging.yml Caddyfile staging.caddy \
  staging-disabled.caddy .env.example release.toml.example \
  release-gate release-gate.sudoers authorized_keys.example stop-entrypoint.sh \
  Dockerfile.game tmpfiles.d.example staging.md; do
  assert_file "$TEMPLATE/$f" "template file $f exists"
done
assert_file "$ROOT/docs/guides/host-a-game.md" "host game guide exists"

py_rc=0
python3 - "$TEMPLATE" "$ROOT" <<'PY' || py_rc=$?
import os
import pathlib
import re
import subprocess
import sys
import tempfile

try:
    import tomllib
    import yaml
except ImportError as exc:
    print(f"SKIP: Python YAML/TOML checks need Python 3.11+ with PyYAML ({exc})", file=sys.stderr)
    raise SystemExit(77)

tpl = pathlib.Path(sys.argv[1])
root = pathlib.Path(sys.argv[2])
errors = []


def check(cond, msg):
    if not cond:
        errors.append(msg)


def read(name):
    return (tpl / name).read_text(encoding="utf-8")


compose_raw = read("docker-compose.yml")
compose = yaml.safe_load(compose_raw)
services = compose["services"]
check(set(services) == {"caddy", "game"}, "compose has caddy and game services")
check(compose["networks"]["peekaboo"]["external"] is True, "shared network is external")
check("PEEKABOO_NETWORK" in compose["networks"]["peekaboo"]["name"],
      "shared network name is env-driven")
check("docker.sock" not in compose_raw, "compose does not mount the Docker socket")

caddy = services["caddy"]
check("caddy" in caddy.get("profiles", []), "caddy is behind the caddy profile")
check(caddy.get("network_mode") == "host", "caddy uses host network")
check(caddy.get("read_only") is True, "caddy root filesystem is read-only")
check(caddy.get("cap_drop") == ["ALL"], "caddy drops all capabilities")
check(caddy.get("cap_add") == ["NET_BIND_SERVICE"], "caddy adds only NET_BIND_SERVICE")
check("no-new-privileges:true" in caddy.get("security_opt", []),
      "caddy sets no-new-privileges")
check("${CADDY_IMAGE" in caddy.get("image", ""), "caddy image is env-driven")
check(":-" in caddy.get("image", ""), "caddy image has a default for projects without caddy")
caddy_env = caddy.get("environment", {})
for key in ("PEEKABOO_TELEMETRY_HOST", "GAME_HOST", "GAME_RELEASES_ROOT",
            "GAME_PUBLISH_PORT"):
    check(key in caddy_env, f"caddy gets {key}")
required_vars = set(re.findall(r"\$\{([A-Z0-9_]+):\?", compose_raw))
caddy_only = {"CADDY_IMAGE", "PEEKABOO_TELEMETRY_HOST", "GAME_HOST",
              "STAGING_GAME_HOST", "STAGING_GAME_RELEASES_ROOT",
              "STAGING_GAME_PUBLISH_PORT"}
check(not (required_vars & caddy_only),
      "Compose does not require caddy-only variables when caddy is unused")
caddy_vols = {v.get("target"): v for v in caddy.get("volumes", []) if isinstance(v, dict)}
caddy_short = [v for v in caddy.get("volumes", []) if isinstance(v, str)]
check(caddy_vols.get("/etc/caddy/Caddyfile", {}).get("read_only") is True,
      "Caddyfile is mounted read-only")
disabled_mount = caddy_vols.get("/etc/caddy/staging-disabled.caddy", {})
check(disabled_mount.get("read_only") is True
      and str(disabled_mount.get("source", "")).endswith("staging-disabled.caddy")
      and disabled_mount.get("bind", {}).get("create_host_path") is False,
      "staging-disabled.caddy is always mounted read-only")
check("/etc/caddy/staging.caddy" not in caddy_vols,
      "staging.caddy is not mounted in the base compose file")
root_mount = next((v for t, v in caddy_vols.items() if "GAME_RELEASES_ROOT" in str(t)), None)
check(root_mount is not None and "GAME_RELEASES_ROOT" in str(root_mount.get("source", "")),
      "caddy mounts GAME_RELEASES_ROOT")
check(root_mount is not None
      and str(root_mount.get("source")) == str(root_mount.get("target")),
      "caddy mounts the release root at the same path")
check(root_mount is not None and root_mount.get("read_only") is True
      and root_mount.get("bind", {}).get("create_host_path") is False,
      "caddy release root mount is read-only and does not create paths")
check("live/web" not in str(root_mount.get("source", ""))
      and "/releases/" not in str(root_mount.get("source", "")),
      "caddy mounts the whole release root, not live/web")
check(any(v.endswith(":/data") for v in caddy_short)
      and any(v.endswith(":/config") for v in caddy_short),
      "caddy data and config volumes are mounted")

staging_raw = read("docker-compose.staging.yml")
staging_compose = yaml.safe_load(staging_raw)
staging_services = staging_compose.get("services", {})
check(set(staging_services) == {"caddy"},
      "staging compose override only touches caddy")
staging_caddy = staging_services.get("caddy", {})
staging_env = staging_caddy.get("environment", {})
check(staging_env.get("CADDY_STAGING_IMPORT") == "/etc/caddy/staging.caddy",
      "staging override enables staging.caddy")
for key in ("STAGING_GAME_HOST", "STAGING_GAME_RELEASES_ROOT",
            "STAGING_GAME_PUBLISH_PORT"):
    check(key in staging_env, f"staging override sets {key}")
staging_vols = {v.get("target"): v for v in staging_caddy.get("volumes", [])
                if isinstance(v, dict)}
scaddy = staging_vols.get("/etc/caddy/staging.caddy", {})
check(scaddy.get("read_only") is True
      and str(scaddy.get("source", "")).endswith("staging.caddy")
      and scaddy.get("bind", {}).get("create_host_path") is False,
      "staging override mounts staging.caddy read-only")
sroot = next((v for t, v in staging_vols.items()
              if "STAGING_GAME_RELEASES_ROOT" in str(t)), None)
check(sroot is not None
      and str(sroot.get("source")) == str(sroot.get("target"))
      and sroot.get("read_only") is True
      and sroot.get("bind", {}).get("create_host_path") is False,
      "staging override mounts the staging release root read-only at the same path")
check("live/web" not in str(sroot.get("source", "")),
      "staging mount covers the whole release root")

game = services["game"]
check("${GAME_RUNTIME_IMAGE" in game.get("image", ""), "game image is env-driven")
check(game.get("read_only") is True, "game root filesystem is read-only")
check(game.get("cap_drop") == ["ALL"], "game drops all capabilities")
check(not game.get("cap_add"), "game adds no capabilities")
check("no-new-privileges:true" in game.get("security_opt", []),
      "game sets no-new-privileges")
check("user" in game, "game runs as a configured non-root user")
check(str(game.get("user", "")) == "${GAME_UID:-10002}:${GAME_GID:-10002}",
      "compose game user defaults to 10002")
check("pids_limit" in game, "game has a pids limit")
check("mem_limit" in game, "game has a memory limit")
check("logging" in game, "game has log limits")
check("stop_grace_period" in game, "game has a stop grace period")
check("peekaboo" in game.get("networks", []), "game joins the shared network")
ports = game.get("ports", [])
check(len(ports) == 1 and str(ports[0]).startswith("127.0.0.1:"),
      "game port is published on loopback only")
env = game.get("environment", {})
for key in ("PEEKABOO_URL", "PEEKABOO_GAME_ID", "PEEKABOO_SERVER_ID",
            "PEEKABOO_AUTH_KEY_FILE", "GAME_PORT", "GAME_STATUS_FILE",
            "GAME_DRAIN_FILE", "GAME_STOP_FILE", "GAME_STOP_TIMEOUT"):
    check(key in env, f"game environment sets {key}")
check(env.get("PEEKABOO_AUTH_KEY_FILE") == "/run/secrets/peekaboo-key.json",
      "key file path matches the mounted secret")
check(any(str(t).startswith("/tmp:") for t in game.get("tmpfs", [])),
      "game has a tmpfs /tmp")
cmd = [str(x) for x in game.get("command", [])]
for flag in ("--serve", "--port", "--status-file", "--drain-file", "--stop-file",
             "--match-seconds", "--build-id"):
    check(flag in cmd, f"game command passes {flag}")
check("--" in cmd and cmd.index("--") == 1 and cmd.index("--serve") == 2,
      "game arguments follow -- so an exported Godot game sees them")
check(any("/game/" in x and "GAME_BINARY" in x for x in cmd),
      "game command launches GAME_BINARY from /game")
hc = game.get("healthcheck", {})
hc_test = hc.get("test", [])
check(isinstance(hc_test, list) and len(hc_test) == 2 and hc_test[0] == "CMD-SHELL",
      "healthcheck is a single CMD-SHELL string")
hc_cmd = hc_test[1] if isinstance(hc_test, list) and len(hc_test) == 2 else ""
check("GAME_PORT" in hc_cmd, "healthcheck uses GAME_PORT")
check("/proc/net/tcp" in hc_cmd and "/proc/net/tcp6" in hc_cmd,
      "healthcheck checks /proc/net/tcp and /proc/net/tcp6")
hc_escaped = "$" not in hc_cmd.replace("$$", "")
check(hc_escaped, "healthcheck escapes every shell $ for Compose")

hc_header = ("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when "
             "retrnsmt   uid  timeout inode\n")
hc_v4 = hc_header + ("   0: 0100007F:2378 00000000:0000 0A 00000000:00000000 "
                     "00:00000000 00000000 10002 0 1 1 0 0 100 0 0 10 0\n")
hc_v6 = hc_header + ("   0: 00000000000000000000000000000000:2378 "
                     "00000000000000000000000000000000:0000 0A 00000000:00000000 "
                     "00:00000000 00000000 10002 0 1 1 0 0 100 0 0 10 0\n")
hc_established = hc_header + ("   0: 0100007F:2378 0100007F:C350 01 00000000:00000000 "
                              "00:00000000 00000000 10002 0 1 1 0 0 100 0 0 10 0\n")
hc_other = hc_header + ("   0: 0100007F:04D2 00000000:0000 0A 00000000:00000000 "
                        "00:00000000 00000000 10002 0 1 1 0 0 100 0 0 10 0\n")
hc_remote_match = hc_header + ("   0: 0100007F:04D2 0100007F:2378 0A 00000000:00000000 "
                               "00:00000000 00000000 10002 0 1 1 0 0 100 0 0 10 0\n")


def run_healthcheck(files, port="9080"):
    if not hc_cmd or not hc_escaped:
        return 127
    with tempfile.TemporaryDirectory() as td:
        netdir = pathlib.Path(td) / "net"
        netdir.mkdir()
        for name, content in files.items():
            (netdir / name).write_text(content, encoding="utf-8")
        rendered = hc_cmd.replace("$$", "$").replace("/proc/net", str(netdir))
        env = dict(os.environ, GAME_PORT=port)
        proc = subprocess.run(["bash", "-c", rendered], env=env,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        return proc.returncode


if hc_escaped:
    check(run_healthcheck({"tcp": hc_v4}) == 0, "healthcheck accepts IPv4 listen fixture")
    check(run_healthcheck({"tcp6": hc_v6}) == 0, "healthcheck accepts IPv6 listen fixture")
    check(run_healthcheck({"tcp": hc_established}) != 0,
          "healthcheck rejects established-only fixture")
    check(run_healthcheck({"tcp": hc_other}) != 0,
          "healthcheck rejects another port fixture")
    check(run_healthcheck({"tcp": hc_remote_match}) != 0,
          "healthcheck rejects fixture matching only remote port")
    check(run_healthcheck({}) != 0, "healthcheck rejects missing fixture files")
vols = {v.get("target"): v for v in game.get("volumes", []) if isinstance(v, dict)}
release_vol = vols.get("/game", {})
check(release_vol.get("read_only") is True, "release directory is read-only")
check("GAME_RELEASE_ID" in str(release_vol.get("source", "")),
      "release path uses release.env GAME_RELEASE_ID")
check(release_vol.get("bind", {}).get("create_host_path") is False,
      "release mount does not create host paths")
key_vol = vols.get("/run/secrets/peekaboo-key.json", {})
check(key_vol.get("read_only") is True, "server key is mounted read-only")
check("GAME_KEY_FILE" in str(key_vol.get("source", "")), "server key path is env-driven")
check(key_vol.get("bind", {}).get("create_host_path") is False,
      "key mount does not create host paths")
run_vol = next((v for k, v in vols.items() if "GAME_RUN_DIR" in str(k)), None)
check(run_vol is not None and run_vol.get("read_only") is not True,
      "game run directory is mounted read-write")
check(run_vol is not None and run_vol.get("bind", {}).get("create_host_path") is False,
      "run directory is not created by Compose")
ep_vol = next((v for v in vols.values() if str(v.get("source", "")).endswith("stop-entrypoint.sh")), None)
check(ep_vol is not None and ep_vol.get("read_only") is True,
      "stop entrypoint is mounted read-only")

env_text = read(".env.example")
env = {}
for line in env_text.splitlines():
    line = line.strip()
    if not line or line.startswith("#") or "=" not in line:
        continue
    k, v = line.split("=", 1)
    env[k.strip()] = v.strip()
for key in ("COMPOSE_PROJECT_NAME", "GAME_ID", "SERVER_ID", "GAME_UID", "GAME_GID",
            "GAME_BINARY", "GAME_PORT", "GAME_PUBLISH_PORT", "GAME_MATCH_SECONDS",
            "GAME_RELEASES_ROOT", "GAME_RUN_DIR", "GAME_STATUS_FILE",
            "GAME_DRAIN_FILE", "GAME_STOP_FILE", "GAME_STOP_TIMEOUT",
            "GAME_STOP_GRACE_PERIOD", "GAME_KEY_FILE", "GAME_RUNTIME_IMAGE",
            "CADDY_IMAGE", "PEEKABOO_TELEMETRY_HOST", "GAME_HOST",
            "COMPOSE_PROFILES"):
    check(key in env and env[key], f".env.example sets {key}")
digest = re.compile(r"@sha256:[0-9a-f]{64}$")
check(digest.search(env.get("GAME_RUNTIME_IMAGE", "")) is not None,
      "GAME_RUNTIME_IMAGE is pinned by digest")
check(digest.search(env.get("CADDY_IMAGE", "")) is not None,
      "CADDY_IMAGE is pinned by digest")
check(env.get("GAME_ID") == "my-game" and env.get("SERVER_ID") == "prod-1",
      ".env.example uses sample ids")
check(env.get("GAME_UID") == "10002" and env.get("GAME_GID") == "10002",
      ".env.example defaults the game uid/gid to 10002")

m = re.fullmatch(r"(\d+)s?", env.get("GAME_STOP_GRACE_PERIOD", ""))
grace = int(m.group(1)) if m else -1
stop_timeout = int(env.get("GAME_STOP_TIMEOUT", "0"))
check(grace >= stop_timeout + min(stop_timeout, 5),
      "stop grace covers the stop timeout and post-SIGTERM wait")
check("default 10 seconds is too short" in env_text.lower() and grace > 10,
      "stop grace is above Docker's 10 second default")

dockerfile = read("Dockerfile.game")
check(re.search(r"^FROM debian:12-slim@sha256:[0-9a-f]{64}$", dockerfile, re.M) is not None,
      "Dockerfile.game pins Debian 12 slim by digest")
check("bash" in dockerfile and "libstdc++6" in dockerfile,
      "Dockerfile.game installs bash and the C++ runtime")
check("--uid 10002" in dockerfile and "--gid 10002" in dockerfile
      and "USER 10002:10002" in dockerfile,
      "Dockerfile.game uses uid/gid 10002")

caddyfile = read("Caddyfile")
for text in ("admin off", "{$PEEKABOO_TELEMETRY_HOST}", "path /telemetry",
             "max_size 32768", "@not_allowed not method POST OPTIONS",
             "respond @not_allowed 405", "log_skip",
             "header_up X-Peekaboo-Client-IP {remote_host}",
             "reverse_proxy 127.0.0.1:8789", "(telemetry)", "(game_site)",
             "{args[0]}", '{args[1]}', '{args[2]}', "import telemetry",
             "handle /telemetry", "handle @websocket",
             "header Connection *Upgrade*", "header Upgrade websocket",
             "reverse_proxy {args[2]}", "root * {args[1]}",
             "encode zstd gzip", "header Cache-Control no-cache", "file_server",
             "import game_site {$GAME_HOST} {$GAME_RELEASES_ROOT}/live/web 127.0.0.1:{$GAME_PUBLISH_PORT}",
             "import {$CADDY_STAGING_IMPORT:/etc/caddy/staging-disabled.caddy}"):
    check(text in caddyfile, f"Caddyfile has {text}")
check("/telemetry" in caddyfile, "Caddyfile routes /telemetry")
check("try_files" not in caddyfile, "Caddyfile has no try_files fallback")
for line in caddyfile.splitlines():
    if "Cross-Origin-" in line:
        check(line.lstrip().startswith("#"),
              "COOP/COEP header lines are commented")
check("Cross-Origin-Opener-Policy" in caddyfile
      and "Cross-Origin-Embedder-Policy" in caddyfile,
      "Caddyfile documents optional COOP/COEP headers")

staging_caddy = read("staging.caddy")
check("import game_site {$STAGING_GAME_HOST} "
      "{$STAGING_GAME_RELEASES_ROOT}/live/web "
      "127.0.0.1:{$STAGING_GAME_PUBLISH_PORT}" in staging_caddy,
      "staging.caddy uses the shared game_site snippet")
disabled_caddy = read("staging-disabled.caddy")
check(all(not line.strip() or line.lstrip().startswith("#")
          for line in disabled_caddy.splitlines()),
      "staging-disabled.caddy is comment-only")

toml = tomllib.loads(read("release.toml.example"))
check(set(toml) == {"game_id", "server_id", "root", "lock_file", "hold_file",
                    "keep", "web", "limits", "game", "compose"},
      "release.toml.example has only known top-level keys")
check(set(toml["game"]) == {"status_file", "status_max_age", "drain_file",
                            "drain_timeout", "stop_file", "stop_timeout"},
      "release.toml.example game keys are known")
check(set(toml["compose"]) == {"project", "directory", "files", "env_file",
                               "service", "health_timeout"},
      "release.toml.example compose keys are known")
check(toml["game_id"] == env["GAME_ID"] and toml["server_id"] == env["SERVER_ID"],
      "release config ids match .env")
check(toml["root"] == env["GAME_RELEASES_ROOT"], "release root matches .env")
check(toml["game"]["status_file"] == env["GAME_STATUS_FILE"]
      and toml["game"]["drain_file"] == env["GAME_DRAIN_FILE"]
      and toml["game"]["stop_file"] == env["GAME_STOP_FILE"],
      "release signal paths match .env")
check(toml["compose"]["project"] == env["COMPOSE_PROJECT_NAME"],
      "release compose project matches .env")
check(toml["compose"]["directory"].startswith("/opt/"),
      "release compose directory is the template folder")
check(toml["compose"]["files"] == ["docker-compose.yml"]
      and toml["compose"]["env_file"] == ".env"
      and toml["compose"]["service"] == "game",
      "release compose file, env file and service match the template")
check(int(toml["game"]["stop_timeout"].rstrip("s")) >= stop_timeout + min(stop_timeout, 5),
      "release stop timeout covers the entrypoint clean-stop wait")

sudoers = [line.strip() for line in read("release-gate.sudoers").splitlines()
           if line.strip() and not line.strip().startswith("#")]
check(any("env_reset" in line and "!setenv" in line and "!use_pty" in line
          for line in sudoers), "sudoers resets the environment and preserves stdin")
commands = [line for line in sudoers if "NOPASSWD:" in line]
check(len(commands) == 3, "sudoers allows exactly three commands")
for verb in ("stage", "status", "rollback"):
    expected = (f"/usr/local/bin/peekaboo-ctl release {verb} "
                "--game my-game --server prod-1")
    check(any(line.endswith(expected) and "*" not in line for line in commands),
          f"sudoers has an exact wildcard-free {verb} command")
check("NOPASSWD: ALL" not in "\n".join(sudoers), "sudoers does not allow all commands")
check("docker" not in "\n".join(sudoers).lower(), "sudoers does not grant Docker access")

auth = read("authorized_keys.example")
check('restrict,command="/usr/local/sbin/peekaboo-release-gate"' in auth,
      "authorized_keys restricts the key to the gate command")
check("ssh-ed25519" in auth, "authorized_keys example has a key placeholder")

tmpfiles = read("tmpfiles.d.example")
check("d /run/my-game 0755 10002 10002 -" in tmpfiles,
      "tmpfiles example creates /run/my-game for the game uid")

for name in ("docker-compose.yml", "docker-compose.staging.yml", "Caddyfile",
             "staging.caddy", "staging-disabled.caddy", ".env.example",
             "release.toml.example", "release-gate", "release-gate.sudoers",
             "authorized_keys.example", "stop-entrypoint.sh", "Dockerfile.game",
             "tmpfiles.d.example", "staging.md"):
    _ = read(name)

guide = (root / "docs" / "guides" / "host-a-game.md").read_text(encoding="utf-8")
for text in ("deploy/host-template", "peekaboo-ctl release", "docker-host.md", "releases.md",
             "backups.md", "docker.md", "GAME_HOST", "web = false", "staging-disabled.caddy",
             "docker-compose.staging.yml", "live", "firewall"):
    check(text in guide, f"host guide mentions {text}")
check("docker compose up" in guide and "not" in guide.lower(),
      "host guide says not to deploy with docker compose up")

gate = read("release-gate")
check("SSH_ORIGINAL_COMMAND" in gate, "release gate reads SSH_ORIGINAL_COMMAND")
check("eval " not in "\n".join(line for line in gate.splitlines()
                               if not line.lstrip().startswith("#")),
      "release gate does not use eval")
check("/usr/local/bin/peekaboo-ctl" in gate, "release gate uses the fixed ctl path")

if errors:
    for err in errors:
        print(f"FAIL: {err}")
    sys.exit(1)
PY
if [ "$py_rc" -eq 0 ]; then
  ok "compose, env, TOML, Caddy, sudoers and guide checks pass"
elif [ "$py_rc" -eq 77 ]; then
  echo "SKIP: static template checks (needs Python 3.11+ and PyYAML)"
else
  bad "static template checks failed"
fi

# ---------------------------------------------------------------------------
# 1b. Validate the Caddyfile for staging off and on when caddy is available.
# ---------------------------------------------------------------------------
CADDY_BIN="${CADDY:-}"
if [ -z "$CADDY_BIN" ] && command -v caddy >/dev/null 2>&1; then
  CADDY_BIN="$(command -v caddy)"
fi
if [ -n "$CADDY_BIN" ] && command -v "$CADDY_BIN" >/dev/null 2>&1; then
  mkdir -p "$WORKROOT/caddy-prod/live" "$WORKROOT/caddy-staging/live"
  if env GAME_HOST=game.example.com PEEKABOO_TELEMETRY_HOST=telemetry.example.com \
    GAME_RELEASES_ROOT="$WORKROOT/caddy-prod" GAME_PUBLISH_PORT=9080 \
    CADDY_STAGING_IMPORT="$TEMPLATE/staging-disabled.caddy" \
    "$CADDY_BIN" validate --config "$TEMPLATE/Caddyfile" --adapter caddyfile \
    >"$WORKROOT/caddy-off.log" 2>&1; then
    ok "Caddyfile validates with staging off"
  else
    bad "Caddyfile validates with staging off (see $WORKROOT/caddy-off.log)"
  fi
  if env GAME_HOST=game.example.com PEEKABOO_TELEMETRY_HOST=telemetry.example.com \
    GAME_RELEASES_ROOT="$WORKROOT/caddy-prod" GAME_PUBLISH_PORT=9080 \
    STAGING_GAME_HOST=staging.example.com \
    STAGING_GAME_RELEASES_ROOT="$WORKROOT/caddy-staging" \
    STAGING_GAME_PUBLISH_PORT=9081 \
    CADDY_STAGING_IMPORT="$TEMPLATE/staging.caddy" \
    "$CADDY_BIN" validate --config "$TEMPLATE/Caddyfile" --adapter caddyfile \
    >"$WORKROOT/caddy-on.log" 2>&1; then
    ok "Caddyfile validates with staging on"
  else
    bad "Caddyfile validates with staging on (see $WORKROOT/caddy-on.log)"
  fi
  # A missing host must stop Caddy, never serve a site under another address.
  for missing in GAME_HOST PEEKABOO_TELEMETRY_HOST; do
    if env PEEKABOO_TELEMETRY_HOST=telemetry.example.com \
      GAME_HOST=game.example.com \
      GAME_RELEASES_ROOT=/var/lib/peekaboo-releases/my-game.prod-1 \
      GAME_PUBLISH_PORT=9080 \
      CADDY_STAGING_IMPORT="$TEMPLATE/staging-disabled.caddy" \
      "$missing=" \
      "$CADDY_BIN" validate --config "$TEMPLATE/Caddyfile" --adapter caddyfile \
      >"$WORKROOT/caddy-empty.log" 2>&1; then
      bad "Caddyfile is rejected when $missing is empty"
    else
      ok "Caddyfile is rejected when $missing is empty"
    fi
  done
else
  echo "SKIP: Caddy validation (caddy not on PATH and CADDY not set)"
fi

# ---------------------------------------------------------------------------
# 2. Release gate: exact commands, rejection and exit code pass-through.
# ---------------------------------------------------------------------------
STUB_BIN="$WORKROOT/bin"
mkdir -p "$STUB_BIN"
cat >"$STUB_BIN/sudo" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"${SUDO_LOG:?}"
if [ -n "${STUB_CAPTURE_STDIN:-}" ]; then
  cat >"$STUB_CAPTURE_STDIN"
fi
if [ -n "${STUB_SUDO_OUT:-}" ]; then
  printf '%s\n' "$STUB_SUDO_OUT"
fi
exit "${STUB_SUDO_RC:-0}"
STUB
cat >"$STUB_BIN/peekaboo-ctl" <<'STUB'
#!/usr/bin/env bash
printf '{"result":"stub-ctl"}\n'
exit 0
STUB
chmod +x "$STUB_BIN/"*
SUDO_LOG="$WORKROOT/sudo.log"

run_gate() {
  local cmd="$1"
  shift
  env -u SSH_ORIGINAL_COMMAND PATH="$STUB_BIN:$PATH" SUDO_LOG="$SUDO_LOG" \
    SSH_ORIGINAL_COMMAND="$cmd" "$@" bash "$TEMPLATE/release-gate"
}

assert_reject() {
  local desc="$1" cmd="$2" rc=0
  : >"$SUDO_LOG"
  run_gate "$cmd" >"$WORKROOT/gate.out" 2>&1 || rc=$?
  if [ "$rc" -eq 2 ] && [ ! -s "$SUDO_LOG" ]; then
    ok "release gate rejects: $desc"
  else
    bad "release gate rejects: $desc (rc=$rc, sudo log=$(cat "$SUDO_LOG"))"
  fi
}

assert_gate() {
  local desc="$1" cmd="$2" expected_rc="$3" expected_out="$4" expected_call="$5"
  local rc=0 out
  : >"$SUDO_LOG"
  out="$(STUB_SUDO_RC="$expected_rc" STUB_SUDO_OUT="$expected_out" run_gate "$cmd")" || rc=$?
  if [ "$rc" -eq "$expected_rc" ] && [ "$out" = "$expected_out" ] &&
    [ "$(cat "$SUDO_LOG")" = "$expected_call" ]; then
    ok "release gate: $desc"
  else
    bad "release gate: $desc (rc=$rc out='$out' call='$(cat "$SUDO_LOG")')"
  fi
}

rc=0
env -u SSH_ORIGINAL_COMMAND PATH="$STUB_BIN:$PATH" SUDO_LOG="$SUDO_LOG" \
  bash "$TEMPLATE/release-gate" >"$WORKROOT/gate.out" 2>&1 || rc=$?
assert_eq "$rc" 2 "release gate rejects unset SSH_ORIGINAL_COMMAND"

assert_reject "empty command" ""
assert_reject "unknown verb" "deploy my-game prod-1"
assert_reject "missing server" "stage my-game"
assert_reject "extra argument" "stage my-game prod-1 extra"
assert_reject "option on stage" "stage my-game prod-1 --apply"
assert_reject "option on rollback" "rollback my-game prod-1 --if-drained"
assert_reject "shell separator" "status my-game prod-1; id"
assert_reject "shell and" "status my-game prod-1 && id"
assert_reject "command substitution" "status my-game \$(id)"
assert_reject "redirection" "status my-game prod-1 >/tmp/x"
assert_reject "pipe" "status my-game prod-1|cat"
assert_reject "newline injection" $'status my-game prod-1\nid'
assert_reject "carriage return" $'status my-game prod-1\rid'
assert_reject "tab separator" $'status my-game\tprod-1'
assert_reject "leading space" " status my-game prod-1"
assert_reject "double space" "status  my-game prod-1"
assert_reject "trailing space" "status my-game prod-1 "
assert_reject "uppercase game id" "status My-Game prod-1"
assert_reject "slash in server id" "status my-game prod/1"
assert_reject "dot in server id" "status my-game prod.1"
assert_reject "path traversal" "status my-game ../prod"

assert_gate "status" "status my-game prod-1" 0 \
  '{"schema":1,"result":"status"}' \
  "-n /usr/local/bin/peekaboo-ctl release status --game my-game --server prod-1"
assert_gate "rollback passes refusal code" "rollback my-game prod-1" 3 \
  '{"schema":1,"result":"refused"}' \
  "-n /usr/local/bin/peekaboo-ctl release rollback --game my-game --server prod-1"
assert_gate "stage staged" "stage my-game prod-1" 0 \
  '{"schema":1,"result":"staged"}' \
  "-n /usr/local/bin/peekaboo-ctl release stage --game my-game --server prod-1"
assert_gate "waiting exit code" "status my-game prod-1" 4 \
  '{"schema":1,"result":"waiting"}' \
  "-n /usr/local/bin/peekaboo-ctl release status --game my-game --server prod-1"
assert_gate "bad archive exit code" "stage my-game prod-1" 7 \
  '{"schema":1,"result":"rejected"}' \
  "-n /usr/local/bin/peekaboo-ctl release stage --game my-game --server prod-1"

printf 'archive-bytes\n' >"$WORKROOT/archive"
rc=0
: >"$SUDO_LOG"
STUB_CAPTURE_STDIN="$WORKROOT/stdin.captured" \
  run_gate "stage my-game prod-1" <"$WORKROOT/archive" >"$WORKROOT/gate.out" || rc=$?
assert_eq "$rc" 0 "release gate stage exits with sudo status"
if [ -f "$WORKROOT/stdin.captured" ] &&
  cmp -s "$WORKROOT/archive" "$WORKROOT/stdin.captured"; then
  ok "release gate stage forwards archive stdin unchanged"
else
  bad "release gate stage did not forward stdin"
fi

# ---------------------------------------------------------------------------
# 3. Stop entrypoint: exit codes, stale stop file, SIGTERM and timeout.
# ---------------------------------------------------------------------------
ENTRY="$TEMPLATE/stop-entrypoint.sh"

cat >"$WORKROOT/exit-game" <<'GAME'
#!/usr/bin/env bash
exit 7
GAME
chmod +x "$WORKROOT/exit-game"
rc=0
GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=1 \
  bash "$ENTRY" "$WORKROOT/exit-game" || rc=$?
assert_eq "$rc" 7 "entrypoint passes through normal game exit code"

cat >"$WORKROOT/stale-game" <<'GAME'
#!/usr/bin/env bash
if [ -e "${GAME_STOP_FILE:?}" ]; then
  exit 99
fi
exit 0
GAME
chmod +x "$WORKROOT/stale-game"
: >"$WORKROOT/stop"
rc=0
GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=1 \
  bash "$ENTRY" "$WORKROOT/stale-game" || rc=$?
assert_eq "$rc" 0 "entrypoint removes a stale stop file before starting the game"
assert_not_exists "$WORKROOT/stop" "stale stop file is gone after startup"

cat >"$WORKROOT/stop-game" <<'GAME'
#!/usr/bin/env bash
stop="${GAME_STOP_FILE:?}"
printf '%s\n' "$$" >"${GAME_PID_FILE:?}"
trap '' TERM
while [ ! -e "$stop" ]; do
  sleep 0.05
done
exit "${GAME_EXIT_CODE:-0}"
GAME
chmod +x "$WORKROOT/stop-game"
rm -f "$WORKROOT/stop" "$WORKROOT/pid"
GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=3 GAME_EXIT_CODE=23 \
  GAME_PID_FILE="$WORKROOT/pid" \
  bash "$ENTRY" "$WORKROOT/stop-game" >"$WORKROOT/term.out" 2>&1 &
ep_pid=$!
for _ in $(seq 1 100); do
  [ -s "$WORKROOT/pid" ] && break
  sleep 0.02
done
kill -TERM "$ep_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
assert_eq "$rc" 23 "entrypoint turns SIGTERM into stop file and passes game exit code"
assert_file "$WORKROOT/stop" "entrypoint creates the stop file on SIGTERM"

cat >"$WORKROOT/term-game" <<'GAME'
#!/usr/bin/env bash
printf '%s\n' "$$" >"${GAME_PID_FILE:?}"
trap 'printf "term\n" >"${TERM_MARKER:?}"; exit 55' TERM
while :; do
  sleep 0.05
done
GAME
chmod +x "$WORKROOT/term-game"
rm -f "$WORKROOT/stop" "$WORKROOT/pid" "$WORKROOT/termmarker"
GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=1 \
  GAME_PID_FILE="$WORKROOT/pid" TERM_MARKER="$WORKROOT/termmarker" \
  bash "$ENTRY" "$WORKROOT/term-game" >"$WORKROOT/term2.out" 2>&1 &
ep_pid=$!
for _ in $(seq 1 100); do
  [ -s "$WORKROOT/pid" ] && break
  sleep 0.02
done
kill -TERM "$ep_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
assert_eq "$rc" 55 "entrypoint forwards SIGTERM after the stop timeout"
assert_file "$WORKROOT/termmarker" "game received the forwarded SIGTERM"

cat >"$WORKROOT/stubborn-game" <<'GAME'
#!/usr/bin/env bash
printf '%s\n' "$$" >"${GAME_PID_FILE:?}"
trap '' TERM
while :; do
  sleep 0.05
done
GAME
chmod +x "$WORKROOT/stubborn-game"
rm -f "$WORKROOT/stop" "$WORKROOT/pid"
GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=1 \
  GAME_PID_FILE="$WORKROOT/pid" \
  bash "$ENTRY" "$WORKROOT/stubborn-game" >"$WORKROOT/term3.out" 2>&1 &
ep_pid=$!
for _ in $(seq 1 100); do
  [ -s "$WORKROOT/pid" ] && break
  sleep 0.02
done
game_pid="$(cat "$WORKROOT/pid")"
kill -TERM "$ep_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
assert_eq "$rc" 137 "entrypoint kills a game that ignores SIGTERM and keeps its exit code"
if kill -0 "$game_pid" 2>/dev/null; then
  bad "entrypoint left the game process running"
else
  ok "entrypoint cleans up the game process"
fi

if [ "$fail_count" -ne 0 ]; then
  echo "$fail_count test(s) failed, $pass_count passed" >&2
  exit 1
fi
echo "$pass_count tests passed"
