package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// DefaultUpdateStatusPath is where the Docker image updater writes its last
// result (deploy/docker/peekaboo-update).
const DefaultUpdateStatusPath = "/var/lib/peekaboo-update/status.json"

// DefaultBackupHookPath is where the root host backup hook writes its last
// off-site copy result. It is optional: missing means the hook is not installed.
const DefaultBackupHookPath = "/var/lib/peekaboo-update/backup-hook.json"

const (
	maxUpdateStatusBytes = 64 * 1024
	backupHookStaleAfter = 36 * time.Hour
)

// UpdateHostTools compares the installed host tools with the service image.
type UpdateHostTools struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Matches *bool  `json:"matches"`
}

// BackupHookStatusView is the safe subset of the off-site backup hook status
// shown in the dashboard.
type BackupHookStatusView struct {
	Status        string `json:"status"`
	Result        string `json:"result,omitempty"`
	Archive       string `json:"archive,omitempty"`
	LastSuccessAt string `json:"last_success_at,omitempty"`
	FinishedAt    string `json:"finished_at,omitempty"`
	Message       string `json:"message,omitempty"`
	Stale         bool   `json:"stale"`
	Error         string `json:"error,omitempty"`
}

// UpdateStatusView is the safe subset of the updater status shown in the
// dashboard. It never includes the channel, failed digest or other local data.
type UpdateStatusView struct {
	Status         string               `json:"status"`
	Result         string               `json:"result,omitempty"`
	Digest         string               `json:"digest,omitempty"`
	PreviousDigest string               `json:"previous_digest,omitempty"`
	FinishedAt     string               `json:"finished_at,omitempty"`
	Tailscale      string               `json:"tailscale,omitempty"`
	HostTools      *UpdateHostTools     `json:"host_tools,omitempty"`
	BackupHook     BackupHookStatusView `json:"backup_hook"`
	Error          string               `json:"error,omitempty"`
}

// UpdateResultValid reports whether result is one written by the image updater.
func UpdateResultValid(result string) bool {
	switch result {
	case "updated", "unchanged", "pinned", "rolled_back", "rollback_failed", "offline", "error":
		return true
	default:
		return false
	}
}

// readStatusFile reads a status file without following symlinks and with a
// bounded size. On success status is empty and data holds the file contents.
// Otherwise status is "missing" or "invalid" with a safe, path-free reason.
func readStatusFile(path, label string) ([]byte, string, string) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, "missing", ""
		case errors.Is(err, syscall.ELOOP):
			return nil, "invalid", label + " is a symlink"
		case errors.Is(err, fs.ErrPermission):
			return nil, "invalid", label + " cannot be read"
		default:
			return nil, "invalid", label + " cannot be opened"
		}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, "invalid", label + " cannot be read"
	}
	if !info.Mode().IsRegular() {
		return nil, "invalid", label + " is not a regular file"
	}
	if info.Size() > maxUpdateStatusBytes {
		return nil, "invalid", label + " is too large"
	}
	data, err := io.ReadAll(io.LimitReader(f, maxUpdateStatusBytes+1))
	if err != nil || len(data) > maxUpdateStatusBytes {
		return nil, "invalid", label + " cannot be read"
	}
	return data, "", ""
}

// readUpdateStatus reads the updater status without following symlinks and
// with a bounded size. Missing means no updater is installed (normal); any
// unreadable or invalid file returns status "invalid" with a safe reason.
func readUpdateStatus(path string) UpdateStatusView {
	if path == "" {
		path = DefaultUpdateStatusPath
	}
	data, status, msg := readStatusFile(path, "status file")
	if status != "" {
		return UpdateStatusView{Status: status, Error: msg}
	}
	v, err := parseUpdateStatus(data)
	if err != nil {
		return UpdateStatusView{Status: "invalid", Error: "status file is invalid"}
	}
	return v
}

// BackupHookResultValid reports whether result is a value written by the
// off-site backup hook.
func BackupHookResultValid(result string) bool {
	switch result {
	case "delivered", "unchanged", "failed", "error":
		return true
	default:
		return false
	}
}

// readBackupHookStatus reads the off-site backup hook status and computes
// whether the last successful copy is older than 36 hours.
func readBackupHookStatus(path string, now time.Time) BackupHookStatusView {
	if path == "" {
		path = DefaultBackupHookPath
	}
	data, status, msg := readStatusFile(path, "backup hook file")
	if status != "" {
		return BackupHookStatusView{Status: status, Error: msg}
	}
	v, err := parseBackupHookStatus(data)
	if err != nil {
		return BackupHookStatusView{Status: "invalid", Error: "backup hook file is invalid"}
	}
	stale := true
	if v.LastSuccessAt != "" {
		if last, err := time.Parse(time.RFC3339, v.LastSuccessAt); err == nil {
			stale = now.Sub(last) > backupHookStaleAfter
		}
	}
	v.Stale = stale
	return v
}

