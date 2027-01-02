package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeRunner struct {
	mu             sync.Mutex
	defaultPolicy  string
	exists         bool
	running        bool
	release        string
	policy         string
	containerID    string
	broken         map[string]bool
	stopFile       string
	exitOnStop     bool
	failInspect    error
	stopErr        error
	upErr          error
	setRestartErr  error
	upCheck        func(string)
	upCalls        []string
	stopCalls      int
	stopTimeouts   []time.Duration
	stopCheck      func()
	setRestartLog  []string
	healthyBlocked error
}

func newFakeRunner(stopFile string) *fakeRunner {
	return &fakeRunner{
		defaultPolicy: "unless-stopped",
		broken:        make(map[string]bool),
		stopFile:      stopFile,
		exitOnStop:    true,
	}
}

func (f *fakeRunner) Inspect(ctx context.Context) (RunningInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failInspect != nil {
		return RunningInfo{}, f.failInspect
	}
	if !f.exists {
		return RunningInfo{}, nil
	}
	return RunningInfo{
		Exists:        true,
		Running:       f.running,
		ReleaseID:     f.release,
		RestartPolicy: f.policy,
		ContainerID:   f.containerID,
	}, nil
}

func (f *fakeRunner) SetRestart(ctx context.Context, containerID, policy string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.setRestartErr != nil {
		return f.setRestartErr
	}
	if !f.exists || (containerID != "" && containerID != f.containerID) {
		return errors.New("no such container")
	}
	f.policy = policy
	f.setRestartLog = append(f.setRestartLog, policy)
	return nil
}

func (f *fakeRunner) WaitExit(ctx context.Context, containerID string, timeout time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.exists || !f.running {
		return true, nil
	}
	if !f.exitOnStop {
		return false, nil
	}
	if f.stopFile != "" {
		if _, err := os.Lstat(f.stopFile); err == nil {
			f.running = false
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeRunner) Stop(ctx context.Context, timeout time.Duration) error {
	f.mu.Lock()
	check := f.stopCheck
	f.mu.Unlock()
	if check != nil {
		check()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCalls++
	f.stopTimeouts = append(f.stopTimeouts, timeout)
	if f.stopErr != nil {
		return f.stopErr
	}
	if f.exists {
		f.running = false
	}
	return nil
}

func (f *fakeRunner) Up(ctx context.Context, releaseID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upCalls = append(f.upCalls, releaseID)
	if f.upCheck != nil {
		f.upCheck(releaseID)
	}
	if f.upErr != nil {
		return f.upErr
	}
	f.exists = true
	f.running = true
	f.release = releaseID
	f.containerID = "cid-1"
	f.policy = f.defaultPolicy
	return nil
}

func (f *fakeRunner) Healthy(ctx context.Context, releaseID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.healthyBlocked != nil {
		return f.healthyBlocked
	}
	if !f.exists || !f.running {
		return errors.New("container is not running")
	}
	if f.release != releaseID {
		return fmt.Errorf("container runs %s, expected %s", f.release, releaseID)
	}
	if f.broken[releaseID] {
		return fmt.Errorf("release %s is unhealthy", releaseID)
	}
	return nil
}

func (f *fakeRunner) setRunning(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = v
}

func (f *fakeRunner) setBroken(id string, v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.broken[id] = v
}

func (f *fakeRunner) setFailInspect(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failInspect = err
}

func (f *fakeRunner) runningRelease() (string, bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.release, f.running, f.policy
}

func (f *fakeRunner) upCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.upCalls)
}

func (f *fakeRunner) setUpCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.upCalls...)
}

func testStatusJSON(draining, drained bool, active int) string {
	return fmt.Sprintf(`{"schema":1,"active_matches":%d,"draining":%t,"version":"1.0","build_id":"b1"}`,
		active, draining)
}

