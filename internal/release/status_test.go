package release

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const statusTestValid = `{"schema":1,"active_matches":0,"draining":true,"version":"1.2.3","build_id":"b42","extra":{"ignored":true}}`

func statusTestConfig(t *testing.T, statusFile string) *Config {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	statusLine := ""
	if statusFile != "" {
		statusLine = fmt.Sprintf("status_file = %q\n", statusFile)
	}
	cfg, err := ParseConfig([]byte(fmt.Sprintf(`
game_id = "my-game"
server_id = "prod-1"
root = %q

[game]
%sstatus_max_age = "10s"

[compose]
project = "game-host"
directory = %q
files = ["docker-compose.yml"]
env_file = ".env"
service = "game"
health_timeout = "6s"
`, root, statusLine, dir)))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	return cfg
}

func statusTestWrite(t *testing.T, path, data string, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func statusTestScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "probe.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadGameStatusFileCases(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	path := filepath.Join(dir, "status.json")
	cfg := statusTestConfig(t, path)

	// Missing.
	st := ReadGameStatus(cfg, now)
	if st.Known || st.Drained || st.Reason == "" {
		t.Fatalf("missing status = %+v", st)
	}

	// Valid with active matches and draining.
	statusTestWrite(t, path, `{"schema":1,"active_matches":2,"draining":true,"version":"2.0.0","build_id":"build-9","unknown":[1,2]}`, now)
	st = ReadGameStatus(cfg, now)
	if !st.Known || st.Drained || !st.Draining || st.Version != "2.0.0" || st.BuildID != "build-9" || st.ActiveMatches != 2 {
		t.Fatalf("valid status = %+v", st)
	}

	// Empty matches is drained.
	statusTestWrite(t, path, statusTestValid, now)
	st = ReadGameStatus(cfg, now)
	if !st.Known || !st.Drained || !st.Draining || st.Version != "1.2.3" || st.BuildID != "b42" {
		t.Fatalf("drained status = %+v", st)
	}

	// Stale.
	statusTestWrite(t, path, statusTestValid, now.Add(-11*time.Second))
	if st = ReadGameStatus(cfg, now); st.Known {
		t.Fatalf("stale status = %+v", st)
	}

	// A file rewritten just after the clock was read is still current.
	statusTestWrite(t, path, statusTestValid, now.Add(500*time.Millisecond))
	if st = ReadGameStatus(cfg, now); !st.Known {
		t.Fatalf("just-written status = %+v", st)
	}
	statusTestWrite(t, path, statusTestValid, now.Add(2*time.Second))
	if st = ReadGameStatus(cfg, now); st.Known {
		t.Fatalf("far future status = %+v", st)
	}

	// Invalid JSON and schema cases.
	badCases := []string{
		``,
		`not json`,
		`[]`,
		statusTestValid + ` {}`,
		`{"active_matches":0}`,
		`{"schema":2,"active_matches":0}`,
		`{"schema":"1","active_matches":0}`,
		`{"schema":1}`,
		`{"schema":1,"active_matches":-1}`,
		`{"schema":1,"active_matches":"0"}`,
		`{"schema":1,"active_matches":null}`,
		`{"schema":1,"active_matches":0,"draining":null}`,
		`{"schema":1,"active_matches":0,"version":3}`,
		`{"schema":1,"active_matches":0,"version":"bad\nnewline"}`,
		fmt.Sprintf(`{"schema":1,"active_matches":0,"build_id":%q}`, strings.Repeat("a", 129)),
	}
	for i, body := range badCases {
		statusTestWrite(t, path, body, now)
		if st = ReadGameStatus(cfg, now); st.Known || st.Reason == "" {
			t.Fatalf("bad case %d (%q): %+v", i, body, st)
		}
	}

	// 128 printable characters is allowed.
	statusTestWrite(t, path, fmt.Sprintf(`{"schema":1,"active_matches":0,"version":%q,"build_id":%q}`, strings.Repeat("v", 128), strings.Repeat("b", 128)), now)
	if st = ReadGameStatus(cfg, now); !st.Known {
		t.Fatalf("128-character fields = %+v", st)
	}

	// Too big.
	big := `{"schema":1,"active_matches":0}` + strings.Repeat(" ", 1<<20)
	if err := os.WriteFile(path, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	if st = ReadGameStatus(cfg, now); st.Known {
		t.Fatalf("oversized status = %+v", st)
	}
}

func TestReadGameStatusFileSpecialEntries(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	path := filepath.Join(dir, "status.json")
	cfg := statusTestConfig(t, path)

	// Symlink to a valid status file is refused.
	target := filepath.Join(dir, "real.json")
	statusTestWrite(t, target, statusTestValid, now)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if st := ReadGameStatus(cfg, now); st.Known || !strings.Contains(st.Reason, "symlink") {
		t.Fatalf("symlink status = %+v", st)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	// A FIFO must not block and must be refused.
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	done := make(chan GameStatus, 1)
	go func() { done <- ReadGameStatus(cfg, now) }()
	select {
	case st := <-done:
		if st.Known {
			t.Fatalf("fifo status = %+v", st)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ReadGameStatus blocked on a FIFO")
	}
}

func TestReadGameStatusProbe(t *testing.T) {
	probe := statusTestScript(t, `printf '%s\n' '{"unit":"active","version":"9.9.9","drained":true,"draining":true,"pending":null,"previous":"","detail":""}'`)
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	cfg, err := ParseConfig([]byte(fmt.Sprintf(`
game_id = "my-game"
server_id = "prod-1"
root = %q

[game]
probe = [%q]

[compose]
project = "game-host"
directory = %q
files = ["docker-compose.yml"]
env_file = ".env"
service = "game"
health_timeout = "6s"
`, root, probe, dir)))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	st := ReadGameStatus(cfg, time.Now())
	if !st.Known || !st.Drained || !st.Draining || st.Version != "9.9.9" || st.Reason != "" {
		t.Fatalf("probe status = %+v", st)
	}

	// Probe without the optional draining field.
	probeNoDraining := statusTestScript(t, `printf '%s\n' '{"unit":"active","version":"1","drained":false,"pending":null,"previous":"","detail":""}'`)
	cfg.Game.Probe = []string{probeNoDraining}
	st = ReadGameStatus(cfg, time.Now())
	if !st.Known || st.Drained || st.Draining || st.Version != "1" {
		t.Fatalf("probe without draining = %+v", st)
	}

	// Probe failure is unknown, not drained.
	badProbe := statusTestScript(t, `echo nope; exit 3`)
	cfg.Game.Probe = []string{badProbe}
	st = ReadGameStatus(cfg, time.Now())
	if st.Known || st.Drained || st.Reason == "" {
		t.Fatalf("failed probe status = %+v", st)
	}

	// Invalid probe JSON is unknown.
	badJSON := statusTestScript(t, `echo 'not-json'`)
	cfg.Game.Probe = []string{badJSON}
	if st = ReadGameStatus(cfg, time.Now()); st.Known {
		t.Fatalf("invalid probe status = %+v", st)
	}
}
