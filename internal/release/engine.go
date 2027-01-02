package release

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultLockTimeout     = 10 * time.Second
	defaultStatusPoll      = time.Second
	defaultDrainRefresh    = 10 * time.Second
	drainFreshWindow       = 60 * time.Second
	maxWaitingAttempts     = 3
	deploymentHookPrefixTo = "deploy_to"
)

var errHookStop = errors.New("release engine stopped by hook")

// ApplyOptions controls Apply.
type ApplyOptions struct {
	Force        bool
	OverrideHold bool
}

// RollbackOptions controls Rollback.
type RollbackOptions struct {
	IfDrained    bool
	OverrideHold bool
}

// RestartOptions controls Restart.
type RestartOptions struct {
	Force bool
}

// Engine runs release commands for one configured game server.
type Engine struct {
	Config      *Config
	Runner      Runner
	Now         func() time.Time
	ReadStatus  func(now time.Time) GameStatus
	Log         func(format string, args ...any)
	LockTimeout time.Duration

	// Shutdown test seams; zero values use the production defaults.
	SystemRunning       func(ctx context.Context) (string, error)
	ShutdownWait        time.Duration
	ShutdownStopTimeout time.Duration
	ShutdownLockTimeout time.Duration

	hook         func(step string) error
	statusPoll   time.Duration
	drainRefresh time.Duration
}

// NewEngine creates an Engine with production defaults for cfg.
func NewEngine(cfg *Config) *Engine {
	e := &Engine{
		Config:       cfg,
		Now:          time.Now,
		Log:          func(string, ...any) {},
		LockTimeout:  defaultLockTimeout,
		statusPoll:   defaultStatusPoll,
		drainRefresh: defaultDrainRefresh,
	}
	if cfg != nil {
		e.Runner = NewComposeRunner(cfg)
	}
	e.ReadStatus = func(now time.Time) GameStatus {
		return ReadGameStatus(cfg, now)
	}
	return e
}

func (e *Engine) validate() error {
	if e == nil || e.Config == nil {
		return errors.New("release engine: nil config")
	}
	if e.Config.Root == "" {
		return errors.New("release engine: empty root")
	}
	return nil
}

func (e *Engine) paths() Paths {
	return NewPaths(e.Config.Root)
}

func (e *Engine) lockPath() string {
	if e.Config.LockFile != "" {
		return e.Config.LockFile
	}
	return filepath.Join(e.Config.Root, "lock")
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) statusNow() GameStatus {
	now := e.now()
	if e.ReadStatus != nil {
		return e.ReadStatus(now)
	}
	return ReadGameStatus(e.Config, now)
}

func (e *Engine) logf(format string, args ...any) {
	if e.Log != nil {
		e.Log(format, args...)
	}
}

func (e *Engine) runner() Runner {
	if e.Runner != nil {
		return e.Runner
	}
	return NewComposeRunner(e.Config)
}

func (e *Engine) after(step string) error {
	if e.hook == nil {
		return nil
	}
	if err := e.hook(step); err != nil {
		return fmt.Errorf("%w: %v", errHookStop, err)
	}
	return nil
}

func (e *Engine) acquireLock(ctx context.Context) (*Lock, error) {
	timeout := e.LockTimeout
	if timeout <= 0 {
		timeout = defaultLockTimeout
	}
	lctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return AcquireLock(lctx, e.lockPath())
}

func (e *Engine) prepareLocked(ctx context.Context) (Paths, *Lock, *Result) {
	p := e.paths()
	if err := p.EnsureLayout(); err != nil {
		r := e.errorResult(err)
		return p, nil, &r
	}
	lock, err := e.acquireLock(ctx)
	if err != nil {
		if errors.Is(err, ErrBusy) {
			r := e.viewResult(nil, ResultBusy, "", "release lock is busy", boolPtr(false))
			return p, nil, &r
		}
		r := e.errorResult(err)
		return p, nil, &r
	}
	if err := CleanIncoming(p); err != nil {
		_ = lock.Release()
		r := e.errorResult(err)
		return p, nil, &r
	}
	return p, lock, nil
}

// runLocked takes the release lock, recovers any transaction, then runs fn.
func (e *Engine) runLocked(ctx context.Context, fn func(p Paths, st *State) (Result, error)) Result {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := e.validate(); err != nil {
		return e.errorResult(err)
	}
	p, lock, fail := e.prepareLocked(ctx)
	if fail != nil {
		return *fail
	}
	defer lock.Release()

	st, err := LoadState(p)
	if err != nil {
		return e.errorResult(err)
	}
	if res, stop, err := e.recoverLocked(ctx, p, st); err != nil {
		return e.errorResult(err)
	} else if stop {
		return res
	}
	res, err := fn(p, st)
	if err != nil {
		return e.errorResult(err)
	}
	return res
}

