package ops

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func writeScript(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "script.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func probeScript(t *testing.T, js string) string {
	t.Helper()
	return writeScript(t, "printf '%s\\n' '"+js+"'\n")
}

const probeOK = `{"unit":"active","version":"1.2.3","drained":true,"pending":null,"previous":"1.2.2","detail":"ok"}`

func writeAdapterFile(t *testing.T, dir, game, server, body string) string {
	t.Helper()
	p := filepath.Join(dir, game+"."+server+".toml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func startHelper(t *testing.T, adaptersDir string, allowed []uint32, audit io.Writer) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "control.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	if err := os.Chmod(sock, 0o660); err != nil {
		t.Fatal(err)
	}
	h := NewHelper(HelperConfig{
		AdaptersDir: adaptersDir,
		AllowedUIDs: allowed,
		Audit:       audit,
		Now:         time.Now,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = h.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		<-done
	})
	return sock
}

func send(t *testing.T, sock string, req Request) *Response {
	t.Helper()
	c := NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resp, err := c.SendRequest(ctx, req)
	if err != nil {
		t.Fatalf("SendRequest: %v", err)
	}
	return resp
}

func sendRaw(t *testing.T, sock string, raw []byte) *Response {
	t.Helper()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(raw); err != nil {
		t.Fatal(err)
	}
	_ = conn.(*net.UnixConn).CloseWrite()
	data, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.Unmarshal(data, &resp); err != nil {
		t.Fatalf("decode response %q: %v", data, err)
	}
	return &resp
}

func currentUID() uint32 { return uint32(os.Getuid()) }

func TestHelperProbeStrictAndUID(t *testing.T) {
	dir := t.TempDir()
	writeAdapterFile(t, dir, "minimal-game", "prod", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
probe = [%q]
`, probeScript(t, probeOK)))
	var audit strings.Builder
	sock := startHelper(t, dir, []uint32{currentUID()}, &audit)
	resp := send(t, sock, Request{ID: "r1", GameID: "minimal-game", ServerID: "prod", Action: ActionProbe})
	if !resp.OK || resp.Result == nil || resp.Result.Probe == nil {
		t.Fatalf("probe = %+v", resp)
	}
	if resp.Result.Probe.Unit != "active" || !resp.Result.Probe.Drained || resp.Result.Probe.Version != "1.2.3" {
		t.Fatalf("probe payload = %+v", resp.Result.Probe)
	}
	if !strings.Contains(audit.String(), AuditPrefix) || !strings.Contains(audit.String(), `"action":"probe"`) {
		t.Fatalf("audit = %q", audit.String())
	}

	// A peer that sends one complete JSON object without half-closing gets a
	// response immediately.
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte(`{"id":"r1b","game_id":"minimal-game","server_id":"prod","action":"probe"}`)); err != nil {
		t.Fatal(err)
	}
	var direct Response
	if err := json.NewDecoder(conn).Decode(&direct); err != nil {
		t.Fatalf("decode direct response: %v", err)
	}
	conn.Close()
	if !direct.OK || direct.ID != "r1b" {
		t.Fatalf("direct probe = %+v", direct)
	}

	// Unknown action enum.
	resp = sendRaw(t, sock, []byte(`{"id":"r2","game_id":"minimal-game","server_id":"prod","action":"rm_rf"}`))
	if resp.OK || resp.Error != "unknown_action" {
		t.Fatalf("unknown action = %+v", resp)
	}
	// Unknown field.
	resp = sendRaw(t, sock, []byte(`{"id":"r3","game_id":"minimal-game","server_id":"prod","action":"probe","argv":["/bin/true"]}`))
	if resp.OK || resp.Error != "invalid_request" {
		t.Fatalf("unknown field = %+v", resp)
	}
	// Oversize request.
	big := `{"id":"r4","game_id":"minimal-game","server_id":"prod","action":"probe","reason":"` + strings.Repeat("a", MaxRequestBytes) + `"}`
	resp = sendRaw(t, sock, []byte(big))
	if resp.OK || resp.Error != "request_too_large" {
		t.Fatalf("oversize = %+v", resp)
	}
	// Missing adapter.
	resp = send(t, sock, Request{ID: "r5", GameID: "minimal-game", ServerID: "other", Action: ActionProbe})
	if resp.OK || resp.Error != "adapter_not_found" {
		t.Fatalf("missing adapter = %+v", resp)
	}

	// Disallowed uid (server configured for a different uid).
	badSock := startHelper(t, dir, []uint32{currentUID() + 12345}, io.Discard)
	resp = send(t, badSock, Request{ID: "r6", GameID: "minimal-game", ServerID: "prod", Action: ActionProbe})
	if resp.OK || resp.Error != "forbidden" {
		t.Fatalf("uid rejection = %+v", resp)
	}
}

func TestHelperTimeoutKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	script := writeScript(t, fmt.Sprintf(`
sleep 30 &
echo $! > %q
wait
`, pidFile))
	writeAdapterFile(t, dir, "minimal-game", "prod", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"

[actions.restart]
argv = [%q]
timeout = "150ms"
`, script))
	sock := startHelper(t, dir, []uint32{currentUID()}, io.Discard)
	start := time.Now()
	resp := send(t, sock, Request{ID: "t1", GameID: "minimal-game", ServerID: "prod", Action: ActionRestart})
	elapsed := time.Since(start)
	if resp.OK || resp.Error != "timeout" {
		t.Fatalf("timeout resp = %+v", resp)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("pid %q: %v", data, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child process %d still alive after process-group kill (err=%v)", pid, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestHelperLogsCapAndUnsupported(t *testing.T) {
	dir := t.TempDir()
	logs := writeScript(t, `
i=1
while [ $i -le 300 ]; do
  echo "line $i"
  i=$((i+1))
done
`)
	writeAdapterFile(t, dir, "minimal-game", "prod", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"

[actions.logs]
argv = [%q]
timeout = "5s"
`, logs))
	sock := startHelper(t, dir, []uint32{currentUID()}, io.Discard)
	resp := send(t, sock, Request{ID: "l1", GameID: "minimal-game", ServerID: "prod", Action: ActionLogs})
	if !resp.OK || resp.Result == nil {
		t.Fatalf("logs = %+v", resp)
	}
	lines := strings.Split(strings.TrimRight(resp.Result.Stdout, "\n"), "\n")
	if len(lines) > MaxLogLines {
		t.Fatalf("logs returned %d lines, want <= %d", len(lines), MaxLogLines)
	}
	if !resp.Result.Truncated {
		t.Fatalf("logs not marked truncated")
	}
	if len(resp.Result.Stdout) > MaxOutputBytes {
		t.Fatalf("logs too large: %d", len(resp.Result.Stdout))
	}
	// Rollback is not configured for this adapter.
	resp = send(t, sock, Request{ID: "l2", GameID: "minimal-game", ServerID: "prod", Action: ActionRollback, Reason: "x"})
	if resp.OK || resp.Error != "unsupported_action" {
		t.Fatalf("unconfigured rollback = %+v", resp)
	}
	// Hold actions unsupported without hold_file/native_lock.
	resp = send(t, sock, Request{ID: "l3", GameID: "minimal-game", ServerID: "prod", Action: ActionHoldSet, Reason: "x"})
	if resp.OK || resp.Error != "hold_unsupported" {
		t.Fatalf("hold unsupported = %+v", resp)
	}
}

func TestHelperPreconditionsAndForce(t *testing.T) {
	dir := t.TempDir()
	probePending := probeScript(t, `{"unit":"active","version":"2","drained":false,"pending":["v2"],"previous":"1","detail":""}`)
	probeDrained := probeScript(t, `{"unit":"active","version":"2","drained":true,"pending":null,"previous":"1","detail":""}`)
	// Adapter 1: rollback requires no pending, probe reports pending.
	writeAdapterFile(t, dir, "minimal-game", "prod", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
probe = [%q]

[actions.rollback]
argv = ["/bin/true"]
timeout = "2s"
requires_no_pending = true
`, probePending))
	// Adapter 2: restart needs drained, allows force, probe drained.
	writeAdapterFile(t, dir, "minimal-game", "stage", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "stage"
probe = [%q]

[actions.restart]
argv = ["/bin/true"]
timeout = "2s"
needs_drained = true
allow_force = true
`, probeDrained))
	// Adapter 3: rollback requires no pending but has no probe -> fail closed.
	writeAdapterFile(t, dir, "minimal-game", "noprobe", `
[adapter]
game_id = "minimal-game"
server_id = "noprobe"

[actions.rollback]
argv = ["/bin/true"]
requires_no_pending = true
`)
	sock := startHelper(t, dir, []uint32{currentUID()}, io.Discard)

	resp := send(t, sock, Request{ID: "p1", GameID: "minimal-game", ServerID: "prod", Action: ActionRollback, Reason: "rollback"})
	if resp.OK || resp.Error != "preconditions_failed" || !contains(resp.Blockers, "pending") {
		t.Fatalf("pending rollback = %+v", resp)
	}

	// Drained restart passes because force is allowed.
	resp = send(t, sock, Request{ID: "p2", GameID: "minimal-game", ServerID: "stage", Action: ActionRestart, Force: true, Reason: "force restart"})
	if !resp.OK {
		t.Fatalf("force restart = %+v", resp)
	}

	// No probe + requires_no_pending -> refuse with "probe required".
	resp = send(t, sock, Request{ID: "p3", GameID: "minimal-game", ServerID: "noprobe", Action: ActionRollback, Reason: "rollback"})
	if resp.OK || resp.Error != "preconditions_failed" || !contains(resp.Blockers, "probe_required") ||
		!strings.Contains(strings.ToLower(resp.Message), "probe required") {
		t.Fatalf("missing probe rollback = %+v", resp)
	}

	// Needs hold, hold not set.
	holdDir := t.TempDir()
	holdFile := filepath.Join(holdDir, "deploy.hold")
	lockFile := filepath.Join(holdDir, "deploy.lock")
	writeAdapterFile(t, dir, "minimal-game", "held", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "held"
hold_file = %q
native_lock = %q
probe = ["/bin/echo", %q]

[actions.rollback]
argv = ["/bin/true"]
needs_hold = true
needs_drained = true
`, holdFile, lockFile, probeOK))
	resp = send(t, sock, Request{ID: "p4", GameID: "minimal-game", ServerID: "held", Action: ActionRollback, Reason: "rollback"})
	if resp.OK || !contains(resp.Blockers, "hold_not_set") {
		t.Fatalf("hold not set = %+v", resp)
	}
	resp = send(t, sock, Request{ID: "p5", GameID: "minimal-game", ServerID: "held", Action: ActionHoldSet, Reason: "prep"})
	if !resp.OK || resp.Result == nil || resp.Result.Hold == nil || !*resp.Result.Hold {
		t.Fatalf("hold_set = %+v", resp)
	}
	if _, err := os.Stat(holdFile); err != nil {
		t.Fatalf("hold file missing: %v", err)
	}
	resp = send(t, sock, Request{ID: "p6", GameID: "minimal-game", ServerID: "held", Action: ActionRollback, Reason: "rollback"})
	if !resp.OK {
		t.Fatalf("rollback with hold = %+v", resp)
	}
	resp = send(t, sock, Request{ID: "p7", GameID: "minimal-game", ServerID: "held", Action: ActionHoldClear, Reason: "done"})
	if !resp.OK || resp.Result.Hold == nil || *resp.Result.Hold {
		t.Fatalf("hold_clear = %+v", resp)
	}
	if _, err := os.Stat(holdFile); !os.IsNotExist(err) {
		t.Fatalf("hold file still exists: %v", err)
	}
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func TestHelperRestartRateLimit(t *testing.T) {
	dir := t.TempDir()
	writeAdapterFile(t, dir, "minimal-game", "prod", `
[adapter]
game_id = "minimal-game"
server_id = "prod"

[actions.restart]
argv = ["/bin/true"]
timeout = "2s"
`)
	sock := startHelper(t, dir, []uint32{currentUID()}, io.Discard)
	for i := 0; i < 3; i++ {
		resp := send(t, sock, Request{ID: fmt.Sprintf("rl%d", i), GameID: "minimal-game", ServerID: "prod", Action: ActionRestart, Reason: "restart"})
		if !resp.OK {
			t.Fatalf("restart %d = %+v", i, resp)
		}
	}
	resp := send(t, sock, Request{ID: "rl4", GameID: "minimal-game", ServerID: "prod", Action: ActionRestart, Reason: "restart"})
	if resp.OK || resp.Error != "rate_limited" {
		t.Fatalf("4th restart = %+v", resp)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestHelperAuditFailureRefusesAction(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
	script := writeScript(t, fmt.Sprintf(`touch %q`, marker))
	writeAdapterFile(t, dir, "minimal-game", "prod", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"

[actions.restart]
argv = [%q]
timeout = "2s"
`, script))
	sock := startHelper(t, dir, []uint32{currentUID()}, failWriter{})
	resp := send(t, sock, Request{ID: "a1", GameID: "minimal-game", ServerID: "prod", Action: ActionRestart, Reason: "restart"})
	if resp.OK || resp.Error != "audit_failed" {
		t.Fatalf("audit failure resp = %+v", resp)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("action ran despite audit failure")
	}
}

func TestHoldWaitsForNativeLock(t *testing.T) {
	dir := t.TempDir()
	holdDir := t.TempDir()
	holdFile := filepath.Join(holdDir, "deploy.hold")
	lockFile := filepath.Join(holdDir, "deploy.lock")
	writeAdapterFile(t, dir, "minimal-game", "prod", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
hold_file = %q
native_lock = %q
`, holdFile, lockFile))
	sock := startHelper(t, dir, []uint32{currentUID()}, io.Discard)

	// Create the hold file directly, then hold the native lock from the test
	// as a deploy process would.
	if err := os.WriteFile(holdFile, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lf, err := os.OpenFile(lockFile, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	done := make(chan *Response, 1)
	go func() {
		done <- send(t, sock, Request{ID: "h1", GameID: "minimal-game", ServerID: "prod", Action: ActionHoldClear, Reason: "clear"})
	}()
	select {
	case resp := <-done:
		t.Fatalf("hold_clear did not wait for native lock: %+v", resp)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := os.Stat(holdFile); err != nil {
		t.Fatalf("hold file removed while lock was held: %v", err)
	}
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	select {
	case resp := <-done:
		if !resp.OK {
			t.Fatalf("hold_clear after unlock = %+v", resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hold_clear did not complete after unlock")
	}
	if _, err := os.Stat(holdFile); !os.IsNotExist(err) {
		t.Fatalf("hold file still exists: %v", err)
	}
}

func TestAdapterValidationAndRegistration(t *testing.T) {
	dir := t.TempDir()
	good := writeScript(t, "echo ok")
	srcDir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(srcDir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(p, 0o644)
		return p
	}
	valid := fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
probe = [%q]
hold_file = %q
native_lock = %q
writable_paths = [%q]

[actions.restart]
argv = [%q]
timeout = "45s"
needs_hold = true
needs_drained = true
allow_force = true

[actions.rollback]
argv = [%q]
requires_no_pending = true
needs_hold = true
needs_drained = true
`, good, filepath.Join(dir, "h"), filepath.Join(dir, "l"), dir, good, good)
	src := write("good.toml", valid)
	a, err := RegisterAdapter(dir, src)
	if err != nil {
		t.Fatalf("RegisterAdapter: %v", err)
	}
	sum := a.Summary()
	if !sum.Capabilities.Restart || !sum.Capabilities.Rollback || !sum.Capabilities.Probe || !sum.Capabilities.Hold {
		t.Fatalf("capabilities = %+v", sum.Capabilities)
	}
	if sum.Capabilities.Logs || sum.Capabilities.ApplyPending {
		t.Fatalf("unexpected capabilities = %+v", sum.Capabilities)
	}
	if _, err := os.Stat(filepath.Join(dir, "minimal-game.prod.toml")); err != nil {
		t.Fatalf("registered file missing: %v", err)
	}
	// Duplicate ids are replaced atomically.
	valid2 := fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"

[actions.logs]
argv = [%q]
`, good)
	src2 := write("good2.toml", valid2)
	if _, err := RegisterAdapter(dir, src2); err != nil {
		t.Fatalf("RegisterAdapter replace: %v", err)
	}
	loaded, err := LoadAdapter(dir, "minimal-game", "prod")
	if err != nil {
		t.Fatalf("LoadAdapter: %v", err)
	}
	if !loaded.Capabilities().Logs || loaded.Capabilities().Restart {
		t.Fatalf("replaced adapter = %+v", loaded.Capabilities())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "minimal-game.prod.toml" {
		t.Fatalf("adapter dir entries = %v", entries)
	}

	// Invalid cases.
	worldWritable := writeScript(t, "echo x")
	if err := os.Chmod(worldWritable, 0o777); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		body string
	}{
		{"relative argv", `
[adapter]
game_id = "minimal-game"
server_id = "prod"

[actions.restart]
argv = ["bin/true"]
`},
		{"device executable", `
[adapter]
game_id = "minimal-game"
server_id = "prod"
probe = ["/dev/null"]
`},
		{"missing executable", `
[adapter]
game_id = "minimal-game"
server_id = "prod"

[actions.restart]
argv = ["/no/such/executable"]
`},
		{"world writable executable", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
probe = [%q]
`, worldWritable)},
		{"unknown key", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
probe = [%q]
extra = true
`, good)},
		{"unknown action", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"

[actions.shell]
argv = [%q]
`, good)},
		{"device hold path", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
hold_file = "/dev/null"
native_lock = %q
`, filepath.Join(dir, "lock"))},
		{"hold file without lock", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
hold_file = %q
`, filepath.Join(dir, "hold"))},
		{"relative hold path", `
[adapter]
game_id = "minimal-game"
server_id = "prod"
hold_file = "hold"
native_lock = "/tmp/lock"
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseAdapter([]byte(tc.body), "test.toml"); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}

	// Source file trust: group/other writable rejected.
	badTrust := write("badtrust.toml", valid2)
	if err := os.Chmod(badTrust, 0o664); err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterAdapter(t.TempDir(), badTrust); err == nil {
		t.Fatal("expected group-writable adapter file to be rejected")
	}
	// Wrong-content source validation via adapter add.
	badContent := write("badcontent.toml", "not toml = [")
	if _, err := RegisterAdapter(t.TempDir(), badContent); err == nil {
		t.Fatal("expected invalid TOML to be rejected")
	}
}

func TestTrustedOwner(t *testing.T) {
	cases := []struct {
		fileUID, euid uint32
		want          bool
	}{
		{0, 0, true},
		{0, 1000, true},
		{0, 65534, true},
		{1000, 1000, true},
		{1001, 1000, false},
		{1000, 0, false},
		{1, 0, false},
	}
	for _, tc := range cases {
		if got := trustedOwner(tc.fileUID, tc.euid); got != tc.want {
			t.Errorf("trustedOwner(%d, %d) = %v, want %v", tc.fileUID, tc.euid, got, tc.want)
		}
	}
}

func TestRootOwnedFileIsTrusted(t *testing.T) {
	const path = "/etc/passwd"
	info, err := os.Stat(path)
	if err != nil {
		t.Skipf("%s unavailable: %v", path, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		t.Skipf("%s is not a root-owned, root-writable file here", path)
	}
	if err := CheckFileTrust(path); err != nil {
		t.Fatalf("CheckFileTrust(%s) = %v, want nil", path, err)
	}
	data, err := ReadTrustedFile(path)
	if err != nil {
		t.Fatalf("ReadTrustedFile(%s) = %v, want nil", path, err)
	}
	if len(data) == 0 || !strings.Contains(string(data), ":") {
		t.Fatalf("ReadTrustedFile(%s) returned %d bytes", path, len(data))
	}
}

func TestAdapterTrustAndTypedErrors(t *testing.T) {
	valid := `
[adapter]
game_id = "minimal-game"
server_id = "prod"
`
	// Missing file is fs.ErrNotExist.
	dir := t.TempDir()
	if _, err := LoadAdapter(dir, "minimal-game", "prod"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing adapter error = %v, want not exist", err)
	}

	// Symlink is untrusted (and ReadTrustedFile refuses it).
	realPath := filepath.Join(dir, "real.toml")
	if err := os.WriteFile(realPath, []byte(valid), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "minimal-game.prod.toml")
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAdapter(dir, "minimal-game", "prod"); !errors.Is(err, ErrAdapterUntrusted) {
		t.Fatalf("symlink adapter error = %v, want ErrAdapterUntrusted", err)
	}
	if _, err := ReadTrustedFile(linkPath); !errors.Is(err, ErrAdapterUntrusted) {
		t.Fatalf("symlink ReadTrustedFile error = %v, want ErrAdapterUntrusted", err)
	}
	_ = os.Remove(linkPath)

	// Group-writable file is untrusted.
	writeAdapterFile(t, dir, "minimal-game", "prod", valid)
	writable := filepath.Join(dir, "minimal-game.prod.toml")
	if err := os.Chmod(writable, 0o664); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAdapter(dir, "minimal-game", "prod"); !errors.Is(err, ErrAdapterUntrusted) {
		t.Fatalf("writable adapter error = %v, want ErrAdapterUntrusted", err)
	}
	if err := os.Chmod(writable, 0o644); err != nil {
		t.Fatal(err)
	}

	// Oversized file is invalid.
	big := filepath.Join(dir, "big.toml")
	if err := os.WriteFile(big, []byte(strings.Repeat("a", 256*1024+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTrustedFile(big); !errors.Is(err, ErrAdapterInvalid) {
		t.Fatalf("oversized ReadTrustedFile error = %v, want ErrAdapterInvalid", err)
	}
	_ = os.Remove(big)

	// Invalid TOML is invalid.
	writeAdapterFile(t, dir, "minimal-game", "prod", "not = [")
	if _, err := LoadAdapter(dir, "minimal-game", "prod"); !errors.Is(err, ErrAdapterInvalid) {
		t.Fatalf("invalid adapter error = %v, want ErrAdapterInvalid", err)
	}
	// Valid TOML with mismatched ids is invalid.
	writeAdapterFile(t, dir, "minimal-game", "prod", `
[adapter]
game_id = "other-game"
server_id = "prod"
`)
	if _, err := LoadAdapter(dir, "minimal-game", "prod"); !errors.Is(err, ErrAdapterInvalid) {
		t.Fatalf("mismatched ids error = %v, want ErrAdapterInvalid", err)
	}
}

func TestHelperAdapterErrorsTyped(t *testing.T) {
	dir := t.TempDir()
	writeAdapterFile(t, dir, "minimal-game", "bad", "not = [")
	writable := filepath.Join(dir, "minimal-game.unsafe.toml")
	if err := os.WriteFile(writable, []byte("[adapter]\ngame_id = \"minimal-game\"\nserver_id = \"unsafe\"\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(writable, 0o666)
	sock := startHelper(t, dir, []uint32{currentUID()}, io.Discard)

	resp := send(t, sock, Request{ID: "e1", GameID: "minimal-game", ServerID: "bad", Action: ActionProbe})
	if resp.OK || resp.Error != "adapter_invalid" || resp.Message == "" {
		t.Fatalf("invalid adapter = %+v", resp)
	}
	resp = send(t, sock, Request{ID: "e2", GameID: "minimal-game", ServerID: "unsafe", Action: ActionProbe})
	if resp.OK || resp.Error != "adapter_untrusted" || resp.Message == "" {
		t.Fatalf("untrusted adapter = %+v", resp)
	}
	resp = send(t, sock, Request{ID: "e3", GameID: "minimal-game", ServerID: "missing", Action: ActionProbe})
	if resp.OK || resp.Error != "adapter_not_found" {
		t.Fatalf("missing adapter = %+v", resp)
	}
}

func TestAdapterProbeOnlyNeverMutates(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "mutated")
	mut := writeScript(t, fmt.Sprintf(`touch %q`, marker))
	writeAdapterFile(t, dir, "minimal-game", "prod", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
probe = [%q]

[actions.restart]
argv = [%q]
`, probeScript(t, probeOK), mut))
	a, err := LoadAdapter(dir, "minimal-game", "prod")
	if err != nil {
		t.Fatal(err)
	}
	p, _, oerr := RunProbeForAdapter(a)
	if oerr != nil || p.Drained != true {
		t.Fatalf("probe = %+v, err=%v", p, oerr)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("probe-only test ran a mutating action")
	}
}

func TestExecFixedEnvAndCwd(t *testing.T) {
	// /bin/sh is executed directly with a script arg (not via sh -c) to print
	// env/cwd. This checks the fixed environment contract.
	script := writeScript(t, `printf '%s|%s|%s|%s' "$HOME" "$LC_ALL" "$PWD" "$PATH"`)
	res, err := RunArgv([]string{script}, 2*time.Second, 4096, 0)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("run = %+v, %v", res, err)
	}
	if res.Stdout != "/nonexistent|C|/|/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" {
		t.Fatalf("env/cwd = %q", res.Stdout)
	}
	// Probe JSON larger than 64 KiB is rejected.
	huge := writeScript(t, `i=0; while [ $i -lt 90000 ]; do printf ' '; i=$((i+1)); done; echo '{}'`)
	dir := t.TempDir()
	writeAdapterFile(t, dir, "minimal-game", "prod", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
probe = [%q]
`, huge))
	a, err := LoadAdapter(dir, "minimal-game", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, oerr := RunProbeForAdapter(a); oerr == nil {
		t.Fatal("expected oversized probe output to fail")
	}
}

func TestParseProbeDraining(t *testing.T) {
	p, err := ParseProbe([]byte(`{"unit":"active","version":"1","drained":true,"draining":true,"pending":null,"previous":"","detail":""}`))
	if err != nil {
		t.Fatalf("ParseProbe with draining: %v", err)
	}
	if p.Draining == nil || !*p.Draining {
		t.Fatalf("draining = %v, want true", p.Draining)
	}
	p, err = ParseProbe([]byte(probeOK))
	if err != nil {
		t.Fatalf("ParseProbe without draining: %v", err)
	}
	if p.Draining != nil {
		t.Fatalf("draining = %v, want nil when absent", *p.Draining)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "draining") {
		t.Fatalf("absent draining should be omitted: %s", raw)
	}
}

func TestParseProbePendingEmpty(t *testing.T) {
	if PendingNonEmpty(nil) || PendingNonEmpty("") || PendingNonEmpty([]any{}) || PendingNonEmpty(map[string]any{}) {
		t.Fatal("empty pending values should be empty")
	}
	if !PendingNonEmpty("v2") || !PendingNonEmpty([]any{"v2"}) || !PendingNonEmpty(map[string]any{"v": 1}) {
		t.Fatal("non-empty pending values should be non-empty")
	}
	// Sanity: exec.LookPath is only used to skip if sleep is absent.
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not available")
	}
}

func TestClientUnavailableAndTimeout(t *testing.T) {
	c := NewClient(filepath.Join(t.TempDir(), "missing.sock"))
	if c.Available(context.Background()) {
		t.Fatal("missing socket reported available")
	}
	if _, err := c.SendRequest(context.Background(), Request{ID: "x"}); err == nil {
		t.Fatal("expected error for missing socket")
	} else {
		var oe *OpError
		if !errors.As(err, &oe) || oe.Code != "helper_unavailable" {
			t.Fatalf("missing socket error = %v", err)
		}
	}

	sock := filepath.Join(t.TempDir(), "slow.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.ReadAll(io.LimitReader(conn, 4096))
		time.Sleep(400 * time.Millisecond)
	}()
	slow := NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = slow.SendRequest(ctx, Request{ID: "slow", GameID: "minimal-game", ServerID: "prod", Action: ActionProbe})
	var oe *OpError
	if !errors.As(err, &oe) || oe.Code != "helper_timeout" {
		t.Fatalf("timeout error = %v", err)
	}
}

func TestAuditStreamWriterLineFormat(t *testing.T) {
	dir := t.TempDir()
	writeAdapterFile(t, dir, "minimal-game", "prod", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
probe = [%q]
`, probeScript(t, probeOK)))
	var buf strings.Builder
	sock := startHelper(t, dir, []uint32{currentUID()}, &buf)
	resp := send(t, sock, Request{ID: "fmt1", GameID: "minimal-game", ServerID: "prod", Action: ActionProbe})
	if !resp.OK {
		t.Fatalf("probe = %+v", resp)
	}
	sc := bufio.NewScanner(strings.NewReader(buf.String()))
	count := 0
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, AuditPrefix) {
			t.Fatalf("audit line missing prefix: %q", line)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, AuditPrefix)), &m); err != nil {
			t.Fatalf("audit line not JSON: %v (%q)", err, line)
		}
		if m["action"] != ActionProbe || m["game_id"] != "minimal-game" || m["server_id"] != "prod" {
			t.Fatalf("audit fields = %v", m)
		}
		count++
	}
	if count == 0 {
		t.Fatal("no audit lines written")
	}
}

func TestUnreadableAdapterIsUntrusted(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read every file")
	}
	path := filepath.Join(t.TempDir(), "g.s.toml")
	if err := os.WriteFile(path, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTrustedFile(path); !errors.Is(err, ErrAdapterUntrusted) {
		t.Fatalf("ReadTrustedFile = %v, want ErrAdapterUntrusted", err)
	}
}

func TestAdapterSyntaxVsCommandExistence(t *testing.T) {
	body := []byte(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
probe = ["/no/such/probe"]

[actions.restart]
argv = ["/no/such/restart"]
`)
	if _, err := ParseAdapterSyntax(body, "test.toml"); err != nil {
		t.Fatalf("ParseAdapterSyntax = %v, want nil", err)
	}
	if _, err := ParseAdapter(body, "test.toml"); !errors.Is(err, ErrAdapterInvalid) {
		t.Fatalf("ParseAdapter missing command error = %v, want ErrAdapterInvalid", err)
	}
	dir := t.TempDir()
	writeAdapterFile(t, dir, "minimal-game", "prod", string(body))
	if _, err := LoadAdapterSyntax(dir, "minimal-game", "prod"); err != nil {
		t.Fatalf("LoadAdapterSyntax = %v, want nil", err)
	}
	if _, err := LoadAdapter(dir, "minimal-game", "prod"); !errors.Is(err, ErrAdapterInvalid) {
		t.Fatalf("LoadAdapter missing command error = %v, want ErrAdapterInvalid", err)
	}
	m := New(Config{AdaptersDir: dir})
	a, oerr := m.Adapter("minimal-game", "prod")
	if oerr != nil || a == nil {
		t.Fatalf("service Manager.Adapter = %+v, %v", a, oerr)
	}
	if !a.Capabilities().Restart || !a.Capabilities().Probe {
		t.Fatalf("service capabilities = %+v", a.Capabilities())
	}
	// The helper still validates commands and rejects the adapter.
	sock := startHelper(t, dir, []uint32{currentUID()}, io.Discard)
	resp := send(t, sock, Request{ID: "s1", GameID: "minimal-game", ServerID: "prod", Action: ActionProbe})
	if resp.OK || resp.Error != "adapter_invalid" {
		t.Fatalf("helper missing command = %+v", resp)
	}
}

func TestHelperStatusReadOnlyHoldState(t *testing.T) {
	dir := t.TempDir()
	work := t.TempDir()
	holdFile := filepath.Join(work, "deploy.hold")
	lockFile := filepath.Join(work, "deploy.lock")
	writeAdapterFile(t, dir, "minimal-game", "prod", fmt.Sprintf(`
[adapter]
game_id = "minimal-game"
server_id = "prod"
hold_file = %q
native_lock = %q
`, holdFile, lockFile))
	writeAdapterFile(t, dir, "minimal-game", "nohold", `
[adapter]
game_id = "minimal-game"
server_id = "nohold"
`)
	sock := startHelper(t, dir, []uint32{currentUID()}, io.Discard)

	resp := send(t, sock, Request{ID: "s1", GameID: "minimal-game", ServerID: "prod", Action: ActionStatus})
	if !resp.OK || resp.Result == nil || resp.Result.HoldSupported == nil || !*resp.Result.HoldSupported {
		t.Fatalf("initial status = %+v", resp)
	}
	if resp.Result.Hold == nil || *resp.Result.Hold {
		t.Fatalf("initial hold = %+v, want false", resp.Result.Hold)
	}
	if _, err := os.Stat(holdFile); !os.IsNotExist(err) {
		t.Fatalf("status action created hold file: %v", err)
	}
	if _, err := os.Stat(lockFile); !os.IsNotExist(err) {
		t.Fatalf("status action created lock file: %v", err)
	}

	// Set a hold with metadata and verify status reads it without changing it.
	if err := os.WriteFile(holdFile, []byte(`{"actor":"alice","reason":"maintenance","at":1700000000123}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(holdFile)
	if err != nil {
		t.Fatal(err)
	}
	resp = send(t, sock, Request{ID: "s2", GameID: "minimal-game", ServerID: "prod", Action: ActionStatus})
	if !resp.OK || resp.Result == nil || resp.Result.Hold == nil || !*resp.Result.Hold {
		t.Fatalf("held status = %+v", resp)
	}
	if resp.Result.HoldActor != "alice" || resp.Result.HoldReason != "maintenance" || resp.Result.HoldAt != 1700000000123 {
		t.Fatalf("hold metadata = %+v", resp.Result)
	}
	after, err := os.ReadFile(holdFile)
	if err != nil || string(after) != string(before) {
		t.Fatalf("status changed hold file: before=%q after=%q err=%v", before, after, err)
	}

	// No hold support is a successful status with supported=false.
	resp = send(t, sock, Request{ID: "s3", GameID: "minimal-game", ServerID: "nohold", Action: ActionStatus})
	if !resp.OK || resp.Result == nil || resp.Result.HoldSupported == nil || *resp.Result.HoldSupported || resp.Result.Hold != nil {
		t.Fatalf("unsupported status = %+v", resp)
	}
}

func startFixedHelper(t *testing.T, response string) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "fake.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				buf := make([]byte, 4096)
				_, _ = c.Read(buf)
				_, _ = c.Write([]byte(response + "\n"))
			}(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
	})
	return sock
}

func TestHoldStateHelperAndOldHelperFallback(t *testing.T) {
	work := t.TempDir()
	holdFile := filepath.Join(work, "hold")
	lockFile := filepath.Join(work, "lock")
	adapter := &Adapter{GameID: "minimal-game", ServerID: "prod", HoldFile: holdFile, NativeLock: lockFile}

	// New helper status says held even though the local folder has no hold.
	sock := startFixedHelper(t, `{"id":"x","ok":true,"action":"status","result":{"duration_ms":0,"hold":true,"hold_supported":true,"hold_actor":"helper","hold_reason":"r","hold_at":42}}`)
	m := New(Config{SocketPath: sock})
	m.client = NewClient(sock)
	st := m.holdState(context.Background(), adapter, "minimal-game", "prod", "op")
	if !st.Supported || st.Held == nil || !*st.Held || st.Actor != "helper" || st.At != 42 {
		t.Fatalf("helper hold state = %+v", st)
	}

	// Old helper answers unknown_action; fallback sees the existing folder and
	// reports not held.
	oldSock := startFixedHelper(t, `{"id":"x","ok":false,"action":"status","error":"unknown_action","message":"unknown action"}`)
	mOld := New(Config{SocketPath: oldSock})
	mOld.client = NewClient(oldSock)
	st = mOld.holdState(context.Background(), adapter, "minimal-game", "prod", "op")
	if !st.Supported || st.Unknown || st.Held == nil || *st.Held {
		t.Fatalf("old helper fallback = %+v, want not held", st)
	}
	if err := os.WriteFile(holdFile, []byte(`{"actor":"local","reason":"set","at":7}`), 0o644); err != nil {
		t.Fatal(err)
	}
	st = mOld.holdState(context.Background(), adapter, "minimal-game", "prod", "op")
	if !st.Supported || st.Unknown || st.Held == nil || !*st.Held || st.Actor != "local" || st.At != 7 {
		t.Fatalf("old helper local held = %+v", st)
	}

	// Old helper with the hold folder not visible reports unknown, not not-held.
	missingDir := filepath.Join(t.TempDir(), "missing")
	missingAdapter := &Adapter{GameID: "minimal-game", ServerID: "prod", HoldFile: filepath.Join(missingDir, "hold"), NativeLock: filepath.Join(missingDir, "lock")}
	st = mOld.holdState(context.Background(), missingAdapter, "minimal-game", "prod", "op")
	if !st.Supported || !st.Unknown || st.Held != nil {
		t.Fatalf("old helper invisible folder = %+v, want unknown", st)
	}
}
