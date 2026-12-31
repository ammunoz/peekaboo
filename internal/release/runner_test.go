package release

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/ops"
)

const (
	runnerTestReleaseA = "20261230T120000Z-0123456789ab"
	runnerTestReleaseB = "20261230T120001Z-0123456789ab"
)

type runnerTestCall struct {
	argv    []string
	timeout time.Duration
	index   int
}

type runnerTestFake struct {
	calls []runnerTestCall
	fn    func(runnerTestCall) (ops.ExecResult, error)
}

func (f *runnerTestFake) run(_ context.Context, argv []string, timeout time.Duration) (ops.ExecResult, error) {
	call := runnerTestCall{
		argv:    append([]string(nil), argv...),
		timeout: timeout,
		index:   len(f.calls),
	}
	f.calls = append(f.calls, call)
	if f.fn == nil {
		return ops.ExecResult{}, errors.New("unexpected command")
	}
	return f.fn(call)
}

func runnerTestConfig(t *testing.T, healthTimeout string) *Config {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	cfg, err := ParseConfig([]byte(fmt.Sprintf(`
game_id = "my-game"
server_id = "prod-1"
root = %q

[game]
status_file = %q
status_max_age = "10s"

[compose]
project = "game-host"
directory = %q
files = ["docker-compose.yml"]
env_file = ".env"
service = "game"
health_timeout = %q
`, root, filepath.Join(dir, "status.json"), dir, healthTimeout)))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	return cfg
}

func runnerTestRunner(cfg *Config, fake *runnerTestFake) *composeRunner {
	return &composeRunner{
		cfg:    cfg,
		paths:  NewPaths(cfg.Root),
		docker: "/usr/bin/docker",
		exec:   fake.run,
		settle: runnerHealthSettle,
		poll:   runnerHealthPoll,
	}
}

// runnerTestBase is the command before the first release: Compose needs some
// GAME_RELEASE_ID to resolve a file that requires one.
func runnerTestBase(cfg *Config) []string {
	return []string{
		"/usr/bin/env", "GAME_RELEASE_ID=none",
		"/usr/bin/docker", "compose",
		"-p", cfg.Compose.Project,
		"--env-file", filepath.Join(cfg.Compose.Directory, cfg.Compose.EnvFile),
		"-f", filepath.Join(cfg.Compose.Directory, cfg.Compose.Files[0]),
	}
}

func runnerTestBaseWithEnv(cfg *Config) []string {
	return []string{
		"/usr/bin/docker", "compose",
		"-p", cfg.Compose.Project,
		"--env-file", filepath.Join(cfg.Compose.Directory, cfg.Compose.EnvFile),
		"--env-file", NewPaths(cfg.Root).EnvFile(),
		"-f", filepath.Join(cfg.Compose.Directory, cfg.Compose.Files[0]),
	}
}

