package release

import (
	"context"
	"errors"
	"fmt"
)

func (e *Engine) recoverTerminal(ctx context.Context, p Paths, st *State, t *Transaction, result, message string) (Result, bool, error) {
	res, err := e.recordTerminalFailure(ctx, p, st, t, result, message)
	if err != nil {
		return Result{}, false, err
	}
	return res, true, nil
}

// recoverLocked resolves an interrupted transaction, restores leftover signal
// files, and keeps the link and release.env aligned with the current release.
func (e *Engine) recoverLocked(ctx context.Context, p Paths, st *State) (Result, bool, error) {
	if e.isShuttingDown() {
		return e.shutdownBlocked(st), true, nil
	}
	// A pending drain request stays while a release waits. Recovering a
	// transaction may start a server, so it removes the drain file.
	if st.Transaction != nil || !e.drainPending(st) {
		if err := e.removeSignal(e.Config.Game.DrainFile, "recover_drain_remove"); err != nil {
			return Result{}, false, err
		}
	}
	if err := e.removeSignal(e.Config.Game.StopFile, "recover_stop_remove"); err != nil {
		return Result{}, false, err
	}
	if e.isStopped() {
		return e.recoverStopped(ctx, p, st)
	}
	if st.Transaction == nil {
		if err := e.setDeployment(p, st.Current, "recover"); err != nil {
			return Result{}, false, err
		}
		if err := e.prune(p, st); err != nil {
			if errors.Is(err, errHookStop) {
				return Result{}, false, err
			}
			e.logf("prune releases: %v", err)
		}
		return Result{}, false, nil
	}

	t := st.Transaction
	r := e.runner()
	info, err := r.Inspect(ctx)
	if err != nil {
		return Result{}, false, fmt.Errorf("recovery: inspect service: %w", err)
	}
	if t.Kind == "restart" {
		return e.recoverRestart(ctx, p, st, t, info)
	}
	if info.Running && t.From != nil && info.ReleaseID == t.From.ID {
		if err := e.setDeployment(p, t.From, "recover"); err != nil {
			return Result{}, false, err
		}
		if t.RestartPolicy != "" && info.RestartPolicy != t.RestartPolicy && info.ContainerID != "" {
			if err := r.SetRestart(ctx, info.ContainerID, t.RestartPolicy); err != nil {
				return Result{}, false, fmt.Errorf("recovery: restore restart policy: %w", err)
			}
			if err := e.after("recover_restart"); err != nil {
				return Result{}, false, err
			}
		}
		return e.resolveInterruptedRestore(p, st, t)
	}
	if info.Running && info.ReleaseID == t.To.ID {
		if err := r.Healthy(ctx, t.To.ID); err == nil {
			if err := e.setDeployment(p, t.To, "recover_commit"); err != nil {
				return Result{}, false, err
			}
			return e.recoverFinishForward(p, st, t)
		}
		return e.recoverRestoreFrom(ctx, p, st, t, info)
	}
	return e.recoverRestoreFrom(ctx, p, st, t, info)
}

func (e *Engine) recoverRestoreFrom(ctx context.Context, p Paths, st *State, t *Transaction, info RunningInfo) (Result, bool, error) {
	if e.isShuttingDown() {
		return e.shutdownBlocked(st), true, nil
	}
	from := t.From
	if from == nil {
		if info.Running {
			if err := e.runner().Stop(ctx, e.Config.Game.StopTimeout); err != nil {
				return e.viewResult(st, ResultRollbackFailed, "", fmt.Sprintf("recovery: stop server: %v", err), boolPtr(false)), true, nil
			}
			if err := e.after("recover_stop"); err != nil {
				return Result{}, false, err
			}
		}
		if err := e.setDeployment(p, nil, "recover"); err != nil {
			return Result{}, false, err
		}
		return e.resolveInterruptedEmpty(p, st, t)
	}
	if err := e.setDeployment(p, from, "recover"); err != nil {
		return Result{}, false, err
	}
	if e.isShuttingDown() {
		return e.shutdownBlocked(st), true, nil
	}
	if err := e.runner().Up(ctx, from.ID); err != nil {
		if e.isShuttingDown() {
			return e.shutdownBlocked(st), true, nil
		}
		return e.recoverTerminal(ctx, p, st, t, ResultRollbackFailed, fmt.Sprintf("recovery: restore release failed: %v", err))
	}
	if err := e.after("recover_up"); err != nil {
		return Result{}, false, err
	}
	if err := e.runner().Healthy(ctx, from.ID); err != nil {
		if e.isShuttingDown() {
			return e.shutdownBlocked(st), true, nil
		}
		return e.recoverTerminal(ctx, p, st, t, ResultRollbackFailed, fmt.Sprintf("recovery: restored release is not healthy: %v", err))
	}
	return e.resolveInterruptedRestore(p, st, t)
}