func writeStatusFile(t *testing.T, cfg *Config, draining, drained bool, active int, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(cfg.Game.StatusFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Game.StatusFile, []byte(testStatusJSON(draining, drained, active)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(cfg.Game.StatusFile, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func newTestEnv(t *testing.T, web bool) (*Config, *fakeRunner, *Engine) {
	t.Helper()
	base := t.TempDir()
	oldShutdownFlagDir := ShutdownFlagDir
	ShutdownFlagDir = filepath.Join(base, "shutdown-flags")
	t.Cleanup(func() { ShutdownFlagDir = oldShutdownFlagDir })
	root := filepath.Join(base, "root")
	statusPath := filepath.Join(base, "run", "status.json")
	drainPath := filepath.Join(base, "run", "drain")
	stopPath := filepath.Join(base, "run", "stop")
	composeDir := filepath.Join(base, "compose")
	text := fmt.Sprintf(`
game_id = "my-game"
server_id = "prod-1"
root = %q
keep = 3
web = %t

[game]
status_file = %q
status_max_age = "10s"
drain_file = %q
drain_timeout = "30ms"
stop_file = %q
stop_timeout = "30ms"

[compose]
project = "game-host"
directory = %q
files = ["docker-compose.yml"]
env_file = ".env"
service = "game"
health_timeout = "6s"
`, root, web, statusPath, drainPath, stopPath, composeDir)
	cfg, err := ParseConfig([]byte(text))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	e := NewEngine(cfg)
	fake := newFakeRunner(stopPath)
	e.Runner = fake
	e.LockTimeout = 100 * time.Millisecond
	e.statusPoll = time.Millisecond
	e.drainRefresh = 5 * time.Millisecond
	e.Log = func(format string, args ...any) {}
	writeStatusFile(t, cfg, true, true, 0, time.Now())
	return cfg, fake, e
}

var testReleaseTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func stageTestRelease(t *testing.T, cfg *Config, name string, at time.Time) *ReleaseRef {
	t.Helper()
	serverDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(serverDir, "game"), []byte("server-"+name), 0o755); err != nil {
		t.Fatal(err)
	}
	webDir := ""
	if cfg.Web {
		webDir = t.TempDir()
		if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("web-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := Pack(PackOptions{
		ServerDir: serverDir,
		WebDir:    webDir,
		Commit:    "abcdef1234567",
		Metadata:  name,
		Out:       &buf,
	}); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	ref, err := Stage(context.Background(), cfg, bytes.NewReader(buf.Bytes()), StageOptions{
		Now: func() time.Time { return at },
	})
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	return ref
}

func mustState(t *testing.T, cfg *Config) *State {
	t.Helper()
	st, err := LoadState(NewPaths(cfg.Root))
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	return st
}

func mustApply(t *testing.T, e *Engine) Result {
	t.Helper()
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultApplied {
		t.Fatalf("Apply = %+v (exit %d)", res, res.ExitCode())
	}
	if res.Current == nil || res.Waiting != nil {
		t.Fatalf("Apply result fields = %+v", res)
	}
	return res
}

func assertConsistent(t *testing.T, cfg *Config, fake *fakeRunner) *State {
	t.Helper()
	p := NewPaths(cfg.Root)
	st, err := LoadState(p)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if st.Transaction != nil {
		t.Fatalf("transaction remains: %+v", st.Transaction)
	}
	if cfg.Game.DrainFile != "" {
		if _, err := os.Lstat(cfg.Game.DrainFile); err == nil {
			t.Fatalf("drain file remains")
		}
	}
	if cfg.Game.StopFile != "" {
		if _, err := os.Lstat(cfg.Game.StopFile); err == nil {
			t.Fatalf("stop file remains")
		}
	}
	envID, err := ReadEnvReleaseID(p)
	if err != nil {
		t.Fatalf("ReadEnvReleaseID: %v", err)
	}
	linkID, err := ReadLiveWeb(p)
	if err != nil {
		t.Fatalf("ReadLiveWeb: %v", err)
	}
	if !cfg.Web && linkID != "" {
		t.Fatalf("live web = %s with web disabled", linkID)
	}
	if st.Current == nil {
		if envID != "" {
			t.Fatalf("release.env names %s with no current release", envID)
		}
		if linkID != "" {
			t.Fatalf("live web names %s with no current release", linkID)
		}
	} else {
		if envID != st.Current.ID {
			t.Fatalf("release.env = %s, current = %s", envID, st.Current.ID)
		}
		if cfg.Web && linkID != st.Current.ID {
			t.Fatalf("live web = %s, current = %s", linkID, st.Current.ID)
		}
	}
	info, err := fake.Inspect(context.Background())
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if st.Current == nil {
		if info.Running {
			t.Fatalf("container running %s with no current release", info.ReleaseID)
		}
	} else {
		if !info.Running || info.ReleaseID != st.Current.ID {
			t.Fatalf("container running=%v release=%s, current=%s", info.Running, info.ReleaseID, st.Current.ID)
		}
		if info.RestartPolicy != fake.defaultPolicy {
			t.Fatalf("restart policy = %q, want %q", info.RestartPolicy, fake.defaultPolicy)
		}
	}
	return st
}

func TestApplyFirstReleaseAndRollbackRepeat(t *testing.T) {
	for _, web := range []bool{true, false} {
		t.Run(fmt.Sprintf("web=%t", web), func(t *testing.T) {
			cfg, fake, e := newTestEnv(t, web)
			refA := stageTestRelease(t, cfg, "a", testReleaseTime)
			res := mustApply(t, e)
			if res.Current.ID != refA.ID || res.Previous != nil {
				t.Fatalf("first apply = %+v", res)
			}
			assertConsistent(t, cfg, fake)

			// Rollback with no previous is refused.
			res = e.Rollback(context.Background(), RollbackOptions{})
			if res.Result != ResultRefused || res.Reason != ReasonNoPrevious || res.ExitCode() != 3 {
				t.Fatalf("rollback no previous = %+v exit %d", res, res.ExitCode())
			}

			refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
			res = mustApply(t, e)
			if res.Current.ID != refB.ID || res.Previous == nil || res.Previous.ID != refA.ID {
				t.Fatalf("second apply = %+v", res)
			}
			assertConsistent(t, cfg, fake)

			res = e.Rollback(context.Background(), RollbackOptions{})
			if res.Result != ResultRolledBack || res.ExitCode() != 0 {
				t.Fatalf("rollback = %+v exit %d", res, res.ExitCode())
			}
			if res.Current == nil || res.Current.ID != refA.ID || res.Previous != nil || res.Waiting != nil {
				t.Fatalf("rollback fields = %+v", res)
			}
			if res.Changed == nil || !*res.Changed {
				t.Fatalf("rollback changed = %v", res.Changed)
			}
			st := assertConsistent(t, cfg, fake)
			if st.Current.ID != refA.ID || st.Previous != nil {
				t.Fatalf("state after rollback = %+v", st)
			}

			// Repeating rollback reports rolled_back with changed=false.
			res = e.Rollback(context.Background(), RollbackOptions{})
			if res.Result != ResultRolledBack || res.Changed == nil || *res.Changed {
				t.Fatalf("repeat rollback = %+v changed=%v", res, res.Changed)
			}
			if res.Current == nil || res.Current.ID != refA.ID || res.Previous != nil {
				t.Fatalf("repeat rollback fields = %+v", res)
			}
			assertConsistent(t, cfg, fake)
		})
	}
}

func TestRestartAndNoCurrent(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	res := e.Restart(context.Background(), RestartOptions{})
	if res.Result != ResultIdle || res.ExitCode() != 0 {
		t.Fatalf("restart with nothing current = %+v exit %d", res, res.ExitCode())
	}
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	before := fake.upCount()
	res = e.Restart(context.Background(), RestartOptions{Force: true})
	if res.Result != ResultRestarted || res.ExitCode() != 0 {
		t.Fatalf("restart = %+v exit %d", res, res.ExitCode())
	}
	if res.Current == nil || res.Current.ID != refA.ID {
		t.Fatalf("restart current = %+v", res.Current)
	}
	if fake.upCount() != before+1 {
		t.Fatalf("restart did not recreate container: %v", fake.setUpCalls())
	}
	assertConsistent(t, cfg, fake)
}

func TestDiscardAllowedAndRemovesFolder(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))

	res := e.Discard(context.Background())
	if res.Result != ResultDiscarded || res.Waiting != nil || res.Changed == nil || !*res.Changed {
		t.Fatalf("discard = %+v", res)
	}
	st := assertConsistent(t, cfg, fake)
	if st.Waiting != nil || st.Current.ID != refA.ID {
		t.Fatalf("state after discard = %+v", st)
	}
	if _, err := os.Lstat(NewPaths(cfg.Root).Release(refB.ID)); err == nil {
		t.Fatalf("discarded release folder still exists")
	}
	res = e.Discard(context.Background())
	if res.Result != ResultDiscarded || res.Changed == nil || *res.Changed {
		t.Fatalf("second discard = %+v", res)
	}
}

func TestForceAndStatusStates(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)

	// Stale status.
	writeStatusFile(t, cfg, false, false, 2, time.Now().Add(-time.Hour))
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonUnknownState || res.ExitCode() != 4 {
		t.Fatalf("stale apply = %+v exit %d", res, res.ExitCode())
	}
	if st := mustState(t, cfg); st.Transaction != nil || st.Current.ID != refA.ID || st.Waiting == nil {
		t.Fatalf("state changed on stale status: %+v", st)
	}

	// Future status is also unknown.
	writeStatusFile(t, cfg, true, true, 0, time.Now().Add(5*time.Second))
	res = e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonUnknownState {
		t.Fatalf("future apply = %+v", res)
	}

	// Active match is game_running.
	writeStatusFile(t, cfg, true, false, 1, time.Now())
	res = e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonGameRunning || res.ExitCode() != 4 {
		t.Fatalf("running apply = %+v exit %d", res, res.ExitCode())
	}
	if _, err := os.Lstat(cfg.Game.DrainFile); err != nil {
		t.Fatalf("drain file missing for waiting release: %v", err)
	}

	// Force ignores status and drain, and removes the drain file before Up.
	writeStatusFile(t, cfg, true, false, 3, time.Now())
	res = e.Apply(context.Background(), ApplyOptions{Force: true})
	if res.Result != ResultApplied || res.Current.ID != refB.ID {
		t.Fatalf("forced apply = %+v", res)
	}
	assertConsistent(t, cfg, fake)

	// Restart without force waits on active matches too.
	writeStatusFile(t, cfg, true, false, 1, time.Now())
	res = e.Restart(context.Background(), RestartOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonGameRunning {
		t.Fatalf("restart active = %+v", res)
	}
	res = e.Restart(context.Background(), RestartOptions{Force: true})
	if res.Result != ResultRestarted {
		t.Fatalf("forced restart = %+v", res)
	}
}

func TestDrainGameStartingAndTimeout(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))

	calls := 0
	e.ReadStatus = func(now time.Time) GameStatus {
		calls++
		if calls == 1 {
			return GameStatus{Known: true, Drained: true}
		}
		return GameStatus{Known: true, Drained: false, Draining: true, ActiveMatches: 1}
	}
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonGameRunning {
		t.Fatalf("game started during drain = %+v (calls=%d)", res, calls)
	}
	if _, err := os.Lstat(cfg.Game.DrainFile); err != nil {
		t.Fatalf("drain file removed while release waiting: %v", err)
	}
	if st := mustState(t, cfg); st.Transaction != nil {
		t.Fatalf("transaction left: %+v", st.Transaction)
	}

	// Never draining: wait until drain_unconfirmed.
	e.ReadStatus = func(now time.Time) GameStatus {
		return GameStatus{Known: true, Drained: true, Draining: false}
	}
	start := time.Now()
	res = e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonDrainUnconfirmed || res.ExitCode() != 4 {
		t.Fatalf("drain unconfirmed = %+v exit %d", res, res.ExitCode())
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("drain wait took too long: %v", time.Since(start))
	}
	if _, err := os.Lstat(cfg.Game.DrainFile); err != nil {
		t.Fatalf("drain file removed after timeout while release waiting: %v", err)
	}
	if st := mustState(t, cfg); st.Transaction != nil {
		t.Fatalf("transaction left after timeout")
	}

	// Signal (context cancel) before the transaction removes the drain file.
	ctx, cancel := context.WithCancel(context.Background())
	calls = 0
	e.ReadStatus = func(now time.Time) GameStatus {
		calls++
		if calls == 1 {
			return GameStatus{Known: true, Drained: true}
		}
		cancel()
		return GameStatus{Known: true, Drained: true, Draining: false}
	}
	res = e.Apply(ctx, ApplyOptions{})
	if res.Result != ResultError && res.Result != ResultWaiting {
		t.Fatalf("canceled apply = %+v", res)
	}
	if _, err := os.Lstat(cfg.Game.DrainFile); err != nil {
		t.Fatalf("drain file removed after cancel while release waiting: %v", err)
	}
	if st := mustState(t, cfg); st.Transaction != nil {
		t.Fatalf("transaction left after cancel")
	}

	// Drain confirmed lets the apply proceed.
	e.ReadStatus = func(now time.Time) GameStatus {
		return GameStatus{Known: true, Drained: true, Draining: true}
	}
	res = e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultApplied {
		t.Fatalf("drain confirmed apply = %+v", res)
	}
	assertConsistent(t, cfg, fake)
}

