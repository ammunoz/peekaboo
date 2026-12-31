package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func assertDrainExists(t *testing.T, cfg *Config) {
	t.Helper()
	if _, err := os.Lstat(cfg.Game.DrainFile); err != nil {
		t.Fatalf("drain file missing: %v", err)
	}
}

func assertDrainGone(t *testing.T, cfg *Config) {
	t.Helper()
	if _, err := os.Lstat(cfg.Game.DrainFile); err == nil {
		t.Fatalf("drain file still exists")
	}
}

func TestApplyActiveKeepsDrainAndLaterTickApplies(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	writeStatusFile(t, cfg, true, false, 1, time.Now())

	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonGameRunning {
		t.Fatalf("active apply = %+v", res)
	}
	assertDrainExists(t, cfg)

	writeStatusFile(t, cfg, true, true, 0, time.Now())
	res = e.Tick(context.Background())
	if res.Result != ResultApplied || res.Current == nil || res.Current.ID != refB.ID {
		t.Fatalf("tick after match = %+v", res)
	}
	assertConsistent(t, cfg, fake)
}

func TestTickAlreadyFreshDrainReadsStatusOnceAndRefreshes(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	if err := RefreshSignalFile(cfg.Game.DrainFile); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * time.Second)
	if err := os.Chtimes(cfg.Game.DrainFile, old, old); err != nil {
		t.Fatal(err)
	}
	calls := 0
	e.ReadStatus = func(time.Time) GameStatus {
		calls++
		return GameStatus{Known: true, Drained: true, Draining: false}
	}
	before := time.Now()
	res := e.Tick(context.Background())
	if res.Result != ResultWaiting || res.Reason != ReasonDrainUnconfirmed {
		t.Fatalf("fresh tick = %+v", res)
	}
	if calls != 1 {
		t.Fatalf("status calls = %d, want 1", calls)
	}
	info, err := os.Lstat(cfg.Game.DrainFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.ModTime().Before(before.Add(-time.Second)) {
		t.Fatalf("drain mtime was not refreshed: %v < %v", info.ModTime(), before)
	}
	assertDrainExists(t, cfg)
	_ = fake
}

func TestStaleDrainFilePolls(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	if err := RefreshSignalFile(cfg.Game.DrainFile); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(cfg.Game.DrainFile, old, old); err != nil {
		t.Fatal(err)
	}
	calls := 0
	e.ReadStatus = func(time.Time) GameStatus {
		calls++
		return GameStatus{Known: true, Drained: true, Draining: false}
	}
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonDrainUnconfirmed {
		t.Fatalf("stale apply = %+v", res)
	}
	if calls < 2 {
		t.Fatalf("status calls = %d, want polling", calls)
	}
	info, err := os.Lstat(cfg.Game.DrainFile)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().After(old) {
		t.Fatalf("drain mtime not refreshed during polling")
	}
	_ = fake
}

func TestUnknownStatusKeepsDrain(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	writeStatusFile(t, cfg, false, false, 0, time.Now().Add(-time.Hour))
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonUnknownState {
		t.Fatalf("unknown apply = %+v", res)
	}
	assertDrainExists(t, cfg)
	_ = fake
}

func TestForceRemovesDrainBeforeUp(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	if err := RefreshSignalFile(cfg.Game.DrainFile); err != nil {
		t.Fatal(err)
	}
	var checkErr error
	fake.upCheck = func(id string) {
		if _, err := os.Lstat(cfg.Game.DrainFile); err == nil {
			checkErr = errors.New("drain file present during Up " + id)
		}
	}
	res := e.Apply(context.Background(), ApplyOptions{Force: true})
	if res.Result != ResultApplied || res.Current == nil || res.Current.ID != refB.ID {
		t.Fatalf("forced apply = %+v", res)
	}
	if checkErr != nil {
		t.Fatal(checkErr)
	}
	assertConsistent(t, cfg, fake)
}

func TestForceRefusesDirectoryAtSignalPathBeforeStop(t *testing.T) {
	for _, name := range []string{"drain", "stop"} {
		t.Run(name, func(t *testing.T) {
			cfg, fake, e := newTestEnv(t, true)
			refA := stageTestRelease(t, cfg, "a", testReleaseTime)
			mustApply(t, e)
			stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
			path := cfg.Game.DrainFile
			if name == "stop" {
				path = cfg.Game.StopFile
			}
			if err := os.MkdirAll(filepath.Join(path, "keep"), 0o755); err != nil {
				t.Fatal(err)
			}
			stops := fake.stopCalls
			res := e.Apply(context.Background(), ApplyOptions{Force: true})
			if res.Result != ResultError {
				t.Fatalf("forced apply = %+v", res)
			}
			if fake.stopCalls != stops {
				t.Fatal("server was stopped although the signal path cannot be cleared")
			}
			st, err := LoadState(NewPaths(cfg.Root))
			if err != nil {
				t.Fatal(err)
			}
			if st.Transaction != nil || st.Current == nil || st.Current.ID != refA.ID || st.Waiting == nil {
				t.Fatalf("state = %+v", st)
			}
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			mustApply(t, e)
			assertConsistent(t, cfg, fake)
		})
	}
}

