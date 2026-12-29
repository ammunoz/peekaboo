package ops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// MaxOutputBytes caps captured stdout/stderr for any action (probe JSON is
// also capped at 64 KiB).
const MaxOutputBytes = 64 * 1024

// MaxLogLines caps the logs action output.
const MaxLogLines = 200

// FixedEnv is the only environment adapter commands see.
var FixedEnv = []string{
	"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
	"HOME=/nonexistent",
	"LC_ALL=C",
}

type capWriter struct {
	maxBytes  int
	maxLines  int
	buf       bytes.Buffer
	lines     int
	truncated bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	n := len(p)
	if w.truncated {
		return n, nil
	}
	for _, b := range p {
		if w.maxBytes > 0 && w.buf.Len() >= w.maxBytes {
			w.truncated = true
			break
		}
		if w.maxLines > 0 && w.lines >= w.maxLines {
			w.truncated = true
			break
		}
		w.buf.WriteByte(b)
		if b == '\n' {
			w.lines++
		}
	}
	return n, nil
}

func (w *capWriter) String() string { return w.buf.String() }

// ExecResult is the raw outcome of running an argv.
type ExecResult struct {
	Stdout     string
	Stderr     string
	ExitCode   int
	Truncated  bool
	TimedOut   bool
	DurationMS int64
}

// RunArgv executes argv directly (no shell) with the fixed environment, cwd /,
// a new process group, a timeout that kills the whole group (SIGTERM then
// SIGKILL), and capped output. startErr is non-nil only when the process could
// not be started.
func RunArgv(argv []string, timeout time.Duration, maxBytes, maxLines int) (ExecResult, error) {
	if len(argv) == 0 {
		return ExecResult{}, errors.New("empty argv")
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if maxBytes <= 0 {
		maxBytes = MaxOutputBytes
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append([]string(nil), FixedEnv...)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	outW := &capWriter{maxBytes: maxBytes, maxLines: maxLines}
	errW := &capWriter{maxBytes: maxBytes, maxLines: 0}
	cmd.Stdout = outW
	cmd.Stderr = errW
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return ExecResult{}, err
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	var res ExecResult
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-timer.C:
		res.TimedOut = true
		pid := cmd.Process.Pid
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		grace := time.NewTimer(500 * time.Millisecond)
		select {
		case waitErr = <-waitCh:
			grace.Stop()
		case <-grace.C:
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			waitErr = <-waitCh
		}
	}
	res.DurationMS = time.Since(start).Milliseconds()
	res.Stdout = outW.String()
	res.Stderr = errW.String()
	res.Truncated = outW.truncated || errW.truncated
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			res.ExitCode = ee.ExitCode()
		} else {
			res.ExitCode = -1
		}
	}
	return res, nil
}

// ParseProbe decodes and validates probe JSON.
func ParseProbe(raw []byte) (*Probe, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("probe output is empty")
	}
	if len(raw) > MaxOutputBytes {
		return nil, errors.New("probe output exceeds 64 KiB")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var p Probe
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("probe output is not valid JSON: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("probe output has trailing data")
	}
	// Must be a JSON object (Probe decodes any JSON scalar silently otherwise).
	if !bytes.HasPrefix(trimmed, []byte("{")) {
		return nil, errors.New("probe output must be a JSON object")
	}
	return &p, nil
}

// RunProbeForAdapter runs only the adapter's probe and returns the parsed
// probe plus the raw stdout. It never runs mutating actions.
func RunProbeForAdapter(a *Adapter) (*Probe, *ExecResult, *OpError) {
	if a == nil || len(a.Probe) == 0 {
		return nil, nil, &OpError{Code: "unsupported_action", Message: "probe is not configured"}
	}
	res, err := RunArgv(a.Probe, ProbeTimeout, MaxOutputBytes, 0)
	if err != nil {
		return nil, nil, &OpError{Code: "probe_failed", Message: fmt.Sprintf("start probe: %v", err)}
	}
	if res.TimedOut {
		return nil, &res, &OpError{Code: "probe_failed", Message: fmt.Sprintf("probe timed out after %s", ProbeTimeout)}
	}
	if res.ExitCode != 0 {
		return nil, &res, &OpError{Code: "probe_failed", Message: fmt.Sprintf("probe exited with code %d", res.ExitCode)}
	}
	if res.Truncated {
		return nil, &res, &OpError{Code: "probe_failed", Message: "probe output exceeds 64 KiB"}
	}
	p, perr := ParseProbe([]byte(res.Stdout))
	if perr != nil {
		return nil, &res, &OpError{Code: "probe_failed", Message: perr.Error()}
	}
	return p, &res, nil
}

// TrimLogOutput enforces the logs cap (200 lines / 64 KiB) on a string.
func trimLogOutput(s string) (string, bool) {
	truncated := false
	// Byte cap.
	if len(s) > MaxOutputBytes {
		s = s[:MaxOutputBytes]
		truncated = true
	}
	lines := strings.SplitAfter(s, "\n")
	if len(lines) > MaxLogLines {
		s = strings.Join(lines[:MaxLogLines], "")
		truncated = true
	}
	return s, truncated
}