func TestDrainRefreshWhileWaiting(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	e.drainRefresh = 3 * time.Millisecond
	cfg.Game.DrainTimeout = 20 * time.Millisecond
	calls := 0
	e.ReadStatus = func(now time.Time) GameStatus {
		calls++
		if calls == 1 {
			return GameStatus{Known: true, Drained: true}
		}
		return GameStatus{Known: true, Drained: true, Draining: false}
	}
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonDrainUnconfirmed {
		t.Fatalf("refresh apply = %+v", res)
	}
	_ = fake
}

func TestNewestWinsAndBadArchive(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	st := mustState(t, cfg)
	if st.Waiting == nil || st.Waiting.ID != refB.ID {
		t.Fatalf("waiting after second stage = %+v", st.Waiting)
	}
	if _, err := os.Lstat(NewPaths(cfg.Root).Release(refA.ID)); err == nil {
		t.Fatalf("replaced waiting release folder still exists")
	}
	// A bad archive leaves the waiting release untouched.
	refC := stageTestRelease(t, cfg, "c", testReleaseTime.Add(2*time.Second))
	_, err := Stage(context.Background(), cfg, strings.NewReader("not an archive"), StageOptions{})
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("bad stage error = %v", err)
	}
	st = mustState(t, cfg)
	if st.Waiting == nil || st.Waiting.ID != refC.ID {
		t.Fatalf("bad archive changed waiting: %+v", st.Waiting)
	}
	if _, err := os.Lstat(NewPaths(cfg.Root).Release(refC.ID)); err != nil {
		t.Fatalf("waiting release lost after bad archive: %v", err)
	}
	mustApply(t, e)
	assertConsistent(t, cfg, fake)
}

