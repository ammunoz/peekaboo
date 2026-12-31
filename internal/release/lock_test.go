package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestTryLockAndRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	l, err := TryLock(path)
	if err != nil {
		t.Fatalf("TryLock = %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("lock mode = %o, want 600", info.Mode().Perm())
	}
	if _, err := TryLock(path); !errors.Is(err, ErrBusy) {
		t.Fatalf("second TryLock = %v, want ErrBusy", err)
	}
	if err := l.Release(); err != nil {
		t.Fatalf("Release = %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatalf("second Release = %v", err)
	}
	l2, err := TryLock(path)
	if err != nil {
		t.Fatalf("TryLock after release = %v", err)
	}
	if err := l2.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestLockRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "lock")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(link); err == nil {
		t.Fatal("TryLock followed a symlink")
	}
}

func TestAcquireLockWaitsAndCancel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	held, err := TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(40 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	if l, err := AcquireLock(ctx, path); !errors.Is(err, ErrBusy) || l != nil {
		t.Fatalf("AcquireLock(cancel) = %v, %v, want ErrBusy", l, err)
	}
	if time.Since(start) < 30*time.Millisecond {
		t.Fatal("AcquireLock returned before cancellation")
	}

	go func() {
		time.Sleep(60 * time.Millisecond)
		_ = held.Release()
	}()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	l, err := AcquireLock(ctx2, path)
	if err != nil {
		t.Fatalf("AcquireLock = %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}

	cancelled, cancel3 := context.WithCancel(context.Background())
	cancel3()
	if _, err := AcquireLock(cancelled, path); !errors.Is(err, ErrBusy) {
		t.Fatalf("AcquireLock(canceled) = %v, want ErrBusy", err)
	}
}

func TestLockInterlocksWithFlock(t *testing.T) {
	// internal/ops takes a plain exclusive flock on the same lock path.
	path := filepath.Join(t.TempDir(), "lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("flock = %v", err)
	}
	if _, err := TryLock(path); !errors.Is(err, ErrBusy) {
		t.Fatalf("TryLock while ops-style flock held = %v, want ErrBusy", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	l, err := TryLock(path)
	if err != nil {
		t.Fatalf("TryLock after unlock = %v", err)
	}
	// While our lock is held, another plain flock must fail.
	other, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Fatal("plain flock succeeded while release lock held")
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("plain flock after release = %v", err)
	}
	_ = syscall.Flock(int(other.Fd()), syscall.LOCK_UN)
}
