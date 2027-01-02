package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func shutdownScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "systemctl")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeShutdownFlag(t *testing.T, cfg *Config) string {
	t.Helper()
	path := ShutdownFlagPath(cfg)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CreateSignalFile(path); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestShutdownFlagPathAndDefault(t *testing.T) {
	old := ShutdownFlagDir
	t.Cleanup(func() { ShutdownFlagDir = old })
	ShutdownFlagDir = DefaultShutdownFlagDir
	want := "/run/peekaboo-release/my-game.prod-1.shutdown"
	if got := ShutdownFlagPathFor("my-game", "prod-1"); got != want {
		t.Fatalf("ShutdownFlagPathFor = %q, want %q", got, want)
	}
	cfg := &Config{GameID: "my-game", ServerID: "prod-1"}
	if got := ShutdownFlagPath(cfg); got != want {
		t.Fatalf("ShutdownFlagPath = %q, want %q", got, want)
	}
	if got := ShutdownFlagPath(nil); got != "" {
		t.Fatalf("ShutdownFlagPath(nil) = %q", got)
	}
	// Test seam: ShutdownFlagDir redirects the path.
	ShutdownFlagDir = t.TempDir()
	if got := ShutdownFlagPath(cfg); got != filepath.Join(ShutdownFlagDir, "my-game.prod-1.shutdown") {
		t.Fatalf("ShutdownFlagPath temp = %q", got)
	}
}

func TestShutdownFlagBlocksEveryLockedCommandAndNeverUps(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	writeStatusFile(t, cfg, true, true, 0, time.Now())
	writeShutdownFlag(t, cfg)
	fake.resetUpCalls()
	before := mustState(t, cfg)

	commands := []struct {
		name string
		run  func() Result
	}{
		{"tick", func() Result { return e.Tick(context.Background()) }},
		{"apply", func() Result { return e.Apply(context.Background(), ApplyOptions{}) }},
		{"apply-force", func() Result { return e.Apply(context.Background(), ApplyOptions{Force: true, OverrideHold: true}) }},
		{"rollback", func() Result { return e.Rollback(context.Background(), RollbackOptions{IfDrained: true}) }},
		{"restart", func() Result { return e.Restart(context.Background(), RestartOptions{Force: true}) }},
		{"start", func() Result { return e.SetStopped(context.Background(), false) }},
	}
	for _, cmd := range commands {
		res := cmd.run()
		if res.ExitCode() != 0 || res.Result == ResultError {
			t.Fatalf("%s while shutting down = %+v exit %d", cmd.name, res, res.ExitCode())
		}
		if fake.upCount() != 0 {
			t.Fatalf("%s called Up while shutting down: %v", cmd.name, fake.setUpCalls())
		}
		after := mustState(t, cfg)
		lastResult := ""
		lastRelease := ""
		if after.LastResult != nil {
			lastResult = after.LastResult.Result
			if after.LastResult.Release != nil {
				lastRelease = after.LastResult.Release.ID
			}
		}
		beforeLastResult := ""
		beforeLastRelease := ""
		if before.LastResult != nil {
			beforeLastResult = before.LastResult.Result
			if before.LastResult.Release != nil {
				beforeLastRelease = before.LastResult.Release.ID
			}
		}
		if !refEqual(after.Current, before.Current) || !refEqual(after.Waiting, before.Waiting) ||
			after.Transaction != nil || lastResult != beforeLastResult || lastRelease != beforeLastRelease {
			t.Fatalf("%s changed state while shutting down: %+v", cmd.name, after)
		}
		if after.Current == nil || after.Current.ID != refA.ID ||
			after.Waiting == nil || after.Waiting.ID != refB.ID {
			t.Fatalf("%s lost current/waiting: %+v", cmd.name, after)
		}
	}
}

func TestShutdownFlagBlocksTickStartingStoppedCurrent(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	fake.setRunning(false)
	writeShutdownFlag(t, cfg)
	fake.resetUpCalls()
	res := e.Tick(context.Background())
	if res.ExitCode() != 0 || res.Result == ResultError {
		t.Fatalf("tick while shutting down = %+v exit %d", res, res.ExitCode())
	}
	if fake.upCount() != 0 {
		t.Fatalf("tick called Up while shutting down: %v", fake.setUpCalls())
	}
	st := mustState(t, cfg)
	if st.Current == nil || st.Current.ID != refA.ID {
		t.Fatalf("state changed: %+v", st)
	}
}

func TestShutdownFlagLeavesInterruptedRecoveryTransactionsForBoot(t *testing.T) {
	for _, kind := range []string{"restore", "restart"} {
		t.Run(kind, func(t *testing.T) {
			cfg, fake, e := newTestEnv(t, true)
			refA := stageTestRelease(t, cfg, "a", testReleaseTime)
			mustApply(t, e)
			refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
			fake.setRunning(false)
			st := mustState(t, cfg)
			if kind == "restore" {
				st.Waiting = refB
				st.Transaction = &Transaction{
					Kind: "apply", From: refA, To: refB,
					RestartPolicy: fake.defaultPolicy, Attempts: 1,
				}
			} else {
				st.Transaction = &Transaction{
					Kind: "restart", From: refA, To: refA,
					RestartPolicy: fake.defaultPolicy, Attempts: 1,
				}
			}
			writeTestState(t, cfg, st)
			writeShutdownFlag(t, cfg)
			fake.resetUpCalls()
			res := e.Tick(context.Background())
			if res.ExitCode() != 0 || res.Result == ResultError {
				t.Fatalf("tick recovery while shutting down = %+v exit %d", res, res.ExitCode())
			}
			if fake.upCount() != 0 {
				t.Fatalf("recovery called Up while shutting down: %v", fake.setUpCalls())
			}
			after := mustState(t, cfg)
			if after.Transaction == nil || after.Transaction.Kind != st.Transaction.Kind {
				t.Fatalf("recovery dropped transaction while shutting down: %+v", after.Transaction)
			}
			if after.Current == nil || after.Current.ID != refA.ID {
				t.Fatalf("recovery changed current: %+v", after.Current)
			}
			if kind == "restore" && (after.Waiting == nil || after.Waiting.ID != refB.ID || after.WaitingAttempts != 0) {
				t.Fatalf("recovery changed waiting: %+v attempts=%d", after.Waiting, after.WaitingAttempts)
			}
		})
	}
}

func TestPerformSwitchShutdownFlagBeforeUpLeavesTransaction(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	writeStatusFile(t, cfg, true, true, 0, time.Now())
	fake.resetUpCalls()
	e.hook = func(step string) error {
		if step == "stop" {
			writeShutdownFlag(t, cfg)
		}
		return nil
	}
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.ExitCode() != 0 || res.Result == ResultError {
		t.Fatalf("apply while shutdown starts = %+v exit %d", res, res.ExitCode())
	}
	if fake.upCount() != 0 {
		t.Fatalf("apply called Up after shutdown flag was set: %v", fake.setUpCalls())
	}
	st := mustState(t, cfg)
	if st.Current == nil || st.Current.ID != refA.ID ||
		st.Waiting == nil || st.Waiting.ID != refB.ID {
		t.Fatalf("state after blocked switch = %+v", st)
	}
	if st.Transaction == nil || st.Transaction.Kind != "apply" || st.Transaction.To == nil || st.Transaction.To.ID != refB.ID {
		t.Fatalf("transaction not left for recovery: %+v", st.Transaction)
	}
	if st.LastResult == nil || st.LastResult.Result != ResultApplied {
		t.Fatalf("last result changed by blocked switch: %+v", st.LastResult)
	}
}

func TestHealthFailureWhileShutdownFlagSetLeavesTransactionForRecovery(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	writeStatusFile(t, cfg, true, true, 0, time.Now())
	fake.setBroken(refB.ID, true)
	fake.resetUpCalls()
	fake.upCheck = func(id string) {
		if id == refB.ID {
			writeShutdownFlag(t, cfg)
		}
	}
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.ExitCode() != 0 || res.Result == ResultError {
		t.Fatalf("apply health failure while shutting down = %+v exit %d", res, res.ExitCode())
	}
	ups := fake.setUpCalls()
	if len(ups) != 1 || ups[0] != refB.ID {
		t.Fatalf("Up calls = %v, want only new release %s (no rollback Up)", ups, refB.ID)
	}
	st := mustState(t, cfg)
	if st.Current == nil || st.Current.ID != refA.ID {
		t.Fatalf("current changed by shutdown health failure: %+v", st.Current)
	}
	if st.Waiting == nil || st.Waiting.ID != refB.ID || st.WaitingAttempts != 0 {
		t.Fatalf("waiting changed by shutdown health failure: %+v attempts=%d", st.Waiting, st.WaitingAttempts)
	}
	if st.Transaction == nil || st.Transaction.Kind != "apply" ||
		st.Transaction.From == nil || st.Transaction.From.ID != refA.ID ||
		st.Transaction.To == nil || st.Transaction.To.ID != refB.ID {
		t.Fatalf("transaction not left for recovery: %+v", st.Transaction)
	}
	if st.LastResult == nil || st.LastResult.Result != ResultApplied ||
		st.LastResult.Release == nil || st.LastResult.Release.ID != refA.ID {
		t.Fatalf("verdict changed by shutdown health failure: %+v", st.LastResult)
	}
}

func TestBootRemovesFlagWithoutRecovery(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	st := mustState(t, cfg)
	st.Waiting = refB
	st.Transaction = &Transaction{
		Kind: "apply", From: refA, To: refB,
		RestartPolicy: fake.defaultPolicy, Attempts: 1,
	}
	writeTestState(t, cfg, st)
	flag := writeShutdownFlag(t, cfg)
	fake.setRunning(false)
	fake.resetUpCalls()
	stops := fake.stopCalls

	res := e.Boot(context.Background())
	if res.Result != ResultIdle || res.ExitCode() != 0 || res.Changed == nil || !*res.Changed {
		t.Fatalf("boot = %+v exit %d", res, res.ExitCode())
	}
	if _, err := os.Lstat(flag); !os.IsNotExist(err) {
		t.Fatalf("boot left shutdown flag: %v", err)
	}
	if fake.upCount() != 0 || fake.stopCalls != stops {
		t.Fatalf("boot ran recovery: ups=%v stops=%d->%d", fake.setUpCalls(), stops, fake.stopCalls)
	}
	after := mustState(t, cfg)
	if after.Transaction == nil || after.Transaction.To == nil || after.Transaction.To.ID != refB.ID ||
		after.Current == nil || after.Current.ID != refA.ID || after.Waiting == nil || after.Waiting.ID != refB.ID {
		t.Fatalf("boot changed state: %+v", after)
	}

	// Boot without a flag is an idempotent no-op.
	res = e.Boot(context.Background())
	if res.Result != ResultIdle || res.ExitCode() != 0 || res.Changed == nil || *res.Changed {
		t.Fatalf("second boot = %+v exit %d", res, res.ExitCode())
	}
}

func TestShutdownNoOpUnlessStopping(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stops := fake.stopCalls

	for _, tc := range []struct {
		name  string
		state string
		err   error
	}{
		{"running", "running", nil},
		{"degraded", "degraded", nil},
		{"starting", "starting", nil},
		{"empty", "", nil},
		{"error", "", errors.New("systemctl failed")},
	} {
		e.SystemRunning = func(ctx context.Context) (string, error) { return tc.state, tc.err }
		res := e.Shutdown(context.Background())
		if res.Result != ResultIdle || res.ExitCode() != 0 || res.Changed == nil || *res.Changed {
			t.Fatalf("%s shutdown = %+v exit %d", tc.name, res, res.ExitCode())
		}
		if fake.stopCalls != stops {
			t.Fatalf("%s shutdown called Stop", tc.name)
		}
		if _, err := os.Lstat(ShutdownFlagPath(cfg)); !os.IsNotExist(err) {
			t.Fatalf("%s shutdown wrote flag: %v", tc.name, err)
		}
		if _, err := os.Lstat(cfg.StoppedFile); !os.IsNotExist(err) {
			t.Fatalf("%s shutdown wrote the deliberate stop flag: %v", tc.name, err)
		}
	}
}

func TestShutdownWritesFlagBeforeLockAndStopsWithTimeout(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	e.SystemRunning = func(ctx context.Context) (string, error) { return "stopping", nil }
	e.ShutdownWait = time.Nanosecond
	flag := ShutdownFlagPath(cfg)
	sawFlag := false
	fake.stopCheck = func() {
		if _, err := os.Lstat(flag); err == nil {
			sawFlag = true
		}
		if _, err := os.Lstat(cfg.StoppedFile); err == nil {
			t.Errorf("shutdown set the deliberate stop flag")
		}
	}

	res := e.Shutdown(context.Background())
	if res.Result != ResultIdle || res.ExitCode() != 0 || res.Changed == nil || !*res.Changed || res.Stopped {
		t.Fatalf("shutdown = %+v exit %d", res, res.ExitCode())
	}
	if !sawFlag {
		t.Fatalf("shutdown flag was not written before Stop")
	}
	if fake.stopCalls != 1 {
		t.Fatalf("Stop calls = %d, want 1", fake.stopCalls)
	}
	if len(fake.stopTimeouts) != 1 || fake.stopTimeouts[0] != 20*time.Second {
		t.Fatalf("Stop timeouts = %v, want [20s]", fake.stopTimeouts)
	}
	if _, running, _ := fake.runningRelease(); running {
		t.Fatalf("container still running after shutdown")
	}
	info, err := os.Lstat(flag)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("shutdown flag = %v err=%v", info, err)
	}
	if _, err := os.Lstat(cfg.StoppedFile); !os.IsNotExist(err) {
		t.Fatalf("shutdown wrote deliberate stop flag: %v", err)
	}
}

