#!/usr/bin/env bash
# Test deploy/docker/peekaboo-update with a stateful stub docker command.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORKROOT="$(mktemp -d "${TMPDIR:-/tmp}/peekaboo-update-test.XXXXXX")"
trap 'rm -rf -- "$WORKROOT"' EXIT

HOST_BIN="$WORKROOT/bin"
mkdir -p "$HOST_BIN"
cat > "$HOST_BIN/peekaboo-ctl" <<'STUB'
#!/usr/bin/env bash
if [ "${1:-}" = version ] && [ "${2:-}" = --json ]; then
  if [ -f "${STUB_DIR:?}/host_tools_missing" ]; then
    exit 127
  fi
  v=0.2.0
  c=dev
  if [ -f "$STUB_DIR/host_tools_version" ]; then v=$(cat "$STUB_DIR/host_tools_version"); fi
  if [ -f "$STUB_DIR/host_tools_commit" ]; then c=$(cat "$STUB_DIR/host_tools_commit"); fi
  printf '{"version":"%s","commit":"%s"}\n' "$v" "$c"
  exit 0
fi
exit 2
STUB
chmod +x "$HOST_BIN/peekaboo-ctl"

STUB_DOCKER="$WORKROOT/stub-docker"
cat > "$STUB_DOCKER" <<'STUB'
#!/usr/bin/env bash
set -uo pipefail
: "${STUB_DIR:?}"

log() { printf '%s\n' "$*" >> "$STUB_DIR/calls.log"; }

getcfg() {
  local key="$1" def="${2:-}" v=""
  if [ -f "$STUB_DIR/config" ]; then
    v=$(awk -F= -v k="$key" '$1 == k { sub(/^[^=]*=/, ""); out = $0 } END { printf "%s", out }' "$STUB_DIR/config")
  fi
  if [ -n "$v" ]; then printf '%s' "$v"; else printf '%s' "$def"; fi
}

resolve_ref() {
  local ref="$1" line r i
  if [ -d "$STUB_DIR/images/$ref" ]; then
    printf '%s' "$ref"
    return 0
  fi
  if [ -f "$STUB_DIR/tags" ]; then
    while IFS=$'\t' read -r r i; do
      if [ "$r" = "$ref" ]; then
        printf '%s' "$i"
        return 0
      fi
    done < "$STUB_DIR/tags"
  fi
  return 1
}

set_tag() {
  local ref="$1" id="$2" tmp
  touch "$STUB_DIR/tags"
  tmp=$(mktemp "$STUB_DIR/.tags.XXXXXX")
  awk -F'\t' -v r="$ref" '$1 != r' "$STUB_DIR/tags" > "$tmp"
  printf '%s\t%s\n' "$ref" "$id" >> "$tmp"
  mv "$tmp" "$STUB_DIR/tags"
}

env_pin() {
  local file="$1" out
  out=$(awk '
    BEGIN { in_s = 0; in_d = 0; v = ""; sq = sprintf("%c", 39) }
    {
      line = $0
      if (!in_s && !in_d && index(line, "PEEKABOO_IMAGE=") == 1) {
        v = substr(line, length("PEEKABOO_IMAGE=") + 1)
      }
      n = length(line)
      i = 1
      while (i <= n) {
        c = substr(line, i, 1)
        if (in_s) {
          if (c == sq) in_s = 0
        } else if (in_d) {
          if (c == "\\") i++
          else if (c == "\"") in_d = 0
        } else {
          if (c == sq) in_s = 1
          else if (c == "\"") in_d = 1
          else if (c == "#") break
        }
        i++
      }
    }
    END { printf "%s", v }
  ' "$file" 2>/dev/null || true)
  if [ -n "$out" ]; then printf '%s' "$out"; else printf '%s' "ghcr.io/ammunoz/peekaboo:latest"; fi
}

apply_container() {
  local svc="$1" img="$2" running="$3" health="$4" config_image="$5" d
  d="$STUB_DIR/containers/$svc"
  mkdir -p "$d"
  printf '%s\n' "$img" > "$d/image"
  printf '%s\n' "$running" > "$d/running"
  printf '%s\n' "$health" > "$d/health"
  printf '0\n' > "$d/restarts"
  printf '%s\n' "$config_image" > "$d/config_image"
  printf '0\n' > "$STUB_DIR/upcheck_$svc"
}

inner_peekaboo() {
  local img="$1"
  shift
  log "peekaboo image=$img args=$*"
  case "${1:-}" in
    version)
      if [ "${2:-}" = "--json" ]; then
        cat "$STUB_DIR/images/$img/version"
      else
        printf 'peekaboo test\n'
      fi
      return 0
      ;;
    backup)
      if [ "${2:-}" = "verify" ]; then
        local vfile=""
        shift 2
        while [ $# -gt 0 ]; do
          case "$1" in
            --file) vfile="$2"; shift 2 ;;
            *) shift ;;
          esac
        done
        if [ "$(getcfg verify_fail 0)" = "1" ]; then
          log "verify fail image=$img file=$vfile"
          return 1
        fi
        if [ ! -f "$STUB_DIR/containerfs$vfile" ]; then
          log "verify missing image=$img file=$vfile"
          return 1
        fi
        log "verify ok image=$img file=$vfile"
        return 0
      fi
      if [ "$(getcfg backup_fail 0)" = "1" ]; then
        log "backup fail image=$img"
        return 1
      fi
      shift
      local outdir="/var/backups/peekaboo" path
      while [ $# -gt 0 ]; do
        case "$1" in
          --out) outdir="$2"; shift 2 ;;
          --config|--db) shift 2 ;;
          *) shift ;;
        esac
      done
      path="$outdir/peekaboo-$(date +%s%N).db.zst"
      mkdir -p "$STUB_DIR/containerfs$outdir"
      printf '%s\n' "$img" > "$STUB_DIR/containerfs$path"
      log "backup ok image=$img path=$path"
      printf '%s\n' "$path"
      return 0
      ;;
    restore)
      if [ "$(getcfg restore_fail 0)" = "1" ]; then
        log "restore fail image=$img"
        return 1
      fi
      shift
      local file=""
      while [ $# -gt 0 ]; do
        case "$1" in
          --file) file="$2"; shift 2 ;;
          --config|--db) shift 2 ;;
          --yes|--force) shift ;;
          *) shift ;;
        esac
      done
      if [ ! -f "$STUB_DIR/containerfs$file" ]; then
        log "restore missing image=$img file=$file"
        return 1
      fi
      printf '%s\n' "$img" >> "$STUB_DIR/restorations.log"
      log "restore ok image=$img file=$file"
      return 0
      ;;
  esac
  return 0
}

