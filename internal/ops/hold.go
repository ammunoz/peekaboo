package ops

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrHoldUnsupported is returned when the adapter has no hold_file/native_lock.
var ErrHoldUnsupported = errors.New("hold is not supported by this adapter")

// withNativeLock takes an exclusive flock on adapter.NativeLock, runs fn, and
// releases the lock.
func withNativeLock(a *Adapter, fn func() error) error {
	if !a.HoldCapable() {
		return ErrHoldUnsupported
	}
	f, err := os.OpenFile(a.NativeLock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open native lock %s: %w", a.NativeLock, err)
	}
	defer f.Close()
	// Bounded wait: a wedged deploy process must not pin a helper goroutine forever.
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN {
			return fmt.Errorf("lock %s: %w", a.NativeLock, err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("lock %s: timed out waiting for native lock", a.NativeLock)
		}
		time.Sleep(50 * time.Millisecond)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

// HoldState is the read-only hold state derived from the adapter and hold
// file. Unknown is set when the hold folder or file cannot be inspected (for
// example because the folder is not mounted in a container); callers must not
// report that as "not held". Actor, Reason and At come from the hold file JSON
// when readable.
type HoldState struct {
	Supported bool
	Held      *bool
	Unknown   bool
	Error     string
	Actor     string
	Reason    string
	At        int64
}

const maxHoldFileBytes = 64 * 1024

// ReadHoldState inspects the adapter hold state without creating or changing
// any file. When the hold file's parent directory is not visible, the state is
// unknown rather than "not held".
func ReadHoldState(a *Adapter) HoldState {
	if a == nil || !a.HoldCapable() {
		return HoldState{}
	}
	st := HoldState{Supported: true}
	if _, err := os.Stat(filepath.Dir(a.HoldFile)); err != nil {
		st.Unknown = true
		st.Error = "hold folder is not visible"
		return st
	}
	info, err := os.Lstat(a.HoldFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			v := false
			st.Held = &v
			return st
		}
		st.Unknown = true
		st.Error = "hold file cannot be checked"
		return st
	}
	v := true
	st.Held = &v
	if info.Mode().IsRegular() && info.Size() <= maxHoldFileBytes {
		readHoldMetadata(a.HoldFile, &st)
	}
	return st
}

func readHoldMetadata(path string, st *HoldState) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxHoldFileBytes {
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, maxHoldFileBytes+1))
	if err != nil || len(data) > maxHoldFileBytes {
		return
	}
	var meta struct {
		Actor  string `json:"actor"`
		Reason string `json:"reason"`
		At     int64  `json:"at"`
	}
	if json.Unmarshal(data, &meta) != nil {
		return
	}
	st.Actor = meta.Actor
	st.Reason = meta.Reason
	st.At = meta.At
}

// HoldStatus reports whether the adapter supports holds and whether the hold
// file currently exists. The bool is nil when unsupported or unknown.
func HoldStatus(a *Adapter) (supported bool, held *bool) {
	st := ReadHoldState(a)
	return st.Supported, st.Held
}

func holdFileExists(a *Adapter) bool {
	_, err := os.Lstat(a.HoldFile)
	return err == nil
}

// SetHold creates the hold file under the native lock. It is idempotent when
// the hold file already exists.
func SetHold(a *Adapter, actor, reason string, now time.Time) error {
	if a == nil {
		return ErrHoldUnsupported
	}
	return withNativeLock(a, func() error {
		payload, _ := json.Marshal(map[string]any{
			"actor":  actor,
			"reason": reason,
			"at":     now.UnixMilli(),
		})
		payload = append(payload, '\n')
		if err := os.WriteFile(a.HoldFile, payload, 0o644); err != nil {
			return fmt.Errorf("write hold file %s: %w", a.HoldFile, err)
		}
		return nil
	})
}

// ClearHold removes the hold file under the native lock. Missing hold file is
// treated as already cleared.
func ClearHold(a *Adapter) error {
	if a == nil {
		return ErrHoldUnsupported
	}
	return withNativeLock(a, func() error {
		err := os.Remove(a.HoldFile)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove hold file %s: %w", a.HoldFile, err)
		}
		return nil
	})
}
