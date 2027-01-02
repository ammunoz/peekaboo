package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Warning codes reported by release staging checks.
const (
	WarningAddonVersionTooOld = "addon_version_too_old"
	WarningFormNotRegistered  = "form_not_registered"
	WarningCouldNotCheckAddon = "could_not_check_addon"
	WarningCouldNotCheckForms = "could_not_check_forms"
)

// WarningsTimeout bounds the warnings_command. It is a variable so tests can
// shorten the timeout; production uses five seconds.
var WarningsTimeout = 5 * time.Second

// Warning is one non-blocking staging warning.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

const maxWarningsOutput = 64 << 10

type warningCapture struct {
	buf       bytes.Buffer
	truncated bool
}

func (w *warningCapture) Write(p []byte) (int, error) {
	remaining := maxWarningsOutput - w.buf.Len()
	if remaining <= 0 {
		w.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		w.buf.Write(p[:remaining])
		w.truncated = true
		return len(p), nil
	}
	w.buf.Write(p)
	return len(p), nil
}

// CheckWarnings runs the configured warnings_command and compares its reply
// with the release requirements. It never returns an error: every failure to
// check becomes a could_not_check warning. A nil or empty requires returns nil
// without running the command.
func CheckWarnings(ctx context.Context, cfg *Config, requires *Requires) []Warning {
	if requires == nil {
		return nil
	}
	if cfg == nil || len(cfg.WarningsCommand) == 0 {
		return warningsCannotRun("warnings_command is not configured")
	}
	if err := ValidateRequires(requires); err != nil {
		return []Warning{
			{Code: WarningCouldNotCheckAddon, Message: "release requirements are invalid: " + err.Error()},
			{Code: WarningCouldNotCheckForms, Message: "release requirements are invalid: " + err.Error()},
		}
	}

	timeout := WarningsTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := make([]string, 0, len(cfg.WarningsCommand)+2)
	args = append(args, cfg.WarningsCommand...)
	args = append(args, "--game", cfg.GameID)
	cmd := exec.CommandContext(runCtx, args[0], args[1:]...)
	if cfg.Compose.Directory != "" {
		if info, err := os.Stat(cfg.Compose.Directory); err == nil && info.IsDir() {
			cmd.Dir = cfg.Compose.Directory
		}
	}
	var stdout, stderr warningCapture
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = 500 * time.Millisecond

	if err := cmd.Run(); err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return warningsCannotRun(fmt.Sprintf("warnings_command timed out after %s", timeout))
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return warningsCannotRun("warnings_command was cancelled")
		}
		detail := strings.TrimSpace(stderr.buf.String())
		if detail != "" {
			if len(detail) > 256 {
				detail = detail[:256] + "..."
			}
			return warningsCannotRun(fmt.Sprintf("warnings_command failed: %v: %s", err, detail))
		}
		return warningsCannotRun(fmt.Sprintf("warnings_command failed: %v", err))
	}
	if stdout.truncated {
		return warningsCannotRun("warnings_command output exceeds size limit")
	}

	var reply struct {
		ServiceVersion *string         `json:"service_version"`
		Forms          json.RawMessage `json:"forms"`
	}
	if err := json.Unmarshal(stdout.buf.Bytes(), &reply); err != nil {
		return warningsCannotRun("warnings_command output is not valid JSON: " + err.Error())
	}

	var warnings []Warning
	if reply.ServiceVersion == nil {
		warnings = append(warnings, Warning{Code: WarningCouldNotCheckAddon, Message: "warnings_command did not report service_version"})
	} else if serviceVersion, ok := parseSemverCore(*reply.ServiceVersion); !ok {
		warnings = append(warnings, Warning{
			Code:    WarningCouldNotCheckAddon,
			Message: fmt.Sprintf("service_version %q is not x.y.z", *reply.ServiceVersion),
		})
	} else if required, _ := parseSemverCore(requires.AddonVersion); serviceVersion.compare(required) < 0 {
		warnings = append(warnings, Warning{
			Code:    WarningAddonVersionTooOld,
			Message: fmt.Sprintf("service version %s is older than required addon version %s", *reply.ServiceVersion, requires.AddonVersion),
		})
	}

	if len(reply.Forms) == 0 || string(reply.Forms) == "null" {
		warnings = append(warnings, Warning{Code: WarningCouldNotCheckForms, Message: "warnings_command did not report forms"})
		return warnings
	}
	var registered []struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(reply.Forms, &registered); err != nil {
		warnings = append(warnings, Warning{Code: WarningCouldNotCheckForms, Message: "warnings_command forms are not valid: " + err.Error()})
		return warnings
	}
	type formKey struct {
		id      string
		version int
	}
	present := make(map[formKey]bool, len(registered))
	for _, f := range registered {
		present[formKey{id: f.ID, version: f.Version}] = true
	}
	for _, want := range requires.Forms {
		if !present[formKey{id: want.ID, version: want.Version}] {
			warnings = append(warnings, Warning{
				Code:    WarningFormNotRegistered,
				Message: fmt.Sprintf("form %q version %d is not registered", want.ID, want.Version),
			})
		}
	}
	return warnings
}

func warningsCannotRun(message string) []Warning {
	return []Warning{
		{Code: WarningCouldNotCheckAddon, Message: message},
		{Code: WarningCouldNotCheckForms, Message: message},
	}
}
