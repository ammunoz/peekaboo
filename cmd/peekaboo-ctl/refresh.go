package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/ops"
)

// Testability seams for the helper ReadWritePaths refresh.
var (
	geteuid             = os.Geteuid
	bashPath            = "bash"
	systemctlPath       = "systemctl"
	pgrepPath           = "pgrep"
	defaultAdaptersDir  = ops.DefaultAdaptersDir
	readwriteDropInPath = "/etc/systemd/system/peekaboo-ctl@.service.d/10-readwrite-paths.conf"
	refreshPollInterval = 250 * time.Millisecond
	refreshTimeout      = 120 * time.Second
)

const (
	readwriteRefreshSkipped   = "skipped"
	readwriteRefreshUnchanged = "unchanged"
	readwriteRefreshUpdated   = "updated"
	readwriteRefreshDeferred  = "deferred"
	readwriteRefreshWarning   = "warning"

	commonShFixedPath = "/usr/local/lib/peekaboo/deploy/lib/common.sh"
)

type readwriteRefreshResult struct {
	Status  string
	Warning string
}

// refreshHelperReadWritePaths updates the helper ReadWritePaths drop-in from
// the adapter files using deploy/lib/common.sh. It only acts as root and only
// for the system adapters directory; all failures are warnings, never errors.
func refreshHelperReadWritePaths(adaptersDir string, stderr *os.File) readwriteRefreshResult {
	if geteuid() != 0 || !samePath(adaptersDir, defaultAdaptersDir) {
		return readwriteRefreshResult{Status: readwriteRefreshSkipped}
	}
	warn := func(format string, args ...any) readwriteRefreshResult {
		msg := fmt.Sprintf(format, args...)
		fmt.Fprintf(stderr, "peekaboo-ctl: warning: %s\n", msg)
		return readwriteRefreshResult{Status: readwriteRefreshWarning, Warning: msg}
	}

	commonSh, ok := locateCommonSh()
	if !ok {
		return warn("helper ReadWritePaths not refreshed: common.sh not found at %s (set PEEKABOO_COMMON_SH or reinstall host tools)", commonSh)
	}

	var stdout, stderrBuf bytes.Buffer
	cmd := exec.Command(bashPath, "-c",
		`. "$1"; peekaboo_readwrite_paths "$2"`,
		"_", commonSh, adaptersDir)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderrBuf.String())
		if detail != "" {
			return warn("helper ReadWritePaths not refreshed: %v: %s", err, detail)
		}
		return warn("helper ReadWritePaths not refreshed: %v", err)
	}
	if extra := strings.TrimSpace(stderrBuf.String()); extra != "" {
		fmt.Fprintf(stderr, "peekaboo-ctl: note: %s\n", extra)
	}
	paths := strings.Join(strings.Fields(stdout.String()), " ")
	if paths == "" {
		return warn("helper ReadWritePaths not refreshed: no paths returned by common.sh")
	}

	existing, err := os.ReadFile(readwriteDropInPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return warn("helper ReadWritePaths not refreshed: read %s: %v", readwriteDropInPath, err)
	}
	content := composeReadWriteDropIn(existing, paths)
	if err == nil && bytes.Equal(existing, content) {
		return readwriteRefreshResult{Status: readwriteRefreshUnchanged}
	}
	if err := writeFileAtomic(readwriteDropInPath, content, 0o644); err != nil {
		return warn("helper ReadWritePaths not refreshed: write %s: %v", readwriteDropInPath, err)
	}

	if _, err := runSystemctl("daemon-reload"); err != nil {
		return warn("wrote %s but systemctl daemon-reload failed: %v", readwriteDropInPath, err)
	}

	units, err := activeHelperUnits()
	if err != nil {
		return warn("wrote %s and reloaded systemd but could not list active helpers: %v", readwriteDropInPath, err)
	}
	if len(units) == 0 {
		return readwriteRefreshResult{Status: readwriteRefreshUpdated}
	}
	restartCmd := "systemctl restart " + strings.Join(units, " ")
	if ok, warning := waitForHelperIdle(units); !ok {
		msg := fmt.Sprintf("%s; restart it manually when idle: %s", warning, restartCmd)
		fmt.Fprintf(stderr, "peekaboo-ctl: warning: %s\n", msg)
		return readwriteRefreshResult{Status: readwriteRefreshDeferred, Warning: msg}
	}
	args := append([]string{"try-restart"}, units...)
	if _, err := runSystemctl(args...); err != nil {
		return warn("helper ReadWritePaths updated but systemctl try-restart failed: %v; restart manually: %s", err, restartCmd)
	}
	return readwriteRefreshResult{Status: readwriteRefreshUpdated}
}