compose_cmd() {
  local sub="$1"
  shift
  case "$sub" in
    ps)
      local any=0 arg svc="" d count
      for arg in "$@"; do
        case "$arg" in
          -*a*) any=1 ;;
          -*) ;;
          *) svc="$arg" ;;
        esac
      done
      [ -n "$svc" ] || return 0
      d="$STUB_DIR/containers/$svc"
      [ -d "$d" ] || return 0
      if [ "$any" = "0" ] && [ -f "$STUB_DIR/upcheck_$svc" ]; then
        count=$(cat "$STUB_DIR/upcheck_$svc")
        count=$((count + 1))
        printf '%s\n' "$count" > "$STUB_DIR/upcheck_$svc"
        if [ "$count" -ge 2 ] && [ "$(getcfg restart_after_up 0)" = "1" ]; then
          printf '1\n' > "$d/restarts"
          if [ "$svc" = "peekaboo" ]; then printf 'unhealthy\n' > "$d/health"; fi
        fi
      fi
      if [ "$any" = "1" ] || [ "$(cat "$d/running")" = "true" ]; then
        printf 'cid-%s\n' "$svc"
      fi
      return 0
      ;;
    up)
      local services=() arg svc pin img health ref new_ts
      while [ $# -gt 0 ]; do
        arg="$1"
        case "$arg" in
          -d|--no-deps|--no-build|--wait) shift ;;
          --pull|--wait-timeout) shift 2 ;;
          -*) shift ;;
          *) services+=("$arg"); shift ;;
        esac
      done
      pin=$(env_pin "$PWD/.env")
      for svc in "${services[@]}"; do
        if [ "$svc" = "tailscale" ]; then
          local d="$STUB_DIR/containers/tailscale"
          if [ ! -d "$d" ]; then return 0; fi
          ref=$(cat "$d/config_image")
          new_ts=$(resolve_ref "$ref" || cat "$d/image")
          health="healthy"
          if [ "$(getcfg tailscale_health healthy)" = "unhealthy" ]; then health="unhealthy"; fi
          apply_container tailscale "$new_ts" true "$health" "$ref"
          if [ "$(getcfg tailscale_up_fail 0)" = "1" ] && [ ! -f "$STUB_DIR/tailscale_up_failed_once" ]; then
            touch "$STUB_DIR/tailscale_up_failed_once"
            printf 'false\n' > "$d/running"
            return 1
          fi
          printf 'true\n' > "$d/running"
          continue
        fi
        if ! img=$(resolve_ref "$pin"); then
          log "compose up unresolved pin=$pin"
          return 1
        fi
        case "$svc" in
          peekaboo|backup)
            health="none"
            if [ "$svc" = "peekaboo" ]; then
              health=$(getcfg health_after_up healthy)
            fi
            if [ -n "$(getcfg unhealthy_image "")" ] && [ "$(getcfg unhealthy_image "")" = "$img" ]; then
              health="unhealthy"
            fi
            apply_container "$svc" "$img" true "$health" "$pin"
            ;;
        esac
      done
      if [ -d "$STUB_DIR/containers/peekaboo" ]; then
        if [ -n "$(getcfg fail_image "")" ] && [ "$(cat "$STUB_DIR/containers/peekaboo/image")" = "$(getcfg fail_image "")" ]; then
          printf 'false\n' > "$STUB_DIR/containers/peekaboo/running"
          return 1
        fi
        if [ "$(getcfg up_fail 0)" = "1" ]; then
          printf 'false\n' > "$STUB_DIR/containers/peekaboo/running"
          return 1
        fi
      fi
      return 0
      ;;
    exec)
      local svc="" rest=() img
      while [ $# -gt 0 ]; do
        case "$1" in
          -T|-i|-t) shift ;;
          --user|-u) shift 2 ;;
          -*) shift ;;
          *) svc="$1"; shift; break ;;
        esac
      done
      if [ $# -gt 0 ]; then shift; fi
      rest=("$@")
      if [ ! -f "$STUB_DIR/containers/$svc/image" ]; then
        log "exec no container $svc"
        return 1
      fi
      img=$(cat "$STUB_DIR/containers/$svc/image")
      log "compose exec service=$svc image=$img args=${rest[*]}"
      inner_peekaboo "$img" "${rest[@]}"
      return $?
      ;;
    run)
      local entry="" svc="" rest=() pin img
      while [ $# -gt 0 ]; do
        case "$1" in
          --rm|--no-deps|-T) shift ;;
          --entrypoint) entry="$2"; shift 2 ;;
          -*) shift ;;
          *) svc="$1"; shift; break ;;
        esac
      done
      rest=("$@")
      pin=$(env_pin "$PWD/.env")
      if ! img=$(resolve_ref "$pin"); then
        log "run unresolved pin=$pin svc=$svc"
        return 1
      fi
      log "compose run service=$svc entrypoint=$entry image=$img"
      inner_peekaboo "$img" "${rest[@]}"
      return $?
      ;;
    stop)
      if [ "$(getcfg stop_fail 0)" = "1" ]; then
        log "stop fail"
        return 1
      fi
      local svc
      for svc in "$@"; do
        if [ -d "$STUB_DIR/containers/$svc" ]; then
          printf 'false\n' > "$STUB_DIR/containers/$svc/running"
        fi
      done
      return 0
      ;;
  esac
  return 0
}

