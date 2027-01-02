#!/usr/bin/env bash
# Shared Docker Engine installation from Docker's official Debian apt repository.
# Sourced by guest/setup.sh and guest/clean-docker-setup.sh. The caller defines
# log() and passes its log tag as the first argument.

install_docker_from_official_repo() {
  local tag="${1:-vm-setup}" VERSION_CODENAME
  export DEBIAN_FRONTEND=noninteractive

  log "installing base packages and Docker from the official Debian repository"
  if ! apt-get update; then
    echo "[${tag}] ERROR: apt-get update failed; outbound network is required" >&2
    exit 1
  fi
  if ! apt-get install -y --no-install-recommends ca-certificates curl gnupg jq python3; then
    echo "[${tag}] ERROR: could not install base packages" >&2
    exit 1
  fi
  install -m 0755 -d /etc/apt/keyrings
  if ! curl -fsSL --retry 3 https://download.docker.com/linux/debian/gpg \
    -o /etc/apt/keyrings/docker.asc; then
    echo "[${tag}] ERROR: could not download Docker's official apt signing key from download.docker.com; outbound network is required" >&2
    exit 1
  fi
  chmod a+r /etc/apt/keyrings/docker.asc
  VERSION_CODENAME="$(sed -n 's/^VERSION_CODENAME=//p' /etc/os-release | head -n 1)"
  if [ -z "$VERSION_CODENAME" ]; then
    echo "[${tag}] ERROR: could not determine Debian codename from /etc/os-release" >&2
    exit 1
  fi
  if ! printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian %s stable\n' \
    "$(dpkg --print-architecture)" "${VERSION_CODENAME}" \
    >/etc/apt/sources.list.d/docker.list; then
    echo "[${tag}] ERROR: could not write Docker's apt source list" >&2
    exit 1
  fi
  if ! apt-get update; then
    echo "[${tag}] ERROR: apt-get update failed for Docker's official Debian repository; outbound network is required" >&2
    exit 1
  fi
  if ! apt-get install -y --no-install-recommends \
    docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin; then
    echo "[${tag}] ERROR: could not install Docker Engine from Docker's official Debian repository" >&2
    exit 1
  fi

  if ! systemctl enable --now docker; then
    echo "[${tag}] ERROR: Docker failed to start; outbound network and Docker's official apt repository are required" >&2
    exit 1
  fi
  for _ in $(seq 1 60); do
    if docker info >/dev/null 2>&1; then
      break
    fi
    sleep 1
  done
  if ! docker info >/dev/null 2>&1; then
    echo "[${tag}] ERROR: Docker is not usable after installation" >&2
    exit 1
  fi
}