func parseBackupHookStatus(data []byte) (BackupHookStatusView, error) {
	raw, err := decodeStatusObject(data)
	if err != nil {
		return BackupHookStatusView{}, err
	}
	if err := checkStatusSchema(raw); err != nil {
		return BackupHookStatusView{}, err
	}
	resultRaw, ok := raw["result"]
	if !ok {
		return BackupHookStatusView{}, errors.New("missing result")
	}
	var result string
	if err := json.Unmarshal(resultRaw, &result); err != nil || !BackupHookResultValid(result) {
		return BackupHookStatusView{}, errors.New("invalid result")
	}
	archive, err := statusStringField(raw, "archive", 255)
	if err != nil {
		return BackupHookStatusView{}, err
	}
	lastSuccess, err := statusStringField(raw, "last_success_at", 64)
	if err != nil {
		return BackupHookStatusView{}, err
	}
	if lastSuccess != "" {
		if _, err := time.Parse(time.RFC3339, lastSuccess); err != nil {
			return BackupHookStatusView{}, errors.New("invalid last_success_at")
		}
	}
	finished, err := statusStringField(raw, "finished_at", 64)
	if err != nil {
		return BackupHookStatusView{}, err
	}
	if finished != "" {
		if _, err := time.Parse(time.RFC3339, finished); err != nil {
			return BackupHookStatusView{}, errors.New("invalid finished_at")
		}
	}
	message, err := statusStringField(raw, "message", 512)
	if err != nil {
		return BackupHookStatusView{}, err
	}
	return BackupHookStatusView{
		Status:        "ok",
		Result:        result,
		Archive:       archive,
		LastSuccessAt: lastSuccess,
		FinishedAt:    finished,
		Message:       message,
	}, nil
}

func decodeStatusObject(data []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("not a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil || raw == nil {
		return nil, errors.New("invalid JSON object")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("trailing data")
	}
	return raw, nil
}

func checkStatusSchema(raw map[string]json.RawMessage) error {
	schemaRaw, ok := raw["schema"]
	if !ok {
		return errors.New("missing schema")
	}
	var schema int
	if err := json.Unmarshal(schemaRaw, &schema); err != nil || schema != 1 {
		return errors.New("unsupported schema")
	}
	return nil
}

func statusStringField(raw map[string]json.RawMessage, key string, max int) (string, error) {
	valueRaw, ok := raw[key]
	if !ok || bytes.Equal(bytes.TrimSpace(valueRaw), []byte("null")) {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(valueRaw, &s); err != nil {
		return "", fmt.Errorf("%s must be a string", key)
	}
	if !validUpdateText(s, max) {
		return "", fmt.Errorf("%s is too long or contains control characters", key)
	}
	return s, nil
}

func parseUpdateStatus(data []byte) (UpdateStatusView, error) {
	raw, err := decodeStatusObject(data)
	if err != nil {
		return UpdateStatusView{}, err
	}
	if err := checkStatusSchema(raw); err != nil {
		return UpdateStatusView{}, err
	}
	resultRaw, ok := raw["result"]
	if !ok {
		return UpdateStatusView{}, errors.New("missing result")
	}
	var result string
	if err := json.Unmarshal(resultRaw, &result); err != nil || !UpdateResultValid(result) {
		return UpdateStatusView{}, errors.New("invalid result")
	}
	digest, err := statusStringField(raw, "digest", 512)
	if err != nil {
		return UpdateStatusView{}, err
	}
	previous, err := statusStringField(raw, "previous_digest", 512)
	if err != nil {
		return UpdateStatusView{}, err
	}
	finished, err := statusStringField(raw, "finished_at", 64)
	if err != nil {
		return UpdateStatusView{}, err
	}
	tailscale, err := statusStringField(raw, "tailscale", 64)
	if err != nil {
		return UpdateStatusView{}, err
	}
	hostTools, err := parseUpdateHostTools(raw["host_tools"])
	if err != nil {
		return UpdateStatusView{}, err
	}
	return UpdateStatusView{
		Status:         "ok",
		Result:         result,
		Digest:         digest,
		PreviousDigest: previous,
		FinishedAt:     finished,
		Tailscale:      tailscale,
		HostTools:      hostTools,
	}, nil
}

func parseUpdateHostTools(valueRaw json.RawMessage) (*UpdateHostTools, error) {
	trimmed := bytes.TrimSpace(valueRaw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return nil, errors.New("host_tools must be an object")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, err
	}
	out := &UpdateHostTools{}
	readStr := func(key string, max int) (string, error) {
		v, ok := raw[key]
		if !ok || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return "", nil
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return "", fmt.Errorf("host_tools.%s must be a string", key)
		}
		if !validUpdateText(s, max) {
			return "", fmt.Errorf("host_tools.%s is invalid", key)
		}
		return s, nil
	}
	var err error
	if out.Version, err = readStr("version", 128); err != nil {
		return nil, err
	}
	if out.Commit, err = readStr("commit", 128); err != nil {
		return nil, err
	}
	if matchesRaw, ok := raw["matches"]; ok {
		m := bytes.TrimSpace(matchesRaw)
		if !bytes.Equal(m, []byte("null")) {
			var b bool
			if err := json.Unmarshal(m, &b); err != nil {
				return nil, errors.New("host_tools.matches must be a boolean or null")
			}
			out.Matches = &b
		}
	}
	return out, nil
}

func validUpdateText(s string, max int) bool {
	if !utf8.ValidString(s) || len(s) > max {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func (s *Server) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	if p.login == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	out := readUpdateStatus(s.updateStatusPath)
	out.BackupHook = readBackupHookStatus(s.backupHookPath, s.now())
	writeJSON(w, http.StatusOK, out)
}
