package ops

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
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

// HoldStatus reports whether the adapter supports holds and whether the hold
// file currently exists. The bool is nil when unsupported.
func HoldStatus(a *Adapter) (supported bool, held *bool) {
	if a == nil || !a.HoldCapable() {
		return false, nil
	}
	v := holdFileExists(a)
	return true, &v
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
