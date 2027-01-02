package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	dir := t.TempDir()
	out, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	errf, err := os.Create(filepath.Join(dir, "err"))
	if err != nil {
		t.Fatal(err)
	}
	code := run(args, out, errf)
	out.Close()
	errf.Close()
	stdout, _ := os.ReadFile(out.Name())
	stderr, _ := os.ReadFile(errf.Name())
	return code, string(stdout), string(stderr)
}

func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCLIAdapterAndHold(t *testing.T) {
	dir := t.TempDir()
	adapters := filepath.Join(t.TempDir(), "adapters.d")
	probe := script(t, dir, "probe.sh", `printf '%s\n' '{"unit":"active","version":"9","drained":true,"pending":null,"previous":"8","detail":"cli"}'`)
	marker := filepath.Join(dir, "mutated")
	mut := script(t, dir, "mutate.sh", fmt.Sprintf(`touch %q`, marker))
	holdFile := filepath.Join(dir, "deploy.hold")
	lockFile := filepath.Join(dir, "deploy.lock")
	src := filepath.Join(dir, "src.toml")
	body := fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
probe = [%q]
hold_file = %q
native_lock = %q

[actions.restart]
argv = [%q]
timeout = "5s"
`, probe, holdFile, lockFile, mut)
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(src, 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runCLI(t, "adapter", "add", src, "--adapters-dir", adapters)
	if code != 0 {
		t.Fatalf("adapter add = %d, stderr=%s", code, errOut)
	}
	var sum map[string]any
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("adapter add output not JSON: %v (%q)", err, out)
	}
	if sum["game_id"] != "minimal-game" || sum["server_id"] != "prod" || sum["hold"] != true {
		t.Fatalf("summary = %v", sum)
	}
	if _, err := os.Stat(filepath.Join(adapters, "minimal-game.prod.toml")); err != nil {
		t.Fatalf("registered adapter missing: %v", err)
	}

	// adapter test runs probe only.
	code, out, errOut = runCLI(t, "adapter", "test", "minimal-game", "prod", "--adapters-dir", adapters)
	if code != 0 {
		t.Fatalf("adapter test = %d, stderr=%s", code, errOut)
	}
	var probeOut map[string]any
	if err := json.Unmarshal([]byte(out), &probeOut); err != nil {
		t.Fatalf("adapter test output not JSON: %v (%q)", err, out)
	}
	if probeOut["unit"] != "active" || probeOut["drained"] != true || probeOut["version"] != "9" {
		t.Fatalf("probe output = %v", probeOut)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("adapter test ran a mutating action")
	}

	// hold set/status/clear work without the daemon.
	code, out, errOut = runCLI(t, "hold", "status", "--game", "minimal-game", "--server", "prod", "--adapters-dir", adapters)
	if code != 0 {
		t.Fatalf("hold status = %d, stderr=%s", code, errOut)
	}
	var st map[string]any
	_ = json.Unmarshal([]byte(out), &st)
	if st["hold_supported"] != true || st["hold"] != false {
		t.Fatalf("hold status before = %v", st)
	}
	code, _, errOut = runCLI(t, "hold", "set", "--game", "minimal-game", "--server", "prod", "--adapters-dir", adapters, "--reason", "maint")
	if code != 0 {
		t.Fatalf("hold set = %d, stderr=%s", code, errOut)
	}
	if _, err := os.Stat(holdFile); err != nil {
		t.Fatalf("hold file not created: %v", err)
	}
	code, out, _ = runCLI(t, "hold", "status", "--game", "minimal-game", "--server", "prod", "--adapters-dir", adapters)
	_ = json.Unmarshal([]byte(out), &st)
	if code != 0 || st["hold"] != true {
		t.Fatalf("hold status after set = %d %v", code, st)
	}
	code, _, errOut = runCLI(t, "hold", "clear", "--game", "minimal-game", "--server", "prod", "--adapters-dir", adapters)
	if code != 0 {
		t.Fatalf("hold clear = %d, stderr=%s", code, errOut)
	}
	if _, err := os.Stat(holdFile); !os.IsNotExist(err) {
		t.Fatalf("hold file still present: %v", err)
	}

	// Unknown subcommand / flag exits 2.
	if code, _, _ := runCLI(t, "nope"); code != 2 {
		t.Fatalf("unknown command = %d, want 2", code)
	}
	if code, _, _ := runCLI(t, "adapter", "add", src, "--bogus", "x"); code != 2 {
		t.Fatalf("unknown flag = %d, want 2", code)
	}
}

func TestCLIAdapterAddRejectsBadFile(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.toml")
	if err := os.WriteFile(bad, []byte("[adapter]\ngame_id = \"minimal-game\"\nserver_id = \"prod\"\nprobe = [\"relative\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(bad, 0o644)
	code, _, errOut := runCLI(t, "adapter", "add", bad, "--adapters-dir", filepath.Join(dir, "adapters"))
	if code != 1 || !strings.Contains(errOut, "absolute") {
		t.Fatalf("bad adapter add = %d, stderr=%s", code, errOut)
	}
}

func TestListenSocketMode(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "run", "control.sock")
	ln, cleanup, err := listen(sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	info, err := os.Lstat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("socket mode = %v", info.Mode())
	}
	if info.Mode().Perm() != 0o660 {
		t.Fatalf("socket perms = %o, want 660", info.Mode().Perm())
	}
	cleanup()
	_ = ln
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("socket not removed on cleanup: %v", err)
	}
}

func writeAdapterSource(t *testing.T, dir, name, dataDir string) string {
	t.Helper()
	src := filepath.Join(dir, name)
	body := fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
hold_file = %q
native_lock = %q
writable_paths = [%q]
`, filepath.Join(dataDir, "deploy.hold"), filepath.Join(dataDir, "deploy.lock"), dataDir)
	if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return src
}