func TestBrokenServerAndBrokenPrevious(t *testing.T) {
	t.Run("broken server restores old release", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
		fake.setBroken(refB.ID, true)
		res := e.Apply(context.Background(), ApplyOptions{})
		if res.Result != ResultFailedRolledBack || res.ExitCode() != 5 {
			t.Fatalf("broken apply = %+v exit %d", res, res.ExitCode())
		}
		if res.Current == nil || res.Current.ID != refA.ID || res.Waiting != nil {
			t.Fatalf("broken apply fields = %+v", res)
		}
		st := assertConsistent(t, cfg, fake)
		if st.Current.ID != refA.ID || st.Previous != nil || st.Waiting != nil || st.WaitingAttempts != 0 {
			t.Fatalf("state after broken apply = %+v", st)
		}
		if st.LastResult == nil || st.LastResult.Result != ResultFailedRolledBack || st.LastResult.Release == nil || st.LastResult.Release.ID != refB.ID {
			t.Fatalf("last result = %+v", st.LastResult)
		}
		if _, err := os.Lstat(NewPaths(cfg.Root).Release(refB.ID)); err == nil {
			t.Fatalf("failed release folder still exists")
		}
	})

	t.Run("broken previous restores current", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
		mustApply(t, e)
		fake.setBroken(refA.ID, true)
		res := e.Rollback(context.Background(), RollbackOptions{})
		if res.Result != ResultFailedRolledBack || res.ExitCode() != 5 {
			t.Fatalf("rollback broken target = %+v exit %d", res, res.ExitCode())
		}
		st := assertConsistent(t, cfg, fake)
		if st.Current == nil || st.Current.ID != refB.ID || st.Previous == nil || st.Previous.ID != refA.ID {
			t.Fatalf("state after failed rollback = %+v", st)
		}
		if _, err := os.Lstat(NewPaths(cfg.Root).Release(refA.ID)); err != nil {
			t.Fatalf("protected previous folder removed: %v", err)
		}
	})

	t.Run("broken both is rollback_failed", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
		mustApply(t, e)
		fake.setBroken(refA.ID, true)
		fake.setBroken(refB.ID, true)
		res := e.Rollback(context.Background(), RollbackOptions{})
		if res.Result != ResultRollbackFailed || res.ExitCode() != 6 {
			t.Fatalf("rollback both broken = %+v exit %d", res, res.ExitCode())
		}
		st := mustState(t, cfg)
		if st.Transaction != nil {
			t.Fatalf("transaction remains after rollback_failed: %+v", st.Transaction)
		}
		if st.LastResult == nil || st.LastResult.Result != ResultRollbackFailed {
			t.Fatalf("last result = %+v", st.LastResult)
		}
	})

	t.Run("previous incomplete is refused before changes", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
		mustApply(t, e)
		// Corrupt a file in the previous release.
		if err := os.WriteFile(filepath.Join(NewPaths(cfg.Root).Server(refA.ID), "game"), []byte("tampered"), 0o755); err != nil {
			t.Fatal(err)
		}
		res := e.Rollback(context.Background(), RollbackOptions{})
		if res.Result != ResultRefused || res.Reason != ReasonPreviousIncomplete || res.ExitCode() != 3 {
			t.Fatalf("rollback incomplete = %+v exit %d", res, res.ExitCode())
		}
		st := assertConsistent(t, cfg, fake)
		if st.Current.ID != refB.ID || st.Previous == nil || st.Previous.ID != refA.ID {
			t.Fatalf("state changed on incomplete previous: %+v", st)
		}
	})
}

