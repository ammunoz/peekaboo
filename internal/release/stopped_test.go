package release

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func assertStoppedFileExists(t *testing.T, cfg *Config) {
	t.Helper()
	if _, err := os.Lstat(cfg.StoppedFile); err != nil {
		t.Fatalf("stopped file missing: %v", err)
	}
}

func assertStoppedFileGone(t *testing.T, cfg *Config) {
	t.Helper()
	if _, err := os.Lstat(cfg.StoppedFile); err == nil {
		t.Fatalf("stopped file still exists")
	}
}

func TestSetStoppedFileFormatAndIdempotence(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	fixed := time.Unix(1700000000, 0)
	e.Now = func() time.Time { return fixed }
	writeStatusFile(t, cfg, true, true, 0, fixed)

	if cfg.StoppedFile != filepath.Join(cfg.Root, "stopped") {
		t.Fatalf("default stopped file = %q", cfg.StoppedFile)
	}

	res := e.SetStopped(context.Background(), true)
	if res.Result != ResultStopped || res.ExitCode() != 0 || res.Changed == nil || !*res.Changed || !res.Stopped {
		t.Fatalf("stop = %+v exit %d", res, res.ExitCode())
	}
	if id, running, _ := fake.runningRelease(); running || id != refA.ID {
		t.Fatalf("game running after stop: %s %v", id, running)
	}
	data, err := os.ReadFile(cfg.StoppedFile)
	if err != nil {
		t.Fatalf("read stopped: %v", err)
	}
	if !strings.HasSuffix(string(data), "\n") {
		t.Fatalf("stopped file is not newline terminated: %q", data)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("stopped JSON: %v", err)
	}
	for _, key := range []string{"actor", "reason", "at"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("stopped payload missing %q: %s", key, data)
		}
	}
	at, ok := payload["at"].(float64)
	if !ok || int64(at) != fixed.UnixMilli() {
		t.Fatalf("stopped at = %v, want %d", payload["at"], fixed.UnixMilli())
	}
	info, err := os.Stat(cfg.StoppedFile)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("stopped mode = %v %v", info, err)
	}

	// Idempotent set does not rewrite the flag or stop again.
	stops := fake.stopCalls
	res = e.SetStopped(context.Background(), true)
	if res.Result != ResultStopped || res.ExitCode() != 0 || res.Changed == nil || *res.Changed {
		t.Fatalf("second stop = %+v", res)
	}
	if fake.stopCalls != stops {
		t.Fatalf("second stop called Stop again")
	}
	after, err := os.ReadFile(cfg.StoppedFile)
	if err != nil || string(after) != string(data) {
		t.Fatalf("second stop rewrote flag: %v", err)
	}

	// Clear is idempotent and reports whether it changed the flag.
	res = e.SetStopped(context.Background(), false)
	if res.Result != ResultRestarted || res.ExitCode() != 0 || res.Changed == nil || !*res.Changed {
		t.Fatalf("start = %+v exit %d", res, res.ExitCode())
	}
	assertStoppedFileGone(t, cfg)
	if id, running, _ := fake.runningRelease(); !running || id != refA.ID {
		t.Fatalf("game not running after start: %s %v", id, running)
	}
	ups := fake.upCount()
	res = e.SetStopped(context.Background(), false)
	if res.Result != ResultRestarted || res.ExitCode() != 0 || res.Changed == nil || *res.Changed {
		t.Fatalf("second start = %+v", res)
	}
	if fake.upCount() != ups {
		t.Fatalf("second start recreated the running game")
	}
	assertConsistent(t, cfg, fake)
}

