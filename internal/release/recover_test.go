package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func (f *fakeRunner) resetUpCalls() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upCalls = nil
}

func writeTestState(t *testing.T, cfg *Config, st *State) {
	t.Helper()
	if err := SaveState(NewPaths(cfg.Root), st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
}

func TestRecoverRunningFromRestoresDeploymentPolicyAndAttempts(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	p := NewPaths(cfg.Root)

	// Simulate a kill after switching deployment and disabling restart policy,
	// while the old container is still the one running.
	fake.mu.Lock()
	fake.policy = "no"
	fake.mu.Unlock()
	if err := SwitchLiveWeb(p, refB.ID); err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvReleaseID(p, refB.ID); err != nil {
		t.Fatal(err)
	}
	st := mustState(t, cfg)
	st.Waiting = refB
	st.WaitingAttempts = 0
	st.Transaction = &Transaction{
		Kind: "apply", From: refA, To: refB,
		RestartPolicy: fake.defaultPolicy, Attempts: 1,
	}
	writeTestState(t, cfg, st)

	// A hold stops Tick after recovery but recovery still runs when held.
	if res := e.SetHold(context.Background(), true); res.Result != ResultIdle {
		t.Fatalf("set hold = %+v", res)
	}
	res := e.Tick(context.Background())
	if res.Result != ResultWaiting || res.Reason != ReasonHeld {
		t.Fatalf("held tick after recovery = %+v", res)
	}
	st = assertConsistent(t, cfg, fake)
	if st.Current == nil || st.Current.ID != refA.ID {
		t.Fatalf("current changed during recovery: %+v", st.Current)
	}
	if st.Waiting == nil || st.Waiting.ID != refB.ID || st.WaitingAttempts != 1 {
		t.Fatalf("waiting/attempts after recovery = %+v attempts=%d", st.Waiting, st.WaitingAttempts)
	}
	if _, _, policy := fake.runningRelease(); policy != fake.defaultPolicy {
		t.Fatalf("restart policy after recovery = %q", policy)
	}

	// Clearing the hold lets the next Tick retry and apply B.
	if res := e.SetHold(context.Background(), false); res.Result != ResultIdle {
		t.Fatalf("clear hold = %+v", res)
	}
	res = e.Tick(context.Background())
	if res.Result != ResultApplied || res.Current == nil || res.Current.ID != refB.ID {
		t.Fatalf("tick after clear = %+v", res)
	}
	st = assertConsistent(t, cfg, fake)
	if st.Current.ID != refB.ID || st.Previous == nil || st.Previous.ID != refA.ID ||
		st.Waiting != nil || st.WaitingAttempts != 0 {
		t.Fatalf("state after retry = %+v", st)
	}
}

func TestRecoverThreeInterruptedAttemptsFailsRelease(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	p := NewPaths(cfg.Root)

	st := mustState(t, cfg)
	st.Waiting = refB
	st.WaitingAttempts = 2
	st.Transaction = &Transaction{
		Kind: "apply", From: refA, To: refB,
		RestartPolicy: fake.defaultPolicy, Attempts: 3,
	}
	writeTestState(t, cfg, st)

	res := e.Tick(context.Background())
	if res.Result != ResultFailedRolledBack || res.ExitCode() != 5 {
		t.Fatalf("third interrupted attempt = %+v exit %d", res, res.ExitCode())
	}
	st = assertConsistent(t, cfg, fake)
	if st.Current == nil || st.Current.ID != refA.ID || st.Waiting != nil || st.WaitingAttempts != 0 {
		t.Fatalf("state after failed attempts = %+v", st)
	}
	if st.LastResult == nil || st.LastResult.Result != ResultFailedRolledBack ||
		st.LastResult.Release == nil || st.LastResult.Release.ID != refB.ID {
		t.Fatalf("last result = %+v", st.LastResult)
	}
	if _, err := os.Lstat(p.Release(refB.ID)); err == nil {
		t.Fatalf("failed release folder still exists")
	}
}

func TestRecoverNewerWaitingWins(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	p := NewPaths(cfg.Root)

	st := mustState(t, cfg)
	st.Waiting = refB
	st.Transaction = &Transaction{
		Kind: "apply", From: refA, To: refB,
		RestartPolicy: fake.defaultPolicy, Attempts: 1,
	}
	writeTestState(t, cfg, st)

	// Stage C while the interrupted transaction still names B as its target.
	refC := stageTestRelease(t, cfg, "c", testReleaseTime.Add(2*time.Second))
	st = mustState(t, cfg)
	if st.Waiting == nil || st.Waiting.ID != refC.ID || st.WaitingAttempts != 0 {
		t.Fatalf("staging C did not reset waiting: %+v attempts=%d", st.Waiting, st.WaitingAttempts)
	}
	if st.Transaction == nil || st.Transaction.To == nil || st.Transaction.To.ID != refB.ID {
		t.Fatalf("transaction changed by stage: %+v", st.Transaction)
	}

	res := e.Tick(context.Background())
	if res.Result != ResultApplied || res.Current == nil || res.Current.ID != refC.ID {
		t.Fatalf("tick with newer waiting = %+v exit %d", res, res.ExitCode())
	}
	st = assertConsistent(t, cfg, fake)
	if st.Current.ID != refC.ID || st.Previous == nil || st.Previous.ID != refA.ID || st.Waiting != nil {
		t.Fatalf("state after newer waiting = %+v", st)
	}
	if _, err := os.Lstat(p.Release(refB.ID)); err == nil {
		t.Fatalf("dropped interrupted release B folder still exists")
	}
	if _, err := os.Lstat(p.Release(refC.ID)); err != nil {
		t.Fatalf("newer waiting C folder missing: %v", err)
	}
}

func TestRecoverRunningToHealthyFinishesForward(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	p := NewPaths(cfg.Root)

	st := mustState(t, cfg)
	st.Waiting = refB
	st.Transaction = &Transaction{
		Kind: "apply", From: refA, To: refB,
		RestartPolicy: fake.defaultPolicy, Attempts: 1,
	}
	writeTestState(t, cfg, st)
	// Docker already restarted B after the kill.
	if err := fake.Up(context.Background(), refB.ID); err != nil {
		t.Fatal(err)
	}
	if err := SwitchLiveWeb(p, refB.ID); err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvReleaseID(p, refB.ID); err != nil {
		t.Fatal(err)
	}
	fake.resetUpCalls()

	res := e.Tick(context.Background())
	if res.Result != ResultIdle {
		t.Fatalf("tick after forward recovery = %+v", res)
	}
	st = assertConsistent(t, cfg, fake)
	if st.Current == nil || st.Current.ID != refB.ID || st.Previous == nil || st.Previous.ID != refA.ID {
		t.Fatalf("state after forward recovery = %+v", st)
	}
	if st.Waiting != nil || st.Transaction != nil || st.LastResult == nil || st.LastResult.Result != ResultApplied {
		t.Fatalf("state after forward recovery = %+v last=%+v", st, st.LastResult)
	}
	if fake.upCount() != 0 {
		t.Fatalf("forward recovery restarted the container: %v", fake.setUpCalls())
	}
}

func TestRecoverRunningToUnhealthyRestoresAndRetries(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	p := NewPaths(cfg.Root)

	st := mustState(t, cfg)
	st.Waiting = refB
	st.Transaction = &Transaction{
		Kind: "apply", From: refA, To: refB,
		RestartPolicy: fake.defaultPolicy, Attempts: 1,
	}
	writeTestState(t, cfg, st)
	if err := fake.Up(context.Background(), refB.ID); err != nil {
		t.Fatal(err)
	}
	fake.setBroken(refB.ID, true)
	if err := SwitchLiveWeb(p, refB.ID); err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvReleaseID(p, refB.ID); err != nil {
		t.Fatal(err)
	}
	if res := e.SetHold(context.Background(), true); res.Result != ResultIdle {
		t.Fatalf("set hold = %+v", res)
	}

	res := e.Tick(context.Background())
	if res.Result != ResultWaiting || res.Reason != ReasonHeld {
		t.Fatalf("held tick after unhealthy recovery = %+v", res)
	}
	st = assertConsistent(t, cfg, fake)
	if st.Current == nil || st.Current.ID != refA.ID || st.Waiting == nil || st.Waiting.ID != refB.ID ||
		st.WaitingAttempts != 1 {
		t.Fatalf("state after restoring from unhealthy target = %+v attempts=%d", st, st.WaitingAttempts)
	}

	// The failing release is tried again and now fails as a normal apply.
	if res := e.SetHold(context.Background(), false); res.Result != ResultIdle {
		t.Fatalf("clear hold = %+v", res)
	}
	res = e.Tick(context.Background())
	if res.Result != ResultFailedRolledBack || res.ExitCode() != 5 {
		t.Fatalf("tick retry broken release = %+v exit %d", res, res.ExitCode())
	}
	st = assertConsistent(t, cfg, fake)
	if st.Current.ID != refA.ID || st.Waiting != nil || st.WaitingAttempts != 0 {
		t.Fatalf("state after failed retry = %+v", st)
	}
	if _, err := os.Lstat(p.Release(refB.ID)); err == nil {
		t.Fatalf("failed release folder still exists")
	}
}

func TestRecoverRestart(t *testing.T) {
	t.Run("starts stopped current", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		fake.setRunning(false)
		st := mustState(t, cfg)
		st.Transaction = &Transaction{
			Kind: "restart", From: refA, To: refA,
			RestartPolicy: fake.defaultPolicy, Attempts: 1,
		}
		writeTestState(t, cfg, st)
		fake.resetUpCalls()

		res := e.Tick(context.Background())
		if res.Result != ResultIdle {
			t.Fatalf("tick after restart recovery = %+v", res)
		}
		st = assertConsistent(t, cfg, fake)
		if st.Transaction != nil || st.Current == nil || st.Current.ID != refA.ID ||
			st.LastResult == nil || st.LastResult.Result != ResultRestarted {
			t.Fatalf("state after restart recovery = %+v last=%+v", st, st.LastResult)
		}
		if len(fake.setUpCalls()) != 1 || fake.setUpCalls()[0] != refA.ID {
			t.Fatalf("restart recovery up calls = %v", fake.setUpCalls())
		}
	})

	t.Run("running current restores policy without up", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		fake.mu.Lock()
		fake.policy = "no"
		fake.mu.Unlock()
		st := mustState(t, cfg)
		st.Transaction = &Transaction{
			Kind: "restart", From: refA, To: refA,
			RestartPolicy: fake.defaultPolicy, Attempts: 1,
		}
		writeTestState(t, cfg, st)
		fake.resetUpCalls()

		res := e.Tick(context.Background())
		if res.Result != ResultIdle {
			t.Fatalf("tick = %+v", res)
		}
		st = assertConsistent(t, cfg, fake)
		if st.LastResult == nil || st.LastResult.Result != ResultRestarted {
			t.Fatalf("last result = %+v", st.LastResult)
		}
		if fake.upCount() != 0 {
			t.Fatalf("healthy running current was recreated: %v", fake.setUpCalls())
		}
	})

	t.Run("unhealthy current fails recovery", func(t *testing.T) {
		cfg, fake, e := newTestEnv(t, true)
		refA := stageTestRelease(t, cfg, "a", testReleaseTime)
		mustApply(t, e)
		fake.setBroken(refA.ID, true)
		st := mustState(t, cfg)
		st.Transaction = &Transaction{
			Kind: "restart", From: refA, To: refA,
			RestartPolicy: fake.defaultPolicy, Attempts: 1,
		}
		writeTestState(t, cfg, st)

		res := e.Tick(context.Background())
		if res.Result != ResultRollbackFailed || res.ExitCode() != 6 {
			t.Fatalf("broken restart recovery = %+v exit %d", res, res.ExitCode())
		}
		st = mustState(t, cfg)
		if st.Transaction != nil || st.LastResult == nil || st.LastResult.Result != ResultRollbackFailed {
			t.Fatalf("state after failed restart recovery = %+v last=%+v", st, st.LastResult)
		}
	})
}

