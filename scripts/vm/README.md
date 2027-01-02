# VM release tests

`scripts/vm/vm-test.sh` runs the game-release workflow inside a real Debian 13
cloud VM under qemu/KVM. It is not part of `make check` or the required CI
jobs; run it with `make vm-test` when changing releases, the host tools,
installers, helper units or the game container path.

The script downloads the pinned Debian genericcloud amd64 image, verifies its
SHA-256 before booting and caches it by checksum under
`${TMPDIR:-/tmp}/peekaboo-vm-cache` (override with `VM_TEST_CACHE`).

- URL: `https://cloud.debian.org/images/cloud/trixie/20261217-2695/debian-13-genericcloud-amd64-20261217-2695.qcow2`
- SHA-256: `439392024a2d372cd83d32f115196f3eec70436ae98a5d3adbf3f9232b1b4369`

The base image is read-only; each run gets a qcow2 overlay. The first boot
installs Docker Engine from Docker's official Debian apt repository
(`https://download.docker.com/linux/debian`), so it needs outbound network
access to the Debian and Docker apt repositories. If the download or Docker
install fails, the run fails with a clear error; it never fakes a pass.

Requirements on the host: `qemu-system-x86_64`, `qemu-img`, `/dev/kvm`,
`cloud-localds`, `genisoimage`, `ssh`, `ssh-keygen`, `curl`, `sha256sum`,
`awk`, `sed`, `tar`, Python 3 and the Go toolchain used by the repository. The default test game
image is built from `scratch` inside the VM, so no container registry is needed. The optional
template phase builds and pushes its runtime image in the guest too, and needs outbound access
to Docker Hub for its pinned public base and Caddy images. The optional Docker phases
build the repository `Dockerfile` in the guest and pull its base images and the other public
images their Compose files use.

## What it covers

The VM runs the repository's real `deploy/install-docker-host.sh` unattended
with the release units, helper socket, tmpfiles entry for `/run/minimal-game`
and generated adapter. Peekaboo itself runs as a native systemd service as the
game user, wired to the helper socket.

Guest tests check:

- first deploy and status/release consistency
- deploy waits for an active match and keeps the drain file present while the release waits
- the drain file is removed after apply, discard and hold
- default mode finishes the current match in full, reports `draining:true` while it finishes and
  starts no new match; with the tick timer on, back-to-back matches finish the running match in
  full and the timer then applies a staged release without a manual apply
- a game starting a new match while draining keeps the release waiting
- missing, invalid and stale status files are unknown and never switch
- wrong-schema, bad-checksum, wrong `--sha256` and path-traversal archives are
  rejected without changing state
- the newest of two staged releases wins and replaced releases are removed
- rollback, repeat rollback and previous-release state
- hold blocks apply/restart/rollback, discard works while held, and clearing
  the hold allows the next deploy
- the Peekaboo service reaches the helper socket, applies and discards through
  the admin operations API, stays within the helper's 32 MB `MemoryMax` for
  `systemctl`-using actions, and recovers after restarting the helper
- Peekaboo stopped and absent: the game and release CLI keep working, a tick
  starts the game while Peekaboo is absent, and the service recovers
- helper socket down: operations return a clear `helper_unavailable` error and
  helper restart recovers
- `peekaboo server status` reports connected build/health, unknown servers exit 3,
  usage errors exit 2 without JSON, and a stopped service exits 4 with `last_seen_at`
- the off-site backup hook delivers a new native backup, skips unchanged ones, reports
  a failing hook through the status file and admin API, retries it, and stays disabled
- reboot with the same overlay: tmpfiles recreates the run folder, units and
  the tick timer come back, state and the running release recover
- killing qemu at random moments during `apply --force` and booting the same
  overlay again: the release tick recovers the interrupted transaction and
  exactly one complete release is live, with state, `live/web`, `release.env`,
  container mount and status build id agreeing

The kill loop defaults to 20 iterations and can be shortened for a quick run.

### Template phase (`VM_TEST_TEMPLATE=1`)

After the default suite, the same VM is prepared from the real `deploy/host-template/` files
under `/opt/game-host` as `my-game`/`prod-1` and `guest/template-tests.sh` checks:

- first deploy over SSH through the release gate as the unprivileged `deploy` user: stage from
  stdin, status, rollback through the gate, bad verbs and extra arguments refused, no shell
- HTTPS page through Caddy shows the release's `web/` content, WebSocket through Caddy gets the
  status snapshot with the build id, `POST /telemetry` works and `GET` returns 405, `state.json`
  is not served
- healthcheck reports healthy and creates no connection to the game; the game connects to
  Peekaboo with the release build id
- staging a release during a match: the match keeps its full length, the tick timer deploys the
  release, page and WebSocket build id switch, and the Caddy container is not restarted