func runnerTestArgvEqual(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func runnerTestHas(argv []string, value string) bool {
	for _, a := range argv {
		if a == value {
			return true
		}
	}
	return false
}

func runnerTestInspectJSON(id, status string, restarting, paused, dead bool, restartCount int, restartName string, restartMax int, health string, mounts ...string) string {
	healthJSON := "null"
	if health != "" {
		healthJSON = fmt.Sprintf("%q", health)
	}
	var mountJSON []string
	for _, m := range mounts {
		mountJSON = append(mountJSON, fmt.Sprintf(`{"source":%q,"destination":"/srv"}`, m))
	}
	return fmt.Sprintf(`{"id":%q,"status":%q,"restarting":%t,"paused":%t,"dead":%t,"restart_count":%d,"restart_name":%q,"restart_max":%d,"health":%s,"mounts":[%s]}`,
		id, status, restarting, paused, dead, restartCount, restartName, restartMax, healthJSON, strings.Join(mountJSON, ","))
}

func runnerTestServerMount(cfg *Config, id string) string {
	return NewPaths(cfg.Root).Server(id)
}

func runnerTestDockerInspectOK(cfg *Config, id, status string, restartCount int, health string, releaseID string) string {
	mounts := []string{}
	if releaseID != "" {
		mounts = append(mounts, runnerTestServerMount(cfg, releaseID))
	}
	return runnerTestInspectJSON(id, status, false, false, false, restartCount, "always", 0, health, mounts...)
}

func TestComposeRunnerInspect(t *testing.T) {
	ctx := context.Background()
	cfg := runnerTestConfig(t, "6s")
	inspectJSON := runnerTestInspectJSON(
		"cid1", "running", false, false, false, 2, "on-failure", 3, "healthy",
		"/tmp", runnerTestServerMount(cfg, runnerTestReleaseA),
	)
	fake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		switch {
		case runnerTestHas(c.argv, "ps"):
			return ops.ExecResult{Stdout: "cid1\n"}, nil
		case len(c.argv) > 1 && c.argv[1] == "inspect":
			return ops.ExecResult{Stdout: inspectJSON}, nil
		}
		return ops.ExecResult{}, fmt.Errorf("unexpected %v", c.argv)
	}}
	r := runnerTestRunner(cfg, fake)
	info, err := r.Inspect(ctx)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if !info.Exists || !info.Running || info.ReleaseID != runnerTestReleaseA ||
		info.RestartPolicy != "on-failure:3" || info.ContainerID != "cid1" || info.RestartCount != 2 {
		t.Fatalf("Inspect info = %+v", info)
	}
	wantPS := append(runnerTestBase(cfg), "ps", "-a", "-q", "game")
	if len(fake.calls) != 2 || !runnerTestArgvEqual(fake.calls[0].argv, wantPS) {
		t.Fatalf("ps argv = %v, want %v", fake.calls, wantPS)
	}
	wantInspect := []string{"/usr/bin/docker", "inspect", "--format", runnerInspectJSONFormat, "cid1"}
	if !runnerTestArgvEqual(fake.calls[1].argv, wantInspect) {
		t.Fatalf("inspect argv = %v, want %v", fake.calls[1].argv, wantInspect)
	}
	if fake.calls[0].timeout != runnerInspectTimeout || fake.calls[1].timeout != runnerInspectTimeout {
		t.Fatalf("inspect timeouts = %v/%v", fake.calls[0].timeout, fake.calls[1].timeout)
	}
}

func TestComposeRunnerInspectStatesAndFailures(t *testing.T) {
	ctx := context.Background()
	cfg := runnerTestConfig(t, "6s")

	// No container is not an error.
	empty := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		return ops.ExecResult{}, nil
	}}
	info, err := runnerTestRunner(cfg, empty).Inspect(ctx)
	if err != nil || info.Exists || info.Running {
		t.Fatalf("empty inspect = %+v, %v", info, err)
	}

	stateCases := []struct {
		name string
		json string
		want bool
	}{
		{"running", runnerTestInspectJSON("cid", "running", false, false, false, 0, "always", 0, ""), true},
		{"exited", runnerTestInspectJSON("cid", "exited", false, false, false, 0, "always", 0, ""), false},
		{"restarting state", runnerTestInspectJSON("cid", "restarting", false, false, false, 0, "always", 0, ""), false},
		{"restarting flag", runnerTestInspectJSON("cid", "running", true, false, false, 0, "always", 0, ""), false},
		{"paused flag", runnerTestInspectJSON("cid", "running", false, true, false, 0, "always", 0, ""), true},
		{"paused state", runnerTestInspectJSON("cid", "paused", false, false, false, 0, "always", 0, ""), true},
		{"dead flag", runnerTestInspectJSON("cid", "running", false, false, true, 0, "always", 0, ""), false},
		{"dead state", runnerTestInspectJSON("cid", "dead", false, false, false, 0, "always", 0, ""), false},
		{"created", runnerTestInspectJSON("cid", "created", false, false, false, 0, "always", 0, ""), false},
	}
	for _, tc := range stateCases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
				if runnerTestHas(c.argv, "ps") {
					return ops.ExecResult{Stdout: "cid\n"}, nil
				}
				return ops.ExecResult{Stdout: tc.json}, nil
			}}
			info, err := runnerTestRunner(cfg, fake).Inspect(ctx)
			if err != nil {
				t.Fatalf("Inspect: %v", err)
			}
			if info.Running != tc.want || !info.Exists {
				t.Fatalf("Running = %v (exists=%v), want %v", info.Running, info.Exists, tc.want)
			}
		})
	}

	// Two containers is an error.
	two := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		return ops.ExecResult{Stdout: "cid1\ncid2\n"}, nil
	}}
	if _, err := runnerTestRunner(cfg, two).Inspect(ctx); err == nil {
		t.Fatal("two containers did not fail")
	}

	// Malformed inspect output is an error.
	malformed := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		if runnerTestHas(c.argv, "ps") {
			return ops.ExecResult{Stdout: "cid\n"}, nil
		}
		return ops.ExecResult{Stdout: "not-json"}, nil
	}}
	if _, err := runnerTestRunner(cfg, malformed).Inspect(ctx); err == nil {
		t.Fatal("malformed inspect output did not fail")
	}

	// Docker failures are errors, never "not running".
	failPS := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		return ops.ExecResult{ExitCode: 1, Stderr: "daemon unavailable"}, nil
	}}
	if _, err := runnerTestRunner(cfg, failPS).Inspect(ctx); err == nil {
		t.Fatal("ps failure did not fail")
	}
	failInspect := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		if runnerTestHas(c.argv, "ps") {
			return ops.ExecResult{Stdout: "cid\n"}, nil
		}
		return ops.ExecResult{ExitCode: 1, Stderr: "no such container"}, nil
	}}
	if _, err := runnerTestRunner(cfg, failInspect).Inspect(ctx); err == nil {
		t.Fatal("inspect failure did not fail")
	}
	truncated := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		if runnerTestHas(c.argv, "ps") {
			return ops.ExecResult{Stdout: "cid\n"}, nil
		}
		return ops.ExecResult{Truncated: true}, nil
	}}
	if _, err := runnerTestRunner(cfg, truncated).Inspect(ctx); err == nil {
		t.Fatal("truncated inspect output did not fail")
	}
	if _, err := runnerTestRunner(cfg, &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		return ops.ExecResult{}, errors.New("start failed")
	}}).Inspect(ctx); err == nil {
		t.Fatal("start error did not fail")
	}
}