func (e *Engine) setDeployment(p Paths, ref *ReleaseRef, prefix string) error {
	want := ""
	if ref != nil {
		want = ref.ID
	}
	if e.Config.Web {
		cur, err := ReadLiveWeb(p)
		if err != nil {
			cur = "\x00"
		}
		if cur != want {
			if ref != nil {
				if err := SwitchLiveWeb(p, ref.ID); err != nil {
					return err
				}
			} else {
				if err := RemoveLiveWeb(p); err != nil {
					return err
				}
			}
			if err := e.after(prefix + "_web"); err != nil {
				return err
			}
		}
	}
	curEnv, err := ReadEnvReleaseID(p)
	if err != nil {
		curEnv = "\x00"
	}
	if curEnv != want {
		if ref != nil {
			if err := WriteEnvReleaseID(p, ref.ID); err != nil {
				return err
			}
		} else {
			if err := removeEnvFile(p); err != nil {
				return err
			}
		}
		if err := e.after(prefix + "_env"); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) removeSignal(path, hookName string) error {
	if path == "" {
		return nil
	}
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := RemoveSignalFile(path); err != nil {
		return err
	}
	if hookName != "" {
		return e.after(hookName)
	}
	return nil
}

// drainPending reports whether a release is waiting for the game to drain:
// the drain file is configured, a release is waiting and no hold is set.
func (e *Engine) drainPending(st *State) bool {
	return e.Config.Game.DrainFile != "" && st != nil && st.Waiting != nil && !e.isHeld() && !e.isStopped()
}

func (e *Engine) drainFileFresh(path string, now time.Time) bool {
	root, base, err := openSignalRoot(path)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Lstat(base)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	d := now.Sub(info.ModTime())
	if d < 0 {
		d = -d
	}
	return d <= drainFreshWindow
}

type drainMode int

const (
	drainApply drainMode = iota
	drainWait
)

type drainSession struct {
	e            *Engine
	touched      bool
	path         string
	refreshCount int
}

func (d *drainSession) remove() error {
	if d == nil || !d.touched {
		return nil
	}
	d.touched = false
	path := d.path
	if path == "" && d.e != nil && d.e.Config != nil {
		path = d.e.Config.Game.DrainFile
	}
	if path == "" {
		return nil
	}
	return d.e.removeSignal(path, "drain_remove")
}

func (d *drainSession) giveUp(st *State) error {
	if d == nil || d.e == nil {
		return nil
	}
	if d.e.drainPending(st) {
		return nil
	}
	return d.remove()
}

func (e *Engine) beginDrain(ctx context.Context, info RunningInfo, st *State, mode drainMode) (*drainSession, *Result, error) {
	sess := &drainSession{e: e, path: e.Config.Game.DrainFile}
	if !info.Running {
		return sess, nil, nil
	}
	applyMode := mode == drainApply
	wasFresh := false
	if applyMode && e.Config.Game.DrainFile != "" {
		wasFresh = e.drainFileFresh(e.Config.Game.DrainFile, e.now())
		if err := RefreshSignalFile(e.Config.Game.DrainFile); err != nil {
			return nil, nil, err
		}
		sess.touched = true
		if err := e.after("drain_create"); err != nil {
			return sess, nil, err
		}
	}
	status := e.statusNow()
	if !status.Known {
		if applyMode {
			if err := sess.giveUp(st); err != nil {
				return sess, nil, err
			}
		}
		r := Result{Result: ResultWaiting, Reason: ReasonUnknownState, Message: "game status is unknown", Changed: boolPtr(false)}
		return nil, &r, nil
	}
	if !status.Drained {
		if applyMode {
			if err := sess.giveUp(st); err != nil {
				return sess, nil, err
			}
		}
		r := Result{Result: ResultWaiting, Reason: ReasonGameRunning, Message: "game has active matches", Changed: boolPtr(false)}
		return nil, &r, nil
	}
	if e.Config.Game.DrainFile == "" {
		return sess, nil, nil
	}
	if !applyMode {
		if err := CreateSignalFile(e.Config.Game.DrainFile); err != nil {
			return nil, nil, err
		}
		sess.touched = true
		if err := e.after("drain_create"); err != nil {
			return sess, nil, err
		}
	}
	if applyMode && status.Draining {
		return sess, nil, nil
	}
	if applyMode && wasFresh {
		if err := sess.giveUp(st); err != nil {
			return sess, nil, err
		}
		r := Result{Result: ResultWaiting, Reason: ReasonDrainUnconfirmed, Message: "drain was not confirmed in time", Changed: boolPtr(false)}
		return nil, &r, nil
	}
	start := e.now()
	deadline := start.Add(e.Config.Game.DrainTimeout)
	refreshEvery := e.drainRefresh
	if refreshEvery <= 0 {
		refreshEvery = defaultDrainRefresh
	}
	poll := e.statusPoll
	if poll <= 0 {
		poll = defaultStatusPoll
	}
	nextRefresh := start.Add(refreshEvery)
	for {
		if err := ctx.Err(); err != nil {
			if rerr := sess.giveUp(st); rerr != nil {
				return sess, nil, rerr
			}
			r := Result{Result: ResultError, Message: "canceled before switch: " + err.Error(), Changed: boolPtr(false)}
			return nil, &r, nil
		}
		status = e.statusNow()
		if status.Known {
			if !status.Drained {
				if err := sess.giveUp(st); err != nil {
					return sess, nil, err
				}
				r := Result{Result: ResultWaiting, Reason: ReasonGameRunning, Message: "game has active matches", Changed: boolPtr(false)}
				return nil, &r, nil
			}
			if status.Draining {
				return sess, nil, nil
			}
		}
		now := e.now()
		if !now.Before(deadline) {
			if err := sess.giveUp(st); err != nil {
				return sess, nil, err
			}
			r := Result{Result: ResultWaiting, Reason: ReasonDrainUnconfirmed, Message: "drain was not confirmed in time", Changed: boolPtr(false)}
			return nil, &r, nil
		}
		waitUntil := deadline
		if nextRefresh.Before(waitUntil) {
			waitUntil = nextRefresh
		}
		wait := poll
		if rem := waitUntil.Sub(now); rem < wait {
			wait = rem
		}
		if wait <= 0 {
			wait = time.Millisecond
		}
		if err := sleepContext(ctx, wait); err != nil {
			if rerr := sess.giveUp(st); rerr != nil {
				return sess, nil, rerr
			}
			r := Result{Result: ResultError, Message: "canceled before switch: " + err.Error(), Changed: boolPtr(false)}
			return nil, &r, nil
		}
		now2 := e.now()
		if !now2.Before(nextRefresh) && now2.Before(deadline) {
			if err := RefreshSignalFile(e.Config.Game.DrainFile); err != nil {
				if rerr := sess.giveUp(st); rerr != nil {
					return sess, nil, rerr
				}
				return nil, nil, err
			}
			sess.refreshCount++
			if err := e.after(fmt.Sprintf("drain_refresh_%d", sess.refreshCount)); err != nil {
				return sess, nil, err
			}
			nextRefresh = now2.Add(refreshEvery)
		}
	}
}

func fillState(r *Result, st *State) {
	if st == nil {
		return
	}
	r.Current = st.Current
	r.Previous = st.Previous
	r.Waiting = st.Waiting
}

// Apply applies the waiting release.
func (e *Engine) Apply(ctx context.Context, opts ApplyOptions) Result {
	return e.runLocked(ctx, func(p Paths, st *State) (Result, error) {
		return e.applyLocked(ctx, p, st, opts)
	})
}

func (e *Engine) applyLocked(ctx context.Context, p Paths, st *State, opts ApplyOptions) (Result, error) {
	if e.isShuttingDown() {
		return e.shutdownBlocked(st), nil
	}
	if e.isStopped() {
		if err := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); err != nil {
			return Result{}, err
		}
		return e.viewResult(st, ResultWaiting, ReasonStopped, "release is stopped", boolPtr(false)), nil
	}
	if st.Waiting == nil {
		return e.viewResult(st, ResultIdle, "", "nothing waiting", boolPtr(false)), nil
	}
	if e.isHeld() && !opts.OverrideHold {
		if err := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); err != nil {
			return Result{}, err
		}
		return e.viewResult(st, ResultWaiting, ReasonHeld, "release is held", boolPtr(false)), nil
	}
	r := e.runner()
	info, err := r.Inspect(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("inspect service: %w", err)
	}
	var sess *drainSession
	if info.Running && !opts.Force {
		var reject *Result
		sess, reject, err = e.beginDrain(ctx, info, st, drainApply)
		if err != nil {
			return Result{}, err
		}
		if reject != nil {
			fillState(reject, st)
			return *reject, nil
		}
	} else {
		sess = &drainSession{e: e}
	}
	from := st.Current
	to := st.Waiting
	attempt := st.WaitingAttempts + 1
	t := &Transaction{
		Kind:          "apply",
		From:          from,
		To:            to,
		RestartPolicy: info.RestartPolicy,
		Attempts:      attempt,
		Force:         opts.Force,
	}
	return e.performSwitch(ctx, p, st, t, info, sess, info.Running && !opts.Force)
}