func TestFirstReleaseFailure(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	fake.setBroken(refA.ID, true)
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultFailedRolledBack || res.ExitCode() != 5 {
		t.Fatalf("broken first release = %+v exit %d", res, res.ExitCode())
	}
	st := mustState(t, cfg)
	if st.Current != nil || st.Previous != nil || st.Waiting != nil || st.Transaction != nil {
		t.Fatalf("state after first release failure = %+v", st)
	}
	if st.LastResult == nil || st.LastResult.Result != ResultFailedRolledBack || st.LastResult.Release == nil || st.LastResult.Release.ID != refA.ID {
		t.Fatalf("last result = %+v", st.LastResult)
	}
	p := NewPaths(cfg.Root)
	if id, err := ReadEnvReleaseID(p); err != nil || id != "" {
		t.Fatalf("release.env not removed: %q %v", id, err)
	}
	if id, err := ReadLiveWeb(p); err != nil || id != "" {
		t.Fatalf("live web not removed: %q %v", id, err)
	}
	info, err := fake.Inspect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Running {
		t.Fatalf("server still running after first release failure")
	}
	if _, err := os.Lstat(p.Release(refA.ID)); err == nil {
		t.Fatalf("failed first release folder still exists")
	}
}

func TestWebFalseNeverTouchesLink(t *testing.T) {
	cfg, fake, e := newTestEnv(t, false)
	p := NewPaths(cfg.Root)
	if err := p.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../releases/20200101T000000Z-aaaaaaaaaaaa/web", p.LiveWeb()); err != nil {
		t.Fatal(err)
	}
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	target, err := os.Readlink(p.LiveWeb())
	if err != nil || target != "../releases/20200101T000000Z-aaaaaaaaaaaa/web" {
		t.Fatalf("web=false changed link: %q %v", target, err)
	}
	if id, err := ReadEnvReleaseID(p); err != nil || id != refA.ID {
		t.Fatalf("env = %q %v", id, err)
	}
	if _, _, policy := fake.runningRelease(); policy != "unless-stopped" {
		t.Fatalf("policy = %q", policy)
	}
	// Rollback with web=false also leaves the link alone.
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	mustApply(t, e)
	res := e.Rollback(context.Background(), RollbackOptions{})
	if res.Result != ResultRolledBack {
		t.Fatalf("rollback = %+v", res)
	}
	target, err = os.Readlink(p.LiveWeb())
	if err != nil || target != "../releases/20200101T000000Z-aaaaaaaaaaaa/web" {
		t.Fatalf("web=false rollback changed link: %q %v", target, err)
	}
	if id, _ := ReadEnvReleaseID(p); id != refA.ID {
		t.Fatalf("env after rollback = %q", id)
	}
}

func TestTickAdminStoppedHeldAndBrokenCurrent(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)

	// An admin-stopped server is brought back by Tick.
	fake.setRunning(false)
	res := e.Tick(context.Background())
	if res.Result != ResultIdle || res.ExitCode() != 0 {
		t.Fatalf("tick admin stopped = %+v exit %d", res, res.ExitCode())
	}
	if id, running, _ := fake.runningRelease(); !running || id != refA.ID {
		t.Fatalf("tick did not start current: id=%s running=%v", id, running)
	}
	assertConsistent(t, cfg, fake)

	// Held tick does not start a stopped server.
	fake.setRunning(false)
	res = e.SetHold(context.Background(), true)
	if res.Result != ResultIdle || res.Changed == nil || !*res.Changed {
		t.Fatalf("set hold = %+v", res)
	}
	res = e.Tick(context.Background())
	if res.Result != ResultIdle {
		t.Fatalf("held tick = %+v", res)
	}
	if _, running, _ := fake.runningRelease(); running {
		t.Fatalf("held tick started current release")
	}
	if res = e.SetHold(context.Background(), false); res.Result != ResultIdle {
		t.Fatalf("clear hold = %+v", res)
	}

	// Stopped broken current: Tick returns error once, then does not loop hot.
	fake.setRunning(false)
	fake.setBroken(refA.ID, true)
	before := fake.upCount()
	res = e.Tick(context.Background())
	if res.Result != ResultError || res.ExitCode() != 1 {
		t.Fatalf("broken tick = %+v exit %d", res, res.ExitCode())
	}
	if fake.upCount() != before+1 {
		t.Fatalf("tick did not try to start current once")
	}
	if err := fake.Healthy(context.Background(), refA.ID); err == nil {
		t.Fatalf("fake should be broken")
	}
	res = e.Tick(context.Background())
	if res.Result != ResultIdle {
		t.Fatalf("second broken tick = %+v", res)
	}
	if fake.upCount() != before+1 {
		t.Fatalf("second tick started current again")
	}
}