func TestComposeRunnerRestartPolicyFormatting(t *testing.T) {
	cases := []struct {
		name string
		max  int
		want string
	}{
		{"no", 0, "no"},
		{"", 0, "no"},
		{"always", 0, "always"},
		{"unless-stopped", 0, "unless-stopped"},
		{"on-failure", 3, "on-failure:3"},
		{"on-failure", 0, "on-failure"},
	}
	for _, tc := range cases {
		if got := formatRestartPolicy(tc.name, tc.max); got != tc.want {
			t.Errorf("formatRestartPolicy(%q, %d) = %q, want %q", tc.name, tc.max, got, tc.want)
		}
	}
}

func TestComposeRunnerUp(t *testing.T) {
	ctx := context.Background()
	cfg := runnerTestConfig(t, "6s")
	paths := NewPaths(cfg.Root)
	if err := os.MkdirAll(cfg.Root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvReleaseID(paths, runnerTestReleaseA); err != nil {
		t.Fatal(err)
	}
	fake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		return ops.ExecResult{}, nil
	}}
	r := runnerTestRunner(cfg, fake)
	if err := r.Up(ctx, runnerTestReleaseA); err != nil {
		t.Fatalf("Up: %v", err)
	}
	want := append(runnerTestBaseWithEnv(cfg),
		"up", "-d", "--no-deps", "--no-build", "--pull", "never",
		"--force-recreate", "--wait", "--wait-timeout", "6", "game")
	if len(fake.calls) != 1 || !runnerTestArgvEqual(fake.calls[0].argv, want) {
		t.Fatalf("Up argv = %v, want %v", fake.calls, want)
	}
	if fake.calls[0].timeout != 6*time.Second+runnerUpGrace {
		t.Fatalf("Up timeout = %v", fake.calls[0].timeout)
	}

	// release.env naming another release fails before running docker.
	other := runnerTestRunner(cfg, &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		t.Fatal("docker ran despite mismatched release.env")
		return ops.ExecResult{}, nil
	}})
	if err := other.Up(ctx, runnerTestReleaseB); err == nil {
		t.Fatal("Up accepted release.env naming another release")
	}
	// Missing release.env fails.
	if err := os.Remove(paths.EnvFile()); err != nil {
		t.Fatal(err)
	}
	if err := other.Up(ctx, runnerTestReleaseA); err == nil {
		t.Fatal("Up accepted missing release.env")
	}
}

func TestCommandLabelSkipsEnvPrefix(t *testing.T) {
	argv := runnerTestBase(runnerTestConfig(t, "6s"))
	if got := commandLabel(argv); got != "docker compose" {
		t.Fatalf("commandLabel = %q", got)
	}
}