func refEqual(a, b *ReleaseRef) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.ID == b.ID && a.Commit == b.Commit && a.Metadata == b.Metadata && a.StagedAt == b.StagedAt
}

func (e *Engine) verifyRelease(p Paths, id string) error {
	if err := VerifyRelease(p, e.Config, id); err != nil {
		return err
	}
	return nil
}

// Rollback switches back to the previous release.
func (e *Engine) Rollback(ctx context.Context, opts RollbackOptions) Result {
	return e.runLocked(ctx, func(p Paths, st *State) (Result, error) {
		return e.rollbackLocked(ctx, p, st, opts)
	})
}

func (e *Engine) rollbackLocked(ctx context.Context, p Paths, st *State, opts RollbackOptions) (Result, error) {
	if e.isShuttingDown() {
		return e.shutdownBlocked(st), nil
	}
	if e.isStopped() {
		return e.viewResult(st, ResultRefused, ReasonStopped, "release is stopped", boolPtr(false)), nil
	}
	if e.isHeld() && !opts.OverrideHold {
		return e.viewResult(st, ResultRefused, ReasonHeld, "release is held", boolPtr(false)), nil
	}
	if st.Waiting != nil {
		return e.viewResult(st, ResultRefused, ReasonReleaseWaiting, "a release is waiting", boolPtr(false)), nil
	}
	if st.Previous == nil {
		if st.LastResult != nil && st.LastResult.Result == ResultRolledBack &&
			st.LastResult.Release != nil && refEqual(st.Current, st.LastResult.Release) {
			return e.viewResult(st, ResultRolledBack, "", "already rolled back", boolPtr(false)), nil
		}
		return e.viewResult(st, ResultRefused, ReasonNoPrevious, "no previous release", boolPtr(false)), nil
	}
	if err := e.verifyRelease(p, st.Previous.ID); err != nil {
		return e.viewResult(st, ResultRefused, ReasonPreviousIncomplete, err.Error(), boolPtr(false)), nil
	}
	r := e.runner()
	info, err := r.Inspect(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("inspect service: %w", err)
	}
	var sess *drainSession
	if opts.IfDrained && info.Running {
		var reject *Result
		sess, reject, err = e.beginDrain(ctx, info, st, drainWait)
		if err != nil {
			return Result{}, err
		}
		if reject != nil {
			fillState(reject, st)
			return *reject, nil
		}
	} else {
		sess = &drainSession{e: e}
	}
	from := st.Current
	to := st.Previous
	t := &Transaction{
		Kind:          "rollback",
		From:          from,
		To:            to,
		RestartPolicy: info.RestartPolicy,
		Attempts:      1,
	}
	return e.performSwitch(ctx, p, st, t, info, sess, opts.IfDrained && info.Running)
}