func TestTickStartsCurrentThenAppliesWaiting(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	fake.setRunning(false)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	res := e.Tick(context.Background())
	if res.Result != ResultApplied || res.Current == nil || res.Current.ID != refB.ID {
		t.Fatalf("tick with waiting = %+v exit %d", res, res.ExitCode())
	}
	calls := fake.setUpCalls()
	if len(calls) < 2 || calls[len(calls)-2] != refA.ID || calls[len(calls)-1] != refB.ID {
		t.Fatalf("tick up order = %v", calls)
	}
	assertConsistent(t, cfg, fake)
}

func TestLockBusyAndStatusNoLock(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))

	lock, err := TryLock(cfg.LockFile)
	if err != nil {
		t.Fatalf("TryLock: %v", err)
	}
	e.LockTimeout = 30 * time.Millisecond
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultBusy || res.ExitCode() != 8 {
		t.Fatalf("busy apply = %+v exit %d", res, res.ExitCode())
	}
	res = e.Discard(context.Background())
	if res.Result != ResultBusy || res.ExitCode() != 8 {
		t.Fatalf("busy discard = %+v exit %d", res, res.ExitCode())
	}
	// Status takes no lock and works while another command holds it.
	noDocker := e.Status(context.Background())
	if noDocker.Game == nil || noDocker.Game.Running != nil || noDocker.Game.RunningError != "" {
		t.Fatalf("status without Docker = %+v", noDocker.Game)
	}
	stRes := e.StatusWithDocker(context.Background())
	if stRes.Result != ResultStatus || stRes.ExitCode() != 0 {
		t.Fatalf("status while locked = %+v exit %d", stRes, stRes.ExitCode())
	}
	if stRes.Current == nil || stRes.Current.ID != refA.ID || stRes.Waiting == nil {
		t.Fatalf("status state = %+v", stRes)
	}
	if stRes.Game == nil || stRes.Game.Running == nil || !*stRes.Game.Running {
		t.Fatalf("status game = %+v", stRes.Game)
	}
	if stRes.Game.Status == nil || !stRes.Game.Status.Known || !stRes.Game.Status.Drained {
		t.Fatalf("status game status = %+v", stRes.Game.Status)
	}
	// SetHold uses the same lock and times out.
	holdRes := e.SetHold(context.Background(), true)
	if holdRes.Result != ResultBusy || holdRes.ExitCode() != 8 {
		t.Fatalf("busy hold = %+v exit %d", holdRes, holdRes.ExitCode())
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	fake.setRunning(true)
}

func TestStatusReportsUnreadableParts(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)

	// Corrupt state: status still succeeds and reports the problem.
	p := NewPaths(cfg.Root)
	if err := os.WriteFile(p.State(), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := e.StatusWithDocker(context.Background())
	if res.Result != ResultStatus || res.ExitCode() != 0 {
		t.Fatalf("status corrupt state = %+v exit %d", res, res.ExitCode())
	}
	if res.Message == "" || !strings.Contains(res.Message, "state") {
		t.Fatalf("status message = %q", res.Message)
	}
	if res.Game == nil || res.Game.Status == nil {
		t.Fatalf("status game = %+v", res.Game)
	}

	// Docker unreachable: reported, not failed.
	fake.setFailInspect(errors.New("docker is not reachable"))
	res = e.Status(context.Background())
	if res.Game == nil || res.Game.Running != nil || res.Game.RunningError != "" {
		t.Fatalf("status without Docker touched the runner: %+v", res.Game)
	}
	res = e.StatusWithDocker(context.Background())
	if res.Result != ResultStatus || res.ExitCode() != 0 {
		t.Fatalf("status docker down = %+v exit %d", res, res.ExitCode())
	}
	if res.Game == nil || res.Game.Running != nil || res.Game.RunningError == "" {
		t.Fatalf("status docker down game = %+v", res.Game)
	}

	// A normal status after restoring state includes the running release.
	if err := os.WriteFile(p.State(), mustJSON(t, &State{Schema: StateSchema, Current: refA}), 0o644); err != nil {
		t.Fatal(err)
	}
	fake.setFailInspect(nil)
	res = e.StatusWithDocker(context.Background())
	if res.Result != ResultStatus || res.Game.Running == nil || !*res.Game.Running || res.Game.RunningRelease != refA.ID {
		t.Fatalf("status normal = %+v game=%+v", res, res.Game)
	}
}