func (e *Engine) resolveInterruptedRestore(p Paths, st *State, t *Transaction) (Result, bool, error) {
	switch t.Kind {
	case "apply":
		attempts := t.Attempts
		if st.Waiting == nil || st.Waiting.ID == t.To.ID {
			if attempts >= maxWaitingAttempts {
				st.Waiting = nil
				st.WaitingAttempts = 0
				st.Transaction = nil
				st.LastResult = e.lastResult(ResultFailedRolledBack, "", t.To, "interrupted attempts reached limit")
				if err := SaveState(p, st); err != nil {
					return Result{}, false, err
				}
				if err := e.after("recover_state"); err != nil {
					return Result{}, false, err
				}
				if _, err := e.removeReleaseIfUnprotected(p, st, t.To.ID); err != nil {
					if errors.Is(err, errHookStop) {
						return Result{}, false, err
					}
					e.logf("remove failed release %s: %v", t.To.ID, err)
				}
				if err := e.prune(p, st); err != nil && errors.Is(err, errHookStop) {
					return Result{}, false, err
				}
				return e.viewResult(st, ResultFailedRolledBack, "", "interrupted attempts reached limit", boolPtr(false)), true, nil
			}
			st.Waiting = t.To
			st.WaitingAttempts = attempts
			st.Transaction = nil
			if err := SaveState(p, st); err != nil {
				return Result{}, false, err
			}
			if err := e.after("recover_state"); err != nil {
				return Result{}, false, err
			}
			if err := e.prune(p, st); err != nil && errors.Is(err, errHookStop) {
				return Result{}, false, err
			}
			return Result{}, false, nil
		}
		// A newer waiting release replaced the interrupted target.
		st.Transaction = nil
		if err := SaveState(p, st); err != nil {
			return Result{}, false, err
		}
		if err := e.after("recover_state"); err != nil {
			return Result{}, false, err
		}
		if _, err := e.removeReleaseIfUnprotected(p, st, t.To.ID); err != nil {
			if errors.Is(err, errHookStop) {
				return Result{}, false, err
			}
			e.logf("remove interrupted release %s: %v", t.To.ID, err)
		}
		if err := e.prune(p, st); err != nil && errors.Is(err, errHookStop) {
			return Result{}, false, err
		}
		return Result{}, false, nil
	case "rollback":
		st.Transaction = nil
		if err := SaveState(p, st); err != nil {
			return Result{}, false, err
		}
		if err := e.after("recover_state"); err != nil {
			return Result{}, false, err
		}
		if err := e.prune(p, st); err != nil && errors.Is(err, errHookStop) {
			return Result{}, false, err
		}
		return Result{}, false, nil
	default:
		st.Transaction = nil
		if err := SaveState(p, st); err != nil {
			return Result{}, false, err
		}
		if err := e.after("recover_state"); err != nil {
			return Result{}, false, err
		}
		if err := e.prune(p, st); err != nil && errors.Is(err, errHookStop) {
			return Result{}, false, err
		}
		return Result{}, false, nil
	}
}

func (e *Engine) resolveInterruptedEmpty(p Paths, st *State, t *Transaction) (Result, bool, error) {
	newerWaiting := st.Waiting != nil && st.Waiting.ID != t.To.ID
	if !newerWaiting {
		st.Waiting = nil
		st.WaitingAttempts = 0
	}
	st.Transaction = nil
	st.LastResult = e.lastResult(ResultFailedRolledBack, "", t.To, "first release could not be completed")
	if err := SaveState(p, st); err != nil {
		return Result{}, false, err
	}
	if err := e.after("recover_state"); err != nil {
		return Result{}, false, err
	}
	if _, err := e.removeReleaseIfUnprotected(p, st, t.To.ID); err != nil {
		if errors.Is(err, errHookStop) {
			return Result{}, false, err
		}
		e.logf("remove failed release %s: %v", t.To.ID, err)
	}
	if err := e.prune(p, st); err != nil && errors.Is(err, errHookStop) {
		return Result{}, false, err
	}
	return e.viewResult(st, ResultFailedRolledBack, "", "first release could not be completed", boolPtr(false)), true, nil
}