// Restart restarts the current release.
func (e *Engine) Restart(ctx context.Context, opts RestartOptions) Result {
	return e.runLocked(ctx, func(p Paths, st *State) (Result, error) {
		return e.restartLocked(ctx, p, st, opts)
	})
}

func (e *Engine) restartLocked(ctx context.Context, p Paths, st *State, opts RestartOptions) (Result, error) {
	if e.isShuttingDown() {
		return e.shutdownBlocked(st), nil
	}
	if e.isStopped() {
		return e.viewResult(st, ResultRefused, ReasonStopped, "release is stopped", boolPtr(false)), nil
	}
	if e.isHeld() {
		return e.viewResult(st, ResultRefused, ReasonHeld, "release is held", boolPtr(false)), nil
	}
	if st.Current == nil {
		return e.viewResult(st, ResultIdle, "", "no current release", boolPtr(false)), nil
	}
	r := e.runner()
	info, err := r.Inspect(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("inspect service: %w", err)
	}
	var sess *drainSession
	if info.Running && !opts.Force {
		var reject *Result
		sess, reject, err = e.beginDrain(ctx, info, st, drainWait)
		if err != nil {
			return Result{}, err
		}
		if reject != nil {
			fillState(reject, st)
			return *reject, nil
		}
	} else {
		sess = &drainSession{e: e}
	}
	t := &Transaction{
		Kind:          "restart",
		From:          st.Current,
		To:            st.Current,
		RestartPolicy: info.RestartPolicy,
		Attempts:      1,
		Force:         opts.Force,
	}
	return e.performSwitch(ctx, p, st, t, info, sess, info.Running && !opts.Force)
}