func TestSetStoppedDrainsAndStopsThenTickNeverStarts(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))

	// While the game is busy the stop records the flag and waits.
	writeStatusFile(t, cfg, true, false, 2, time.Now())
	res := e.SetStopped(context.Background(), true)
	if res.Result != ResultWaiting || res.Reason != ReasonStopped || res.ExitCode() != 4 || !res.Stopped {
		t.Fatalf("busy stop = %+v exit %d", res, res.ExitCode())
	}
	assertStoppedFileExists(t, cfg)
	assertDrainGone(t, cfg)
	if _, running, _ := fake.runningRelease(); !running {
		t.Fatalf("game stopped while busy")
	}

	// The next tick retries and stops once drained.
	writeStatusFile(t, cfg, true, true, 0, time.Now())
	fake.resetUpCalls()
	res = e.Tick(context.Background())
	if res.Result != ResultStopped || res.ExitCode() != 0 || !res.Stopped {
		t.Fatalf("stopped tick = %+v exit %d", res, res.ExitCode())
	}
	if _, running, _ := fake.runningRelease(); running {
		t.Fatalf("tick did not stop the game")
	}
	if fake.upCount() != 0 {
		t.Fatalf("stopped tick called Up: %v", fake.setUpCalls())
	}
	assertDrainGone(t, cfg)
	if _, err := os.Lstat(cfg.Game.StopFile); err == nil {
		t.Fatalf("stop file remains")
	}

	// A waiting release is not applied and the game is not started by Tick.
	res = e.Tick(context.Background())
	if res.Result != ResultStopped || res.Reason != "" || res.ExitCode() != 0 {
		t.Fatalf("second stopped tick = %+v", res)
	}
	if fake.upCount() != 0 {
		t.Fatalf("stopped tick started a release: %v", fake.setUpCalls())
	}
	st := mustState(t, cfg)
	if st.Current == nil || st.Current.ID != refA.ID || st.Waiting == nil || st.Waiting.ID != refB.ID {
		t.Fatalf("state changed while stopped: %+v", st)
	}

	// An externally restarted container is stopped again, never left running.
	if err := fake.Up(context.Background(), refA.ID); err != nil {
		t.Fatal(err)
	}
	fake.resetUpCalls()
	stops := fake.stopCalls
	res = e.Tick(context.Background())
	if res.Result != ResultStopped || res.ExitCode() != 0 {
		t.Fatalf("tick after external start = %+v", res)
	}
	if _, running, _ := fake.runningRelease(); running {
		t.Fatalf("tick left externally started game running")
	}
	if fake.upCount() != 0 {
		t.Fatalf("tick called Up: %v", fake.setUpCalls())
	}
	// Stopping via Up followed by Tick used the clean stop protocol.
	if fake.stopCalls == stops {
		t.Fatalf("tick did not call Stop")
	}
}

func TestStopProtocolHooksAndSignalCleanup(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	var steps []string
	e.hook = func(step string) error {
		steps = append(steps, step)
		return nil
	}
	res := e.SetStopped(context.Background(), true)
	if res.Result != ResultStopped || res.ExitCode() != 0 {
		t.Fatalf("stop = %+v", res)
	}
	want := []string{"stopped_set", "drain_create", "stop_file_create", "stop", "stop_file_remove", "drain_remove"}
	if strings.Join(steps, ",") != strings.Join(want, ",") {
		t.Fatalf("stop hooks = %v, want %v", steps, want)
	}
	if _, running, _ := fake.runningRelease(); running {
		t.Fatalf("game still running")
	}
	assertDrainGone(t, cfg)
	if _, err := os.Lstat(cfg.Game.StopFile); err == nil {
		t.Fatalf("stop file remains")
	}
	steps = nil
	res = e.SetStopped(context.Background(), false)
	if res.Result != ResultRestarted {
		t.Fatalf("start = %+v", res)
	}
	if strings.Join(steps, ",") != "stopped_clear,start_up" {
		t.Fatalf("start hooks = %v", steps)
	}
}

