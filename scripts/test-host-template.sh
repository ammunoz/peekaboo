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
for f in docker-compose.yml docker-compose.game.example.yml docker-compose.staging.yml Caddyfile \
  caddy-global.caddy caddy-game-site.caddy caddy-extra.caddy \
  telemetry.caddy telemetry-site.caddy staging.caddy \
  staging-disabled.caddy .env.example release.toml.example \
  release-gate release-gate.sudoers authorized_keys.example stop-entrypoint.sh \
  Dockerfile.game tmpfiles.d.example staging.md; do
  assert_file "$TEMPLATE/$f" "template file $f exists"
done
assert_file "$ROOT/docs/guides/host-a-game.md" "host game guide exists"

SHUTDOWN_UNIT="$ROOT/deploy/systemd/peekaboo-release-shutdown@.service"
assert_file "$SHUTDOWN_UNIT" "release shutdown unit exists"
if grep -q '^After=docker.service peekaboo.service$' "$SHUTDOWN_UNIT" &&
  grep -q '^Before=shutdown.target reboot.target halt.target$' "$SHUTDOWN_UNIT" &&
  grep -q '^Type=oneshot$' "$SHUTDOWN_UNIT" &&
  grep -q '^RemainAfterExit=yes$' "$SHUTDOWN_UNIT" &&
  grep -q '^ExecStart=/usr/local/bin/peekaboo-ctl release run %i.boot$' "$SHUTDOWN_UNIT" &&
  grep -q '^ExecStop=/usr/local/bin/peekaboo-ctl release run %i.shutdown$' "$SHUTDOWN_UNIT" &&
  grep -q '^TimeoutStopSec=40s$' "$SHUTDOWN_UNIT" &&
  grep -q '^WantedBy=multi-user.target$' "$SHUTDOWN_UNIT" &&
  grep -q '^ProtectSystem=strict$' "$SHUTDOWN_UNIT" &&
  grep -q '^ReadWritePaths=/run /var/lib/peekaboo-releases$' "$SHUTDOWN_UNIT"; then
  ok "release shutdown unit has the clean-stop settings and hardening"
else
  bad "release shutdown unit is missing clean-stop settings or hardening"
fi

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
            "GAME_PUBLISH_PORT", "CADDY_TELEMETRY_IMPORT"):
    check(key in caddy_env, f"caddy gets {key}")
telemetry_import = caddy_env.get("CADDY_TELEMETRY_IMPORT", "")
check(telemetry_import == "/etc/caddy/telemetry${PEEKABOO_TELEMETRY_HOST:+-site}.caddy",
      "caddy picks telemetry.caddy or telemetry-site.caddy from PEEKABOO_TELEMETRY_HOST")
check(telemetry_import.replace("${PEEKABOO_TELEMETRY_HOST:+-site}", "-site")
      == "/etc/caddy/telemetry-site.caddy"
      and telemetry_import.replace("${PEEKABOO_TELEMETRY_HOST:+-site}", "")
      == "/etc/caddy/telemetry.caddy",
      "telemetry import expression resolves both ways")
required_vars = set(re.findall(r"\$\{([A-Z0-9_]+):\?", compose_raw))
caddy_only = {"CADDY_IMAGE", "PEEKABOO_TELEMETRY_HOST", "GAME_HOST",
              "STAGING_GAME_HOST", "STAGING_GAME_RELEASES_ROOT",
              "STAGING_GAME_PUBLISH_PORT"}
check(not (required_vars & caddy_only),
      "Compose does not require caddy-only variables when caddy is unused")
check("PEEKABOO_TELEMETRY_HOST" not in required_vars,
      "Compose does not require PEEKABOO_TELEMETRY_HOST")
caddy_vols = {v.get("target"): v for v in caddy.get("volumes", []) if isinstance(v, dict)}
caddy_short = [v for v in caddy.get("volumes", []) if isinstance(v, str)]
check(caddy_vols.get("/etc/caddy/Caddyfile", {}).get("read_only") is True,
      "Caddyfile is mounted read-only")
for name in ("staging-disabled.caddy", "caddy-global.caddy",
             "caddy-game-site.caddy", "caddy-extra.caddy",
             "telemetry.caddy", "telemetry-site.caddy"):
    mount = caddy_vols.get(f"/etc/caddy/{name}", {})
    check(mount.get("read_only") is True
          and str(mount.get("source", "")).endswith(name)
          and mount.get("bind", {}).get("create_host_path") is False,
          f"{name} is always mounted read-only")
check("/etc/caddy/staging.caddy" not in caddy_vols,
      "staging.caddy is not mounted in the base compose file")
caddy_tmpfs = [str(t).split(":")[0] for t in caddy.get("tmpfs", [])]
check("/run/caddy" in caddy_tmpfs
      and any(str(t).startswith("/run/caddy:") and "noexec" in str(t) for t in caddy.get("tmpfs", [])),
      "caddy has a hardened /run/caddy tmpfs for the admin socket")