// Discard removes the waiting release.
func (e *Engine) Discard(ctx context.Context) Result {
	return e.runLocked(ctx, func(p Paths, st *State) (Result, error) {
		if st.Waiting == nil {
			return e.viewResult(st, ResultDiscarded, "", "nothing waiting", boolPtr(false)), nil
		}
		removed := st.Waiting
		id := st.Waiting.ID
		st.Waiting = nil
		st.WaitingAttempts = 0
		if err := SaveState(p, st); err != nil {
			return Result{}, err
		}
		if err := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); err != nil {
			return Result{}, err
		}
		if err := e.after("state_discard"); err != nil {
			return Result{}, err
		}
		if _, err := e.removeReleaseIfUnprotected(p, st, id); err != nil {
			if errors.Is(err, errHookStop) {
				return Result{}, err
			}
			e.logf("discard release %s: %v", id, err)
		}
		if err := e.prune(p, st); err != nil {
			return Result{}, err
		}
		res := e.viewResult(st, ResultDiscarded, "", "discarded waiting release", boolPtr(true))
		res.Release = removed
		return res, nil
	})
}

// Tick is what the timer runs: recover, bring the current release up if it is
// not running, then apply a waiting release normally.
func (e *Engine) Tick(ctx context.Context) Result {
	return e.runLocked(ctx, func(p Paths, st *State) (Result, error) {
		return e.tickLocked(ctx, p, st)
	})
}

func (e *Engine) tickLocked(ctx context.Context, p Paths, st *State) (Result, error) {
	if e.isShuttingDown() {
		return e.shutdownBlocked(st), nil
	}
	if e.isStopped() {
		if err := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); err != nil {
			return Result{}, err
		}
		return e.stopWhileStopped(ctx, st, false, true), nil
	}
	if e.isHeld() {
		if err := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); err != nil {
			return Result{}, err
		}
		if st.Waiting != nil {
			return e.viewResult(st, ResultWaiting, ReasonHeld, "release is held", boolPtr(false)), nil
		}
		return e.viewResult(st, ResultIdle, "", "release is held", boolPtr(false)), nil
	}
	r := e.runner()
	info, err := r.Inspect(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("inspect service: %w", err)
	}
	if st.Current != nil && (!info.Running || info.ReleaseID != st.Current.ID) {
		if err := e.setDeployment(p, st.Current, "tick"); err != nil {
			return Result{}, err
		}
		if e.isShuttingDown() {
			return e.shutdownBlocked(st), nil
		}
		if err := r.Up(ctx, st.Current.ID); err != nil {
			if e.isShuttingDown() {
				return e.shutdownBlocked(st), nil
			}
			return Result{}, fmt.Errorf("start current release: %w", err)
		}
		if err := e.after("tick_up"); err != nil {
			return Result{}, err
		}
		if err := r.Healthy(ctx, st.Current.ID); err != nil {
			if e.isShuttingDown() {
				return e.shutdownBlocked(st), nil
			}
			return Result{}, fmt.Errorf("current release is not healthy: %w", err)
		}
	}
	return e.applyLocked(ctx, p, st, ApplyOptions{})
}

func (e *Engine) detach(ctx context.Context) (context.Context, context.CancelFunc) {
	base := context.WithoutCancel(ctx)
	d := e.Config.Compose.HealthTimeout + 2*e.Config.Game.StopTimeout + e.Config.Game.DrainTimeout
	if d <= 0 {
		d = 2 * time.Minute
	}
	return context.WithTimeout(base, d)
}

func (e *Engine) commitSwitchState(st *State, t *Transaction) {
	st.Transaction = nil
	switch t.Kind {
	case "apply":
		st.Current = t.To
		st.Previous = t.From
		if st.Waiting != nil && st.Waiting.ID == t.To.ID {
			st.Waiting = nil
			st.WaitingAttempts = 0
		}
		st.LastResult = e.lastResult(ResultApplied, "", t.To, "")
	case "rollback":
		st.Current = t.To
		st.Previous = nil
		if st.Waiting != nil && st.Waiting.ID == t.To.ID {
			st.Waiting = nil
			st.WaitingAttempts = 0
		}
		st.LastResult = e.lastResult(ResultRolledBack, "", t.To, "")
	case "restart":
		if st.Waiting != nil && st.Waiting.ID == t.To.ID {
			st.Waiting = nil
			st.WaitingAttempts = 0
		}
		st.LastResult = e.lastResult(ResultRestarted, "", t.To, "")
	}
}

