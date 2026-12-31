package release

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ammunoz/peekaboo/internal/ops"
)

const maxStatusFileBytes = 1 << 20

// GameStatus is the game server's current drain and build state.
type GameStatus struct {
	Known         bool
	Reason        string
	Drained       bool
	Draining      bool
	Version       string
	BuildID       string
	ActiveMatches int
}

// ReadGameStatus reads the configured status file or runs the configured probe.
// Missing, stale or invalid input is reported as unknown and not drained.
func ReadGameStatus(cfg *Config, now time.Time) GameStatus {
	if cfg == nil {
		return unknownGameStatus("no release config")
	}
	if cfg.Game.StatusFile != "" {
		return readStatusFile(cfg.Game.StatusFile, cfg.Game.StatusMaxAge, now)
	}
	if len(cfg.Game.Probe) > 0 {
		return readProbeStatus(cfg.Game.Probe)
	}
	return unknownGameStatus("no game status source configured")
}

func unknownGameStatus(reason string) GameStatus {
	return GameStatus{Known: false, Reason: reason}
}

func readStatusFile(path string, maxAge time.Duration, now time.Time) GameStatus {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return unknownGameStatus("status file is missing")
		case errors.Is(err, syscall.ELOOP):
			return unknownGameStatus("status file is a symlink")
		default:
			return unknownGameStatus("status file cannot be opened")
		}
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return unknownGameStatus("status file cannot be stat'd")
	}
	if !info.Mode().IsRegular() {
		return unknownGameStatus("status file is not a regular file")
	}
	if info.Size() > maxStatusFileBytes {
		return unknownGameStatus("status file exceeds 1 MiB")
	}
	age := now.Sub(info.ModTime())
	// The game may rewrite the file between reading the clock and opening it.
	if age < -time.Second {
		return unknownGameStatus("status file timestamp is in the future")
	}
	if age > maxAge {
		return unknownGameStatus("status file is stale")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxStatusFileBytes+1))
	if err != nil {
		return unknownGameStatus("status file cannot be read")
	}
	if len(data) > maxStatusFileBytes {
		return unknownGameStatus("status file exceeds 1 MiB")
	}
	st, err := parseStatusFile(data)
	if err != nil {
		return unknownGameStatus("status file is invalid: " + err.Error())
	}
	return st
}

func parseStatusFile(data []byte) (GameStatus, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return GameStatus{}, errors.New("empty")
	}
	if trimmed[0] != '{' {
		return GameStatus{}, errors.New("not a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return GameStatus{}, err
	}
	if raw == nil {
		return GameStatus{}, errors.New("not a JSON object")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return GameStatus{}, errors.New("trailing data")
	}

	schemaRaw, ok := raw["schema"]
	if !ok {
		return GameStatus{}, errors.New("missing schema")
	}
	var schema int
	if err := json.Unmarshal(schemaRaw, &schema); err != nil || schema != 1 {
		return GameStatus{}, errors.New("unsupported schema")
	}

	activeRaw, ok := raw["active_matches"]
	if !ok {
		return GameStatus{}, errors.New("missing active_matches")
	}
	if bytes.Equal(bytes.TrimSpace(activeRaw), []byte("null")) {
		return GameStatus{}, errors.New("active_matches must be a non-negative integer")
	}
	var active int
	if err := json.Unmarshal(activeRaw, &active); err != nil || active < 0 {
		return GameStatus{}, errors.New("active_matches must be a non-negative integer")
	}

	draining := false
	if drainingRaw, ok := raw["draining"]; ok {
		var value *bool
		if err := json.Unmarshal(drainingRaw, &value); err != nil || value == nil {
			return GameStatus{}, errors.New("draining must be a boolean")
		}
		draining = *value
	}

	version, err := statusText(raw, "version")
	if err != nil {
		return GameStatus{}, err
	}
	buildID, err := statusText(raw, "build_id")
	if err != nil {
		return GameStatus{}, err
	}

	return GameStatus{
		Known:         true,
		Drained:       active == 0,
		Draining:      draining,
		Version:       version,
		BuildID:       buildID,
		ActiveMatches: active,
	}, nil
}

func statusText(raw map[string]json.RawMessage, key string) (string, error) {
	valueRaw, ok := raw[key]
	if !ok {
		return "", nil
	}
	if bytes.Equal(bytes.TrimSpace(valueRaw), []byte("null")) {
		return "", fmt.Errorf("%s must be a string", key)
	}
	var s string
	if err := json.Unmarshal(valueRaw, &s); err != nil {
		return "", fmt.Errorf("%s must be a string", key)
	}
	if !validStatusText(s) {
		return "", fmt.Errorf("%s must be at most 128 printable characters", key)
	}
	return s, nil
}

func validStatusText(s string) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > 128 {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func readProbeStatus(argv []string) GameStatus {
	res, err := ops.RunArgv(argv, ops.ProbeTimeout, ops.MaxOutputBytes, 0)
	if err != nil {
		return unknownGameStatus("probe cannot be started")
	}
	if res.TimedOut {
		return unknownGameStatus("probe timed out")
	}
	if res.Truncated {
		return unknownGameStatus("probe output exceeds 64 KiB")
	}
	if res.ExitCode != 0 {
		return unknownGameStatus(fmt.Sprintf("probe exited with code %d", res.ExitCode))
	}
	p, err := ops.ParseProbe([]byte(res.Stdout))
	if err != nil {
		return unknownGameStatus("probe is invalid: " + err.Error())
	}
	draining := false
	if p.Draining != nil {
		draining = *p.Draining
	}
	return GameStatus{
		Known:    true,
		Drained:  p.Drained,
		Draining: draining,
		Version:  p.Version,
	}
}