func TestStoppedBlocksApplyRollbackRestartButNotDiscard(t *testing.T) {
	cfg, _, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	mustApply(t, e)
	if res := e.SetStopped(context.Background(), true); res.Result != ResultStopped {
		t.Fatalf("stop = %+v", res)
	}
	refC := stageTestRelease(t, cfg, "c", testReleaseTime.Add(2*time.Second))

	for _, opts := range []ApplyOptions{{}, {Force: true}, {Force: true, OverrideHold: true}} {
		res := e.Apply(context.Background(), opts)
		if res.Result != ResultWaiting || res.Reason != ReasonStopped || res.ExitCode() != 4 || !res.Stopped {
			t.Fatalf("stopped apply %+v = %+v exit %d", opts, res, res.ExitCode())
		}
		if res.Current == nil || res.Current.ID != refB.ID || res.Waiting == nil || res.Waiting.ID != refC.ID {
			t.Fatalf("apply stopped result lost state: %+v", res)
		}
	}
	st := mustState(t, cfg)
	if st.Current.ID != refB.ID || st.Waiting == nil || st.Waiting.ID != refC.ID {
		t.Fatalf("state changed by stopped apply: %+v", st)
	}

	for _, opts := range []RollbackOptions{{}, {IfDrained: true}, {OverrideHold: true}} {
		res := e.Rollback(context.Background(), opts)
		if res.Result != ResultRefused || res.Reason != ReasonStopped || res.ExitCode() != 3 || !res.Stopped {
			t.Fatalf("stopped rollback %+v = %+v exit %d", opts, res, res.ExitCode())
		}
	}
	for _, opts := range []RestartOptions{{}, {Force: true}} {
		res := e.Restart(context.Background(), opts)
		if res.Result != ResultRefused || res.Reason != ReasonStopped || res.ExitCode() != 3 || !res.Stopped {
			t.Fatalf("stopped restart %+v = %+v exit %d", opts, res, res.ExitCode())
		}
	}

	// Hold does not change the reason while stopped.
	if res := e.SetHold(context.Background(), true); res.Changed == nil || !*res.Changed {
		t.Fatalf("set hold = %+v", res)
	}
	if res := e.Apply(context.Background(), ApplyOptions{OverrideHold: true}); res.Reason != ReasonStopped {
		t.Fatalf("stopped held apply = %+v", res)
	}

	// Discard and stage still work while stopped.
	refD := stageTestRelease(t, cfg, "d", testReleaseTime.Add(3*time.Second))
	res := e.Discard(context.Background())
	if res.Result != ResultDiscarded || res.Waiting != nil {
		t.Fatalf("stopped discard = %+v", res)
	}
	if _, err := os.Lstat(NewPaths(cfg.Root).Release(refD.ID)); err == nil {
		t.Fatalf("discarded release folder still exists")
	}
	st = mustState(t, cfg)
	if st.Waiting != nil || st.Current.ID != refB.ID {
		t.Fatalf("state after stopped discard: %+v", st)
	}
}

func TestStageWhileStoppedThenStartApplies(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	if res := e.SetStopped(context.Background(), true); res.Result != ResultStopped {
		t.Fatalf("stop = %+v", res)
	}
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	res := e.SetStopped(context.Background(), false)
	if res.Result != ResultApplied || res.ExitCode() != 0 ||
		res.Current == nil || res.Current.ID != refB.ID ||
		res.Previous == nil || res.Previous.ID != refA.ID {
		t.Fatalf("start with waiting = %+v exit %d", res, res.ExitCode())
	}
	assertStoppedFileGone(t, cfg)
	if id, running, _ := fake.runningRelease(); !running || id != refB.ID {
		t.Fatalf("after start running %s %v", id, running)
	}
	assertConsistent(t, cfg, fake)
}

func TestStartNoWaitingAndNoCurrent(t *testing.T) {
	t.Run("brings current up", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		if res := e.SetStopped(context.Background(), true); res.Result != ResultStopped {
			t.Fatalf("stop = %+v", res)
		}
		fake.resetUpCalls()
		res := e.SetStopped(context.Background(), false)
		if res.Result != ResultRestarted || res.ExitCode() != 0 || !*res.Changed ||
			res.Current == nil || res.Current.ID != refA.ID {
			t.Fatalf("start = %+v exit %d", res, res.ExitCode())
		}
		if calls := fake.setUpCalls(); len(calls) != 1 || calls[0] != refA.ID {
			t.Fatalf("start up calls = %v", calls)
		}
		assertConsistent(t, cfg, fake)
	})
	t.Run("idle no current", func(t *testing.T) {
		cfg, _, e := newTestEnv(t, true)
		res := e.SetStopped(context.Background(), true)
		if res.Result != ResultStopped || res.ExitCode() != 0 {
			t.Fatalf("stop no current = %+v", res)
		}
		res = e.SetStopped(context.Background(), false)
		if res.Result != ResultIdle || res.ExitCode() != 0 || res.Changed == nil || !*res.Changed {
			t.Fatalf("start no current = %+v", res)
		}
		assertStoppedFileGone(t, cfg)
	})
}