check("/tmp" in caddy_tmpfs, "caddy keeps its /tmp tmpfs")
check("ports" not in caddy, "caddy publishes no host ports")
check("2019" not in compose_raw, "compose does not expose a TCP Caddy admin port")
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
check(str(game.get("cgroup_parent", "")) == "${GAME_CGROUP_PARENT:-}",
      "game cgroup_parent is optional and defaults to empty")
check("GAME_CGROUP_PARENT" not in required_vars,
      "Compose does not require GAME_CGROUP_PARENT")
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
release_source = str(release_vol.get("source", ""))
check(release_vol.get("read_only") is True, "release directory is read-only")
check(release_source == "${GAME_RELEASES_ROOT:?set GAME_RELEASES_ROOT in .env}"
      "/releases/${GAME_RELEASE_ID:-none}/server",
      "release path defaults GAME_RELEASE_ID to none before the first release")
check("${GAME_RELEASE_ID:?" not in compose_raw,
      "Compose does not require GAME_RELEASE_ID before the first release")
check("GAME_RELEASE_ID" not in required_vars,
      "GAME_RELEASE_ID is not a required Compose variable")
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

check(not (tpl / "docker-compose.override.yml").exists(),
      "game override is not named docker-compose.override.yml")
override_raw = read("docker-compose.game.example.yml")
override = yaml.safe_load(override_raw)
override_services = override.get("services", {})
check(set(override_services) == {"game"},
      "game override only touches the game service")
override_game = override_services.get("game", {})
override_cmd = override_game.get("command")
check(isinstance(override_cmd, list) and len(override_cmd) >= 2,
      "game override defines a command list")
override_env = override_game.get("environment", {})
check(isinstance(override_env, dict) and bool(override_env),
      "game override has an example environment key")
for text in ("command", "environment", "volumes", "docker compose"):
    check(text in override_raw, f"game override comment documents {text}")
check("Godot" in override_raw,
      "game override comment mentions the Godot -- separator")
# Simulate Compose merge: command replaces, environment merges by key, volumes
# merge by target, and other service settings are inherited.
merged_services = {k: dict(v) if isinstance(v, dict) else v for k, v in services.items()}
merged_game = dict(game)
if "command" in override_game:
    merged_game["command"] = override_game["command"]
base_game_env = game.get("environment", {})
merged_env = dict(base_game_env)
merged_env.update(override_env)
merged_game["environment"] = merged_env
merged_vols = {v.get("target"): v for v in game.get("volumes", []) if isinstance(v, dict)}
for v in override_game.get("volumes", []):
    if isinstance(v, dict):
        merged_vols[v.get("target")] = v
merged_game["volumes"] = list(merged_vols.values())
merged_services["game"] = merged_game
check(merged_game.get("command") == override_game.get("command"),
      "merged game command equals the override command")
merged_cmd = [str(x) for x in merged_game.get("command", [])]
for flag in ("--serve", "--match-seconds", "--build-id"):
    check(flag not in merged_cmd,
          f"merged game command has none of the base example {flag}")
check(merged_game.get("entrypoint") == game.get("entrypoint"),
      "merged game entrypoint is inherited from the base file")
for key in base_game_env:
    check(key in merged_env, f"merged game environment keeps base key {key}")
for key in override_env:
    check(key in merged_env, f"merged game environment has override key {key}")
check("caddy" not in override_services,
      "game override does not touch the caddy service")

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
            "CADDY_IMAGE", "GAME_HOST", "COMPOSE_PROFILES"):
    check(key in env and env[key], f".env.example sets {key}")
check("PEEKABOO_TELEMETRY_HOST" not in env,
      ".env.example leaves PEEKABOO_TELEMETRY_HOST optional")
check(re.search(r"^#\s*PEEKABOO_TELEMETRY_HOST=telemetry\.example\.com\s*$",
                env_text, re.M) is not None,
      ".env.example has a commented telemetry host example")
check(re.search(r"^#\s*GAME_CGROUP_PARENT=peekaboo-egress\.slice\s*$",
                env_text, re.M) is not None,
      ".env.example has a commented GAME_CGROUP_PARENT example")
for name in ("caddy-global.caddy", "caddy-game-site.caddy", "caddy-extra.caddy",
             "telemetry.caddy", "telemetry-site.caddy"):
    check(name in env_text, f".env.example documents {name}")