cmd="$1"
shift
log "docker $cmd $*"
case "$cmd" in
  compose)
    compose_cmd "$@"
    ;;
  pull)
    ref="$1"
    if [ "$(getcfg fail_pull 0)" = "1" ]; then
      log "pull fail $ref"
      exit 1
    fi
    id=""
    if [ -f "$STUB_DIR/pullmap" ]; then
      id=$(awk -F'\t' -v r="$ref" '$1 == r { v = $2 } END { printf "%s", v }' "$STUB_DIR/pullmap")
    fi
    if [ -z "$id" ]; then
      log "pull unknown $ref"
      exit 1
    fi
    if [ ! -d "$STUB_DIR/images/$id" ] && [ -d "$STUB_DIR/registry/$id" ]; then
      cp -R "$STUB_DIR/registry/$id" "$STUB_DIR/images/$id"
    fi
    set_tag "$ref" "$id"
    if [ -f "$STUB_DIR/images/$id/repodigests" ]; then
      while IFS= read -r dig; do
        [ -n "$dig" ] && set_tag "$dig" "$id"
      done < "$STUB_DIR/images/$id/repodigests"
    fi
    ;;
  image)
    sub="$1"
    shift
    case "$sub" in
      inspect)
        fmt=""
        ref=""
        while [ $# -gt 0 ]; do
          case "$1" in
            --format) fmt="$2"; shift 2 ;;
            *) ref="$1"; shift ;;
          esac
        done
        if ! id=$(resolve_ref "$ref"); then
          log "image inspect unknown $ref"
          exit 1
        fi
        case "$fmt" in
          *'{{.Id}}'*)
            printf '%s\n' "$id"
            ;;
          *RepoDigests*)
            if [ -f "$STUB_DIR/images/$id/repodigests" ]; then cat "$STUB_DIR/images/$id/repodigests"; fi
            if [ -f "$STUB_DIR/images/$id/repotags" ]; then cat "$STUB_DIR/images/$id/repotags"; fi
            ;;
          *)
            cat "$STUB_DIR/images/$id/version" 2>/dev/null || true
            ;;
        esac
        ;;
      ls)
        for d in "$STUB_DIR"/images/*; do
          [ -d "$d" ] || continue
          basename "$d"
        done
        ;;
    esac
    ;;
  inspect)
    fmt=""
    cid=""
    while [ $# -gt 0 ]; do
      case "$1" in
        --format) fmt="$2"; shift 2 ;;
        -*) shift ;;
        *) cid="$1"; shift ;;
      esac
    done
    case "$cid" in
      cid-*) svc="${cid#cid-}" ;;
      *) log "inspect unknown cid $cid"; exit 1 ;;
    esac
    d="$STUB_DIR/containers/$svc"
    [ -d "$d" ] || { log "inspect missing $cid"; exit 1; }
    case "$fmt" in
      *'Config.Image'*) cat "$d/config_image" ;;
      *'State.Running'*) cat "$d/running" ;;
      *'State.Health'*) cat "$d/health" ;;
      *'RestartCount'*) cat "$d/restarts" ;;
      *'.Image'*) cat "$d/image" ;;
      *) ;;
    esac
    ;;
  tag)
    src="$1"
    dst="$2"
    if ! id=$(resolve_ref "$src"); then
      log "tag unknown $src"
      exit 1
    fi
    set_tag "$dst" "$id"
    ;;
  rmi)
    if ! id=$(resolve_ref "$1"); then
      exit 0
    fi
    for d in "$STUB_DIR"/containers/*; do
      [ -d "$d" ] || continue
      if [ "$(cat "$d/image" 2>/dev/null)" = "$id" ]; then
        log "rmi in use $id"
        exit 1
      fi
    done
    log "rmi $id"
    rm -rf "$STUB_DIR/images/$id"
    if [ -f "$STUB_DIR/tags" ]; then
      tmp=$(mktemp "$STUB_DIR/.tags.XXXXXX")
      awk -F'\t' -v i="$id" '$2 != i' "$STUB_DIR/tags" > "$tmp"
      mv "$tmp" "$STUB_DIR/tags"
    fi
    ;;
  run)
    entry=""
    img=""
    rest=()
    while [ $# -gt 0 ]; do
      case "$1" in
        --rm) shift ;;
        --network) shift 2 ;;
        --entrypoint) entry="$2"; shift 2 ;;
        -*) shift ;;
        *) img="$1"; shift; break ;;
      esac
    done
    rest=("$@")
    if ! id=$(resolve_ref "$img"); then
      log "run unknown image $img"
      exit 1
    fi
    log "docker run entrypoint=$entry image=$id args=${rest[*]}"
    inner_peekaboo "$id" "${rest[@]}"
    ;;
esac
STUB
chmod +x "$STUB_DOCKER"

pass_count=0
fail_count=0
ok() {
  pass_count=$((pass_count + 1))
  printf 'PASS: %s\n' "$1"
}
bad() {
  fail_count=$((fail_count + 1))
  printf 'FAIL: %s\n' "$1"
}
assert_eq() {
  local desc="$1" want="$2" got="$3"
  if [ "$want" = "$got" ]; then ok "$desc"; else bad "$desc (want '$want', got '$got')"; fi
}
assert_out_has() {
  local desc="$1" text="$2"
  case "$OUT" in
    *"$text"*) ok "$desc" ;;
    *) bad "$desc (missing '$text' in output: $OUT)" ;;
  esac
}
assert_file_has() {
  local desc="$1" file="$2" text="$3"
  if grep -qF -- "$text" "$file" 2>/dev/null; then
    ok "$desc"
  else
    bad "$desc (missing '$text' in $file)"
  fi
}
assert_file_lacks() {
  local desc="$1" file="$2" text="$3"
  if grep -qF -- "$text" "$file" 2>/dev/null; then
    bad "$desc (unexpected '$text' in $file)"
  else
    ok "$desc"
  fi
}

CASE=""
STUB=""
OUT=""
RC=0

setup_case() {
  CASE="$WORKROOT/$1"
  STUB="$CASE/stub"
  mkdir -p "$CASE/project" "$CASE/state" "$STUB/images" "$STUB/registry" "$STUB/containers"
  printf '%s\n' "$CASE/project" > "$CASE/conf"
  : > "$STUB/tags"
  : > "$STUB/pullmap"
}

add_image() {
  local id="$1" version="$2" db="$3" repo="$4" dig="$5"
  mkdir -p "$STUB/images/$id"
  cat > "$STUB/images/$id/version" <<JSON
{
  "version": "$version",
  "commit": "dev",
  "database_version": $db
}
JSON
  if [ -n "$repo" ] && [ -n "$dig" ]; then
    printf '%s@%s\n' "$repo" "$dig" > "$STUB/images/$id/repodigests"
  fi
  cp -R "$STUB/images/$id" "$STUB/registry/$id"
}
add_tag() {
  printf '%s\t%s\n' "$1" "$2" >> "$STUB/tags"
}
map_pull() {
  printf '%s\t%s\n' "$1" "$2" >> "$STUB/pullmap"
}
cfg_set() {
  printf '%s=%s\n' "$1" "$2" >> "$STUB/config"
}
add_container() {
  local svc="$1" img="$2" running="$3" health="$4" restarts="$5" config_image="$6" d
  d="$STUB/containers/$svc"
  mkdir -p "$d"
  printf '%s\n' "$img" > "$d/image"
  printf '%s\n' "$running" > "$d/running"
  printf '%s\n' "$health" > "$d/health"
  printf '%s\n' "$restarts" > "$d/restarts"
  printf '%s\n' "$config_image" > "$d/config_image"
  rm -f "$STUB/upcheck_$svc"
}

ENV_SAMPLE="# project settings
TS_AUTHKEY=
TAILSCALE_HOST=peekaboo.example.ts.net
PEEKABOO_ADMIN=admin@example.com
PEEKABOO_CHANNEL=registry.example/peekaboo:edge
PEEKABOO_IMAGE=registry.example/peekaboo:old
EXTRA_CONFIG='
PEEKABOO_IMAGE=registry.example/peekaboo:decoy
'
EXTRA_ROLES='
[[grant]]
login = \"bob@example.com\"
'
#PEEKABOO_IMAGE=registry.example/peekaboo:commented
"

standard_case() {
  local name="$1" old_db="$2" new_db="$3"
  setup_case "$name"
  add_image "sha256:oldimg" "0.1.0" "$old_db" "registry.example/peekaboo" "sha256:olddig"
  add_image "sha256:newimg" "0.2.0" "$new_db" "registry.example/peekaboo" "sha256:newdig"
  add_tag "registry.example/peekaboo:old" "sha256:oldimg"
  add_tag "registry.example/peekaboo:new" "sha256:newimg"
  add_tag "registry.example/peekaboo@sha256:olddig" "sha256:oldimg"
  map_pull "registry.example/peekaboo:edge" "sha256:newimg"
  add_container peekaboo "sha256:oldimg" true healthy 0 "registry.example/peekaboo:old"
  add_container backup "sha256:oldimg" true none 0 "registry.example/peekaboo:old"
  printf '%s' "$ENV_SAMPLE" > "$CASE/project/.env"
  chmod 0600 "$CASE/project/.env"
}

run_update() {
  local hook="${1:-}" rc=0
  local -a envargs=(
    "PATH=$HOST_BIN:$PATH"
    "STUB_DIR=$STUB"
    "PEEKABOO_UPDATE_DOCKER=$STUB_DOCKER"
    "PEEKABOO_UPDATE_CONF=$CASE/conf"
    "PEEKABOO_UPDATE_STATE_DIR=$CASE/state"
    "PEEKABOO_UPDATE_SLEEP=0"
    "PEEKABOO_UPDATE_WAIT_TIMEOUT=5"
    "PEEKABOO_UPDATE_TEST_KILL_AFTER=$hook"
  )
  set +e
  OUT=$(env -u PEEKABOO_IMAGE -u PEEKABOO_CHANNEL -u COMPOSE_PROJECT_NAME "${envargs[@]}" \
    "$ROOT/deploy/docker/peekaboo-update" 2>&1)
  rc=$?
  set -e
  RC=$rc
}

status_field() {
  sed -n 's/.*"'"$1"'":"\([^"]*\)".*/\1/p' "$CASE/state/status.json"
}
restore_count() {
  if [ -f "$STUB/restorations.log" ]; then
    wc -l < "$STUB/restorations.log" | tr -d ' '
  else
    printf 0
  fi
}
calls_matching() {
  local pat="$1"
  if [ -f "$STUB/calls.log" ]; then
    grep -cF -- "$pat" "$STUB/calls.log" || true
  else
    printf 0
  fi
}
env_value() {
  awk '
    BEGIN { in_s = 0; in_d = 0; v = ""; sq = sprintf("%c", 39) }
    {
      line = $0
      if (!in_s && !in_d && index(line, "PEEKABOO_IMAGE=") == 1) {
        v = substr(line, length("PEEKABOO_IMAGE=") + 1)
      }
      n = length(line)
      i = 1
      while (i <= n) {
        c = substr(line, i, 1)
        if (in_s) {
          if (c == sq) in_s = 0
        } else if (in_d) {
          if (c == "\\") i++
          else if (c == "\"") in_d = 0
        } else {
          if (c == sq) in_s = 1
          else if (c == "\"") in_d = 1
          else if (c == "#") break
        }
        i++
      }
    }
    END { printf "%s", v }
  ' "$CASE/project/.env"
}
expected_env_with_pin() {
  local file="$1" value="$2"
  awk -v newval="$value" '
    BEGIN { in_s = 0; in_d = 0; sq = sprintf("%c", 39) }
    {
      line = $0
      if (!in_s && !in_d && index(line, "PEEKABOO_IMAGE=") == 1) {
        print "PEEKABOO_IMAGE=" newval
      } else {
        print line
      }
      n = length(line)
      i = 1
      while (i <= n) {
        c = substr(line, i, 1)
        if (in_s) {
          if (c == sq) in_s = 0
        } else if (in_d) {
          if (c == "\\") i++
          else if (c == "\"") in_d = 0
        } else {
          if (c == sq) in_s = 1
          else if (c == "\"") in_d = 1
          else if (c == "#") break
        }
        i++
      }
    }
  ' "$file"
}
env_mode() {
  stat -c '%a' "$CASE/project/.env"
}
env_owner() {
  stat -c '%u:%g' "$CASE/project/.env"
}