func TestHoldAndStopAreIndependent(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	if res := e.SetStopped(context.Background(), true); res.Result != ResultStopped {
		t.Fatalf("stop = %+v", res)
	}
	if res := e.SetHold(context.Background(), true); res.Changed == nil || !*res.Changed {
		t.Fatalf("hold set = %+v", res)
	}
	if res := e.SetStopped(context.Background(), false); res.Result != ResultRestarted {
		t.Fatalf("start with hold = %+v", res)
	}
	assertStoppedFileGone(t, cfg)
	if _, err := os.Lstat(cfg.HoldFile); err != nil {
		t.Fatalf("start cleared hold: %v", err)
	}
	if _, running, _ := fake.runningRelease(); !running {
		t.Fatalf("start did not bring game up while held")
	}
	// Clearing a hold does not clear a stop.
	fake.setRunning(false)
	if res := e.SetHold(context.Background(), false); res.Changed == nil || !*res.Changed {
		t.Fatalf("hold clear = %+v", res)
	}
	if res := e.SetStopped(context.Background(), true); res.Result != ResultStopped {
		t.Fatalf("stop = %+v", res)
	}
	tick := e.Tick(context.Background())
	if tick.Result != ResultStopped {
		t.Fatalf("stopped tick after hold clear = %+v", tick)
	}
}

func TestStoppedPersistenceStatusAndFailClosed(t *testing.T) {
	cfg, _, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	if res := e.SetStopped(context.Background(), true); res.Result != ResultStopped {
		t.Fatalf("stop = %+v", res)
	}

	// A fresh Engine with the same config sees the flag and does not start.
	fake2 := newFakeRunner(cfg.Game.StopFile)
	e2 := NewEngine(cfg)
	e2.Runner = fake2
	e2.LockTimeout = 100 * time.Millisecond
	e2.statusPoll = time.Millisecond
	e2.drainRefresh = 5 * time.Millisecond
	e2.Log = func(string, ...any) {}
	res := e2.Tick(context.Background())
	if res.Result != ResultStopped || res.ExitCode() != 0 {
		t.Fatalf("tick on fresh engine = %+v", res)
	}
	if fake2.upCount() != 0 {
		t.Fatalf("fresh engine started the game: %v", fake2.setUpCalls())
	}

	sres := e2.Status(context.Background())
	if sres.Result != ResultStatus || sres.ExitCode() != 0 || !sres.Stopped {
		t.Fatalf("status stopped = %+v exit %d", sres, sres.ExitCode())
	}
	if sres.Game == nil || !sres.Game.Stopped || sres.Game.StoppedError != "" {
		t.Fatalf("status game stopped = %+v", sres.Game)
	}

	// A stopped flag check error fails closed in status and apply.
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	badCfg := *cfg
	badCfg.StoppedFile = filepath.Join(notDir, "stopped")
	e3 := NewEngine(&badCfg)
	e3.Runner = fake2
	e3.ReadStatus = e2.ReadStatus
	sres = e3.Status(context.Background())
	if sres.Result != ResultStatus || sres.ExitCode() != 0 || !sres.Stopped {
		t.Fatalf("status with stopped error = %+v exit %d", sres, sres.ExitCode())
	}
	if sres.Game == nil || !sres.Game.Stopped || sres.Game.StoppedError == "" {
		t.Fatalf("status game with stopped error = %+v", sres.Game)
	}
	if !strings.Contains(sres.Message, "stopped:") {
		t.Fatalf("status message = %q", sres.Message)
	}
	res = e3.Apply(context.Background(), ApplyOptions{Force: true})
	if res.Result != ResultWaiting || res.Reason != ReasonStopped || res.ExitCode() != 4 {
		t.Fatalf("apply with stopped error = %+v exit %d", res, res.ExitCode())
	}
}