func TestLeftoversCleanedAndKeepRespected(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	mustApply(t, e)

	p := NewPaths(cfg.Root)
	// Leftover signal files and incoming upload directory.
	if err := CreateSignalFile(cfg.Game.DrainFile); err != nil {
		t.Fatal(err)
	}
	if err := CreateSignalFile(cfg.Game.StopFile); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(p.Incoming(), "upload-leftover")
	if err := os.Mkdir(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	// Orphans in releases/: valid ids and a non-release name.
	oldOrphan := "20200101T000000Z-aaaaaaaaaaaa"
	newOrphan := "20200101T000001Z-bbbbbbbbbbbb"
	for _, name := range []string{oldOrphan, newOrphan, "not-a-release"} {
		if err := os.Mkdir(p.Release(name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Protected: current B, previous A. Keep=3 leaves one newest orphan.
	cfg.Keep = 3
	res := e.Tick(context.Background())
	if res.Result != ResultIdle {
		t.Fatalf("tick leftovers = %+v", res)
	}
	if _, err := os.Lstat(cfg.Game.DrainFile); err == nil {
		t.Fatalf("drain leftover not removed")
	}
	if _, err := os.Lstat(cfg.Game.StopFile); err == nil {
		t.Fatalf("stop leftover not removed")
	}
	if _, err := os.Lstat(leftover); err == nil {
		t.Fatalf("incoming leftover not removed")
	}
	if _, err := os.Lstat(p.Release(oldOrphan)); err == nil {
		t.Fatalf("oldest orphan not pruned")
	}
	if _, err := os.Lstat(p.Release(newOrphan)); err != nil {
		t.Fatalf("newest orphan within keep was removed: %v", err)
	}
	if _, err := os.Lstat(p.Release("not-a-release")); err != nil {
		t.Fatalf("non-release directory was touched: %v", err)
	}
	st := assertConsistent(t, cfg, fake)
	if st.Current.ID != refB.ID || st.Previous == nil || st.Previous.ID != refA.ID {
		t.Fatalf("state changed: %+v", st)
	}

	// Now with Keep=1, only max(Keep, protected)=2 remain.
	cfg.Keep = 1
	refC := stageTestRelease(t, cfg, "c", testReleaseTime.Add(2*time.Second))
	writeStatusFile(t, cfg, true, true, 0, time.Now())
	mustApply(t, e)
	assertConsistent(t, cfg, fake)
	if _, err := os.Lstat(p.Release(newOrphan)); err == nil {
		t.Fatalf("orphan beyond keep survived")
	}
	if _, err := os.Lstat(p.Release(refA.ID)); err == nil {
		t.Fatalf("old non-protected release beyond keep survived")
	}
	if _, err := os.Lstat(p.Release(refB.ID)); err != nil {
		t.Fatalf("previous release removed: %v", err)
	}
	if _, err := os.Lstat(p.Release(refC.ID)); err != nil {
		t.Fatalf("current release removed: %v", err)
	}
	if _, err := os.Lstat(p.Release("not-a-release")); err != nil {
		t.Fatalf("non-release directory was touched: %v", err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(data, '\n')
}

type killScenario struct {
	name         string
	web          bool
	op           string
	expectedLast *ReleaseRef // nil means only consistency is asserted
}

func setupKillScenario(t *testing.T, web bool, op string) (*Config, *fakeRunner, *Engine, *ReleaseRef) {
	t.Helper()
	cfg, fake, e := newTestEnv(t, web)
	var target *ReleaseRef
	switch op {
	case "first":
		a := stageTestRelease(t, cfg, "a", testReleaseTime)
		target = a
	case "apply":
		stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		b := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
		target = b
	case "rollback":
		stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
		mustApply(t, e)
		a := mustState(t, cfg).Previous
		target = a
	case "restart":
		a := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		target = a
	default:
		t.Fatalf("unknown scenario %q", op)
	}
	writeStatusFile(t, cfg, true, true, 0, time.Now())
	return cfg, fake, e, target
}

func runKillOperation(t *testing.T, e *Engine, op string) Result {
	t.Helper()
	ctx := context.Background()
	switch op {
	case "first", "apply":
		return e.Apply(ctx, ApplyOptions{})
	case "rollback":
		return e.Rollback(ctx, RollbackOptions{})
	case "restart":
		return e.Restart(ctx, RestartOptions{})
	default:
		t.Fatalf("unknown operation %q", op)
		return Result{}
	}
}

func TestKillAfterEveryHookStepRecovers(t *testing.T) {
	for _, op := range []string{"first", "apply", "rollback", "restart"} {
		for _, web := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/web=%t", op, web), func(t *testing.T) {
				// Discover the hook steps this operation performs.
				cfg, fake, e, _ := setupKillScenario(t, web, op)
				var steps []string
				e.hook = func(step string) error {
					steps = append(steps, step)
					return nil
				}
				res := runKillOperation(t, e, op)
				wantSuccess := map[string]string{
					"first": ResultApplied, "apply": ResultApplied,
					"rollback": ResultRolledBack, "restart": ResultRestarted,
				}[op]
				if res.Result != wantSuccess {
					t.Fatalf("discovery operation = %+v, want %s", res, wantSuccess)
				}
				if len(steps) == 0 {
					t.Fatalf("no hook steps recorded")
				}
				assertConsistent(t, cfg, fake)

				// Stop after each distinct hook step and recover with Tick.
				for k := range steps {
					cfg, fake, e, target := setupKillScenario(t, web, op)
					count := 0
					e.hook = func(step string) error {
						count++
						if count > k {
							return errors.New("kill -9")
						}
						return nil
					}
					res := runKillOperation(t, e, op)
					if res.Result == ResultStaged || res.ExitCode() == 0 {
						// The injected stop makes the command fail before
						// returning a normal success result.
						t.Fatalf("step %d (%s): killed operation returned %+v", k, steps[k], res)
					}
					// Note: hooks live on the old Engine. Reset hook on a fresh
					// Engine and run Tick to simulate the timer after reboot.
					fresh := NewEngine(cfg)
					fresh.Runner = fake
					fresh.LockTimeout = e.LockTimeout
					fresh.statusPoll = e.statusPoll
					fresh.drainRefresh = e.drainRefresh
					fresh.Log = func(string, ...any) {}
					tickRes := fresh.Tick(context.Background())
					if tickRes.Result == ResultError || tickRes.Result == ResultBusy ||
						tickRes.Result == ResultRollbackFailed {
						t.Fatalf("step %d (%s): recovery Tick = %+v exit %d", k, steps[k], tickRes, tickRes.ExitCode())
					}
					st := assertConsistent(t, cfg, fake)
					if op == "first" && tickRes.Result == ResultFailedRolledBack {
						if st.Current != nil || st.Waiting != nil {
							t.Fatalf("step %d (%s): failed first release left state %+v",
								k, steps[k], st)
						}
					} else if op != "rollback" && target != nil {
						if st.Current == nil || st.Current.ID != target.ID {
							t.Fatalf("step %d (%s): final current = %+v, want %s",
								k, steps[k], st.Current, target.ID)
						}
					}
				}
			})
		}
	}
}

func TestFirstReleaseFailureWithWeb(t *testing.T) {
	for _, web := range []bool{true, false} {
		t.Run(fmt.Sprintf("web=%t", web), func(t *testing.T) {
			cfg, fake, e := newTestEnv(t, web)
			refA := stageTestRelease(t, cfg, "a", testReleaseTime)
			fake.setBroken(refA.ID, true)
			res := e.Apply(context.Background(), ApplyOptions{})
			if res.Result != ResultFailedRolledBack {
				t.Fatalf("apply = %+v", res)
			}
			p := NewPaths(cfg.Root)
			if id, err := ReadEnvReleaseID(p); err != nil || id != "" {
				t.Fatalf("env = %q %v", id, err)
			}
			if id, err := ReadLiveWeb(p); err != nil || id != "" {
				t.Fatalf("link = %q %v", id, err)
			}
		})
	}
}

func TestSwitchFailuresLeaveConsistentState(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(*fakeRunner)
		results []string
	}{
		{"set restart policy fails", func(f *fakeRunner) { f.setRestartErr = errors.New("update failed") }, []string{ResultFailedRolledBack}},
		{"stop fails", func(f *fakeRunner) { f.stopErr = errors.New("stop failed") }, []string{ResultFailedRolledBack}},
		{"start new release fails", func(f *fakeRunner) { f.upErr = errors.New("up failed") }, []string{ResultRollbackFailed}},
		{"new release unhealthy", func(f *fakeRunner) { f.healthyBlocked = errors.New("unhealthy") }, []string{ResultRollbackFailed}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, fake, e := newTestEnv(t, true)
			stageTestRelease(t, cfg, "a", testReleaseTime)
			mustApply(t, e)
			refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
			fake.mu.Lock()
			tc.setup(fake)
			fake.mu.Unlock()
			res := e.Apply(context.Background(), ApplyOptions{})
			ok := false
			for _, want := range tc.results {
				if res.Result == want {
					ok = true
				}
			}
			if !ok {
				t.Fatalf("Apply = %+v (exit %d), want one of %v", res, res.ExitCode(), tc.results)
			}
			for _, path := range []string{cfg.Game.DrainFile, cfg.Game.StopFile} {
				if path == "" {
					continue
				}
				if _, err := os.Lstat(path); err == nil {
					t.Fatalf("signal file %s left behind", path)
				}
			}
			p := NewPaths(cfg.Root)
			st, err := LoadState(p)
			if err != nil {
				t.Fatal(err)
			}
			if st.Transaction != nil {
				t.Fatalf("transaction remains: %+v", st.Transaction)
			}
			// The failed release folder may stay if the container might run it,
			// but the engine must never report it as current.
			if st.Current != nil && st.Current.ID == refB.ID {
				t.Fatalf("failed release became current")
			}
		})
	}
}

func TestRecheckAbortLeavesCurrentInPlace(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	calls := 0
	e.ReadStatus = func(time.Time) GameStatus {
		calls++
		if calls == 1 {
			return GameStatus{Known: true, Drained: true, Draining: true, ActiveMatches: 0}
		}
		return GameStatus{Known: true, Drained: false, ActiveMatches: 2}
	}
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonGameRunning || res.Changed == nil || *res.Changed {
		t.Fatalf("recheck abort = %+v", res)
	}
	if _, err := os.Lstat(cfg.Game.DrainFile); err != nil {
		t.Fatalf("recheck abort removed pending drain file: %v", err)
	}
	p := NewPaths(cfg.Root)
	st, err := LoadState(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Current == nil || st.Current.ID != refA.ID || st.Waiting == nil || st.Waiting.ID != refB.ID || st.Transaction != nil {
		t.Fatalf("state after recheck abort = %+v", st)
	}
	if got, err := ReadEnvReleaseID(p); err != nil || got != refA.ID {
		t.Fatalf("release.env = %q, %v", got, err)
	}
	if id, err := ReadLiveWeb(p); err != nil || id != refA.ID {
		t.Fatalf("live web = %q, %v", id, err)
	}
	if rel, running, _ := fake.runningRelease(); !running || rel != refA.ID {
		t.Fatalf("running = %s %v", rel, running)
	}
}

func TestFailedReleaseFolderKeptWhenDockerUnconfirmed(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	fake.mu.Lock()
	fake.healthyBlocked = errors.New("unhealthy")
	fake.mu.Unlock()
	e.hook = func(step string) error {
		if step == "state_failure" {
			fake.setFailInspect(errors.New("docker down"))
		}
		return nil
	}
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultRollbackFailed {
		t.Fatalf("Apply = %+v", res)
	}
	if _, err := os.Lstat(NewPaths(cfg.Root).Release(refB.ID)); err != nil {
		t.Fatalf("failed release folder was removed without confirmation: %v", err)
	}
}