# 1. Good update: pin written, backup verified with old image, cleanup, .env preserved.
standard_case good 7 8
cp "$CASE/project/.env" "$CASE/env.before"
owner_before=$(env_owner)
mode_before=$(env_mode)
add_image "sha256:extra" "0.0.1" 6 "registry.example/peekaboo" "sha256:extradig"
add_tag "registry.example/peekaboo:extra" "sha256:extra"
run_update
assert_eq "good update exit 0" 0 "$RC"
assert_eq "good update status updated" updated "$(status_field result)"
assert_eq "good update digest" "registry.example/peekaboo@sha256:newdig" "$(status_field digest)"
assert_eq "good update previous digest" "registry.example/peekaboo@sha256:olddig" "$(status_field previous_digest)"
assert_eq "good update status failed empty" "" "$(status_field failed_digest)"
assert_eq "good update tailscale skipped" skipped "$(status_field tailscale)"
assert_file_has "good update records matching host tools" "$CASE/state/status.json" '"host_tools":{"version":"0.2.0","commit":"dev","matches":true}'
assert_eq "good update env pin" "registry.example/peekaboo@sha256:newdig" "$(env_value)"
assert_eq "good update env mode kept" "$mode_before" "$(env_mode)"
assert_eq "good update env owner kept" "$owner_before" "$(env_owner)"
expected_env_with_pin "$CASE/env.before" "registry.example/peekaboo@sha256:newdig" > "$CASE/env.expected"
if cmp -s "$CASE/env.expected" "$CASE/project/.env"; then ok "good update preserves other .env bytes"; else bad "good update changed other .env bytes"; fi
assert_file_has "good update keeps decoy inside quotes" "$CASE/project/.env" "PEEKABOO_IMAGE=registry.example/peekaboo:decoy"
assert_eq "good update restore never runs" 0 "$(restore_count)"
assert_file_has "good update backup used old image" "$STUB/calls.log" "backup ok image=sha256:oldimg path=/var/backups/peekaboo/pre-update/"
assert_file_has "good update verify used old image" "$STUB/calls.log" "verify ok image=sha256:oldimg"
assert_file_has "good update up waits with no deps" "$STUB/calls.log" "compose up -d --no-deps --no-build --pull never --wait --wait-timeout 5 peekaboo backup"
assert_file_has "good update kept previous tag" "$STUB/tags" $'peekaboo-update:previous\tsha256:oldimg'
if [ ! -d "$STUB/images/sha256:extra" ]; then ok "good update removed old repo image"; else bad "good update kept old repo image"; fi
if [ -d "$STUB/images/sha256:oldimg" ] && [ -d "$STUB/images/sha256:newimg" ]; then ok "good update kept current and previous"; else bad "good update removed current or previous"; fi