func TestSetStoppedInspectAndStopErrorsKeepFlag(t *testing.T) {
	t.Run("inspect error", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		fake.setFailInspect(errors.New("docker daemon unreachable"))
		res := e.SetStopped(context.Background(), true)
		if res.Result != ResultError || res.ExitCode() != 1 || !res.Stopped {
			t.Fatalf("stop inspect error = %+v exit %d", res, res.ExitCode())
		}
		if !strings.Contains(res.Message, "stop is recorded") {
			t.Fatalf("message = %q", res.Message)
		}
		assertStoppedFileExists(t, cfg)
		if _, running, _ := fake.runningRelease(); !running {
			t.Fatalf("game stopped despite inspect error")
		}
		fake.setFailInspect(nil)
		res = e.Tick(context.Background())
		if res.Result != ResultStopped || res.ExitCode() != 0 {
			t.Fatalf("tick after inspect error = %+v", res)
		}
		if _, running, _ := fake.runningRelease(); running {
			t.Fatalf("tick did not retry pending stop")
		}
	})

	t.Run("stop error", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		fake.mu.Lock()
		fake.stopErr = errors.New("docker stop failed")
		fake.exitOnStop = false
		fake.mu.Unlock()
		res := e.SetStopped(context.Background(), true)
		if res.Result != ResultError || res.ExitCode() != 1 || !res.Stopped {
			t.Fatalf("stop error = %+v exit %d", res, res.ExitCode())
		}
		if !strings.Contains(res.Message, "stop is recorded") || !strings.Contains(res.Message, "docker stop failed") {
			t.Fatalf("message = %q", res.Message)
		}
		assertStoppedFileExists(t, cfg)
		assertDrainGone(t, cfg)
		if _, err := os.Lstat(cfg.Game.StopFile); err == nil {
			t.Fatalf("stop file remains after stop error")
		}
		if _, running, _ := fake.runningRelease(); !running {
			t.Fatalf("game reported stopped despite Stop error")
		}
		fake.mu.Lock()
		fake.stopErr = nil
		fake.mu.Unlock()
		res = e.Tick(context.Background())
		if res.Result != ResultStopped || res.ExitCode() != 0 {
			t.Fatalf("tick retry after stop error = %+v", res)
		}
		if _, running, _ := fake.runningRelease(); running {
			t.Fatalf("tick did not stop after error cleared")
		}
	})
}

func TestSetStoppedUsesReleaseLockAndReportsCorruptState(t *testing.T) {
	t.Run("lock busy", func(t *testing.T) {
		cfg, _, e := newTestEnv(t, true)
		if err := NewPaths(cfg.Root).EnsureLayout(); err != nil {
			t.Fatal(err)
		}
		lock, err := TryLock(cfg.LockFile)
		if err != nil {
			t.Fatal(err)
		}
		e.LockTimeout = 30 * time.Millisecond
		res := e.SetStopped(context.Background(), true)
		if res.Result != ResultBusy || res.ExitCode() != 8 {
			t.Fatalf("locked stop = %+v exit %d", res, res.ExitCode())
		}
		if _, err := os.Lstat(cfg.StoppedFile); err == nil {
			t.Fatalf("stopped file written while lock busy")
		}
		if err := lock.Release(); err != nil {
			t.Fatal(err)
		}
		res = e.SetStopped(context.Background(), true)
		if res.Result != ResultStopped || res.Changed == nil || !*res.Changed {
			t.Fatalf("stop after unlock = %+v", res)
		}
		assertStoppedFileExists(t, cfg)
	})
	t.Run("corrupt state", func(t *testing.T) {
		cfg, _, e := newTestEnv(t, true)
		p := NewPaths(cfg.Root)
		if err := p.EnsureLayout(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p.State(), []byte("{broken"), 0o644); err != nil {
			t.Fatal(err)
		}
		res := e.SetStopped(context.Background(), true)
		if res.Result != ResultStopped || !strings.Contains(res.Message, "state:") {
			t.Fatalf("SetStopped = %+v", res)
		}
	})
}