func (e *Engine) recoverFinishForward(p Paths, st *State, t *Transaction) (Result, bool, error) {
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
	}
	if err := SaveState(p, st); err != nil {
		return Result{}, false, err
	}
	if err := e.after("recover_state"); err != nil {
		return Result{}, false, err
	}
	if err := e.prune(p, st); err != nil && errors.Is(err, errHookStop) {
		return Result{}, false, err
	}
	return Result{}, false, nil
}

func (e *Engine) recoverRestart(ctx context.Context, p Paths, st *State, t *Transaction, info RunningInfo) (Result, bool, error) {
	if e.isShuttingDown() {
		return e.shutdownBlocked(st), true, nil
	}
	ref := t.To
	if err := e.setDeployment(p, ref, "recover_commit"); err != nil {
		return Result{}, false, err
	}
	healthy := false
	if info.Running && info.ReleaseID == ref.ID {
		if t.RestartPolicy != "" && info.RestartPolicy != t.RestartPolicy && info.ContainerID != "" {
			if err := e.runner().SetRestart(ctx, info.ContainerID, t.RestartPolicy); err != nil {
				return Result{}, false, fmt.Errorf("recovery: restore restart policy: %w", err)
			}
			if err := e.after("recover_restart"); err != nil {
				return Result{}, false, err
			}
		}
		if err := e.runner().Healthy(ctx, ref.ID); err == nil {
			healthy = true
		}
	}
	if !healthy {
		if e.isShuttingDown() {
			return e.shutdownBlocked(st), true, nil
		}
		if err := e.runner().Up(ctx, ref.ID); err != nil {
			if e.isShuttingDown() {
				return e.shutdownBlocked(st), true, nil
			}
			return e.recoverTerminal(ctx, p, st, t, ResultRollbackFailed, fmt.Sprintf("recovery: restart release failed: %v", err))
		}
		if err := e.after("recover_up"); err != nil {
			return Result{}, false, err
		}
		if err := e.runner().Healthy(ctx, ref.ID); err != nil {
			if e.isShuttingDown() {
				return e.shutdownBlocked(st), true, nil
			}
			return e.recoverTerminal(ctx, p, st, t, ResultRollbackFailed, fmt.Sprintf("recovery: restarted release is not healthy: %v", err))
		}
	}
	st.Transaction = nil
	if st.Waiting != nil && st.Waiting.ID == t.To.ID {
		st.Waiting = nil
		st.WaitingAttempts = 0
	}
	st.LastResult = e.lastResult(ResultRestarted, "", ref, "")
	if err := SaveState(p, st); err != nil {
		return Result{}, false, err
	}
	if err := e.after("recover_state"); err != nil {
		return Result{}, false, err
	}
	if err := e.prune(p, st); err != nil && errors.Is(err, errHookStop) {
		return Result{}, false, err
	}
	return Result{}, false, nil
}

// recoverStopped resolves an interrupted transaction while a deliberate stop is
// set without starting any release, and ensures a running container is stopped
// and the deployment links match the current release.
func (e *Engine) recoverStopped(ctx context.Context, p Paths, st *State) (Result, bool, error) {
	r := e.runner()
	info, err := r.Inspect(ctx)
	if err != nil {
		return Result{}, false, fmt.Errorf("recovery: inspect service: %w", err)
	}
	if info.Running {
		if info.ContainerID == "" {
			return Result{}, false, errors.New("recovery: running container has no id")
		}
		dctx, cancel := e.detach(ctx)
		defer cancel()
		stopErr, herr := e.stopContainer(dctx, info)
		if herr != nil {
			return Result{}, false, herr
		}
		if stopErr != nil {
			return Result{}, false, fmt.Errorf("recovery: stop server: %w; stop is recorded", stopErr)
		}
	}
	var terminal *Result
	if st.Transaction != nil {
		res, stop, err := e.resolveInterruptedRestore(p, st, st.Transaction)
		if err != nil {
			return Result{}, false, err
		}
		if stop {
			terminal = &res
		}
	}
	if err := e.setDeployment(p, st.Current, "recover"); err != nil {
		return Result{}, false, err
	}
	if err := e.prune(p, st); err != nil {
		if errors.Is(err, errHookStop) {
			return Result{}, false, err
		}
		e.logf("prune releases: %v", err)
	}
	if terminal != nil {
		return *terminal, true, nil
	}
	return Result{}, false, nil
}