# 2. Already running the channel digest.
standard_case unchanged 7 7
map_pull "registry.example/peekaboo:edge" "sha256:oldimg"
run_update
assert_eq "unchanged exit 0" 0 "$RC"
assert_eq "unchanged status unchanged" unchanged "$(status_field result)"
assert_eq "unchanged env pin kept" "registry.example/peekaboo:old" "$(env_value)"
assert_eq "unchanged no backup" 0 "$(calls_matching 'backup ok')"
assert_eq "unchanged no up" 0 "$(calls_matching 'compose up')"

# 3. Unhealthy after the health window: rollback, restore, record failed digest.
standard_case unhealthy 7 8
cfg_set restart_after_up 1
run_update
assert_eq "unhealthy exit 1" 1 "$RC"
assert_eq "unhealthy status rolled_back" rolled_back "$(status_field result)"
assert_eq "unhealthy digest" "registry.example/peekaboo@sha256:newdig" "$(status_field digest)"
assert_eq "unhealthy failed digest" "registry.example/peekaboo@sha256:newdig" "$(status_field failed_digest)"
assert_eq "unhealthy restore once" 1 "$(restore_count)"
assert_file_has "unhealthy restore used old image" "$STUB/calls.log" "restore ok image=sha256:oldimg"
assert_file_lacks "restore never uses --force" "$STUB/calls.log" "--force"
assert_eq "unhealthy old pin written back" "registry.example/peekaboo:old" "$(env_value)"
assert_eq "unhealthy old container running" true "$(cat "$STUB/containers/peekaboo/running")"
assert_eq "unhealthy old image running" "sha256:oldimg" "$(cat "$STUB/containers/peekaboo/image")"

