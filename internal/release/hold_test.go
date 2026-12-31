package release

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetHoldFileFormatAndIdempotence(t *testing.T) {
	cfg, _, e := newTestEnv(t, true)
	fixed := time.Unix(1700000000, 0)
	e.Now = func() time.Time { return fixed }

	res := e.SetHold(context.Background(), true)
	if res.Result != ResultIdle || res.ExitCode() != 0 || res.Changed == nil || !*res.Changed {
		t.Fatalf("set hold = %+v exit %d", res, res.ExitCode())
	}
	holdPath := cfg.HoldFile
	data, err := os.ReadFile(holdPath)
	if err != nil {
		t.Fatalf("read hold: %v", err)
	}
	if !strings.HasSuffix(string(data), "\n") {
		t.Fatalf("hold file is not newline terminated: %q", data)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("hold JSON: %v", err)
	}
	for _, key := range []string{"actor", "reason", "at"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("hold payload missing %q: %s", key, data)
		}
	}
	at, ok := payload["at"].(float64)
	if !ok || int64(at) != fixed.UnixMilli() {
		t.Fatalf("hold at = %v, want %d", payload["at"], fixed.UnixMilli())
	}
	if _, ok := payload["actor"].(string); !ok {
		t.Fatalf("hold actor is not a string")
	}
	if _, ok := payload["reason"].(string); !ok {
		t.Fatalf("hold reason is not a string")
	}
	info, err := os.Stat(holdPath)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("hold mode = %v %v", info, err)
	}

	// Idempotent set and clear.
	res = e.SetHold(context.Background(), true)
	if res.Result != ResultIdle || res.Changed == nil || *res.Changed {
		t.Fatalf("second set hold = %+v", res)
	}
	res = e.SetHold(context.Background(), false)
	if res.Result != ResultIdle || res.Changed == nil || !*res.Changed {
		t.Fatalf("clear hold = %+v", res)
	}
	if _, err := os.Lstat(holdPath); !os.IsNotExist(err) {
		t.Fatalf("hold file still exists: %v", err)
	}
	res = e.SetHold(context.Background(), false)
	if res.Result != ResultIdle || res.Changed == nil || *res.Changed {
		t.Fatalf("second clear hold = %+v", res)
	}
}

func TestHoldBlocksApplyRollbackRestartButNotDiscard(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	mustApply(t, e)

	if res := e.SetHold(context.Background(), true); res.Changed == nil || !*res.Changed {
		t.Fatalf("set hold = %+v", res)
	}
	refC := stageTestRelease(t, cfg, "c", testReleaseTime.Add(2*time.Second))

	res := e.Apply(context.Background(), ApplyOptions{})
	if res.Result != ResultWaiting || res.Reason != ReasonHeld || res.ExitCode() != 4 {
		t.Fatalf("held apply = %+v exit %d", res, res.ExitCode())
	}
	if st := mustState(t, cfg); st.Current.ID != refB.ID || st.Waiting == nil || st.Waiting.ID != refC.ID {
		t.Fatalf("state changed by held apply: %+v", st)
	}
	// Force does not override a hold.
	res = e.Apply(context.Background(), ApplyOptions{Force: true})
	if res.Result != ResultWaiting || res.Reason != ReasonHeld {
		t.Fatalf("held forced apply = %+v", res)
	}
	// OverrideHold applies the waiting release.
	res = e.Apply(context.Background(), ApplyOptions{OverrideHold: true})
	if res.Result != ResultApplied || res.Current == nil || res.Current.ID != refC.ID {
		t.Fatalf("override hold apply = %+v exit %d", res, res.ExitCode())
	}
	assertConsistent(t, cfg, fake)

	res = e.Rollback(context.Background(), RollbackOptions{})
	if res.Result != ResultRefused || res.Reason != ReasonHeld || res.ExitCode() != 3 {
		t.Fatalf("held rollback = %+v exit %d", res, res.ExitCode())
	}
	res = e.Restart(context.Background(), RestartOptions{Force: true})
	if res.Result != ResultRefused || res.Reason != ReasonHeld || res.ExitCode() != 3 {
		t.Fatalf("held restart = %+v exit %d", res, res.ExitCode())
	}
	// Discard is allowed while held.
	refD := stageTestRelease(t, cfg, "d", testReleaseTime.Add(3*time.Second))
	res = e.Discard(context.Background())
	if res.Result != ResultDiscarded || res.Waiting != nil {
		t.Fatalf("held discard = %+v", res)
	}
	if _, err := os.Lstat(NewPaths(cfg.Root).Release(refD.ID)); err == nil {
		t.Fatalf("discarded release folder still exists")
	}
	// OverrideHold lets rollback through.
	res = e.Rollback(context.Background(), RollbackOptions{OverrideHold: true})
	if res.Result != ResultRolledBack || res.Current == nil || res.Current.ID != refB.ID {
		t.Fatalf("override hold rollback = %+v exit %d", res, res.ExitCode())
	}
	st := assertConsistent(t, cfg, fake)
	if st.Current.ID != refB.ID || st.Previous != nil {
		t.Fatalf("state after rollback = %+v", st)
	}
	_ = refA

	// Status reports the hold without taking the lock.
	if res := e.Status(context.Background()); res.Game == nil || !res.Game.Held {
		t.Fatalf("status held = %+v", res.Game)
	}
	if res := e.SetHold(context.Background(), false); res.Changed == nil || !*res.Changed {
		t.Fatalf("clear hold = %+v", res)
	}
	if res := e.Status(context.Background()); res.Game == nil || res.Game.Held {
		t.Fatalf("status after clear = %+v", res.Game)
	}
}