func TestForceWithMissingRunFolderNeverLeavesGameDown(t *testing.T) {
	for _, stopFile := range []bool{true, false} {
		cfg, fake, e := newTestEnv(t, true)
		if !stopFile {
			cfg.Game.StopFile = ""
		}
		stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
		if err := os.RemoveAll(filepath.Dir(cfg.Game.DrainFile)); err != nil {
			t.Fatal(err)
		}
		res := e.Apply(context.Background(), ApplyOptions{Force: true})
		info, err := fake.Inspect(context.Background())
		if err != nil || !info.Running {
			t.Fatalf("stop file %v: server is down after %+v (inspect %v)", stopFile, res, err)
		}
		st, err := LoadState(NewPaths(cfg.Root))
		if err != nil || st.Transaction != nil {
			t.Fatalf("stop file %v: state = %+v, %v", stopFile, st, err)
		}
		if st.Current == nil || info.ReleaseID != st.Current.ID {
			t.Fatalf("stop file %v: running %s, state = %+v", stopFile, info.ReleaseID, st)
		}
		t.Logf("stop file %v: %s", stopFile, res.Result)
	}
}

func TestNotRunningRemovesDrainBeforeUp(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	fake.setRunning(false)
	if err := RefreshSignalFile(cfg.Game.DrainFile); err != nil {
		t.Fatal(err)
	}
	var checkErr error
	fake.upCheck = func(id string) {
		if _, err := os.Lstat(cfg.Game.DrainFile); err == nil {
			checkErr = errors.New("drain file present during Up " + id)
		}
	}
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultApplied || res.Current == nil || res.Current.ID != refB.ID {
		t.Fatalf("not-running apply = %+v", res)
	}
	if checkErr != nil {
		t.Fatal(checkErr)
	}
	assertConsistent(t, cfg, fake)
}

func TestDiscardRemovesDrain(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	if err := RefreshSignalFile(cfg.Game.DrainFile); err != nil {
		t.Fatal(err)
	}
	res := e.Discard(context.Background())
	if res.Result != ResultDiscarded {
		t.Fatalf("discard = %+v", res)
	}
	assertDrainGone(t, cfg)
	_ = fake
}

func TestHeldTickAndApplyRemoveDrain(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	if res := e.SetHold(context.Background(), true); res.Result != ResultIdle {
		t.Fatalf("set hold = %+v", res)
	}
	if err := RefreshSignalFile(cfg.Game.DrainFile); err != nil {
		t.Fatal(err)
	}
	res := e.Tick(context.Background())
	if res.Result != ResultWaiting || res.Reason != ReasonHeld {
		t.Fatalf("held tick = %+v", res)
	}
	assertDrainGone(t, cfg)

	if err := RefreshSignalFile(cfg.Game.DrainFile); err != nil {
		t.Fatal(err)
	}
	res = e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonHeld {
		t.Fatalf("held apply = %+v", res)
	}
	assertDrainGone(t, cfg)
	_ = fake
}

func TestOverrideHoldGiveUpRemovesDrain(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	if res := e.SetHold(context.Background(), true); res.Result != ResultIdle {
		t.Fatalf("set hold = %+v", res)
	}
	writeStatusFile(t, cfg, true, false, 1, time.Now())
	res := e.Apply(context.Background(), ApplyOptions{OverrideHold: true})
	if res.Result != ResultWaiting || res.Reason != ReasonGameRunning {
		t.Fatalf("override-hold apply = %+v", res)
	}
	assertDrainGone(t, cfg)
	_ = fake
}

func TestTerminalFailureRemovesDrain(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	fake.mu.Lock()
	fake.setRestartErr = errors.New("policy update failed")
	fake.mu.Unlock()
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultFailedRolledBack {
		t.Fatalf("apply = %+v", res)
	}
	assertDrainGone(t, cfg)
	if st := mustState(t, cfg); st.Waiting != nil {
		t.Fatalf("waiting release left: %+v", st.Waiting)
	}
}

func TestTerminalFailureKeepsDrainForNewerWaiting(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	p := NewPaths(cfg.Root)
	st := mustState(t, cfg)
	st.Waiting = &ReleaseRef{ID: "20200101T000000Z-cccccccccccc", Commit: "abcdef1234567", StagedAt: "2020-01-01T00:00:00Z"}
	if err := RefreshSignalFile(cfg.Game.DrainFile); err != nil {
		t.Fatal(err)
	}
	tx := &Transaction{Kind: "apply", From: refA, To: refB, RestartPolicy: fake.defaultPolicy, Attempts: 1}
	res, err := e.recordTerminalFailure(context.Background(), p, st, tx, ResultFailedRolledBack, "failed")
	if err != nil {
		t.Fatal(err)
	}
	if res.Result != ResultFailedRolledBack {
		t.Fatalf("recordTerminalFailure = %+v", res)
	}
	assertDrainExists(t, cfg)
	got := mustState(t, cfg)
	if got.Waiting == nil || got.Waiting.ID != st.Waiting.ID {
		t.Fatalf("newer waiting lost: %+v", got.Waiting)
	}
}