# 4. Failed digest is not retried on the next run.
up_before=$(calls_matching 'compose up')
cfg_set restart_after_up 0
run_update
assert_eq "failed digest rerun exit 0" 0 "$RC"
assert_eq "failed digest rerun unchanged" unchanged "$(status_field result)"
assert_eq "failed digest still recorded" "registry.example/peekaboo@sha256:newdig" "$(status_field failed_digest)"
assert_eq "failed digest not retried" "$up_before" "$(calls_matching 'compose up')"
assert_eq "failed digest restore still once" 1 "$(restore_count)"

# 5. Failed start with a database version change restores the pre-update backup.
standard_case upfail 7 8
cfg_set fail_image "sha256:newimg"
run_update
assert_eq "up failure exit 1" 1 "$RC"
assert_eq "up failure status rolled_back" rolled_back "$(status_field result)"
assert_eq "up failure restore once" 1 "$(restore_count)"
assert_file_has "up failure restore used old image" "$STUB/calls.log" "restore ok image=sha256:oldimg"
assert_eq "up failure old pin written back" "registry.example/peekaboo:old" "$(env_value)"
assert_eq "up failure old image healthy" healthy "$(cat "$STUB/containers/peekaboo/health")"

# 6. Same database version skips restore during rollback.
standard_case sameversion 7 7
cfg_set restart_after_up 1
run_update
assert_eq "same version rollback exit 1" 1 "$RC"
assert_eq "same version rollback status" rolled_back "$(status_field result)"
assert_eq "same version restore skipped" 0 "$(restore_count)"
assert_eq "same version old image restored" "sha256:oldimg" "$(cat "$STUB/containers/peekaboo/image")"
assert_eq "same version old pin restored" "registry.example/peekaboo:old" "$(env_value)"

# 7. Killed after pull (before step 6): recovery does nothing and rerun updates.
standard_case killpull 7 7
run_update after_pull
assert_eq "killed after pull exit 137" 137 "$RC"
run_update
assert_eq "killed after pull rerun exit 0" 0 "$RC"
assert_eq "killed after pull rerun updated" updated "$(status_field result)"
assert_eq "killed after pull no restore" 0 "$(restore_count)"

# 8. Killed after backup (before step 6).
standard_case killbackup 7 7
run_update after_backup
assert_eq "killed after backup exit 137" 137 "$RC"
run_update
assert_eq "killed after backup rerun exit 0" 0 "$RC"
assert_eq "killed after backup rerun updated" updated "$(status_field result)"
assert_eq "killed after backup no restore" 0 "$(restore_count)"

# 9. Killed in step 6 after the pin was written, before up: old pin back, never restore.
standard_case killpin 7 8
run_update after_pin
assert_eq "killed after pin exit 137" 137 "$RC"
assert_eq "killed after pin env had new pin" "registry.example/peekaboo@sha256:newdig" "$(env_value)"
assert_eq "killed after pin old still running" "sha256:oldimg" "$(cat "$STUB/containers/peekaboo/image")"
run_update
assert_eq "killed after pin rerun exit 0" 0 "$RC"
assert_eq "killed after pin rerun updated" updated "$(status_field result)"
assert_eq "killed after pin restore never runs" 0 "$(restore_count)"

# 10. Killed in step 7 with new version healthy: finish as success, no restore.
standard_case killuphealthy 7 8
run_update after_up
assert_eq "killed after up exit 137" 137 "$RC"
assert_eq "killed after up new running" "sha256:newimg" "$(cat "$STUB/containers/peekaboo/image")"
run_update
assert_eq "killed healthy rerun exit 0" 0 "$RC"
assert_eq "killed healthy rerun updated" updated "$(status_field result)"
assert_eq "killed healthy no restore" 0 "$(restore_count)"
assert_eq "killed healthy no second up" 1 "$(calls_matching 'compose up')"

# 11. Killed in step 7 with new version unhealthy: rollback without marking failed, retry once.
standard_case killupbad 7 8
cfg_set restart_after_up 0
cfg_set unhealthy_image "sha256:newimg"
run_update after_up
assert_eq "killed unhealthy exit 137" 137 "$RC"
run_update
assert_eq "killed unhealthy rerun exit 1" 1 "$RC"
assert_eq "killed unhealthy retried once then rolled_back" rolled_back "$(status_field result)"
assert_eq "killed unhealthy restore ran twice" 2 "$(restore_count)"
assert_eq "killed unhealthy failed digest recorded after retry" "registry.example/peekaboo@sha256:newdig" "$(status_field failed_digest)"

# 12. Killed in step 8 before restore: rerun completes rollback and restores once.
standard_case killrollbackstop 7 8
cfg_set restart_after_up 1
run_update after_rollback_stop
assert_eq "killed before restore exit 137" 137 "$RC"
assert_eq "killed before restore no restore yet" 0 "$(restore_count)"
assert_eq "killed before restore old pin written" "registry.example/peekaboo:old" "$(env_value)"
cfg_set restart_after_up 0
run_update
assert_eq "killed before restore rerun exit 1" 1 "$RC"
assert_eq "killed before restore rerun rolled_back" rolled_back "$(status_field result)"
assert_eq "killed before restore restore once" 1 "$(restore_count)"
assert_eq "killed before restore no new retry" rolled_back "$(status_field result)"