func TestComposeRunnerSetRestartStopWaitExit(t *testing.T) {
	ctx := context.Background()
	cfg := runnerTestConfig(t, "6s")

	fake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		return ops.ExecResult{}, nil
	}}
	r := runnerTestRunner(cfg, fake)
	if err := r.SetRestart(ctx, "cid1", "on-failure:3"); err != nil {
		t.Fatalf("SetRestart: %v", err)
	}
	wantUpdate := []string{"/usr/bin/docker", "update", "--restart", "on-failure:3", "cid1"}
	if len(fake.calls) != 1 || !runnerTestArgvEqual(fake.calls[0].argv, wantUpdate) {
		t.Fatalf("SetRestart argv = %v, want %v", fake.calls, wantUpdate)
	}
	if err := r.Stop(ctx, 5*time.Second); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	wantStop := append(runnerTestBase(cfg), "stop", "--timeout", "5", "game")
	if !runnerTestArgvEqual(fake.calls[1].argv, wantStop) {
		t.Fatalf("Stop argv = %v, want %v", fake.calls[1].argv, wantStop)
	}
	if fake.calls[1].timeout != 5*time.Second+runnerStopGrace {
		t.Fatalf("Stop timeout = %v", fake.calls[1].timeout)
	}

	failFake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		return ops.ExecResult{ExitCode: 2, Stderr: "bad policy"}, nil
	}}
	if err := runnerTestRunner(cfg, failFake).SetRestart(ctx, "cid1", "bogus"); err == nil {
		t.Fatal("SetRestart docker failure did not fail")
	}

	// WaitExit polls until the container is no longer running.
	waitFake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		state := "running"
		if c.index > 0 {
			state = "exited"
		}
		return ops.ExecResult{Stdout: runnerTestInspectJSON("cid1", state, false, false, false, 0, "no", 0, "")}, nil
	}}
	waitRunner := runnerTestRunner(cfg, waitFake)
	waitRunner.poll = time.Millisecond
	exited, err := waitRunner.WaitExit(ctx, "cid1", 200*time.Millisecond)
	if err != nil || !exited {
		t.Fatalf("WaitExit = %v, %v", exited, err)
	}
	wantInspect := []string{"/usr/bin/docker", "inspect", "--format", runnerInspectJSONFormat, "cid1"}
	if len(waitFake.calls) < 2 || !runnerTestArgvEqual(waitFake.calls[0].argv, wantInspect) {
		t.Fatalf("WaitExit argv = %v", waitFake.calls)
	}

	// WaitExit returns false when timeout expires.
	stillRunning := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		return ops.ExecResult{Stdout: runnerTestInspectJSON("cid1", "running", false, false, false, 0, "no", 0, "")}, nil
	}}
	waitRunner = runnerTestRunner(cfg, stillRunning)
	waitRunner.poll = time.Millisecond
	exited, err = waitRunner.WaitExit(ctx, "cid1", 20*time.Millisecond)
	if err != nil || exited {
		t.Fatalf("WaitExit timeout = %v, %v", exited, err)
	}

	// WaitExit treats docker failure as an error.
	failWait := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		return ops.ExecResult{ExitCode: 1, Stderr: "no such container"}, nil
	}}
	if _, err := runnerTestRunner(cfg, failWait).WaitExit(ctx, "cid1", time.Second); err == nil {
		t.Fatal("WaitExit docker failure did not fail")
	}
}

