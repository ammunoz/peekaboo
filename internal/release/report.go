package release

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Result values returned by release commands.
const (
	ResultStaged           = "staged"
	ResultApplied          = "applied"
	ResultRolledBack       = "rolled_back"
	ResultRestarted        = "restarted"
	ResultDiscarded        = "discarded"
	ResultIdle             = "idle"
	ResultStatus           = "status"
	ResultStarted          = "started"
	ResultStopped          = "stopped"
	ResultError            = "error"
	ResultRefused          = "refused"
	ResultWaiting          = "waiting"
	ResultFailedRolledBack = "failed_rolled_back"
	ResultRollbackFailed   = "rollback_failed"
	ResultRejected         = "rejected"
	ResultBusy             = "busy"
)

// Reason values for refused and waiting results.
const (
	ReasonGameRunning        = "game_running"
	ReasonUnknownState       = "unknown_state"
	ReasonDrainUnconfirmed   = "drain_unconfirmed"
	ReasonHeld               = "held"
	ReasonStopped            = "stopped"
	ReasonReleaseWaiting     = "release_waiting"
	ReasonNoPrevious         = "no_previous"
	ReasonPreviousIncomplete = "previous_incomplete"
)

// Result is the outcome of a release command.
type Result struct {
	Result   string      `json:"result"`
	Reason   string      `json:"reason,omitempty"`
	Message  string      `json:"message,omitempty"`
	Changed  *bool       `json:"changed,omitempty"`
	Release  *ReleaseRef `json:"release,omitempty"`
	Current  *ReleaseRef `json:"current"`
	Previous *ReleaseRef `json:"previous"`
	Waiting  *ReleaseRef `json:"waiting"`
	Stopped  bool        `json:"stopped,omitempty"`
	Game     *GameReport `json:"game,omitempty"`
	Warnings []Warning   `json:"warnings,omitempty"`
}

// ExitCode maps the result to the command exit status.
func (r Result) ExitCode() int {
	switch r.Result {
	case ResultStaged, ResultApplied, ResultRolledBack, ResultRestarted,
		ResultDiscarded, ResultIdle, ResultStatus, ResultStarted, ResultStopped:
		return 0
	case ResultRefused:
		return 3
	case ResultWaiting:
		return 4
	case ResultFailedRolledBack:
		return 5
	case ResultRollbackFailed:
		return 6
	case ResultRejected:
		return 7
	case ResultBusy:
		return 8
	default:
		return 1
	}
}

// GameReport is the live picture reported by Status.
type GameReport struct {
	Held           bool          `json:"held"`
	HeldError      string        `json:"held_error,omitempty"`
	Stopped        bool          `json:"stopped"`
	StoppedError   string        `json:"stopped_error,omitempty"`
	Running        *bool         `json:"running,omitempty"`
	RunningRelease string        `json:"running_release,omitempty"`
	RestartPolicy  string        `json:"restart_policy,omitempty"`
	RunningError   string        `json:"running_error,omitempty"`
	Status         *StatusReport `json:"status,omitempty"`
}

// StatusReport is the game's drain and build state in JSON form.
type StatusReport struct {
	Known         bool   `json:"known"`
	Drained       bool   `json:"drained"`
	Draining      bool   `json:"draining"`
	ActiveMatches int    `json:"active_matches"`
	Version       string `json:"version"`
	BuildID       string `json:"build_id"`
	Reason        string `json:"reason,omitempty"`
}

func boolPtr(v bool) *bool { return &v }

func (e *Engine) viewResult(st *State, result, reason, message string, changed *bool) Result {
	r := Result{
		Result:  result,
		Reason:  reason,
		Message: message,
		Changed: changed,
		Stopped: e.isStopped(),
	}
	if st != nil {
		r.Current = st.Current
		r.Previous = st.Previous
		r.Waiting = st.Waiting
	}
	return r
}

func (e *Engine) errorResult(err error) Result {
	msg := ""
	if err != nil {
		if errors.Is(err, errHookStop) {
			msg = "interrupted"
		} else {
			msg = err.Error()
		}
	}
	return Result{Result: ResultError, Message: msg, Changed: boolPtr(false)}
}

func (e *Engine) lastResult(result, reason string, ref *ReleaseRef, message string) *LastResult {
	lr := &LastResult{
		Result:     result,
		Reason:     reason,
		Release:    ref,
		Message:    message,
		FinishedAt: e.now().UTC().Format(time.RFC3339),
	}
	return lr
}

func removeEnvFile(p Paths) error {
	err := os.Remove(p.EnvFile())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("remove release.env: %w", err)
	}
	if err := syncDir(filepath.Dir(p.EnvFile())); err != nil {
		return fmt.Errorf("remove release.env: %w", err)
	}
	return nil
}

func stateProtected(st *State, id string) bool {
	if st == nil || id == "" {
		return false
	}
	if st.Current != nil && st.Current.ID == id {
		return true
	}
	if st.Previous != nil && st.Previous.ID == id {
		return true
	}
	if st.Waiting != nil && st.Waiting.ID == id {
		return true
	}
	if st.Transaction != nil {
		if st.Transaction.From != nil && st.Transaction.From.ID == id {
			return true
		}
		if st.Transaction.To != nil && st.Transaction.To.ID == id {
			return true
		}
	}
	return false
}

// removeReleaseIfUnprotected deletes releases/<id> unless the state protects
// it. It reports whether a folder was removed.
func (e *Engine) removeReleaseIfUnprotected(p Paths, st *State, id string) (bool, error) {
	if !ValidReleaseID(id) || stateProtected(st, id) {
		return false, nil
	}
	full := p.Release(id)
	if _, err := os.Lstat(full); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("remove release %s: %w", id, err)
	}
	if err := os.RemoveAll(full); err != nil {
		return false, fmt.Errorf("remove release %s: %w", id, err)
	}
	if err := syncDir(p.Releases()); err != nil {
		return false, err
	}
	if err := e.after("remove_release_" + id); err != nil {
		return true, err
	}
	return true, nil
}

// prune removes old non-protected release folders so at most
// max(Keep, protected) releases remain. Names that are not valid release ids
// are never touched.
func (e *Engine) prune(p Paths, st *State) error {
	entries, err := os.ReadDir(p.Releases())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		e.logf("prune releases: read: %v", err)
		return nil
	}
	var protected []string
	var others []string
	seen := make(map[string]bool)
	for _, de := range entries {
		name := de.Name()
		if !ValidReleaseID(name) || seen[name] {
			continue
		}
		seen[name] = true
		if stateProtected(st, name) {
			protected = append(protected, name)
		} else {
			others = append(others, name)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(protected)))
	sort.Sort(sort.Reverse(sort.StringSlice(others)))
	keepTotal := e.Config.Keep
	if keepTotal < len(protected) {
		keepTotal = len(protected)
	}
	keepOthers := keepTotal - len(protected)
	if keepOthers < 0 {
		keepOthers = 0
	}
	if keepOthers >= len(others) {
		return nil
	}
	removed := false
	for _, id := range others[keepOthers:] {
		full := p.Release(id)
		if err := os.RemoveAll(full); err != nil {
			e.logf("prune release %s: %v", id, err)
			continue
		}
		removed = true
		if err := e.after("prune_" + id); err != nil {
			return err
		}
	}
	if removed {
		if err := syncDir(p.Releases()); err != nil {
			e.logf("prune releases: %v", err)
		}
	}
	return nil
}