check("--address unix//run/caddy/admin.sock" in env_text
      and "reload caddy as root" in env_text.lower()
      and "no tcp admin port" in env_text.lower(),
      ".env.example documents the root-only Caddy reload without a TCP admin port")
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
# With GAME_STOP_FILE set the game ignores TERM/INT, so the entrypoint kills it
# at GAME_STOP_TIMEOUT and only the stop timeout counts. Without a stop file it
# forwards SIGTERM at the timeout and may wait up to 5 more seconds for the
# game to exit. The grace period must cover the longer unprotected path so a
# host that leaves GAME_STOP_FILE empty is still stopped cleanly.
check(grace >= stop_timeout + min(stop_timeout, 5),
      "stop grace covers the stop timeout and unprotected post-SIGTERM wait")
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
check("admin off" not in caddyfile, "Caddyfile does not turn the admin API off")
check("2019" not in caddyfile, "Caddyfile has no TCP admin port")
for text in ("admin unix//run/caddy/admin.sock",
             "import /etc/caddy/caddy-global.caddy",
             "import /etc/caddy/caddy-game-site.caddy",
             "import /etc/caddy/caddy-extra.caddy",
             "import {$CADDY_TELEMETRY_IMPORT:/etc/caddy/telemetry.caddy}",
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
check("{$PEEKABOO_TELEMETRY_HOST}" not in caddyfile,
      "Caddyfile does not hard-code the telemetry-only site")
global_block = re.search(r"^\{\n(.*?)^\}", caddyfile, re.M | re.S)
check(global_block is not None
      and "\tadmin unix//run/caddy/admin.sock" in global_block.group(1)
      and "\timport /etc/caddy/caddy-global.caddy" in global_block.group(1),
      "Caddyfile global block has the admin socket and global import")
game_snippet = re.search(r"^\(game_site\) \{\n(.*?)^\}", caddyfile, re.M | re.S)
check(game_snippet is not None
      and "import /etc/caddy/caddy-game-site.caddy" in game_snippet.group(1)
      and game_snippet.group(1).index("import /etc/caddy/caddy-game-site.caddy")
      > game_snippet.group(1).index("file_server"),
      "caddy-game-site.caddy is imported inside (game_site) after built-in handlers")
caddy_code_lines = [line.strip() for line in caddyfile.splitlines()
                    if line.strip() and not line.lstrip().startswith("#")]
check(caddy_code_lines[-1] == "import /etc/caddy/caddy-extra.caddy",
      "caddy-extra.caddy is imported last")
check(caddyfile.index("import /etc/caddy/caddy-extra.caddy")
      > caddyfile.index("import {$CADDY_STAGING_IMPORT:/etc/caddy/staging-disabled.caddy}"),
      "caddy-extra.caddy comes after the staging import")
check("/telemetry" in caddyfile, "Caddyfile routes /telemetry")
check("try_files" not in caddyfile, "Caddyfile has no try_files fallback")
for line in caddyfile.splitlines():
    if "Cross-Origin-" in line:
        check(line.lstrip().startswith("#"),
              "COOP/COEP header lines are commented")
check("Cross-Origin-Opener-Policy" in caddyfile
      and "Cross-Origin-Embedder-Policy" in caddyfile,
      "Caddyfile documents optional COOP/COEP headers")

for name in ("staging-disabled.caddy", "caddy-global.caddy",
             "caddy-game-site.caddy", "caddy-extra.caddy", "telemetry.caddy"):
    body = read(name)
    check(all(not line.strip() or line.lstrip().startswith("#")
              for line in body.splitlines()),
          f"{name} is comment-only")
telemetry_site = read("telemetry-site.caddy")
for text in ("{$PEEKABOO_TELEMETRY_HOST}", "path /telemetry",
             "handle @telemetry", "import telemetry"):
    check(text in telemetry_site, f"telemetry-site.caddy has {text}")
staging_caddy = read("staging.caddy")
check("import game_site {$STAGING_GAME_HOST} "
      "{$STAGING_GAME_RELEASES_ROOT}/live/web "
      "127.0.0.1:{$STAGING_GAME_PUBLISH_PORT}" in staging_caddy,
      "staging.caddy uses the shared game_site snippet")

release_toml_raw = read("release.toml.example")
toml = tomllib.loads(release_toml_raw)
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
      "release compose defaults to the one-file setup, env file and game service")
check(re.search(r'^#\s*files\s*=\s*\["docker-compose\.yml",\s*"docker-compose\.game\.yml"\]\s*$',
                release_toml_raw, re.M) is not None,
      "release.toml.example has the commented two-file alternative")
check(re.search(r"^#\s*warnings_command\s*=", release_toml_raw, re.M) is not None,
      "release.toml.example keeps the commented warnings_command example")
check(int(toml["game"]["stop_timeout"].rstrip("s")) >= stop_timeout + min(stop_timeout, 5),
      "release stop timeout covers the entrypoint clean-stop wait")

sudoers = [line.strip() for line in read("release-gate.sudoers").splitlines()
           if line.strip() and not line.strip().startswith("#")]
check(any("env_reset" in line and "!setenv" in line and "!use_pty" in line
          for line in sudoers), "sudoers resets the environment and preserves stdin")
commands = [line for line in sudoers if "NOPASSWD:" in line]
check(len(commands) == 4, "sudoers allows exactly four commands")
for verb in ("stage", "status", "rollback"):
    expected = (f"/usr/local/bin/peekaboo-ctl release {verb} "
                "--game my-game --server prod-1")
    check(any(line.endswith(expected) and "*" not in line for line in commands),
          f"sudoers has an exact wildcard-free {verb} command")
expected_deploy = ("/usr/local/bin/peekaboo-ctl release stage "
                   "--game my-game --server prod-1 --apply")
check(any(line.endswith(expected_deploy) and "*" not in line for line in commands),
      "sudoers has the exact wildcard-free deploy command")
check("NOPASSWD: ALL" not in "\n".join(sudoers), "sudoers does not allow all commands")
check("docker" not in "\n".join(sudoers).lower(), "sudoers does not grant Docker access")