func TestRecoverDockerUnreachableLeavesState(t *testing.T) {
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
	fake.setFailInspect(errors.New("docker daemon unreachable"))

	res := e.Tick(context.Background())
	if res.Result != ResultError || res.ExitCode() != 1 {
		t.Fatalf("tick with docker unreachable = %+v exit %d", res, res.ExitCode())
	}
	st = mustState(t, cfg)
	if st.Transaction == nil || st.Transaction.To == nil || st.Transaction.To.ID != refB.ID ||
		st.Waiting == nil || st.Waiting.ID != refB.ID {
		t.Fatalf("state changed when docker unreachable: %+v", st)
	}
}

func TestRecoverFirstReleaseEmptyRestoresEmpty(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	p := NewPaths(cfg.Root)
	if err := fake.Up(context.Background(), refA.ID); err != nil {
		t.Fatal(err)
	}
	fake.setBroken(refA.ID, true)
	if err := SwitchLiveWeb(p, refA.ID); err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvReleaseID(p, refA.ID); err != nil {
		t.Fatal(err)
	}
	st := &State{
		Schema:  StateSchema,
		Waiting: refA,
		Transaction: &Transaction{
			Kind: "apply", To: refA,
			RestartPolicy: fake.defaultPolicy, Attempts: 1,
		},
	}
	writeTestState(t, cfg, st)

	res := e.Tick(context.Background())
	if res.Result != ResultFailedRolledBack || res.ExitCode() != 5 {
		t.Fatalf("recover first release = %+v exit %d", res, res.ExitCode())
	}
	st = assertConsistent(t, cfg, fake)
	if st.Current != nil || st.Previous != nil || st.Waiting != nil || st.Transaction != nil {
		t.Fatalf("state after empty restore = %+v", st)
	}
	if st.LastResult == nil || st.LastResult.Result != ResultFailedRolledBack ||
		st.LastResult.Release == nil || st.LastResult.Release.ID != refA.ID {
		t.Fatalf("last result = %+v", st.LastResult)
	}
	if _, err := os.Lstat(p.Release(refA.ID)); err == nil {
		t.Fatalf("failed first release folder still exists")
	}
}

