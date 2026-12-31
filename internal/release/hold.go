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

func (e *Engine) holdPath() string {
	if e.Config.HoldFile != "" {
		return e.Config.HoldFile
	}
	return filepath.Join(e.Config.Root, "hold")
}

// isHeld reports whether a hold is present. Any error checking the hold file
// counts as held so callers fail closed.
func (e *Engine) isHeld() bool {
	_, err := os.Lstat(e.holdPath())
	if err == nil {
		return true
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	return true
}

// heldState reports whether a hold is present and any check error.
func (e *Engine) heldState() (held bool, err error) {
	_, err = os.Lstat(e.holdPath())
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return true, err
}

// SetHold creates or clears the hold file under the release lock. The file
// uses the same JSON format as the helper's hold file.
func (e *Engine) SetHold(ctx context.Context, held bool) Result {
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

	path := e.holdPath()
	if path == "" {
		return e.errorResult(fmt.Errorf("release hold: hold_file is empty"))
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
		return e.errorResult(fmt.Errorf("release hold: stat %s: %w", path, statErr))
	}
	if held {
		if exists {
			return finish(e.viewResult(st, ResultIdle, "", "hold is already set", boolPtr(false)))
		}
		payload, _ := json.Marshal(map[string]any{
			"actor":  "peekaboo-release",
			"reason": "manual hold",
			"at":     e.now().UnixMilli(),
		})
		payload = append(payload, '\n')
		if err := WriteFileAtomic(path, payload, 0o644); err != nil {
			return e.errorResult(fmt.Errorf("write hold file %s: %w", path, err))
		}
		if err := e.after("hold_set"); err != nil {
			return e.errorResult(err)
		}
		return finish(e.viewResult(st, ResultIdle, "", "hold set", boolPtr(true)))
	}
	if !exists {
		return finish(e.viewResult(st, ResultIdle, "", "hold is already clear", boolPtr(false)))
	}
	if cur != nil && cur.IsDir() {
		return e.errorResult(fmt.Errorf("remove hold file %s: is a directory", path))
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return finish(e.viewResult(st, ResultIdle, "", "hold is already clear", boolPtr(false)))
		}
		return e.errorResult(fmt.Errorf("remove hold file %s: %w", path, err))
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return e.errorResult(err)
	}
	if err := e.after("hold_clear"); err != nil {
		return e.errorResult(err)
	}
	return finish(e.viewResult(st, ResultIdle, "", "hold cleared", boolPtr(true)))
}