# 13. Killed in step 8 after restore recorded: rerun never restores twice.
standard_case killrollbackrestore 7 8
cfg_set restart_after_up 1
run_update after_rollback_restore
assert_eq "killed after restore exit 137" 137 "$RC"
assert_eq "killed after restore ran once" 1 "$(restore_count)"
cfg_set restart_after_up 0
run_update
assert_eq "killed after restore rerun exit 1" 1 "$RC"
assert_eq "killed after restore rerun rolled_back" rolled_back "$(status_field result)"
assert_eq "restore never ran twice" 1 "$(restore_count)"
assert_eq "killed after restore failed digest recorded" "registry.example/peekaboo@sha256:newdig" "$(status_field failed_digest)"

# 14. No network: offline, nothing changed.
standard_case offline 7 7
cfg_set fail_pull 1
cp "$CASE/project/.env" "$CASE/env.before"
run_update
assert_eq "offline exit 0" 0 "$RC"
assert_eq "offline status offline" offline "$(status_field result)"
if cmp -s "$CASE/env.before" "$CASE/project/.env"; then ok "offline keeps .env unchanged"; else bad "offline changed .env"; fi
assert_eq "offline no backup" 0 "$(calls_matching 'backup ok')"
assert_eq "offline no up" 0 "$(calls_matching 'compose up')"
assert_file_has "offline clears transaction" "$CASE/state/state" "STEP="

# 15. Manual pin: PEEKABOO_IMAGE differs from the last written digest.
standard_case pinned 7 7
mkdir -p "$CASE/state"
printf 'LAST_WRITTEN=registry.example/peekaboo@sha256:previouswritten\n' > "$CASE/state/state"
cp "$CASE/project/.env" "$CASE/env.before"
run_update
assert_eq "manual pin exit 0" 0 "$RC"
assert_eq "manual pin status pinned" pinned "$(status_field result)"
if cmp -s "$CASE/env.before" "$CASE/project/.env"; then ok "manual pin keeps .env unchanged"; else bad "manual pin changed .env"; fi
assert_eq "manual pin no pull" 0 "$(calls_matching 'docker pull')"
assert_eq "manual pin no backup" 0 "$(calls_matching 'backup ok')"

# 16. Empty channel: exit 0 and do nothing at all.
standard_case nochannel 7 7
printf 'PEEKABOO_CHANNEL=\nPEEKABOO_IMAGE=whatever\n' > "$CASE/project/.env"
run_update
assert_eq "empty channel exit 0" 0 "$RC"
if [ ! -f "$STUB/calls.log" ]; then ok "empty channel makes no docker calls"; else bad "empty channel called docker"; fi
if [ ! -f "$CASE/state/status.json" ]; then ok "empty channel writes no status"; else bad "empty channel wrote status"; fi

# 17. Adding PEEKABOO_IMAGE when absent preserves every other byte and the mode.
standard_case addpin 7 7
cat > "$CASE/project/.env" <<'ENV'
TS_AUTHKEY=
TAILSCALE_HOST=peekaboo.example.ts.net
PEEKABOO_ADMIN=admin@example.com
PEEKABOO_CHANNEL=registry.example/peekaboo:edge
EXTRA_CONFIG='
PEEKABOO_IMAGE=registry.example/peekaboo:decoy
'
ENV
chmod 0640 "$CASE/project/.env"
cp "$CASE/project/.env" "$CASE/env.before"
before_lines=$(wc -l < "$CASE/env.before")
run_update
assert_eq "add pin exit 0" 0 "$RC"
assert_eq "add pin status updated" updated "$(status_field result)"
assert_eq "add pin mode kept" 640 "$(env_mode)"
assert_eq "add pin value" "registry.example/peekaboo@sha256:newdig" "$(env_value)"
head -n "$before_lines" "$CASE/project/.env" > "$CASE/env.head"
if cmp -s "$CASE/env.before" "$CASE/env.head"; then ok "add pin keeps earlier bytes"; else bad "add pin changed earlier bytes"; fi
assert_eq "add pin appends pin as last line" "PEEKABOO_IMAGE=registry.example/peekaboo@sha256:newdig" "$(tail -n 1 "$CASE/project/.env")"
assert_file_has "add pin keeps decoy inside quotes" "$CASE/project/.env" "PEEKABOO_IMAGE=registry.example/peekaboo:decoy"

# 18. Locally built running image is refused with a message.
standard_case localimage 7 7
rm -f "$STUB/images/sha256:oldimg/repodigests"
add_container peekaboo "sha256:oldimg" true healthy 0 "peekaboo:local"
printf 'PEEKABOO_CHANNEL=registry.example/peekaboo:edge\nPEEKABOO_IMAGE=peekaboo:local\n' > "$CASE/project/.env"
cp "$CASE/project/.env" "$CASE/env.before"
run_update
assert_eq "local image exit 1" 1 "$RC"
assert_eq "local image status error" error "$(status_field result)"
assert_out_has "local image explains how to switch" "switch"
assert_eq "local image no backup" 0 "$(calls_matching 'backup ok')"
if cmp -s "$CASE/env.before" "$CASE/project/.env"; then ok "local image keeps .env unchanged"; else bad "local image changed .env"; fi

# 19. No container: clear message, exit 1, no state or env changes.
setup_case nocontainer
printf 'PEEKABOO_CHANNEL=registry.example/peekaboo:edge\n' > "$CASE/project/.env"
cp "$CASE/project/.env" "$CASE/env.before"
run_update
assert_eq "missing container exit 1" 1 "$RC"
assert_out_has "missing container message" "no peekaboo container"
if cmp -s "$CASE/env.before" "$CASE/project/.env"; then ok "missing container keeps .env unchanged"; else bad "missing container changed .env"; fi
if [ ! -f "$CASE/state/state" ] && [ ! -f "$CASE/state/status.json" ]; then ok "missing container writes no state"; else bad "missing container wrote state"; fi

