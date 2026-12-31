package release

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"time"
)

// StateSchema is the only supported state schema version.
const StateSchema = 1

var releaseIDPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}$`)

// ReleaseRef describes one staged release.
type ReleaseRef struct {
	ID       string `json:"id"`
	Commit   string `json:"commit"`
	Metadata string `json:"metadata"`
	StagedAt string `json:"staged_at"`
}

// Transaction records an in-progress change that recovery may need to finish.
type Transaction struct {
	Kind          string      `json:"kind"`
	From          *ReleaseRef `json:"from"`
	To            *ReleaseRef `json:"to"`
	RestartPolicy string      `json:"restart_policy"`
	Attempts      int         `json:"attempts"`
	Force         bool        `json:"force,omitempty"`
}

// LastResult records the outcome of the most recent command.
type LastResult struct {
	Result     string      `json:"result"`
	Reason     string      `json:"reason,omitempty"`
	Release    *ReleaseRef `json:"release,omitempty"`
	FinishedAt string      `json:"finished_at"`
	Message    string      `json:"message,omitempty"`
}

// State is the contents of state.json, the only record of truth.
type State struct {
	Schema          int          `json:"schema"`
	Current         *ReleaseRef  `json:"current"`
	Previous        *ReleaseRef  `json:"previous"`
	Waiting         *ReleaseRef  `json:"waiting"`
	WaitingAttempts int          `json:"waiting_attempts,omitempty"`
	Transaction     *Transaction `json:"transaction"`
	LastResult      *LastResult  `json:"last_result"`
}

// ValidReleaseID reports whether id has the generated release id form.
func ValidReleaseID(id string) bool {
	if !releaseIDPattern.MatchString(id) {
		return false
	}
	_, err := time.Parse("20060102T150405Z", id[:16])
	return err == nil
}

// NewReleaseID builds a release id from the UTC time and the archive SHA-256
// hex digest.
func NewReleaseID(now time.Time, archiveSHA256 string) (string, error) {
	s := strings.TrimSpace(archiveSHA256)
	if len(s) != 64 {
		return "", fmt.Errorf("release id: archive sha256 must be 64 hex characters")
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", fmt.Errorf("release id: archive sha256: %w", err)
	}
	s = strings.ToLower(s)
	return now.UTC().Format("20060102T150405Z") + "-" + s[:12], nil
}

// LoadState reads state.json. A missing file yields an empty schema 1 state;
// corrupt files, unknown schemas and invalid release ids are errors.
func LoadState(p Paths) (*State, error) {
	data, err := os.ReadFile(p.State())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return &State{Schema: StateSchema}, nil
		}
		return nil, fmt.Errorf("release state: read: %w", err)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("release state: decode: %w", err)
	}
	if err := validateState(&st); err != nil {
		return nil, err
	}
	return &st, nil
}

// SaveState validates and atomically writes state.json with mode 0644.
func SaveState(p Paths, st *State) error {
	if st == nil {
		return fmt.Errorf("release state: nil state")
	}
	if st.Schema == 0 {
		st.Schema = StateSchema
	}
	if err := validateState(st); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("release state: encode: %w", err)
	}
	data = append(data, '\n')
	if err := WriteFileAtomic(p.State(), data, 0o644); err != nil {
		return fmt.Errorf("release state: write: %w", err)
	}
	return nil
}

func validateState(st *State) error {
	if st.Schema != StateSchema {
		return fmt.Errorf("release state: unsupported schema %d", st.Schema)
	}
	for _, ref := range []*ReleaseRef{st.Current, st.Previous, st.Waiting} {
		if err := validateRef("state", ref); err != nil {
			return err
		}
	}
	if t := st.Transaction; t != nil {
		switch t.Kind {
		case "apply", "rollback", "restart":
		default:
			return fmt.Errorf("release state: unknown transaction kind %q", t.Kind)
		}
		if t.To == nil {
			return fmt.Errorf("release state: transaction has no target")
		}
		if t.Attempts < 0 {
			return fmt.Errorf("release state: negative transaction attempts")
		}
		if err := validateRef("transaction.from", t.From); err != nil {
			return err
		}
		if err := validateRef("transaction.to", t.To); err != nil {
			return err
		}
	}
	if lr := st.LastResult; lr != nil {
		if err := validateRef("last_result.release", lr.Release); err != nil {
			return err
		}
	}
	return nil
}

func validateRef(where string, ref *ReleaseRef) error {
	if ref == nil {
		return nil
	}
	if !ValidReleaseID(ref.ID) {
		return fmt.Errorf("release state: %s has invalid release id %q", where, ref.ID)
	}
	return nil
}