func setupRefreshSeams(t *testing.T) (systemDir, stateDir, dropIn, systemctl, pgrep string) {
	t.Helper()
	root := t.TempDir()
	systemDir = filepath.Join(root, "adapters.d")
	stateDir = t.TempDir()
	dropIn = filepath.Join(root, "systemd", "peekaboo-ctl@.service.d", "10-readwrite-paths.conf")
	systemctl = filepath.Join(root, "systemctl")
	pgrep = filepath.Join(root, "pgrep")
	t.Setenv("FAKE_STATE", stateDir)
	t.Setenv("PEEKABOO_COMMON_SH", filepath.Join("..", "..", "deploy", "lib", "common.sh"))

	systemctlBody := `#!/bin/sh
printf '%s\n' "$*" >>"$FAKE_STATE/systemctl.log"
case "$1" in
  list-units)
    if [ -f "$FAKE_STATE/units" ]; then
      while IFS= read -r u; do
        [ -n "$u" ] && printf '%s loaded active running fake\n' "$u"
      done <"$FAKE_STATE/units"
    fi
    exit 0
    ;;
  show)
    if [ -f "$FAKE_STATE/pid" ]; then cat "$FAKE_STATE/pid"; else printf '4242\n'; fi
    exit 0
    ;;
esac
exit 0
`
	if err := os.WriteFile(systemctl, []byte(systemctlBody), 0o755); err != nil {
		t.Fatal(err)
	}
	pgrepBody := `#!/bin/sh
printf '%s\n' "$*" >>"$FAKE_STATE/pgrep.log"
if [ -f "$FAKE_STATE/busy" ]; then
  n="$(cat "$FAKE_STATE/busy")"
  if [ "$n" -gt 0 ] 2>/dev/null; then
    printf '%s\n' "$((n - 1))" >"$FAKE_STATE/busy"
    exit 0
  fi
fi
exit 1
`
	if err := os.WriteFile(pgrep, []byte(pgrepBody), 0o755); err != nil {
		t.Fatal(err)
	}

	oldEUID, oldDefault, oldDropIn := geteuid, defaultAdaptersDir, readwriteDropInPath
	oldSystemctl, oldPgrep, oldBash := systemctlPath, pgrepPath, bashPath
	oldPoll, oldTimeout := refreshPollInterval, refreshTimeout
	t.Cleanup(func() {
		geteuid, defaultAdaptersDir, readwriteDropInPath = oldEUID, oldDefault, oldDropIn
		systemctlPath, pgrepPath, bashPath = oldSystemctl, oldPgrep, oldBash
		refreshPollInterval, refreshTimeout = oldPoll, oldTimeout
	})
	geteuid = func() int { return 0 }
	defaultAdaptersDir = systemDir
	readwriteDropInPath = dropIn
	systemctlPath = systemctl
	pgrepPath = pgrep
	bashPath = "bash"
	refreshPollInterval = 5 * time.Millisecond
	refreshTimeout = 500 * time.Millisecond

	if err := os.WriteFile(filepath.Join(stateDir, "units"), []byte("peekaboo-ctl@main.service\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return systemDir, stateDir, dropIn, systemctl, pgrep
}

func TestCLIAdapterRemoveAndRefresh(t *testing.T) {
	systemDir, stateDir, dropIn, _, _ := setupRefreshSeams(t)
	work := t.TempDir()
	dataDir := filepath.Join(work, "game-data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := writeAdapterSource(t, work, "adapter.toml", dataDir)

	code, out, errOut := runCLI(t, "adapter", "add", src, "--adapters-dir", systemDir)
	if code != 0 {
		t.Fatalf("adapter add = %d, stderr=%s", code, errOut)
	}
	var sum map[string]any
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("adapter add output not JSON: %v (%q)", err, out)
	}
	if sum["readwrite_paths_refresh"] != "updated" {
		t.Fatalf("add refresh = %v, want updated", sum["readwrite_paths_refresh"])
	}
	if _, ok := sum["readwrite_paths_warning"]; ok {
		t.Fatalf("add unexpected warning: %v", sum)
	}
	content, err := os.ReadFile(dropIn)
	if err != nil {
		t.Fatalf("read drop-in: %v", err)
	}
	if !strings.Contains(string(content), "[Service]\nReadWritePaths=/run/peekaboo-ctl "+dataDir) {
		t.Fatalf("drop-in = %q", content)
	}
	logData, _ := os.ReadFile(filepath.Join(stateDir, "systemctl.log"))
	if !strings.Contains(string(logData), "daemon-reload") || !strings.Contains(string(logData), "try-restart peekaboo-ctl@main.service") {
		t.Fatalf("systemctl log = %q", logData)
	}

	// Adding the same adapter again leaves the drop-in unchanged: no reload/restart.
	_ = os.Remove(filepath.Join(stateDir, "systemctl.log"))
	code, out, errOut = runCLI(t, "adapter", "add", src, "--adapters-dir", systemDir)
	if code != 0 {
		t.Fatalf("second adapter add = %d, stderr=%s", code, errOut)
	}
	sum = map[string]any{}
	_ = json.Unmarshal([]byte(out), &sum)
	if sum["readwrite_paths_refresh"] != "unchanged" {
		t.Fatalf("second add refresh = %v, want unchanged", sum["readwrite_paths_refresh"])
	}
	if logData, err := os.ReadFile(filepath.Join(stateDir, "systemctl.log")); err == nil && len(logData) > 0 {
		t.Fatalf("unchanged drop-in ran systemctl: %q", logData)
	}

	// Preserve an existing installer header when rewriting the drop-in.
	customHeader := "# Generated by deploy/install.sh; rewritten from /etc/peekaboo/adapters.d/*.toml.\n"
	content, _ = os.ReadFile(dropIn)
	parts := strings.SplitN(string(content), "\n", 2)
	if len(parts) == 2 {
		if err := os.WriteFile(dropIn, []byte(customHeader+parts[1]), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	code, out, errOut = runCLI(t, "adapter", "remove", "minimal-game", "prod", "--adapters-dir", systemDir)
	if code != 0 {
		t.Fatalf("adapter remove = %d, stderr=%s", code, errOut)
	}
	sum = map[string]any{}
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("adapter remove output not JSON: %v (%q)", err, out)
	}
	if sum["game_id"] != "minimal-game" || sum["server_id"] != "prod" || sum["readwrite_paths_refresh"] != "updated" {
		t.Fatalf("remove summary = %v", sum)
	}
	content, err = os.ReadFile(dropIn)
	if err != nil {
		t.Fatalf("read drop-in after remove: %v", err)
	}
	if !strings.HasPrefix(string(content), customHeader) {
		t.Fatalf("drop-in header not preserved: %q", content)
	}
	if strings.Contains(string(content), dataDir) {
		t.Fatalf("drop-in still has removed adapter path: %q", content)
	}
	if _, err := os.Stat(filepath.Join(systemDir, "minimal-game.prod.toml")); !os.IsNotExist(err) {
		t.Fatalf("adapter file still present: %v", err)
	}
	logData, _ = os.ReadFile(filepath.Join(stateDir, "systemctl.log"))
	if !strings.Contains(string(logData), "daemon-reload") || !strings.Contains(string(logData), "try-restart peekaboo-ctl@main.service") {
		t.Fatalf("remove systemctl log = %q", logData)
	}

	// Missing adapter exits 1; usage errors exit 2.
	code, _, errOut = runCLI(t, "adapter", "remove", "minimal-game", "prod", "--adapters-dir", systemDir)
	if code != 1 || !strings.Contains(errOut, "no such file") {
		t.Fatalf("missing remove = %d, stderr=%s", code, errOut)
	}
	if code, _, _ := runCLI(t, "adapter", "remove", "minimal-game", "--adapters-dir", systemDir); code != 2 {
		t.Fatalf("remove missing server = %d, want 2", code)
	}
	if code, _, _ := runCLI(t, "adapter", "remove", "minimal-game", "prod", "--bogus"); code != 2 {
		t.Fatalf("remove unknown flag = %d, want 2", code)
	}
}

func TestCLIAdapterRefreshBusyWaitsThenRestarts(t *testing.T) {
	systemDir, stateDir, _, _, _ := setupRefreshSeams(t)
	work := t.TempDir()
	dataDir := filepath.Join(work, "game-data")
	_ = os.MkdirAll(dataDir, 0o755)
	src := writeAdapterSource(t, work, "adapter.toml", dataDir)
	if code, _, errOut := runCLI(t, "adapter", "add", src, "--adapters-dir", systemDir); code != 0 {
		t.Fatalf("adapter add = %d, stderr=%s", code, errOut)
	}
	_ = os.Remove(filepath.Join(stateDir, "systemctl.log"))
	_ = os.Remove(filepath.Join(stateDir, "pgrep.log"))
	if err := os.WriteFile(filepath.Join(stateDir, "busy"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshTimeout = time.Second
	code, out, errOut := runCLI(t, "adapter", "remove", "minimal-game", "prod", "--adapters-dir", systemDir)
	if code != 0 {
		t.Fatalf("adapter remove while busy = %d, stderr=%s", code, errOut)
	}
	var sum map[string]any
	_ = json.Unmarshal([]byte(out), &sum)
	if sum["readwrite_paths_refresh"] != "updated" {
		t.Fatalf("refresh = %v, want updated after child exits", sum)
	}
	logData, _ := os.ReadFile(filepath.Join(stateDir, "systemctl.log"))
	if !strings.Contains(string(logData), "try-restart peekaboo-ctl@main.service") {
		t.Fatalf("did not restart after idle: %q", logData)
	}
	pgrepLog, _ := os.ReadFile(filepath.Join(stateDir, "pgrep.log"))
	if strings.Count(string(pgrepLog), "-P 4242") < 2 {
		t.Fatalf("expected polling until idle, pgrep log = %q", pgrepLog)
	}
}

func TestCLIAdapterRefreshBusyDefersOnTimeoutAndMissingPgrep(t *testing.T) {
	systemDir, stateDir, dropIn, _, _ := setupRefreshSeams(t)
	work := t.TempDir()
	dataDir := filepath.Join(work, "game-data")
	_ = os.MkdirAll(dataDir, 0o755)
	src := writeAdapterSource(t, work, "adapter.toml", dataDir)
	if code, _, errOut := runCLI(t, "adapter", "add", src, "--adapters-dir", systemDir); code != 0 {
		t.Fatalf("adapter add = %d, stderr=%s", code, errOut)
	}
	_ = os.Remove(filepath.Join(stateDir, "systemctl.log"))
	_ = os.WriteFile(filepath.Join(stateDir, "busy"), []byte("1000\n"), 0o644)
	refreshPollInterval = 5 * time.Millisecond
	refreshTimeout = 20 * time.Millisecond
	code, out, errOut := runCLI(t, "adapter", "remove", "minimal-game", "prod", "--adapters-dir", systemDir)
	if code != 0 {
		t.Fatalf("busy timeout remove = %d, stderr=%s", code, errOut)
	}
	var sum map[string]any
	_ = json.Unmarshal([]byte(out), &sum)
	if sum["readwrite_paths_refresh"] != "deferred" {
		t.Fatalf("refresh = %v, want deferred", sum["readwrite_paths_refresh"])
	}
	warning, _ := sum["readwrite_paths_warning"].(string)
	if warning == "" || !strings.Contains(warning, "systemctl restart") {
		t.Fatalf("deferred warning = %q", warning)
	}
	if !strings.Contains(errOut, "warning") || !strings.Contains(errOut, "systemctl restart") {
		t.Fatalf("deferred stderr = %q", errOut)
	}
	logData, _ := os.ReadFile(filepath.Join(stateDir, "systemctl.log"))
	if strings.Contains(string(logData), "try-restart") {
		t.Fatalf("busy helper was restarted: %q", logData)
	}

	// pgrep unavailable also defers without restarting.
	_ = os.Remove(dropIn)
	pgrepPath = filepath.Join(work, "missing-pgrep")
	code, out, errOut = runCLI(t, "adapter", "add", src, "--adapters-dir", systemDir)
	if code != 0 {
		t.Fatalf("missing pgrep add = %d, stderr=%s", code, errOut)
	}
	sum = map[string]any{}
	_ = json.Unmarshal([]byte(out), &sum)
	if sum["readwrite_paths_refresh"] != "deferred" {
		t.Fatalf("missing pgrep refresh = %v, want deferred", sum["readwrite_paths_refresh"])
	}
	if !strings.Contains(errOut, "pgrep") || !strings.Contains(errOut, "systemctl restart") {
		t.Fatalf("missing pgrep stderr = %q", errOut)
	}
}

func TestCLIAdapterRefreshSkippedNonSystemOrNonRoot(t *testing.T) {
	systemDir, stateDir, dropIn, _, _ := setupRefreshSeams(t)
	work := t.TempDir()
	dataDir := filepath.Join(work, "game-data")
	_ = os.MkdirAll(dataDir, 0o755)
	src := writeAdapterSource(t, work, "adapter.toml", dataDir)
	otherDir := filepath.Join(work, "other-adapters.d")

	code, out, errOut := runCLI(t, "adapter", "add", src, "--adapters-dir", otherDir)
	if code != 0 {
		t.Fatalf("non-system add = %d, stderr=%s", code, errOut)
	}
	var sum map[string]any
	_ = json.Unmarshal([]byte(out), &sum)
	if sum["readwrite_paths_refresh"] != "skipped" {
		t.Fatalf("non-system refresh = %v, want skipped", sum["readwrite_paths_refresh"])
	}
	if errOut != "" {
		t.Fatalf("non-system stderr = %q", errOut)
	}
	if _, err := os.Stat(dropIn); !os.IsNotExist(err) {
		t.Fatalf("non-system dir wrote drop-in: %v", err)
	}
	if logData, err := os.ReadFile(filepath.Join(stateDir, "systemctl.log")); err == nil && len(logData) > 0 {
		t.Fatalf("non-system dir ran systemctl: %q", logData)
	}

	geteuid = func() int { return 1000 }
	code, out, errOut = runCLI(t, "adapter", "add", src, "--adapters-dir", systemDir)
	if code != 0 {
		t.Fatalf("non-root add = %d, stderr=%s", code, errOut)
	}
	sum = map[string]any{}
	_ = json.Unmarshal([]byte(out), &sum)
	if sum["readwrite_paths_refresh"] != "skipped" {
		t.Fatalf("non-root refresh = %v, want skipped", sum["readwrite_paths_refresh"])
	}
	if errOut != "" {
		t.Fatalf("non-root stderr = %q", errOut)
	}
	if _, err := os.Stat(dropIn); !os.IsNotExist(err) {
		t.Fatalf("non-root wrote drop-in: %v", err)
	}
}

func TestCLIAdapterRefreshMissingCommonShAndFailureWarnExitZero(t *testing.T) {
	systemDir, stateDir, dropIn, _, _ := setupRefreshSeams(t)
	work := t.TempDir()
	dataDir := filepath.Join(work, "game-data")
	_ = os.MkdirAll(dataDir, 0o755)
	src := writeAdapterSource(t, work, "adapter.toml", dataDir)

	t.Setenv("PEEKABOO_COMMON_SH", filepath.Join(work, "missing-common.sh"))
	code, out, errOut := runCLI(t, "adapter", "add", src, "--adapters-dir", systemDir)
	if code != 0 {
		t.Fatalf("missing common.sh add = %d, want 0, stderr=%s", code, errOut)
	}
	var sum map[string]any
	_ = json.Unmarshal([]byte(out), &sum)
	if sum["readwrite_paths_refresh"] != "warning" {
		t.Fatalf("missing common.sh refresh = %v, want warning", sum["readwrite_paths_refresh"])
	}
	if !strings.Contains(errOut, "common.sh") {
		t.Fatalf("missing common.sh stderr = %q", errOut)
	}
	if _, err := os.Stat(dropIn); !os.IsNotExist(err) {
		t.Fatalf("missing common.sh wrote drop-in: %v", err)
	}
	if logData, err := os.ReadFile(filepath.Join(stateDir, "systemctl.log")); err == nil && len(logData) > 0 {
		t.Fatalf("missing common.sh ran systemctl: %q", logData)
	}

	// A failing common.sh rule is also a warning with exit 0.
	failing := filepath.Join(work, "failing-common.sh")
	if err := os.WriteFile(failing, []byte("peekaboo_readwrite_paths() {\n  echo 'rule failed' >&2\n  return 1\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PEEKABOO_COMMON_SH", failing)
	_ = os.Remove(filepath.Join(systemDir, "minimal-game.prod.toml"))
	code, out, errOut = runCLI(t, "adapter", "add", src, "--adapters-dir", systemDir)
	if code != 0 {
		t.Fatalf("failed refresh add = %d, want 0, stderr=%s", code, errOut)
	}
	sum = map[string]any{}
	_ = json.Unmarshal([]byte(out), &sum)
	if sum["readwrite_paths_refresh"] != "warning" {
		t.Fatalf("failed refresh = %v, want warning", sum["readwrite_paths_refresh"])
	}
	if !strings.Contains(errOut, "warning") || !strings.Contains(errOut, "rule failed") {
		t.Fatalf("failed refresh stderr = %q", errOut)
	}
	if _, err := os.Stat(dropIn); !os.IsNotExist(err) {
		t.Fatalf("failed refresh wrote drop-in: %v", err)
	}
}