# 20. Stop failure: rollback_failed without restore, loud message names backup file.
standard_case stopfail 7 8
cfg_set restart_after_up 1
cfg_set stop_fail 1
run_update
assert_eq "stop failure exit 1" 1 "$RC"
assert_eq "stop failure status rollback_failed" rollback_failed "$(status_field result)"
assert_eq "stop failure no restore" 0 "$(restore_count)"
assert_out_has "stop failure names rollback_failed" "ROLLBACK FAILED"
assert_out_has "stop failure names backup file" "Backup file:"
assert_out_has "stop failure names backup path" "/var/backups/peekaboo/pre-update/"

# 21. Old version unhealthy after rollback: rollback_failed names the backup file.
standard_case oldunhealthy 7 8
cfg_set restart_after_up 1
cfg_set unhealthy_image "sha256:oldimg"
run_update
assert_eq "old unhealthy exit 1" 1 "$RC"
assert_eq "old unhealthy status rollback_failed" rollback_failed "$(status_field result)"
assert_eq "old unhealthy restored before failing" 1 "$(restore_count)"
assert_out_has "old unhealthy loud rollback_failed" "ROLLBACK FAILED"
assert_out_has "old unhealthy names backup path" "/var/backups/peekaboo/pre-update/"

# 22. Backup verification failure aborts with nothing changed.
standard_case verifyfail 7 7
cfg_set verify_fail 1
cp "$CASE/project/.env" "$CASE/env.before"
run_update
assert_eq "verify fail exit 1" 1 "$RC"
assert_eq "verify fail status error" error "$(status_field result)"
assert_eq "verify fail no up" 0 "$(calls_matching 'compose up')"
if cmp -s "$CASE/env.before" "$CASE/project/.env"; then ok "verify fail keeps .env unchanged"; else bad "verify fail changed .env"; fi

# 23. Tailscale update failure restores its old image and leaves Peekaboo updated.
standard_case tailscale 7 7
add_image "sha256:tsold" "ts1" 0 "tailscale/tailscale" "sha256:tsolddig"
add_image "sha256:tsnew" "ts2" 0 "tailscale/tailscale" "sha256:tsnewdig"
add_tag "tailscale/tailscale:latest" "sha256:tsold"
add_container tailscale "sha256:tsold" true healthy 0 "tailscale/tailscale:latest"
map_pull "tailscale/tailscale:latest" "sha256:tsnew"
cfg_set tailscale_up_fail 1
run_update
assert_eq "tailscale failure exit 1" 1 "$RC"
assert_eq "tailscale failure peekaboo updated" updated "$(status_field result)"
assert_eq "tailscale failure recorded" failed "$(status_field tailscale)"
assert_eq "tailscale failure env new pin" "registry.example/peekaboo@sha256:newdig" "$(env_value)"
assert_file_has "tailscale failure put old image tag back" "$STUB/tags" $'tailscale/tailscale:latest\tsha256:tsold'
assert_eq "tailscale failure old container running" "sha256:tsold" "$(cat "$STUB/containers/tailscale/image")"

# 24. Tailscale normally updates.
standard_case tailscaleok 7 7
add_image "sha256:tsold" "ts1" 0 "tailscale/tailscale" "sha256:tsolddig"
add_image "sha256:tsnew" "ts2" 0 "tailscale/tailscale" "sha256:tsnewdig"
add_tag "tailscale/tailscale:latest" "sha256:tsold"
add_container tailscale "sha256:tsold" true healthy 0 "tailscale/tailscale:latest"
map_pull "tailscale/tailscale:latest" "sha256:tsnew"
run_update
assert_eq "tailscale update exit 0" 0 "$RC"
assert_eq "tailscale update status updated" updated "$(status_field result)"
assert_eq "tailscale update recorded" updated "$(status_field tailscale)"
assert_eq "tailscale new container running" "sha256:tsnew" "$(cat "$STUB/containers/tailscale/image")"

# 25. Tailscale stopped is skipped.
standard_case tailscaleskip 7 7
add_image "sha256:tsold" "ts1" 0 "tailscale/tailscale" "sha256:tsolddig"
add_tag "tailscale/tailscale:latest" "sha256:tsold"
add_container tailscale "sha256:tsold" false healthy 0 "tailscale/tailscale:latest"
map_pull "tailscale/tailscale:latest" "sha256:tsnew"
run_update
assert_eq "tailscale stopped exit 0" 0 "$RC"
assert_eq "tailscale stopped skipped" skipped "$(status_field tailscale)"
assert_eq "tailscale stopped no pull" 0 "$(calls_matching 'docker pull tailscale/tailscale:latest')"

# 26. Host tools mismatch is recorded and warned, never a failure.
standard_case hostmismatch 7 7
printf '0.1.0\n' > "$STUB/host_tools_version"
run_update
assert_eq "host mismatch exit 0" 0 "$RC"
assert_eq "host mismatch status updated" updated "$(status_field result)"
assert_file_has "host mismatch records false" "$CASE/state/status.json" '"host_tools":{"version":"0.1.0","commit":"dev","matches":false}'
assert_out_has "host mismatch warns" "do not match peekaboo 0.2.0"

# 27. Missing peekaboo-ctl records null matches.
standard_case hostmissing 7 7
touch "$STUB/host_tools_missing"
run_update
assert_eq "host missing exit 0" 0 "$RC"
assert_file_has "host missing records null" "$CASE/state/status.json" '"host_tools":{"version":"","commit":"","matches":null}'
if [ "${OUT#*do not match}" = "$OUT" ]; then ok "host missing has no mismatch warning"; else bad "host missing warned about mismatch"; fi

echo "results: $pass_count passed, $fail_count failed"
[[ "$fail_count" -eq 0 ]]