- a broken first release leaves nothing running; a later one rolls back to the previous release; rollback through the gate works
- `docker stop` records exit code 0; with Peekaboo stopped the release tick starts the game, the
  game keeps running, and it reconnects when Peekaboo returns
- staging is turned on per the guide with a second Compose project on its own release root,
  port and run folder, serves its own page isolated from production, then is turned off
- reboot during a match three times with the same overlay: each reboot records the server run
  as `stopped` with `clean=1`, the boot verb removes the shutdown flag, tmpfiles recreates
  `/run/my-game`, Peekaboo, the helper socket, Docker, the relay, the tick timer, production
  and staging games and Caddy return, and the production page, WebSocket build id and Peekaboo
  connection work again without manual steps

Allowed substitutions in the guest template copy, and nothing else in the template files:

- values in `/opt/game-host/.env` (`GAME_ID`, `SERVER_ID`, `PEEKABOO_URL`, `GAME_RUNTIME_IMAGE`,
  `GAME_BINARY`, paths, `GAME_MATCH_SECONDS=20`, hostnames)
- `tls internal` added to the guest's `/opt/game-host/Caddyfile` copy for the game and telemetry
  sites (Caddy's internal CA is then used with test hostnames)
- the test hostnames `game.example.com`, `telemetry.example.com` and `staging.example.com` in
  `/etc/hosts` pointing at `127.0.0.1` (no public DNS); a small unit ordered after cloud-init's
  final stage and enabled in `cloud-init.target` restores them after cloud-init rewrites
  `/etc/hosts` at boot
- the runtime image is built from the actual `Dockerfile.game` in the guest and pushed to a
  local registry on `127.0.0.1:5000`, so `.env` gets a real digest; the pinned Caddy image is
  pulled in the guest
- staging uses its own copy of the template at `/opt/game-host-staging` with its own `.env`,
  release config, key and run folder as the guide's staging steps require
- the test game is the Go `scripts/vm/testgame` binary in the release archives

Peekaboo runs as a native service in this phase. That service listens on loopback only, which a
game container cannot reach, so the guest runs a small `agent-relay.py` unit that forwards the
Docker bridge gateway's port `18788` to `127.0.0.1:8788`. It is ordered to stop after
`peekaboo-release-shutdown@my-game.prod-1.service` so the game's goodbye still reaches Peekaboo
during a reboot. Real hosts run Peekaboo in Docker for games in Docker.

### Real example archive (`VM_TEST_TEMPLATE=1` and `VM_TEST_EXAMPLE_ARCHIVE=FILE`)

After the template tests, including the reboot check, the same guest deploys the real exported
`minimal-game` archive at `FILE` over the host template:

- registers `minimal-game` and its real manifest in Peekaboo, rotates its `prod-1` server key
  (the default suite already owns that server row), and switches `/opt/game-host/.env` to
  `GAME_BINARY=minimal-game.x86_64`, `GAME_ID=minimal-game` and the example key file
- stages the archive through the SSH release gate during a match; the running match keeps its
  full length, the tick timer applies the release after it finishes, and the release files
  match `release.json`
- checks the example page through Caddy (`index.html`), `index.wasm` and `index.pck` with HTTP
  200, the WebSocket status snapshot with the release build id, the example game connected to
  Peekaboo with that build id, and `docker stop` exiting 0

### Docker Peekaboo (`VM_TEST_DOCKER=1`)

Runs on its own clone of the default-suite overlay. It stops the native Peekaboo service and
the default suite, builds the real repository `Dockerfile` in the guest as `peekaboo:local`,
and starts only the `net`, `peekaboo`, `relay` and `backup` Compose services; tailscale is not
started because it needs a login. The host template game uses the shipped default
`PEEKABOO_URL=ws://peekaboo:18788/v1/server`. `guest/docker-tests.sh` checks:

- Peekaboo Compose runs as uid 10001, its healthcheck is healthy and it cannot see or mount the
  Docker socket; the helper socket is active with mode 0660 and group 10001, and a game
  container running as uid 10002 with the host run folder mounted gets permission denied
- first deploy and game connection, health, helper capabilities and probe through the admin API
  reached in the Compose network namespace with `Host`, `Tailscale-User-Login` and CSRF
- dashboard `restart`, `apply_pending`, `rollback`, `discard_pending` and `hold_set`/`hold_clear`,
  each checked against release state, files, container image/mount, health and status build id
- `apply_pending` during a match leaves the release waiting and keeps the old release running;
  the match finishes its full length and the next apply switches to the new release
- helper restart recovers, and with the helper socket down the admin API reports
  `helper_unavailable` (503) before recovering when the socket returns
- a dashboard apply racing a CLI apply leaves one consistent release, state, `release.env` and
  container
- removing and recreating only the Peekaboo container while the game runs leaves the game
  container and release untouched and the game reconnects; `peekaboo server status` works
  inside the stack, exits 4 with a null build id while removed, and works after recreation
- the off-site backup hook reads the Compose backup volume, copies the archive, reports
  delivered/unchanged through the status file and admin API, and state survives reboot
- reboot returns the Compose stack, native Peekaboo stays disabled, the helper, tick timer and
  run folder return, and the game, release state and Peekaboo connection recover

### Updater Docker test (`VM_TEST_UPDATE_DOCKER=1`)

Runs on its own clone of the default-suite overlay. It stops and disables the native Peekaboo
service to free loopback ports 8788/8789, checks the tracked source payload at
`/opt/peekaboo-vm/src`, then runs `scripts/test-update-docker.sh` unchanged from that directory.
The optional source payload includes `Dockerfile` inputs, the root Compose files, updater helpers
and the test script, all copied from `git ls-files`.

### Installer host-fixes phase (`VM_TEST_HOST_FIXES=1`)

Runs on its own clone of the default-suite overlay. It installs the Docker-host tools with a
fresh helper gid and game uid, `--operator game-operator` and `--egress-block`, then checks that
`peekaboo-helper` was created, the operator can read a `0640` status file but not the key or
helper socket, the run folder is `2750` with group `peekaboo-operators`, and the egress slice
allows loopback while blocking internet, before and after a reboot.

### Clean Docker-only phase (`VM_TEST_CLEAN_DOCKER=1`)

Runs on a fresh overlay of the pinned pristine Debian base image, not on the default-suite
overlay, with its own minimal cloud-init seed (`scripts/vm/cloud-init/clean-user-data.tmpl`).
The guest setup only installs Docker from Docker's official Debian repository and copies the
guest scripts, deploy assets and binaries to `/opt/peekaboo-vm`; it creates no Peekaboo group
or user. `guest/clean-docker-tests.sh` first asserts the guest has no group with gid `10001`,
no passwd entry with uid `10001`, and no `peekaboo` or `peekaboo-helper` group or user, then
runs `deploy/install-docker-host.sh --binary ... --yes` with the default helper gid `10001`
and game uid `10002`. It checks that `peekaboo-helper` was created with gid `10001`, no
`peekaboo` group or user was created, the helper socket is active with mode `0660` and group
`10001`, `--check` exits 0, and the installer state records `HELPER_GROUP_CREATED`. After a
reboot it checks the socket and group persist and `--check` still exits 0.

## Options

| Environment | Meaning |
|---|---|
| `VM_TEST_KEEP=1` | keep the overlay, ISO files, logs and SSH key and print the path |
| `VM_TEST_KILL_ITERATIONS=N` | kill-during-apply iterations (default `20`; `0` skips) |
| `VM_TEST_CACHE=DIR` | image cache directory |
| `VM_TEST_SKIP_DOWNLOAD=1` | require an already cached image with the pinned checksum; fail otherwise |
| `VM_TEST_ALLOW_TCG=1` | allow slow TCG emulation when KVM is unavailable |
| `VM_TEST_TEMPLATE=1` | also run the `deploy/host-template` phase (default `0`) |
| `VM_TEST_EXAMPLE_ARCHIVE=FILE` | with `VM_TEST_TEMPLATE=1`: deploy this real example archive after the template checks |
| `VM_TEST_DOCKER=1` | also run the Docker Peekaboo + helper phase (default `0`) |
| `VM_TEST_UPDATE_DOCKER=1` | also run `scripts/test-update-docker.sh` unchanged (default `0`) |
| `VM_TEST_HOST_FIXES=1` | also run the installer group, operator and egress phase (default `0`) |
| `VM_TEST_CLEAN_DOCKER=1` | also run the clean Docker-only install phase on the pristine base image (default `0`) |
| `VM_TEST_MEM=MB` | guest memory (default `2048`; `3072` optional, `4096` with Docker/update) |
| `VM_TEST_CPUS=N` | guest CPUs (default `2`; `4` with an optional phase) |
| `VM_TEST_SSH_PORT=PORT` | fixed loopback SSH forward port; default picks a free port per boot |

Each optional phase runs on a fresh qcow2 clone and resizes the overlay virtual disk as needed
(6 GiB template and clean Docker, 8 GiB with an example archive, 12 GiB for the Docker and
updater phases), keeping the phases independently selectable and combinable. Except for the
clean Docker phase, which boots a fresh overlay of the pristine cache image, they clone the
default-suite overlay. The phases run one VM at a time.

On failure, the latest serial console and guest test logs are printed. With
`VM_TEST_KEEP=1` the work directory and per-iteration serial logs are kept.