func (e *Engine) successResult(kind string) string {
	switch kind {
	case "rollback":
		return ResultRolledBack
	case "restart":
		return ResultRestarted
	default:
		return ResultApplied
	}
}

func (e *Engine) performSwitch(ctx context.Context, p Paths, st *State, t *Transaction, info RunningInfo, sess *drainSession, recheck bool) (Result, error) {
	if e.isShuttingDown() {
		return e.shutdownBlocked(st), nil
	}
	if err := ctx.Err(); err != nil {
		if rerr := sess.giveUp(st); rerr != nil {
			return Result{}, rerr
		}
		return e.viewResult(st, ResultError, "", "canceled before switch: "+err.Error(), boolPtr(false)), nil
	}
	// The drain and stop files must be removable before a server starts, so
	// refuse a path that cannot be cleared while the old server still runs.
	for _, path := range []string{e.Config.Game.DrainFile, e.Config.Game.StopFile} {
		if err := checkSignalPath(path); err != nil {
			if rerr := sess.giveUp(st); rerr != nil {
				return Result{}, errors.Join(err, rerr)
			}
			return Result{}, err
		}
	}
	// Record the transaction before changing anything.
	st.Transaction = t
	if err := SaveState(p, st); err != nil {
		if rerr := sess.giveUp(st); rerr != nil {
			return Result{}, rerr
		}
		return Result{}, err
	}
	if err := e.after("state_transaction"); err != nil {
		return Result{}, err
	}

	dctx, cancel := e.detach(ctx)
	defer cancel()

	if recheck {
		status := e.statusNow()
		if !status.Known || !status.Drained {
			reason := ReasonGameRunning
			msg := "game has active matches"
			if !status.Known {
				reason = ReasonUnknownState
				msg = "game status is unknown"
			}
			st.Transaction = nil
			if err := SaveState(p, st); err != nil {
				return Result{}, err
			}
			if err := e.after("state_abort"); err != nil {
				return Result{}, err
			}
			if err := e.setDeployment(p, t.From, "deploy_abort"); err != nil {
				return Result{}, err
			}
			if err := sess.giveUp(st); err != nil {
				return Result{}, err
			}
			return e.viewResult(st, ResultWaiting, reason, msg, boolPtr(false)), nil
		}
	}

	if err := e.setDeployment(p, t.To, deploymentHookPrefixTo); err != nil {
		if errors.Is(err, errHookStop) {
			return Result{}, err
		}
		return e.switchFailure(dctx, p, st, t, info, false, sess, "switching to new release failed: "+err.Error())
	}

	oldConfirmedStopped := !info.Running
	if info.Running {
		if info.ContainerID == "" {
			return e.switchFailure(dctx, p, st, t, info, false, sess, "running container has no id")
		}
		if err := e.runner().SetRestart(dctx, info.ContainerID, "no"); err != nil {
			return e.switchFailure(dctx, p, st, t, info, false, sess, "disable restart policy: "+err.Error())
		}
		if err := e.after("restart_disable"); err != nil {
			return Result{}, err
		}
		stopErr, herr := e.stopContainer(dctx, info)
		if herr != nil {
			return Result{}, herr
		}
		if stopErr != nil {
			return e.switchFailure(dctx, p, st, t, info, false, sess, stopErr.Error())
		}
		oldConfirmedStopped = true
	}

	// The old server is stopped (or was not running): remove the drain file
	// before any server starts, including with --force.
	if err := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); err != nil {
		return Result{}, err
	}
	sess.touched = false

	if e.isShuttingDown() {
		return e.shutdownBlocked(st), nil
	}
	if err := e.runner().Up(dctx, t.To.ID); err != nil {
		if e.isShuttingDown() {
			return e.shutdownBlocked(st), nil
		}
		return e.switchFailure(dctx, p, st, t, info, oldConfirmedStopped, sess, "start new release failed: "+err.Error())
	}
	if err := e.after("up"); err != nil {
		return Result{}, err
	}
	if err := e.runner().Healthy(dctx, t.To.ID); err != nil {
		return e.switchFailure(dctx, p, st, t, info, oldConfirmedStopped, sess, "new release is not healthy: "+err.Error())
	}

	e.commitSwitchState(st, t)
	if err := SaveState(p, st); err != nil {
		return Result{}, err
	}
	if err := e.after("state_commit"); err != nil {
		return Result{}, err
	}
	if err := e.prune(p, st); err != nil {
		if errors.Is(err, errHookStop) {
			return Result{}, err
		}
		e.logf("prune releases: %v", err)
	}
	return e.viewResult(st, e.successResult(t.Kind), "", "", boolPtr(true)), nil
}