auth = read("authorized_keys.example")
check('restrict,command="/usr/local/sbin/peekaboo-release-gate"' in auth,
      "authorized_keys restricts the key to the gate command")
check("ssh-ed25519" in auth, "authorized_keys example has a key placeholder")

tmpfiles = read("tmpfiles.d.example")
check("d /run/my-game 0755 10002 10002 -" in tmpfiles,
      "tmpfiles example creates /run/my-game for the game uid")

for name in ("docker-compose.yml", "docker-compose.game.example.yml",
             "docker-compose.staging.yml", "Caddyfile",
             "caddy-global.caddy", "caddy-game-site.caddy", "caddy-extra.caddy",
             "telemetry.caddy", "telemetry-site.caddy", "staging.caddy",
             "staging-disabled.caddy", ".env.example", "release.toml.example",
             "release-gate", "release-gate.sudoers", "authorized_keys.example",
             "stop-entrypoint.sh", "Dockerfile.game", "tmpfiles.d.example",
             "staging.md"):
    _ = read(name)

guide = (root / "docs" / "guides" / "host-a-game.md").read_text(encoding="utf-8")
for text in ("deploy/host-template", "peekaboo-ctl release", "docker-host.md", "releases.md",
             "backups.md", "docker.md", "GAME_HOST", "web = false", "staging-disabled.caddy",
             "caddy-global.caddy", "caddy-game-site.caddy", "caddy-extra.caddy",
             "telemetry.caddy", "telemetry-site.caddy",
             "--address unix//run/caddy/admin.sock --config /etc/caddy/Caddyfile",
             "docker-compose.staging.yml", "docker-compose.game.example.yml",
             "docker-compose.game.yml", "One-file setup", "Two-file setup",
             "-f docker-compose.yml -f docker-compose.game.yml",
             "-f docker-compose.yml -f docker-compose.game.yml -f docker-compose.staging.yml",
             "base, game override, staging override",
             "config", "without merging", "live", "firewall"):
    check(text in guide, f"host guide mentions {text}")
check("docker compose up" in guide and "not" in guide.lower(),
      "host guide says not to deploy with docker compose up")
check(re.search(r"no TCP\s+admin port", guide, re.I) is not None,
      "host guide says the Caddy admin API is not on a TCP port")
guide_flat = " ".join(guide.split())
check("Caddy can start before the first release" in guide_flat
      and "cannot start until a release is staged" in guide_flat
      and "refuses to start" in guide_flat and "release.env" in guide_flat,
      "host guide documents Caddy before the first release and the release.env game guard")
check("GAME_RELEASE_ID=dev" not in guide,
      "host guide does not need a dummy GAME_RELEASE_ID before the first release")
releases_doc = (root / "docs" / "reference" / "releases.md").read_text(encoding="utf-8")
check("${GAME_RELEASE_ID:-none}" in releases_doc,
      "releases reference documents the GAME_RELEASE_ID none default")
check("refuses to start" in " ".join(releases_doc.split()) and "release.env" in releases_doc,
      "releases reference documents the release.env guard")
staging_md = read("staging.md")
staging_flat = " ".join(staging_md.split())
for text in ("caddy-global.caddy", "caddy-game-site.caddy", "caddy-extra.caddy",
             "telemetry.caddy", "telemetry-site.caddy",
             "--address unix//run/caddy/admin.sock --config /etc/caddy/Caddyfile",
             "docker-compose.game.example.yml", "docker-compose.game.yml",
             "One-file setup", "Two-file setup",
             "-f docker-compose.yml -f docker-compose.game.yml",
             "-f docker-compose.yml -f docker-compose.game.yml -f docker-compose.staging.yml",
             "base, game override, staging override", "without merging command edits"):
    check(text in staging_md, f"staging.md mentions {text}")
check("Caddy can start before the first release" in staging_flat
      and "cannot start until a release is staged" in staging_flat
      and "release.env" in staging_flat,
      "staging.md documents Caddy before the first release and the release.env game guard")
check("GAME_RELEASE_ID=dev" not in staging_md,
      "staging.md does not need a dummy GAME_RELEASE_ID before the first release")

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
# 1a. Validate the merged base + game override with Docker Compose when the
#     binary is available. Skipped without Docker; config is client-side.
# ---------------------------------------------------------------------------
if command -v docker >/dev/null 2>&1; then
  if docker compose version >/dev/null 2>&1; then
    compose_log="$WORKROOT/compose-config.log"
    if env \
      GAME_ID=my-game SERVER_ID=prod-1 COMPOSE_PROJECT_NAME=game-host \
      GAME_RUNTIME_IMAGE="registry.example.com/game@sha256:0000000000000000000000000000000000000000000000000000000000000000" \
      GAME_KEY_FILE=/run/peekaboo-key.json \
      GAME_RELEASES_ROOT=/var/lib/peekaboo-releases/my-game.prod-1 \
      GAME_RELEASE_ID=test \
      GAME_HOST=game.example.com \
      PEEKABOO_TELEMETRY_HOST= \
      CADDY_IMAGE="caddy@sha256:0000000000000000000000000000000000000000000000000000000000000000" \
      docker compose --project-directory "$TEMPLATE" \
      -f "$TEMPLATE/docker-compose.yml" \
      -f "$TEMPLATE/docker-compose.game.example.yml" \
      config --format json >"$compose_log" 2>&1; then
      if python3 - "$compose_log" <<'PY'
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
cmd = data["services"]["game"].get("command", [])
if isinstance(cmd, str):
    cmd = cmd.split()
