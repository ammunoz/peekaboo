package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