func TestHoldFileExistenceMeansHeldAndErrorsFailClosed(t *testing.T) {
	t.Run("empty hold file is held", func(t *testing.T) {
		cfg, _, e := newTestEnv(t, true)
		stageTestRelease(t, cfg, "a", testReleaseTime)
		if err := os.WriteFile(cfg.HoldFile, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		res := e.Apply(context.Background(), ApplyOptions{})
		if res.Result != ResultWaiting || res.Reason != ReasonHeld {
			t.Fatalf("empty hold file apply = %+v", res)
		}
	})

	t.Run("hold check error is held", func(t *testing.T) {
		cfg, _, e := newTestEnv(t, true)
		stageTestRelease(t, cfg, "a", testReleaseTime)
		notDir := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(notDir, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg.HoldFile = filepath.Join(notDir, "hold")
		res := e.Apply(context.Background(), ApplyOptions{})
		if res.Result != ResultWaiting || res.Reason != ReasonHeld || res.ExitCode() != 4 {
			t.Fatalf("hold error apply = %+v exit %d", res, res.ExitCode())
		}
		// Status reports the error instead of failing.
		sres := e.Status(context.Background())
		if sres.Result != ResultStatus || sres.ExitCode() != 0 {
			t.Fatalf("status with hold error = %+v exit %d", sres, sres.ExitCode())
		}
		if sres.Game == nil || !sres.Game.Held || sres.Game.HeldError == "" {
			t.Fatalf("status game with hold error = %+v", sres.Game)
		}
	})
}

func TestSetHoldUsesReleaseLock(t *testing.T) {
	cfg, _, e := newTestEnv(t, true)
	if err := NewPaths(cfg.Root).EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	lock, err := TryLock(cfg.LockFile)
	if err != nil {
		t.Fatal(err)
	}
	e.LockTimeout = 30 * time.Millisecond
	res := e.SetHold(context.Background(), true)
	if res.Result != ResultBusy || res.ExitCode() != 8 {
		t.Fatalf("locked set hold = %+v exit %d", res, res.ExitCode())
	}
	if _, err := os.Lstat(cfg.HoldFile); err == nil {
		t.Fatalf("hold file written while lock busy")
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	res = e.SetHold(context.Background(), true)
	if res.Result != ResultIdle || res.Changed == nil || !*res.Changed {
		t.Fatalf("set hold after unlock = %+v", res)
	}
	if _, err := os.Lstat(cfg.HoldFile); err != nil {
		t.Fatalf("hold file missing after set: %v", err)
	}
}

func TestSetHoldReportsCorruptState(t *testing.T) {
	cfg, _, e := newTestEnv(t, true)
	p := NewPaths(cfg.Root)
	if err := p.EnsureLayout(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.State(), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := e.SetHold(context.Background(), true)
	if res.Result != ResultIdle || !strings.Contains(res.Message, "state:") {
		t.Fatalf("SetHold = %+v", res)
	}
}