func TestComposeRunnerHealthy(t *testing.T) {
	ctx := context.Background()
	cfg := runnerTestConfig(t, "6s")
	cfg.Compose.Health = []string{"/usr/bin/health-check"}

	fake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		switch {
		case runnerTestHas(c.argv, "ps"):
			return ops.ExecResult{Stdout: "cid1\n"}, nil
		case len(c.argv) > 1 && c.argv[1] == "inspect":
			return ops.ExecResult{Stdout: runnerTestDockerInspectOK(cfg, "cid1", "running", 1, "healthy", runnerTestReleaseA)}, nil
		case len(c.argv) > 0 && c.argv[0] == "/usr/bin/health-check":
			return ops.ExecResult{ExitCode: 0}, nil
		}
		return ops.ExecResult{}, fmt.Errorf("unexpected %v", c.argv)
	}}
	r := runnerTestRunner(cfg, fake)
	r.settle = 20 * time.Millisecond
	r.poll = 5 * time.Millisecond
	if err := r.Healthy(ctx, runnerTestReleaseA); err != nil {
		t.Fatalf("Healthy: %v", err)
	}
	last := fake.calls[len(fake.calls)-1]
	if !runnerTestArgvEqual(last.argv, []string{"/usr/bin/health-check"}) {
		t.Fatalf("last call = %v, want health command", last.argv)
	}
	if len(fake.calls) < 4 {
		t.Fatalf("Healthy made too few calls: %d", len(fake.calls))
	}

	// No healthcheck defined: null health is accepted.
	noHealthCfg := runnerTestConfig(t, "6s")
	noHealthFake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		if runnerTestHas(c.argv, "ps") {
			return ops.ExecResult{Stdout: "cid1\n"}, nil
		}
		return ops.ExecResult{Stdout: runnerTestDockerInspectOK(noHealthCfg, "cid1", "running", 0, "", runnerTestReleaseA)}, nil
	}}
	noHealthRunner := runnerTestRunner(noHealthCfg, noHealthFake)
	noHealthRunner.settle = 0
	if err := noHealthRunner.Healthy(ctx, runnerTestReleaseA); err != nil {
		t.Fatalf("Healthy without healthcheck: %v", err)
	}

	// Restart during the settle window fails.
	restartCfg := runnerTestConfig(t, "6s")
	restartCalls := 0
	restartFake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		if runnerTestHas(c.argv, "ps") {
			return ops.ExecResult{Stdout: "cid1\n"}, nil
		}
		count := 0
		if restartCalls > 0 {
			count = 1
		}
		restartCalls++
		return ops.ExecResult{Stdout: runnerTestDockerInspectOK(restartCfg, "cid1", "running", count, "", runnerTestReleaseA)}, nil
	}}
	restartRunner := runnerTestRunner(restartCfg, restartFake)
	restartRunner.settle = 200 * time.Millisecond
	restartRunner.poll = 5 * time.Millisecond
	if err := restartRunner.Healthy(ctx, runnerTestReleaseA); err == nil || !strings.Contains(err.Error(), "restarted") {
		t.Fatalf("Healthy restart window = %v", err)
	}

	// Negative health cases.
	badCases := []struct {
		name     string
		ps       string
		inspect  string
		health   string
		wantText string
	}{
		{"missing container", "", "", "", "does not exist"},
		{"not running", "cid1\n", runnerTestInspectJSON("cid1", "exited", false, false, false, 0, "no", 0, ""), "", "not running"},
		{"wrong release", "cid1\n", runnerTestDockerInspectOK(cfg, "cid1", "running", 0, "", runnerTestReleaseB), "", "release"},
		{"unhealthy", "cid1\n", runnerTestDockerInspectOK(cfg, "cid1", "running", 0, "unhealthy", runnerTestReleaseA), "", "health"},
		{"starting", "cid1\n", runnerTestDockerInspectOK(cfg, "cid1", "running", 0, "starting", runnerTestReleaseA), "", "health"},
		{"paused", "cid1\n", runnerTestInspectJSON("cid1", "paused", false, true, false, 0, "no", 0, "", runnerTestServerMount(cfg, runnerTestReleaseA)), "", "not running"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			badCfg := cfg
			badFake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
				if runnerTestHas(c.argv, "ps") {
					return ops.ExecResult{Stdout: tc.ps}, nil
				}
				if len(c.argv) > 1 && c.argv[1] == "inspect" {
					return ops.ExecResult{Stdout: tc.inspect}, nil
				}
				return ops.ExecResult{ExitCode: 1}, nil
			}}
			badRunner := runnerTestRunner(badCfg, badFake)
			badRunner.poll = time.Millisecond
			badRunner.settle = 0
			err := badRunner.Healthy(ctx, runnerTestReleaseA)
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("Healthy = %v, want containing %q", err, tc.wantText)
			}
		})
	}

	// Optional health command must exit 0.
	failHealthCfg := runnerTestConfig(t, "6s")
	failHealthCfg.Compose.Health = []string{"/usr/bin/health-check"}
	failHealthFake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		if runnerTestHas(c.argv, "ps") {
			return ops.ExecResult{Stdout: "cid1\n"}, nil
		}
		if len(c.argv) > 1 && c.argv[1] == "inspect" {
			return ops.ExecResult{Stdout: runnerTestDockerInspectOK(failHealthCfg, "cid1", "running", 0, "", runnerTestReleaseA)}, nil
		}
		return ops.ExecResult{ExitCode: 7, Stderr: "unhealthy"}, nil
	}}
	failHealthRunner := runnerTestRunner(failHealthCfg, failHealthFake)
	failHealthRunner.settle = 0
	if err := failHealthRunner.Healthy(ctx, runnerTestReleaseA); err == nil || !strings.Contains(err.Error(), "health command") {
		t.Fatalf("Healthy failed health command = %v", err)
	}

	// Health timeout bounds the settle window.
	timeoutCfg := runnerTestConfig(t, "6s")
	timeoutCfg.Compose.HealthTimeout = 20 * time.Millisecond
	timeoutFake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		if runnerTestHas(c.argv, "ps") {
			return ops.ExecResult{Stdout: "cid1\n"}, nil
		}
		return ops.ExecResult{Stdout: runnerTestDockerInspectOK(timeoutCfg, "cid1", "running", 0, "", runnerTestReleaseA)}, nil
	}}
	timeoutRunner := runnerTestRunner(timeoutCfg, timeoutFake)
	timeoutRunner.settle = 500 * time.Millisecond
	timeoutRunner.poll = 5 * time.Millisecond
	start := time.Now()
	if err := timeoutRunner.Healthy(ctx, runnerTestReleaseA); err == nil {
		t.Fatal("Healthy exceeded health_timeout without error")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("Healthy took %s", time.Since(start))
	}
}