func (e *Engine) switchFailure(dctx context.Context, p Paths, st *State, t *Transaction, info RunningInfo, oldConfirmedStopped bool, sess *drainSession, cause string) (Result, error) {
	if e.isShuttingDown() {
		return e.shutdownBlocked(st), nil
	}
	from := t.From
	if err := e.removeSignal(e.Config.Game.StopFile, "restore_stop_file"); err != nil {
		return Result{}, err
	}

	recordFromHealthy := func(healthy bool, message string) (Result, error) {
		if healthy {
			return e.recordTerminalFailure(dctx, p, st, t, ResultFailedRolledBack, cause)
		}
		return e.recordTerminalFailure(dctx, p, st, t, ResultRollbackFailed, message)
	}
	if oldConfirmedStopped {
		if err := e.setDeployment(p, from, "restore"); err != nil {
			return Result{}, err
		}
		if from == nil {
			if err := e.runner().Stop(dctx, e.Config.Game.StopTimeout); err != nil {
				if rerr := sess.giveUp(st); rerr != nil {
					return Result{}, rerr
				}
				return e.viewResult(st, ResultRollbackFailed, "", fmt.Sprintf("%s; could not stop server: %v", cause, err), boolPtr(false)), nil
			}
			if err := e.after("restore_stop"); err != nil {
				return Result{}, err
			}
			return recordFromHealthy(true, cause)
		}
		if err := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); err != nil {
			return Result{}, err
		}
		if e.isShuttingDown() {
			return e.shutdownBlocked(st), nil
		}
		if err := e.runner().Up(dctx, from.ID); err != nil {
			if e.isShuttingDown() {
				return e.shutdownBlocked(st), nil
			}
			return recordFromHealthy(false, fmt.Sprintf("%s; restoring release failed: %v", cause, err))
		}
		if err := e.after("restore_up"); err != nil {
			return Result{}, err
		}
		if err := e.runner().Healthy(dctx, from.ID); err != nil {
			if e.isShuttingDown() {
				return e.shutdownBlocked(st), nil
			}
			return recordFromHealthy(false, fmt.Sprintf("%s; restored release is not healthy: %v", cause, err))
		}
		return recordFromHealthy(true, cause)
	}

	// The old server may still be running. Inspect before deciding.
	info2, err := e.runner().Inspect(dctx)
	if err != nil {
		if rerr := sess.giveUp(st); rerr != nil {
			return Result{}, rerr
		}
		// Cannot confirm the server stopped; keep the transaction for recovery.
		return e.viewResult(st, ResultRollbackFailed, "", fmt.Sprintf("%s; could not confirm server state: %v", cause, err), boolPtr(false)), nil
	}
	if info2.Running && from != nil && info2.ReleaseID == from.ID {
		if err := e.setDeployment(p, from, "restore"); err != nil {
			return Result{}, err
		}
		if t.RestartPolicy != "" && info2.RestartPolicy != t.RestartPolicy && info2.ContainerID != "" {
			if err := e.runner().SetRestart(dctx, info2.ContainerID, t.RestartPolicy); err != nil {
				if rerr := sess.giveUp(st); rerr != nil {
					return Result{}, rerr
				}
				return e.viewResult(st, ResultRollbackFailed, "", fmt.Sprintf("%s; restore restart policy: %v", cause, err), boolPtr(false)), nil
			}
			if err := e.after("restore_restart"); err != nil {
				return Result{}, err
			}
		}
		if err := e.runner().Healthy(dctx, from.ID); err != nil {
			if e.isShuttingDown() {
				return e.shutdownBlocked(st), nil
			}
			return recordFromHealthy(false, fmt.Sprintf("%s; restored release is not healthy: %v", cause, err))
		}
		return recordFromHealthy(true, cause)
	}

	if from != nil {
		if err := e.setDeployment(p, from, "restore"); err != nil {
			return Result{}, err
		}
		if err := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); err != nil {
			return Result{}, err
		}
		if e.isShuttingDown() {
			return e.shutdownBlocked(st), nil
		}
		if err := e.runner().Up(dctx, from.ID); err != nil {
			if e.isShuttingDown() {
				return e.shutdownBlocked(st), nil
			}
			return recordFromHealthy(false, fmt.Sprintf("%s; restoring release failed: %v", cause, err))
		}
		if err := e.after("restore_up"); err != nil {
			return Result{}, err
		}
		if err := e.runner().Healthy(dctx, from.ID); err != nil {
			if e.isShuttingDown() {
				return e.shutdownBlocked(st), nil
			}
			return recordFromHealthy(false, fmt.Sprintf("%s; restored release is not healthy: %v", cause, err))
		}
		return recordFromHealthy(true, cause)
	}

	if info2.Running {
		if err := e.runner().Stop(dctx, e.Config.Game.StopTimeout); err != nil {
			if rerr := sess.giveUp(st); rerr != nil {
				return Result{}, rerr
			}
			return e.viewResult(st, ResultRollbackFailed, "", fmt.Sprintf("%s; could not stop server: %v", cause, err), boolPtr(false)), nil
		}
		if err := e.after("restore_stop"); err != nil {
			return Result{}, err
		}
	}
	if err := e.setDeployment(p, nil, "restore"); err != nil {
		return Result{}, err
	}
	return recordFromHealthy(true, cause)
}