func TestRecoveryWhileStoppedResolvesTransactionsWithoutStarting(t *testing.T) {
	t.Run("apply returns to waiting", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
		if res := e.SetStopped(context.Background(), true); res.Result != ResultStopped {
			t.Fatalf("stop = %+v", res)
		}
		st := mustState(t, cfg)
		st.Waiting = refB
		st.Transaction = &Transaction{
			Kind: "apply", From: refA, To: refB,
			RestartPolicy: fake.defaultPolicy, Attempts: 1,
		}
		writeTestState(t, cfg, st)
		// Simulate a container that came back after the crash.
		if err := fake.Up(context.Background(), refB.ID); err != nil {
			t.Fatal(err)
		}
		fake.resetUpCalls()

		res := e.Tick(context.Background())
		if res.Result != ResultStopped || res.ExitCode() != 0 || !res.Stopped {
			t.Fatalf("tick recovery stopped = %+v exit %d", res, res.ExitCode())
		}
		st = mustState(t, cfg)
		if st.Transaction != nil || st.Waiting == nil || st.Waiting.ID != refB.ID || st.WaitingAttempts != 1 {
			t.Fatalf("state after stopped apply recovery = %+v attempts=%d", st, st.WaitingAttempts)
		}
		if st.Current == nil || st.Current.ID != refA.ID {
			t.Fatalf("current changed during stopped recovery: %+v", st.Current)
		}
		if fake.upCount() != 0 {
			t.Fatalf("stopped recovery called Up: %v", fake.setUpCalls())
		}
		if _, running, _ := fake.runningRelease(); running {
			t.Fatalf("stopped recovery left container running")
		}
		p := NewPaths(cfg.Root)
		if id, err := ReadEnvReleaseID(p); err != nil || id != refA.ID {
			t.Fatalf("release.env after stopped recovery = %q %v", id, err)
		}
		if id, err := ReadLiveWeb(p); err != nil || id != refA.ID {
			t.Fatalf("live web after stopped recovery = %q %v", id, err)
		}
		assertDrainGone(t, cfg)
		if _, err := os.Lstat(cfg.Game.StopFile); err == nil {
			t.Fatalf("stop file remains after stopped recovery")
		}
	})

	t.Run("apply at attempt limit fails release", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
		if res := e.SetStopped(context.Background(), true); res.Result != ResultStopped {
			t.Fatalf("stop = %+v", res)
		}
		st := mustState(t, cfg)
		st.Waiting = refB
		st.WaitingAttempts = 2
		st.Transaction = &Transaction{
			Kind: "apply", From: refA, To: refB,
			RestartPolicy: fake.defaultPolicy, Attempts: 3,
		}
		writeTestState(t, cfg, st)
		fake.resetUpCalls()

		res := e.Tick(context.Background())
		if res.Result != ResultFailedRolledBack || res.ExitCode() != 5 {
			t.Fatalf("stopped recovery attempt limit = %+v exit %d", res, res.ExitCode())
		}
		st = mustState(t, cfg)
		if st.Transaction != nil || st.Waiting != nil || st.WaitingAttempts != 0 ||
			st.Current == nil || st.Current.ID != refA.ID {
			t.Fatalf("state after attempt limit = %+v", st)
		}
		if _, err := os.Lstat(NewPaths(cfg.Root).Release(refB.ID)); err == nil {
			t.Fatalf("failed release folder still exists")
		}
		if fake.upCount() != 0 {
			t.Fatalf("stopped recovery called Up: %v", fake.setUpCalls())
		}
	})

	t.Run("rollback drops transaction keeps current", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
		mustApply(t, e)
		if res := e.SetStopped(context.Background(), true); res.Result != ResultStopped {
			t.Fatalf("stop = %+v", res)
		}
		st := mustState(t, cfg)
		st.Transaction = &Transaction{
			Kind: "rollback", From: refB, To: refA,
			RestartPolicy: fake.defaultPolicy, Attempts: 1,
		}
		writeTestState(t, cfg, st)
		fake.resetUpCalls()

		res := e.Tick(context.Background())
		if res.Result != ResultStopped || res.ExitCode() != 0 {
			t.Fatalf("stopped rollback recovery = %+v exit %d", res, res.ExitCode())
		}
		st = mustState(t, cfg)
		if st.Transaction != nil || st.Current == nil || st.Current.ID != refB.ID ||
			st.Previous == nil || st.Previous.ID != refA.ID {
			t.Fatalf("state after stopped rollback recovery = %+v", st)
		}
		if fake.upCount() != 0 {
			t.Fatalf("stopped rollback recovery called Up: %v", fake.setUpCalls())
		}
		if _, running, _ := fake.runningRelease(); running {
			t.Fatalf("container running after stopped rollback recovery")
		}
	})

	t.Run("restart transaction dropped", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		if res := e.SetStopped(context.Background(), true); res.Result != ResultStopped {
			t.Fatalf("stop = %+v", res)
		}
		st := mustState(t, cfg)
		st.Transaction = &Transaction{
			Kind: "restart", From: refA, To: refA,
			RestartPolicy: fake.defaultPolicy, Attempts: 1,
		}
		writeTestState(t, cfg, st)
		fake.resetUpCalls()

		res := e.Tick(context.Background())
		if res.Result != ResultStopped || res.ExitCode() != 0 {
			t.Fatalf("stopped restart recovery = %+v", res)
		}
		st = mustState(t, cfg)
		if st.Transaction != nil || st.Current == nil || st.Current.ID != refA.ID {
			t.Fatalf("state after stopped restart recovery = %+v", st)
		}
		if fake.upCount() != 0 {
			t.Fatalf("stopped restart recovery called Up: %v", fake.setUpCalls())
		}
	})
}