func TestComposeRunnerWaitExitIgnoresPausedAndRestarting(t *testing.T) {
	cfg := runnerTestConfig(t, "6s")
	for _, state := range []string{"paused", "restarting", "removing"} {
		fake := &runnerTestFake{fn: func(runnerTestCall) (ops.ExecResult, error) {
			return ops.ExecResult{Stdout: runnerTestInspectJSON("cid1", state, state == "restarting", state == "paused", false, 0, "no", 0, "")}, nil
		}}
		r := runnerTestRunner(cfg, fake)
		r.poll = time.Millisecond
		exited, err := r.WaitExit(context.Background(), "cid1", 20*time.Millisecond)
		if err != nil || exited {
			t.Errorf("%s: WaitExit = %v, %v; want false, nil", state, exited, err)
		}
	}
}

func TestComposeRunnerHealthyTimeoutDuringInspect(t *testing.T) {
	cfg := runnerTestConfig(t, "5s")
	cfg.Compose.HealthTimeout = 100 * time.Millisecond
	fake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		if runnerTestHas(c.argv, "ps") {
			time.Sleep(2 * cfg.Compose.HealthTimeout)
			return ops.ExecResult{Stdout: "cid1\n"}, nil
		}
		return ops.ExecResult{Stdout: runnerTestDockerInspectOK(cfg, "cid1", "running", 0, "starting", runnerTestReleaseA)}, nil
	}}
	r := runnerTestRunner(cfg, fake)
	r.settle = 0
	r.poll = time.Millisecond
	err := r.Healthy(context.Background(), runnerTestReleaseA)
	if err == nil || !strings.Contains(err.Error(), "health") || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Healthy timeout = %v, want wrapped health deadline error", err)
	}
}

func TestComposeRunnerHealthyWaitsForStarting(t *testing.T) {
	cfg := runnerTestConfig(t, "6s")
	inspects := 0
	fake := &runnerTestFake{fn: func(c runnerTestCall) (ops.ExecResult, error) {
		if runnerTestHas(c.argv, "ps") {
			return ops.ExecResult{Stdout: "cid1\n"}, nil
		}
		inspects++
		health := "starting"
		if inspects > 3 {
			health = "healthy"
		}
		return ops.ExecResult{Stdout: runnerTestDockerInspectOK(cfg, "cid1", "running", 0, health, runnerTestReleaseA)}, nil
	}}
	r := runnerTestRunner(cfg, fake)
	r.settle = 0
	r.poll = time.Millisecond
	if err := r.Healthy(context.Background(), runnerTestReleaseA); err != nil {
		t.Fatalf("Healthy = %v", err)
	}
	if inspects != 4 {
		t.Fatalf("inspected %d times, want 4", inspects)
	}
}

func TestComposeRunnerNilConfig(t *testing.T) {
	r := NewComposeRunner(nil)
	ctx := context.Background()
	if _, err := r.Inspect(ctx); err == nil {
		t.Error("Inspect on nil config succeeded")
	}
	if err := r.Stop(ctx, time.Second); err == nil {
		t.Error("Stop on nil config succeeded")
	}
	if err := r.Up(ctx, runnerTestReleaseA); err == nil {
		t.Error("Up on nil config succeeded")
	}
	if err := r.Healthy(ctx, runnerTestReleaseA); err == nil {
		t.Error("Healthy on nil config succeeded")
	}
}

func TestDefaultRunnerExecReturnsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := defaultRunnerExec(ctx, []string{"/bin/sh", "-c", "sleep 5"}, 10*time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("cancel took %s", time.Since(start))
	}
}