cmd = [str(x) for x in cmd]
bad = [f for f in ("--serve", "--match-seconds", "--build-id") if f in cmd]
raise SystemExit(0 if not bad else 1)
PY
      then
        ok "docker compose config merges the game override without base example arguments"
      else
        bad "docker compose config merged command still has base example arguments (see $compose_log)"
      fi
    else
      bad "docker compose config failed for base + game override (see $compose_log)"
    fi
    compose_no_id_log="$WORKROOT/compose-config-no-release-id.log"
    if env -u GAME_RELEASE_ID \
      GAME_ID=my-game SERVER_ID=prod-1 COMPOSE_PROJECT_NAME=game-host \
      GAME_RUNTIME_IMAGE="registry.example.com/game@sha256:0000000000000000000000000000000000000000000000000000000000000000" \
      GAME_KEY_FILE=/run/peekaboo-key.json \
      GAME_RELEASES_ROOT=/var/lib/peekaboo-releases/my-game.prod-1 \
      GAME_HOST=game.example.com \
      PEEKABOO_TELEMETRY_HOST= \
      CADDY_IMAGE="caddy@sha256:0000000000000000000000000000000000000000000000000000000000000000" \
      docker compose --project-directory "$TEMPLATE" \
      -f "$TEMPLATE/docker-compose.yml" \
      config --format json >"$compose_no_id_log" 2>&1; then
      if python3 - "$compose_no_id_log" <<'PY'
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
vols = data["services"]["game"].get("volumes", [])
sources = [str(v.get("source", "")) for v in vols if isinstance(v, dict)]
ok = any(s.endswith("/releases/none/server") for s in sources)
raise SystemExit(0 if ok else 1)
PY
      then
        ok "docker compose config parses without GAME_RELEASE_ID or release.env"
      else
        bad "docker compose config without GAME_RELEASE_ID did not use releases/none/server (see $compose_no_id_log)"
      fi
    else
      bad "docker compose config failed without GAME_RELEASE_ID (see $compose_no_id_log)"
    fi
  else
    echo "SKIP: docker compose config check (docker compose plugin not available)"
  fi
else
  echo "SKIP: docker compose config check (docker not on PATH)"
fi

# ---------------------------------------------------------------------------
# 1b. Validate the Caddyfile with caddy when available:
#     telemetry off/on x staging off/on x empty/non-empty imports.
# ---------------------------------------------------------------------------
CADDY_BIN="${CADDY:-}"
if [ -z "$CADDY_BIN" ] && command -v caddy >/dev/null 2>&1; then
  CADDY_BIN="$(command -v caddy)"
fi
if [ -n "$CADDY_BIN" ] && command -v "$CADDY_BIN" >/dev/null 2>&1; then
  CADDY_FIXTURES="$WORKROOT/caddy-fixtures"
  mkdir -p "$CADDY_FIXTURES"
  cat >"$CADDY_FIXTURES/global.caddy" <<'EOF'
email admin@example.com
EOF
  cat >"$CADDY_FIXTURES/site.caddy" <<'EOF'
header X-Game-Host yes
@closed {
	not header Connection *Upgrade*
	not header Upgrade websocket
	not path /telemetry
}
handle @closed {
	respond "Closed for now" 503
}
EOF
  cat >"$CADDY_FIXTURES/extra.caddy" <<'EOF'
extra.example.com {
	respond "extra"
}
EOF
  cat >"$CADDY_FIXTURES/telemetry.caddy" <<'EOF'