func (e *Engine) recordTerminalFailure(ctx context.Context, p Paths, st *State, t *Transaction, result, message string) (Result, error) {
	if t.Kind == "apply" {
		if st.Waiting == nil || st.Waiting.ID == t.To.ID {
			st.Waiting = nil
			st.WaitingAttempts = 0
		}
	}
	st.Transaction = nil
	st.LastResult = e.lastResult(result, "", t.To, message)
	if err := SaveState(p, st); err != nil {
		return Result{}, err
	}
	if err := e.after("state_failure"); err != nil {
		return Result{}, err
	}
	if !e.drainPending(st) {
		if err := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); err != nil {
			return Result{}, err
		}
	}
	// Keep the failed release's folder while the container might still be
	// running it; a later successful command prunes it once Docker confirms
	// otherwise. Pruning is skipped here so it cannot delete it either.
	keep := true
	if info, ierr := e.runner().Inspect(ctx); ierr == nil {
		keep = info.Running && info.ReleaseID == t.To.ID
	}
	if keep {
		e.logf("keeping release %s: container state not confirmed", t.To.ID)
	} else {
		if _, err := e.removeReleaseIfUnprotected(p, st, t.To.ID); err != nil {
			if errors.Is(err, errHookStop) {
				return Result{}, err
			}
			e.logf("remove failed release %s: %v", t.To.ID, err)
		}
		if err := e.prune(p, st); err != nil {
			if errors.Is(err, errHookStop) {
				return Result{}, err
			}
			e.logf("prune releases: %v", err)
		}
	}
	return e.viewResult(st, result, "", message, boolPtr(false)), nil
}

// Status reports state, live game status and the hold flag without taking the
// release lock or calling Docker.
func (e *Engine) Status(ctx context.Context) Result {
	return e.status(ctx, false)
}

// StatusWithDocker is Status plus the container's state, for callers that may
// run Docker themselves.
func (e *Engine) StatusWithDocker(ctx context.Context) Result {
	return e.status(ctx, true)
}

func (e *Engine) status(ctx context.Context, inspect bool) Result {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := e.validate(); err != nil {
		return e.errorResult(err)
	}
	p := e.paths()
	r := Result{Result: ResultStatus}
	var msgs []string
	st, err := LoadState(p)
	if err != nil {
		msgs = append(msgs, "state: "+err.Error())
		st = &State{}
	} else {
		r.Current = st.Current
		r.Previous = st.Previous
		r.Waiting = st.Waiting
	}
	game := &GameReport{}
	held, herr := e.heldState()
	game.Held = held
	if herr != nil {
		game.Held = true
		game.HeldError = herr.Error()
		msgs = append(msgs, "hold: "+herr.Error())
	}
	stopped, serr := e.stoppedState()
	game.Stopped = stopped
	if serr != nil {
		game.Stopped = true
		game.StoppedError = serr.Error()
		msgs = append(msgs, "stopped: "+serr.Error())
	}
	r.Stopped = stopped
	status := e.statusNow()
	game.Status = &StatusReport{
		Known:         status.Known,
		Drained:       status.Drained,
		Draining:      status.Draining,
		ActiveMatches: status.ActiveMatches,
		Version:       status.Version,
		BuildID:       status.BuildID,
		Reason:        status.Reason,
	}
	if inspect {
		info, ierr := e.runner().Inspect(ctx)
		if ierr != nil {
			game.RunningError = ierr.Error()
			msgs = append(msgs, "docker: "+ierr.Error())
		} else {
			running := info.Running
			game.Running = &running
			game.RunningRelease = info.ReleaseID
			game.RestartPolicy = info.RestartPolicy
		}
	}
	r.Game = game
	if len(msgs) > 0 {
		r.Message = strings.Join(msgs, "; ")
	}
	return r
}
