package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// StoppedFilePath returns the configured deliberate-stop flag path.
func StoppedFilePath(cfg *Config) string {
	if cfg == nil {
		return ""
	}
	if cfg.StoppedFile != "" {
		return cfg.StoppedFile
	}
	if cfg.HoldFile != "" {
		return filepath.Join(filepath.Dir(cfg.HoldFile), "stopped")
	}
	return filepath.Join(cfg.Root, "stopped")
}

// StoppedState reports whether the deliberate-stop flag is present and any
// check error. Callers that cannot read the flag should fail closed.
func StoppedState(cfg *Config) (stopped bool, err error) {
	path := StoppedFilePath(cfg)
	if path == "" {
		return false, errors.New("release stop: empty stopped_file")
	}
	_, err = os.Lstat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return true, err
}

func (e *Engine) stoppedPath() string {
	return StoppedFilePath(e.Config)
}

// isStopped reports whether a deliberate stop is present. Any error checking
// the flag counts as stopped so callers fail closed.
func (e *Engine) isStopped() bool {
	stopped, _ := e.stoppedState()
	return stopped
}

func (e *Engine) stoppedState() (bool, error) {
	return StoppedState(e.Config)
}

// stopContainer runs the clean stop protocol for a running container: create
// the stop file, wait for exit, stop the service and remove the stop file. It
// returns a stop failure separately from a hook/protocol error so callers can
// react to a failed stop without losing hook errors.
func (e *Engine) stopContainer(ctx context.Context, info RunningInfo) (stopErr error, err error) {
	stopFileCreated := false
	if e.Config.Game.StopFile != "" {
		if err := CreateSignalFile(e.Config.Game.StopFile); err != nil {
			return fmt.Errorf("create stop file: %w", err), nil
		}
		stopFileCreated = true
		if err := e.after("stop_file_create"); err != nil {
			return nil, err
		}
	}
	var serr error
	_, werr := e.runner().WaitExit(ctx, info.ContainerID, e.Config.Game.StopTimeout)
	if werr != nil {
		serr = fmt.Errorf("wait for server exit: %w", werr)
	}
	if err := e.runner().Stop(ctx, e.Config.Game.StopTimeout); err != nil {
		if serr == nil {
			serr = fmt.Errorf("stop service: %w", err)
		} else {
			serr = fmt.Errorf("%v; stop service: %w", serr, err)
		}
	} else {
		if err := e.after("stop"); err != nil {
			return nil, err
		}
	}
	if serr != nil {
		if stopFileCreated {
			if err := e.removeSignal(e.Config.Game.StopFile, "stop_file_remove"); err != nil {
				return nil, err
			}
		}
		return serr, nil
	}
	if stopFileCreated {
		if err := e.removeSignal(e.Config.Game.StopFile, "stop_file_remove"); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (e *Engine) stoppedErrorResult(st *State, changed bool, err error) Result {
	r := e.errorResult(err)
	if r.Message == "" {
		r.Message = "stop is recorded"
	} else {
		r.Message = "stop is recorded; " + r.Message
	}
	if st != nil {
		fillState(&r, st)
	}
	r.Changed = boolPtr(changed)
	r.Stopped = true
	return r
}

// stopWhileStopped runs the deliberate stop protocol while the stopped flag is
// set. It never starts the game. Drain rejection returns waiting/stopped so the
// next tick retries the stop.
func (e *Engine) stopWhileStopped(ctx context.Context, st *State, changed bool, alreadySet bool) Result {
	r := e.runner()
	info, err := r.Inspect(ctx)
	if err != nil {
		return e.stoppedErrorResult(st, changed, fmt.Errorf("inspect service: %w", err))
	}
	if info.Running {
		sess, reject, err := e.beginDrain(ctx, info, st, drainWait)
		if err != nil {
			if rerr := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); rerr != nil {
				return e.stoppedErrorResult(st, changed, errors.Join(err, rerr))
			}
			return e.stoppedErrorResult(st, changed, err)
		}
		if reject != nil {
			if rerr := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); rerr != nil {
				return e.stoppedErrorResult(st, changed, rerr)
			}
			if reject.Result == ResultError {
				return e.stoppedErrorResult(st, changed, errors.New(reject.Message))
			}
			msg := "stop is recorded"
			if reject.Message != "" {
				msg += "; " + reject.Message
			}
			res := e.viewResult(st, ResultWaiting, ReasonStopped, msg, boolPtr(changed))
			res.Stopped = true
			return res
		}
		dctx, cancel := e.detach(ctx)
		defer cancel()
		stopErr, herr := e.stopContainer(dctx, info)
		if herr != nil {
			if rerr := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); rerr != nil {
				return e.stoppedErrorResult(st, changed, errors.Join(herr, rerr))
			}
			return e.stoppedErrorResult(st, changed, herr)
		}
		if stopErr != nil {
			if rerr := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); rerr != nil {
				return e.stoppedErrorResult(st, changed, errors.Join(stopErr, rerr))
			}
			return e.stoppedErrorResult(st, changed, stopErr)
		}
		if err := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); err != nil {
			return e.stoppedErrorResult(st, changed, err)
		}
		if sess != nil {
			sess.touched = false
		}
		msg := "game stopped"
		if alreadySet && !changed {
			msg = "stop is already set"
		}
		res := e.viewResult(st, ResultStopped, "", msg, boolPtr(changed))
		res.Stopped = true
		return res
	}
	if err := e.removeSignal(e.Config.Game.StopFile, "stop_file_remove"); err != nil {
		return e.stoppedErrorResult(st, changed, err)
	}
	if err := e.removeSignal(e.Config.Game.DrainFile, "drain_remove"); err != nil {
		return e.stoppedErrorResult(st, changed, err)
	}
	msg := "game is already stopped"
	if !alreadySet {
		msg = "stop set"
	}
	res := e.viewResult(st, ResultStopped, "", msg, boolPtr(changed))
	res.Stopped = true
	return res
}