(unused_telemetry) {
	respond "unused"
}
EOF

  # Run from a copy with /etc/caddy rewritten under WORKROOT so the test can
  # create and edit the import files without touching the host's /etc/caddy.
  prepare_caddy_case() {
    local case_dir="$1"
    local caddy_etc="$case_dir/etc/caddy"
    rm -rf "$case_dir"
    mkdir -p "$caddy_etc" "$case_dir/prod/live" "$case_dir/staging/live"
    cp "$TEMPLATE"/*.caddy "$caddy_etc/"
    sed "s#/etc/caddy/#${caddy_etc}/#g" "$TEMPLATE/Caddyfile" >"$case_dir/Caddyfile"
  }

  validate_caddy_case() {
    local telemetry="$1" staging="$2" imports="$3"
    local case_dir="$WORKROOT/caddy-case"
    local caddy_etc="$case_dir/etc/caddy"
    local log="$WORKROOT/caddy-${telemetry}-${staging}-${imports}.log"
    local label="telemetry $telemetry, staging $staging, $imports imports"
    prepare_caddy_case "$case_dir"
    if [ "$imports" = non-empty ]; then
      cp "$CADDY_FIXTURES/global.caddy" "$caddy_etc/caddy-global.caddy"
      cp "$CADDY_FIXTURES/site.caddy" "$caddy_etc/caddy-game-site.caddy"
      cp "$CADDY_FIXTURES/extra.caddy" "$caddy_etc/caddy-extra.caddy"
      if [ "$telemetry" = off ]; then
        cp "$CADDY_FIXTURES/telemetry.caddy" "$caddy_etc/telemetry.caddy"
      fi
    fi
    local env_args=(
      "GAME_HOST=game.example.com"
      "GAME_RELEASES_ROOT=$case_dir/prod"
      "GAME_PUBLISH_PORT=9080"
    )
    if [ "$telemetry" = on ]; then
      env_args+=("PEEKABOO_TELEMETRY_HOST=telemetry.example.com"
        "CADDY_TELEMETRY_IMPORT=$caddy_etc/telemetry-site.caddy")
    else
      env_args+=("PEEKABOO_TELEMETRY_HOST="
        "CADDY_TELEMETRY_IMPORT=$caddy_etc/telemetry.caddy")
    fi
    if [ "$staging" = on ]; then
      env_args+=("STAGING_GAME_HOST=staging.example.com"
        "STAGING_GAME_RELEASES_ROOT=$case_dir/staging"
        "STAGING_GAME_PUBLISH_PORT=9081"
        "CADDY_STAGING_IMPORT=$caddy_etc/staging.caddy")
    else
      env_args+=("CADDY_STAGING_IMPORT=$caddy_etc/staging-disabled.caddy")
    fi
    if env -u STAGING_GAME_HOST -u STAGING_GAME_RELEASES_ROOT \
      -u STAGING_GAME_PUBLISH_PORT "${env_args[@]}" \
      "$CADDY_BIN" validate --config "$case_dir/Caddyfile" --adapter caddyfile \
      >"$log" 2>&1; then
      ok "Caddyfile validates with $label"
    else
      bad "Caddyfile validates with $label (see $log)"
    fi
  }

  for telemetry in off on; do
    for staging in off on; do
      for imports in empty non-empty; do
        validate_caddy_case "$telemetry" "$staging" "$imports"
      done
    done
  done

  # The Caddyfile's default telemetry import must work without the Compose
  # variables, and the admin socket must be the Unix socket in the config.
  default_case="$WORKROOT/caddy-default"
  prepare_caddy_case "$default_case"
  if env -u CADDY_TELEMETRY_IMPORT -u PEEKABOO_TELEMETRY_HOST \
    -u STAGING_GAME_HOST -u STAGING_GAME_RELEASES_ROOT \
    -u STAGING_GAME_PUBLISH_PORT \
    GAME_HOST=game.example.com \
    GAME_RELEASES_ROOT="$default_case/prod" GAME_PUBLISH_PORT=9080 \
    CADDY_STAGING_IMPORT="$default_case/etc/caddy/staging-disabled.caddy" \
    "$CADDY_BIN" validate --config "$default_case/Caddyfile" --adapter caddyfile \
    >"$WORKROOT/caddy-default.log" 2>&1; then
    ok "Caddyfile validates with default imports and no telemetry host"
  else
    bad "Caddyfile validates with default imports and no telemetry host (see $WORKROOT/caddy-default.log)"
  fi

  # A missing game host must stop Caddy, never serve a site under another
  # address. An empty telemetry host is allowed and means no telemetry site.
  if env GAME_HOST= \
    GAME_RELEASES_ROOT="$default_case/prod" GAME_PUBLISH_PORT=9080 \
    PEEKABOO_TELEMETRY_HOST= \
    CADDY_TELEMETRY_IMPORT="$default_case/etc/caddy/telemetry.caddy" \
    CADDY_STAGING_IMPORT="$default_case/etc/caddy/staging-disabled.caddy" \
    "$CADDY_BIN" validate --config "$default_case/Caddyfile" --adapter caddyfile \
    >"$WORKROOT/caddy-empty-game-host.log" 2>&1; then
    bad "Caddyfile is rejected when GAME_HOST is empty"
  else
    ok "Caddyfile is rejected when GAME_HOST is empty"
  fi
  if env GAME_HOST=game.example.com \
    GAME_RELEASES_ROOT="$default_case/prod" GAME_PUBLISH_PORT=9080 \
    PEEKABOO_TELEMETRY_HOST= \
    CADDY_TELEMETRY_IMPORT="$default_case/etc/caddy/telemetry.caddy" \
    CADDY_STAGING_IMPORT="$default_case/etc/caddy/staging-disabled.caddy" \
    "$CADDY_BIN" validate --config "$default_case/Caddyfile" --adapter caddyfile \
    >"$WORKROOT/caddy-empty-telemetry-host.log" 2>&1; then
    ok "Caddyfile accepts an empty PEEKABOO_TELEMETRY_HOST"
  else
    bad "Caddyfile accepts an empty PEEKABOO_TELEMETRY_HOST (see $WORKROOT/caddy-empty-telemetry-host.log)"
  fi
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
assert_reject "unknown verb" "destroy my-game prod-1"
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
assert_gate "deploy applies" "deploy my-game prod-1" 0 \
  '{"schema":1,"result":"applied"}' \
  "-n /usr/local/bin/peekaboo-ctl release stage --game my-game --server prod-1 --apply"
assert_gate "deploy waiting exit code" "deploy my-game prod-1" 4 \
  '{"schema":1,"result":"waiting"}' \
  "-n /usr/local/bin/peekaboo-ctl release stage --game my-game --server prod-1 --apply"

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
assert_eq "$rc" 7 "entrypoint passes through normal game exit code (protected)"
rc=0
env -u GAME_STOP_FILE GAME_STOP_TIMEOUT=1 \
  bash "$ENTRY" "$WORKROOT/exit-game" || rc=$?
assert_eq "$rc" 7 "entrypoint passes through normal game exit code (no stop file)"

cat >"$WORKROOT/exit-200-game" <<'GAME'
#!/usr/bin/env bash
exit 200
GAME
chmod +x "$WORKROOT/exit-200-game"
rc=0
GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=1 \
  bash "$ENTRY" "$WORKROOT/exit-200-game" || rc=$?
assert_eq "$rc" 200 "entrypoint passes through an exit code above 128"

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

ep_pid=""
wait_for_pid() {
  for _ in $(seq 1 200); do
    [ -s "$WORKROOT/pid" ] && return 0
    sleep 0.01
  done
  return 1
}

start_entry() {
  local log="$1" game="$2"
  shift 2
  rm -f "$WORKROOT/pid"
  env -u GAME_STOP_FILE -u GAME_STOP_TIMEOUT -u GAME_PID_FILE \
    -u GAME_EXIT_CODE -u TERM_MARKER GAME_PID_FILE="$WORKROOT/pid" "$@" \
    bash "$ENTRY" "$game" >"$log" 2>&1 &
  ep_pid=$!
  wait_for_pid
}

rm -f "$WORKROOT/stop" "$WORKROOT/pid"
start_entry "$WORKROOT/term.out" "$WORKROOT/stop-game" \
  GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=3 GAME_EXIT_CODE=23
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

# Unprotected: entrypoint first forwards SIGTERM after the timeout.
rm -f "$WORKROOT/stop" "$WORKROOT/pid" "$WORKROOT/termmarker"
start_entry "$WORKROOT/term2.out" "$WORKROOT/term-game" \
  GAME_STOP_TIMEOUT=1 TERM_MARKER="$WORKROOT/termmarker"
kill -TERM "$ep_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
assert_eq "$rc" 55 "unprotected entrypoint forwards SIGTERM after the stop timeout"
assert_file "$WORKROOT/termmarker" "game received the forwarded SIGTERM"
assert_not_exists "$WORKROOT/stop" "no stop file is created without GAME_STOP_FILE"

# Unprotected: signal to the game first.
rm -f "$WORKROOT/stop" "$WORKROOT/pid" "$WORKROOT/termmarker"
start_entry "$WORKROOT/term-game-first.out" "$WORKROOT/term-game" \
  GAME_STOP_TIMEOUT=1 TERM_MARKER="$WORKROOT/termmarker"
game_pid="$(cat "$WORKROOT/pid")"
kill -TERM "$game_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
assert_eq "$rc" 55 "unprotected game handles SIGTERM sent to the game first"
assert_file "$WORKROOT/termmarker" "unprotected game received the direct SIGTERM"

# Unprotected: signal to both the game and the entrypoint.
rm -f "$WORKROOT/stop" "$WORKROOT/pid" "$WORKROOT/termmarker"
start_entry "$WORKROOT/term-game-both.out" "$WORKROOT/term-game" \
  GAME_STOP_TIMEOUT=1 TERM_MARKER="$WORKROOT/termmarker"
game_pid="$(cat "$WORKROOT/pid")"
kill -TERM "$game_pid" 2>/dev/null || true
kill -TERM "$ep_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
assert_eq "$rc" 55 "unprotected entrypoint passes the exit code when both get SIGTERM"
assert_file "$WORKROOT/termmarker" "unprotected game received SIGTERM when both are signaled"

# Protected: signal to the game first is ignored; the entrypoint still stops it
# through the stop file.
rm -f "$WORKROOT/stop" "$WORKROOT/pid"
start_entry "$WORKROOT/protected-game-first.out" "$WORKROOT/stop-game" \
  GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=3 GAME_EXIT_CODE=23
game_pid="$(cat "$WORKROOT/pid")"
kill -TERM "$game_pid" 2>/dev/null || true
sleep 0.2
if kill -0 "$game_pid" 2>/dev/null; then
  ok "protected game ignores a direct SIGTERM"
else
  bad "protected game exited on a direct SIGTERM"
fi
assert_not_exists "$WORKROOT/stop" "direct game signal does not create the stop file"
kill -TERM "$ep_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
assert_eq "$rc" 23 "protected entrypoint stops a game signaled first via stop file"
assert_file "$WORKROOT/stop" "protected entrypoint creates the stop file"

# Protected: signal to both the game and the entrypoint.
rm -f "$WORKROOT/stop" "$WORKROOT/pid"
start_entry "$WORKROOT/protected-both.out" "$WORKROOT/stop-game" \
  GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=3 GAME_EXIT_CODE=23
game_pid="$(cat "$WORKROOT/pid")"
kill -TERM "$game_pid" 2>/dev/null || true
kill -TERM "$ep_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
assert_eq "$rc" 23 "protected entrypoint stops via stop file when both get SIGTERM"
assert_file "$WORKROOT/stop" "protected entrypoint creates stop file when both are signaled"

cat >"$WORKROOT/stubborn-game" <<'GAME'
#!/usr/bin/env bash
printf '%s\n' "$$" >"${GAME_PID_FILE:?}"
trap '' TERM
while :; do
  sleep 0.05
done
GAME
chmod +x "$WORKROOT/stubborn-game"

# Protected: timeout goes straight to SIGKILL.
rm -f "$WORKROOT/stop" "$WORKROOT/pid"
start_entry "$WORKROOT/term3.out" "$WORKROOT/stubborn-game" \
  GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=1
game_pid="$(cat "$WORKROOT/pid")"
kill -TERM "$ep_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
assert_eq "$rc" 137 "protected entrypoint kills a stubborn game at the stop timeout"
if kill -0 "$game_pid" 2>/dev/null; then
  bad "entrypoint left the protected game process running"
else
  ok "entrypoint cleans up the protected game process"
fi
if grep -q "did not exit after SIGTERM" "$WORKROOT/term3.out"; then
  bad "protected timeout message claims a forwarded SIGTERM"
else
  ok "protected timeout reports the stop timeout, not a forwarded SIGTERM"
fi

# Unprotected: timeout forwards SIGTERM, waits up to 5s, then kills.
rm -f "$WORKROOT/stop" "$WORKROOT/pid"
start_entry "$WORKROOT/term3-unprotected.out" "$WORKROOT/stubborn-game" \
  GAME_STOP_TIMEOUT=1
game_pid="$(cat "$WORKROOT/pid")"
kill -TERM "$ep_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
assert_eq "$rc" 137 "unprotected entrypoint kills a stubborn game after SIGTERM"
if kill -0 "$game_pid" 2>/dev/null; then
  bad "entrypoint left the unprotected stubborn game running"
else
  ok "entrypoint cleans up the unprotected stubborn game"
fi
if grep -q "did not exit after SIGTERM" "$WORKROOT/term3-unprotected.out"; then
  ok "unprotected timeout reports the forwarded SIGTERM path"
else
  bad "unprotected timeout did not report the forwarded SIGTERM path"
fi
assert_not_exists "$WORKROOT/stop" "unprotected stop does not create a stop file"

# Protected: second signal goes straight to SIGKILL before the timeout.
rm -f "$WORKROOT/stop" "$WORKROOT/pid"
start_entry "$WORKROOT/second-protected.out" "$WORKROOT/stubborn-game" \
  GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=8
game_pid="$(cat "$WORKROOT/pid")"
SECONDS=0
kill -TERM "$ep_pid" 2>/dev/null || true
sleep 0.2
kill -TERM "$ep_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
elapsed=$SECONDS
assert_eq "$rc" 137 "protected second signal kills a stubborn game"
if [ "$elapsed" -lt 4 ]; then
  ok "protected second signal did not wait for the timeout"
else
  bad "protected second signal waited ${elapsed}s for the timeout"
fi
if kill -0 "$game_pid" 2>/dev/null; then
  bad "entrypoint left the protected game running after a second signal"
else
  ok "protected second signal cleans up the game process"
fi

# Unprotected: second signal forwards SIGTERM immediately.
rm -f "$WORKROOT/stop" "$WORKROOT/pid" "$WORKROOT/termmarker"
start_entry "$WORKROOT/second-unprotected.out" "$WORKROOT/term-game" \
  GAME_STOP_TIMEOUT=8 TERM_MARKER="$WORKROOT/termmarker"
SECONDS=0
kill -TERM "$ep_pid" 2>/dev/null || true
sleep 0.2
kill -TERM "$ep_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
elapsed=$SECONDS
assert_eq "$rc" 55 "unprotected second signal forwards SIGTERM and passes exit code"
assert_file "$WORKROOT/termmarker" "unprotected game received SIGTERM on the second signal"
if [ "$elapsed" -lt 4 ]; then
  ok "unprotected second signal did not wait for the timeout"
else
  bad "unprotected second signal waited ${elapsed}s for the timeout"
fi

# A child killed from outside keeps the 128+signal status without a stop signal.
rm -f "$WORKROOT/stop" "$WORKROOT/pid"
start_entry "$WORKROOT/external-kill.out" "$WORKROOT/stubborn-game" \
  GAME_STOP_FILE="$WORKROOT/stop" GAME_STOP_TIMEOUT=8
game_pid="$(cat "$WORKROOT/pid")"
kill -KILL "$game_pid" 2>/dev/null || true
rc=0
wait "$ep_pid" || rc=$?
assert_eq "$rc" 137 "entrypoint keeps the exit status when the game is killed externally"
if kill -0 "$game_pid" 2>/dev/null; then
  bad "externally killed game process still exists"
else
  ok "externally killed game process is gone"
fi

if [ "$fail_count" -ne 0 ]; then
  echo "$fail_count test(s) failed, $pass_count passed" >&2
  exit 1
fi
echo "$pass_count tests passed"
