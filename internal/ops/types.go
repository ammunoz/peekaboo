// Package ops implements the root helper protocol (peekaboo-ctl), adapter
// configuration, scripted action execution, the hold contract, and the
// service-side Operations client and job orchestration.
package ops

import (
	"fmt"
	"strings"
	"time"
)

// Default paths.
const (
	DefaultHelperSocket = "/run/peekaboo-ctl/control.sock"
	DefaultAdaptersDir  = "/etc/peekaboo/adapters.d"
)

// Actions accepted by the helper. No other action name is valid.
const (
	ActionRestart        = "restart"
	ActionApplyPending   = "apply_pending"
	ActionRollback       = "rollback"
	ActionDiscardPending = "discard_pending"
	ActionLogs           = "logs"
	ActionProbe          = "probe"
	ActionHoldSet        = "hold_set"
	ActionHoldClear      = "hold_clear"
	ActionStatus         = "status"
)

// MaxRequestBytes is the helper request size cap.
const MaxRequestBytes = 4 * 1024

// Request is one helper socket request; it matches
// contracts/helper-request.schema.json exactly.
type Request struct {
	ID       string `json:"id"`
	GameID   string `json:"game_id"`
	ServerID string `json:"server_id"`
	Action   string `json:"action"`
	Force    bool   `json:"force,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Actor    string `json:"actor,omitempty"`
}

// Probe is the JSON contract printed by an adapter probe.
type Probe struct {
	Unit     string `json:"unit"`
	Version  string `json:"version"`
	Drained  bool   `json:"drained"`
	Draining *bool  `json:"draining,omitempty"`
	Pending  any    `json:"pending"`
	Previous string `json:"previous"`
	Detail   string `json:"detail"`
}

// PendingNonEmpty reports whether a probe's pending field is meaningfully
// non-empty (null/empty string/empty list/empty object/false/0 are empty).
func PendingNonEmpty(p any) bool {
	switch v := p.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(v) != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	case bool:
		return v
	case float64:
		return v != 0
	case int:
		return v != 0
	case int64:
		return v != 0
	default:
		return true
	}
}

// Result is the structured outcome of one helper action.
type Result struct {
	ExitCode      int    `json:"exit_code"`
	Stdout        string `json:"stdout,omitempty"`
	Stderr        string `json:"stderr,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
	DurationMS    int64  `json:"duration_ms"`
	Probe         *Probe `json:"probe,omitempty"`
	Hold          *bool  `json:"hold,omitempty"`
	HoldSupported *bool  `json:"hold_supported,omitempty"`
	HoldUnknown   bool   `json:"hold_unknown,omitempty"`
	HoldError     string `json:"hold_error,omitempty"`
	HoldActor     string `json:"hold_actor,omitempty"`
	HoldReason    string `json:"hold_reason,omitempty"`
	HoldAt        int64  `json:"hold_at,omitempty"`
}

// Response is the helper's reply on the socket.
type Response struct {
	ID       string   `json:"id,omitempty"`
	OK       bool     `json:"ok"`
	Action   string   `json:"action,omitempty"`
	Result   *Result  `json:"result,omitempty"`
	Error    string   `json:"error,omitempty"`
	Message  string   `json:"message,omitempty"`
	Blockers []string `json:"blockers,omitempty"`
}

// Capabilities reports which actions an adapter makes available.
type Capabilities struct {
	Restart        bool `json:"restart"`
	ApplyPending   bool `json:"apply_pending"`
	Rollback       bool `json:"rollback"`
	DiscardPending bool `json:"discard_pending"`
	Logs           bool `json:"logs"`
	Probe          bool `json:"probe"`
	Hold           bool `json:"hold"`
}

// ValidAction reports whether action is one of the helper action names.
func ValidAction(a string) bool {
	switch a {
	case ActionRestart, ActionApplyPending, ActionRollback, ActionDiscardPending,
		ActionLogs, ActionProbe, ActionHoldSet, ActionHoldClear, ActionStatus:
		return true
	default:
		return false
	}
}

// IsMutating reports whether an action changes server state.
func IsMutating(a string) bool {
	switch a {
	case ActionRestart, ActionApplyPending, ActionRollback, ActionDiscardPending,
		ActionHoldSet, ActionHoldClear:
		return true
	default:
		return false
	}
}

// HighRisk reports whether an action requires typed confirmation.
// hold_clear only requires it when force is set.
func HighRisk(a string, force bool) bool {
	switch a {
	case ActionRestart, ActionApplyPending, ActionRollback, ActionDiscardPending:
		return true
	case ActionHoldClear:
		return force
	default:
		return false
	}
}

// ConfirmPhrase returns the phrase an operator must type for a high-risk
// action (the upper-case action name), or "" when none is needed.
func ConfirmPhrase(a string, force bool) string {
	if !HighRisk(a, force) {
		return ""
	}
	return strings.ToUpper(a)
}

// OpError is a structured refusal or failure returned by helper or manager
// code. Status is the HTTP status the admin API should use (0 = helper/exec
// failure represented in the job result).
type OpError struct {
	Code     string
	Message  string
	Blockers []string
	Status   int
	Audited  bool
}

func (e *OpError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Code
}

// Errorf builds an OpError.
func Errorf(status int, code, format string, args ...any) *OpError {
	return &OpError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// ProbeSnapshot is a cached probe result with its capture time.
type ProbeSnapshot struct {
	At    int64 `json:"at"`
	Probe Probe `json:"probe"`
}

// AdapterKey identifies an adapter registration.
type AdapterKey struct {
	GameID   string
	ServerID string
}

// DefaultTimeout is used for actions without an explicit timeout.
const DefaultTimeout = 30 * time.Second

// ProbeTimeout bounds one probe execution.
const ProbeTimeout = 5 * time.Second

// StatusTimeout bounds the read-only hold status request.
const StatusTimeout = 3 * time.Second