func TestRestartGiveUpKeepsDrainOnlyWhenReleaseWaits(t *testing.T) {
	t.Run("no waiting release", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		calls := 0
		e.ReadStatus = func(time.Time) GameStatus {
			calls++
			if calls == 1 {
				return GameStatus{Known: true, Drained: true}
			}
			return GameStatus{Known: true, Drained: true, Draining: false}
		}
		res := e.Restart(context.Background(), RestartOptions{})
		if res.Result != ResultWaiting || res.Reason != ReasonDrainUnconfirmed {
			t.Fatalf("restart = %+v", res)
		}
		assertDrainGone(t, cfg)
		_ = fake
	})
	t.Run("waiting release", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
		calls := 0
		e.ReadStatus = func(time.Time) GameStatus {
			calls++
			if calls == 1 {
				return GameStatus{Known: true, Drained: true}
			}
			return GameStatus{Known: true, Drained: true, Draining: false}
		}
		res := e.Restart(context.Background(), RestartOptions{})
		if res.Result != ResultWaiting || res.Reason != ReasonDrainUnconfirmed {
			t.Fatalf("restart = %+v", res)
		}
		assertDrainExists(t, cfg)
		_ = fake
	})
}

func TestStageKeepsPendingDrain(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	if err := RefreshSignalFile(cfg.Game.DrainFile); err != nil {
		t.Fatal(err)
	}
	refC := stageTestRelease(t, cfg, "c", testReleaseTime.Add(2*time.Second))
	assertDrainExists(t, cfg)
	st := mustState(t, cfg)
	if st.Waiting == nil || st.Waiting.ID != refC.ID {
		t.Fatalf("waiting = %+v, want %s", st.Waiting, refC.ID)
	}
	_ = fake
}

func TestRecoverKeepsPendingDrainOnCommandError(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	if err := RefreshSignalFile(cfg.Game.DrainFile); err != nil {
		t.Fatal(err)
	}
	fake.setFailInspect(errors.New("docker down"))
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultError {
		t.Fatalf("apply = %+v", res)
	}
	assertDrainExists(t, cfg)
}

func TestCrashBetweenStopAndUpConverges(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	writeStatusFile(t, cfg, true, true, 0, time.Now())
	e.hook = func(step string) error {
		if step == "drain_remove" {
			return errors.New("kill -9")
		}
		return nil
	}
	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultError {
		t.Fatalf("killed apply = %+v", res)
	}
	st := mustState(t, cfg)
	if st.Transaction == nil {
		t.Fatalf("transaction missing after kill: %+v", st)
	}

	fresh := NewEngine(cfg)
	fresh.Runner = fake
	fresh.LockTimeout = e.LockTimeout
	fresh.statusPoll = e.statusPoll
	fresh.drainRefresh = e.drainRefresh
	fresh.Log = func(string, ...any) {}
	tick := fresh.Tick(context.Background())
	if tick.Result != ResultApplied || tick.Current == nil || tick.Current.ID != refB.ID {
		t.Fatalf("recovery tick = %+v", tick)
	}
	assertConsistent(t, cfg, fake)
}

func TestRefreshSignalFileSymlinkAndDirectory(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(target, old, old); err != nil {
		t.Fatal(err)
	}
	targetInfo, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "drain")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := RefreshSignalFile(link); err != nil {
		t.Fatalf("RefreshSignalFile(link) = %v", err)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		t.Fatalf("refreshed link is not a regular file: %v", info.Mode())
	}
	afterTarget, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if !afterTarget.ModTime().Equal(targetInfo.ModTime()) {
		t.Fatalf("refresh changed symlink target mtime")
	}

	missing := filepath.Join(dir, "missing")
	if err := RefreshSignalFile(missing); err != nil {
		t.Fatalf("RefreshSignalFile(missing) = %v", err)
	}
	if info, err := os.Lstat(missing); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o644 {
		t.Fatalf("created signal file = %v, %v", info, err)
	}

	dirPath := filepath.Join(dir, "drain-dir")
	if err := os.Mkdir(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	err = RefreshSignalFile(dirPath)
	if err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("RefreshSignalFile(directory) = %v", err)
	}
	if info, err := os.Lstat(dirPath); err != nil || !info.IsDir() {
		t.Fatalf("directory was changed: %v, %v", info, err)
	}
}