func TestRecoverNoTransactionFixesLinkAndEnv(t *testing.T) {
	cfg, fake, e := newTestEnv(t, true)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	mustApply(t, e)
	refB := stageTestRelease(t, cfg, "b", testReleaseTime.Add(time.Second))
	res := e.Discard(context.Background())
	if res.Result != ResultDiscarded {
		t.Fatalf("discard = %+v", res)
	}
	p := NewPaths(cfg.Root)
	if err := SwitchLiveWeb(p, refB.ID); err != nil {
		t.Fatal(err)
	}
	if err := WriteEnvReleaseID(p, refB.ID); err != nil {
		t.Fatal(err)
	}
	res = e.Tick(context.Background())
	if res.Result != ResultIdle {
		t.Fatalf("tick after drift = %+v", res)
	}
	st := assertConsistent(t, cfg, fake)
	if st.Current == nil || st.Current.ID != refA.ID {
		t.Fatalf("current = %+v", st.Current)
	}
}

func TestRecoverUnhealthyFirstReleaseFolderDeleted(t *testing.T) {
	cfg, fake, e := newTestEnv(t, false)
	refA := stageTestRelease(t, cfg, "a", testReleaseTime)
	p := NewPaths(cfg.Root)
	st := &State{
		Schema:  StateSchema,
		Waiting: refA,
		Transaction: &Transaction{
			Kind: "apply", To: refA,
			RestartPolicy: fake.defaultPolicy, Attempts: 1,
		},
	}
	writeTestState(t, cfg, st)
	fake.setRunning(false)
	res := e.Tick(context.Background())
	// Nothing was running, so restoring empty records a failed first release.
	if res.Result != ResultFailedRolledBack {
		t.Fatalf("recover empty first release = %+v", res)
	}
	if _, err := os.Lstat(p.Release(refA.ID)); err == nil {
		t.Fatalf("failed release folder still exists")
	}
	if _, err := os.Lstat(p.EnvFile()); err == nil {
		t.Fatalf("release.env exists with no current release")
	}
	if _, err := os.Lstat(filepath.Join(p.Root(), "live", "web")); err == nil {
		t.Fatalf("web link exists with no current release")
	}
}