func samePath(a, b string) bool {
	return canonicalPath(a) == canonicalPath(b)
}

func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return filepath.Clean(abs)
}

func locateCommonSh() (string, bool) {
	if env := strings.TrimSpace(os.Getenv("PEEKABOO_COMMON_SH")); env != "" {
		return env, isRegularFile(env)
	}
	if isRegularFile(commonShFixedPath) {
		return commonShFixedPath, true
	}
	if exe := executablePath(); exe != "" {
		dir := filepath.Dir(exe)
		candidates := []string{
			filepath.Join(dir, "..", "lib", "peekaboo", "deploy", "lib", "common.sh"),
			filepath.Join(dir, "..", "share", "lib", "common.sh"),
			filepath.Join(dir, "..", "share", "peekaboo", "deploy", "lib", "common.sh"),
			filepath.Join(dir, "..", "deploy", "lib", "common.sh"),
		}
		for _, c := range candidates {
			c = filepath.Clean(c)
			if isRegularFile(c) {
				return c, true
			}
		}
	}
	return commonShFixedPath, false
}

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func composeReadWriteDropIn(existing []byte, paths string) []byte {
	header := "# Generated by peekaboo-ctl adapter add/remove; rewritten from /etc/peekaboo/adapters.d/*.toml."
	var comments []string
	for _, line := range strings.Split(string(existing), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			comments = append(comments, line)
			continue
		}
		break
	}
	if len(comments) > 0 {
		header = strings.Join(comments, "\n")
	}
	return []byte(header + "\n[Service]\nReadWritePaths=" + paths + "\n")
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".readwrite-paths-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return err
	}
	if dir, err := os.Open(dir); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func runSystemctl(args ...string) (string, error) {
	cmd := exec.Command(systemctlPath, args...)
	var stdout, stderrBuf bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err != nil {
		if detail := strings.TrimSpace(stderrBuf.String()); detail != "" {
			return stdout.String(), fmt.Errorf("%v: %s", err, detail)
		}
		return stdout.String(), err
	}
	return stdout.String(), nil
}

func activeHelperUnits() ([]string, error) {
	out, err := runSystemctl("list-units", "--type=service", "--state=active", "--no-legend", "--plain", "peekaboo-ctl@*.service")
	if err != nil {
		return nil, err
	}
	var units []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		unit := fields[0]
		if strings.HasPrefix(unit, "peekaboo-ctl@") && strings.HasSuffix(unit, ".service") {
			units = append(units, unit)
		}
	}
	return units, nil
}

func waitForHelperIdle(units []string) (bool, string) {
	if _, err := exec.LookPath(pgrepPath); err != nil {
		return false, "pgrep is unavailable; helper state could not be checked"
	}
	deadline := time.Now().Add(refreshTimeout)
	for {
		idle, err := helperUnitsIdle(units)
		if err != nil {
			return false, fmt.Sprintf("could not check whether the helper is idle: %v", err)
		}
		if idle {
			return true, ""
		}
		if !time.Now().Before(deadline) {
			return false, "helper is still running an action after waiting"
		}
		time.Sleep(refreshPollInterval)
	}
}

func helperUnitsIdle(units []string) (bool, error) {
	for _, unit := range units {
		out, err := runSystemctl("show", "-p", "MainPID", "--value", unit)
		if err != nil {
			return false, err
		}
		pidStr := strings.TrimSpace(out)
		if pidStr == "" {
			continue
		}
		pid, err := strconv.Atoi(pidStr)
		if err != nil {
			return false, fmt.Errorf("invalid MainPID %q for %s", pidStr, unit)
		}
		if pid <= 0 {
			continue
		}
		cmd := exec.Command(pgrepPath, "-P", strconv.Itoa(pid))
		err = cmd.Run()
		if err == nil {
			return false, nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			continue
		}
		return false, fmt.Errorf("pgrep -P %d: %w", pid, err)
	}
	return true, nil
}