// SetStopped sets or clears the deliberate-stop flag under the release lock.
// Setting it writes the flag first and then stops a running game cleanly.
// Clearing it applies a waiting release, or brings the current release up.
func (e *Engine) SetStopped(ctx context.Context, stopped bool) Result {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := e.validate(); err != nil {
		return e.errorResult(err)
	}
	p, lock, res := e.prepareLocked(ctx)
	if res != nil {
		return *res
	}
	defer lock.Release()

	path := e.stoppedPath()
	if path == "" {
		return e.errorResult(fmt.Errorf("release stop: stopped_file is empty"))
	}
	var stateMsg string
	st, err := LoadState(p)
	if err != nil {
		stateMsg = "state: " + err.Error()
		st = &State{}
	}
	finish := func(r Result) Result {
		if stateMsg != "" {
			if r.Message != "" {
				r.Message = stateMsg + "; " + r.Message
			} else {
				r.Message = stateMsg
			}
		}
		return r
	}
	cur, statErr := os.Lstat(path)
	exists := statErr == nil
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return finish(e.errorResult(fmt.Errorf("release stop: stat %s: %w", path, statErr)))
	}

	if stopped {
		changed := false
		if !exists {
			payload, _ := json.Marshal(map[string]any{
				"actor":  "peekaboo-release",
				"reason": "manual stop",
				"at":     e.now().UnixMilli(),
			})
			payload = append(payload, '\n')
			if err := WriteFileAtomic(path, payload, 0o644); err != nil {
				return finish(e.errorResult(fmt.Errorf("write stopped file %s: %w", path, err)))
			}
			if err := e.after("stopped_set"); err != nil {
				r := e.stoppedErrorResult(st, true, err)
				return finish(r)
			}
			changed = true
		}
		return finish(e.stopWhileStopped(ctx, st, changed, exists))
	}

	changed := false
	if exists {
		if cur != nil && cur.IsDir() {
			return finish(e.errorResult(fmt.Errorf("remove stopped file %s: is a directory", path)))
		}
		if err := os.Remove(path); err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				return finish(e.errorResult(fmt.Errorf("remove stopped file %s: %w", path, err)))
			}
		} else {
			if err := syncDir(filepath.Dir(path)); err != nil {
				return finish(e.errorResult(err))
			}
			if err := e.after("stopped_clear"); err != nil {
				return finish(e.errorResult(err))
			}
			changed = true
		}
	}
	if st.Waiting != nil {
		r, err := e.applyLocked(ctx, p, st, ApplyOptions{})
		if err != nil {
			return finish(e.errorResult(err))
		}
		if changed {
			r.Changed = boolPtr(true)
		}
		return finish(r)
	}
	if st.Current != nil {
		if e.isShuttingDown() {
			return finish(e.shutdownBlocked(st))
		}
		if err := e.setDeployment(p, st.Current, "start"); err != nil {
			return finish(e.errorResult(err))
		}
		r := e.runner()
		info, err := r.Inspect(ctx)
		if err != nil {
			return finish(e.errorResult(fmt.Errorf("inspect service: %w", err)))
		}
		alreadyRunning := info.Running && info.ReleaseID == st.Current.ID
		if !alreadyRunning {
			if e.isShuttingDown() {
				return finish(e.shutdownBlocked(st))
			}
			if err := r.Up(ctx, st.Current.ID); err != nil {
				if e.isShuttingDown() {
					return finish(e.shutdownBlocked(st))
				}
				return finish(e.errorResult(fmt.Errorf("start current release: %w", err)))
			}
			if err := e.after("start_up"); err != nil {
				return finish(e.errorResult(err))
			}
			changed = true
		}
		if err := r.Healthy(ctx, st.Current.ID); err != nil {
			if e.isShuttingDown() {
				return finish(e.shutdownBlocked(st))
			}
			return finish(e.errorResult(fmt.Errorf("current release is not healthy: %w", err)))
		}
		return finish(e.viewResult(st, ResultRestarted, "", "release started", boolPtr(changed)))
	}
	return finish(e.viewResult(st, ResultIdle, "", "no current release", boolPtr(changed)))
}