func TestShutdownContinuesWhenReleaseLockIsBusy(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	e.SystemRunning = func(ctx context.Context) (string, error) { return "stopping", nil }
	e.ShutdownWait = time.Nanosecond
	e.ShutdownLockTimeout = 20 * time.Millisecond
	lock, err := TryLock(cfg.LockFile)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	stops := fake.stopCalls
	res := e.Shutdown(context.Background())
	if res.Result != ResultIdle || res.ExitCode() != 0 {
		t.Fatalf("shutdown with busy lock = %+v exit %d", res, res.ExitCode())
	}
	if fake.stopCalls != stops+1 {
		t.Fatalf("shutdown did not stop while lock busy")
	}
	if _, err := os.Lstat(ShutdownFlagPath(cfg)); err != nil {
		t.Fatalf("shutdown flag missing: %v", err)
	}
}

func TestShutdownDefaultSystemctlSeam(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	old := SystemctlPath
	t.Cleanup(func() { SystemctlPath = old })
	// systemctl is-system-running exits non-zero for "stopping"; the state
	// on stdout is what counts.
	SystemctlPath = shutdownScript(t, "printf 'stopping\\n'; exit 1\n")
	e.ShutdownWait = time.Nanosecond
	res := e.Shutdown(context.Background())
	if res.Result != ResultIdle || res.ExitCode() != 0 || fake.stopCalls != 1 {
		t.Fatalf("shutdown with stopping exit 1 = %+v stops=%d", res, fake.stopCalls)
	}

	// A missing binary is treated as not stopping (no-op).
	writeShutdownFlag(t, cfg)
	if err := os.Remove(ShutdownFlagPath(cfg)); err != nil {
		t.Fatal(err)
	}
	stops := fake.stopCalls
	SystemctlPath = filepath.Join(t.TempDir(), "missing-systemctl")
	res = e.Shutdown(context.Background())
	if res.Result != ResultIdle || res.ExitCode() != 0 || fake.stopCalls != stops {
		t.Fatalf("shutdown with missing systemctl = %+v stops=%d", res, fake.stopCalls)
	}
}

func TestShutdownStopErrorLeavesFlagForBoot(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	e.SystemRunning = func(ctx context.Context) (string, error) { return "stopping", nil }
	e.ShutdownWait = time.Nanosecond
	fake.stopErr = errors.New("docker stop failed")
	res := e.Shutdown(context.Background())
	if res.Result != ResultError || res.ExitCode() != 1 {
		t.Fatalf("shutdown stop error = %+v exit %d", res, res.ExitCode())
	}
	if _, err := os.Lstat(ShutdownFlagPath(cfg)); err != nil {
		t.Fatalf("shutdown flag not kept after stop error: %v", err)
	}
	fake.stopErr = nil
	res = e.Boot(context.Background())
	if res.Result != ResultIdle || res.ExitCode() != 0 {
		t.Fatalf("boot after failed shutdown = %+v", res)
	}
	if _, err := os.Lstat(ShutdownFlagPath(cfg)); !os.IsNotExist(err) {
		t.Fatalf("boot did not clear flag after failed shutdown: %v", err)
	}
}
