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

	"github.com/ammunoz/peekaboo/internal/ops"
)

const (
	// DefaultShutdownFlagDir is where per-server shutdown flags are written.
	DefaultShutdownFlagDir = "/run/peekaboo-release"

	defaultShutdownStopTimeout   = 20 * time.Second
	defaultShutdownWait          = time.Second
	defaultShutdownLockTimeout   = 2 * time.Second
	defaultShutdownSystemTimeout = 5 * time.Second
)

// ShutdownFlagDir holds <game>.<server>.shutdown flag files. Tests may point
// it at a temporary directory.
var ShutdownFlagDir = DefaultShutdownFlagDir

// SystemctlPath is the systemctl binary used to query the host state.
var SystemctlPath = "/usr/bin/systemctl"

// ShutdownFlagPathFor returns the shutdown flag path for a game server.
func ShutdownFlagPathFor(game, server string) string {
	return filepath.Join(ShutdownFlagDir, game+"."+server+".shutdown")
}

// ShutdownFlagPath returns the configured game server's shutdown flag path.
func ShutdownFlagPath(cfg *Config) string {
	if cfg == nil {
		return ""
	}
	return ShutdownFlagPathFor(cfg.GameID, cfg.ServerID)
}

func (e *Engine) shutdownFlagPath() string {
	return ShutdownFlagPath(e.Config)
}

// isShuttingDown reports whether the shutdown flag is present. An unreadable
// flag counts as present so no command starts a game during shutdown.
func (e *Engine) isShuttingDown() bool {
	path := e.shutdownFlagPath()
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	if err == nil {
		return true
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	e.logf("check shutdown flag %s: %v", path, err)
	return true
}

func shutdownBlockedResult(st *State, message string) Result {
	r := Result{Result: ResultIdle, Message: message, Changed: boolPtr(false)}
	if st != nil {
		r.Current = st.Current
		r.Previous = st.Previous
		r.Waiting = st.Waiting
	}
	return r
}

func (e *Engine) shutdownBlocked(st *State) Result {
	return shutdownBlockedResult(st, "host is shutting down")
}

func (e *Engine) writeShutdownFlag() error {
	path := e.shutdownFlagPath()
	if path == "" {
		return errors.New("shutdown flag: empty path")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create shutdown flag directory %s: %w", dir, err)
	}
	if err := CreateSignalFile(path); err != nil {
		return err
	}
	return nil
}

func (e *Engine) removeShutdownFlag() (bool, error) {
	path := e.shutdownFlagPath()
	if path == "" {
		return false, errors.New("shutdown flag: empty path")
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat shutdown flag %s: %w", path, err)
	}
	if info.IsDir() {
		return false, fmt.Errorf("remove shutdown flag %s: is a directory", path)
	}
	if err := RemoveSignalFile(path); err != nil {
		return false, err
	}
	return true, nil
}

func (e *Engine) systemRunningState(ctx context.Context) (string, error) {
	if e.SystemRunning != nil {
		return e.SystemRunning(ctx)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	res, err := ops.RunArgv([]string{SystemctlPath, "is-system-running"}, defaultShutdownSystemTimeout, 4096, 0)
	if err != nil {
		return "", err
	}
	if res.TimedOut {
		return "", errors.New("systemctl is-system-running timed out")
	}
	// systemctl exits non-zero for states other than running, including
	// stopping; the stdout state is what matters.
	return strings.TrimSpace(res.Stdout), nil
}

// Boot removes the shutdown flag without running transaction recovery. The
// next release tick recovers anything an interrupted apply left behind.
func (e *Engine) Boot(ctx context.Context) Result {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := e.validate(); err != nil {
		return e.errorResult(err)
	}
	changed, err := e.removeShutdownFlag()
	if err != nil {
		return e.errorResult(err)
	}
	r := Result{Result: ResultIdle, Message: "no shutdown flag", Changed: boolPtr(changed)}
	if changed {
		r.Message = "shutdown flag removed"
	}
	if st, err := LoadState(e.paths()); err == nil {
		r.Current = st.Current
		r.Previous = st.Previous
		r.Waiting = st.Waiting
	}
	return r
}

// Shutdown stops the game cleanly at host shutdown. It does nothing unless
// the host is stopping. The shutdown flag is written before any lock attempt
// so an in-flight release tick cannot start the game again; the container is
// then stopped with a 20 second timeout and a one second grace wait.
func (e *Engine) Shutdown(ctx context.Context) Result {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := e.validate(); err != nil {
		return e.errorResult(err)
	}
	state, err := e.systemRunningState(ctx)
	if err != nil || state != "stopping" {
		return shutdownBlockedResult(nil, "host is not shutting down")
	}
	if err := e.writeShutdownFlag(); err != nil {
		return e.errorResult(err)
	}

	lockTimeout := e.ShutdownLockTimeout
	if lockTimeout <= 0 {
		lockTimeout = defaultShutdownLockTimeout
	}
	lctx, cancel := context.WithTimeout(ctx, lockTimeout)
	lock, err := AcquireLock(lctx, e.lockPath())
	cancel()
	if err != nil {
		e.logf("shutdown: release lock unavailable, continuing without it: %v", err)
	} else {
		defer lock.Release()
	}

	stopTimeout := e.ShutdownStopTimeout
	if stopTimeout <= 0 {
		stopTimeout = defaultShutdownStopTimeout
	}
	if err := e.runner().Stop(ctx, stopTimeout); err != nil {
		return e.errorResult(fmt.Errorf("stop service for shutdown: %w", err))
	}
	wait := e.ShutdownWait
	if wait < 0 {
		wait = 0
	} else if wait == 0 {
		wait = defaultShutdownWait
	}
	if wait > 0 {
		if err := sleepContext(ctx, wait); err != nil {
			return e.errorResult(fmt.Errorf("wait after shutdown stop: %w", err))
		}
	}
	r := Result{Result: ResultIdle, Message: "game stopped for shutdown", Changed: boolPtr(true)}
	if st, err := LoadState(e.paths()); err == nil {
		r.Current = st.Current
		r.Previous = st.Previous
		r.Waiting = st.Waiting
	}
	return r
}
