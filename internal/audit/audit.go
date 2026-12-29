// Package audit appends entries to the store's append-only audit_log.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/store"
)

// Reserved parameter keys used to carry request metadata in the existing
// audit_log schema (which has no remote/request_id columns).
const (
	ParamRemote    = "_remote"
	ParamRequestID = "_request_id"
)

// Entry is one audit event. Params may be any JSON-marshalable value; nil is
// stored as {}.
type Entry struct {
	At        int64
	Actor     string
	Role      string
	Action    string
	GameID    string
	ServerID  string
	Target    string
	Params    any
	Result    string // ok | denied | error
	Remote    string
	RequestID string
}

// Writer appends audit entries through the store.
type Writer struct {
	st  *store.Store
	now func() time.Time
}

// New returns a Writer backed by st.
func New(st *store.Store) *Writer {
	return &Writer{st: st, now: time.Now}
}

// WithClock overrides the clock (tests).
func (w *Writer) WithClock(now func() time.Time) *Writer {
	if now != nil {
		w.now = now
	}
	return w
}

// Write stores e. Remote and RequestID are merged into the params object under
// reserved keys so the baseline schema stays unchanged.
func (w *Writer) Write(ctx context.Context, e Entry) error {
	if w == nil || w.st == nil {
		return nil
	}
	if strings.TrimSpace(e.Actor) == "" {
		e.Actor = "anonymous"
	}
	if strings.TrimSpace(e.Role) == "" {
		e.Role = "none"
	}
	switch e.Result {
	case "", "ok", "denied", "error":
	default:
		return fmt.Errorf("audit: invalid result %q", e.Result)
	}
	if e.At == 0 {
		e.At = w.now().UnixMilli()
	}
	params, err := marshalParams(e.Params)
	if err != nil {
		return err
	}
	if e.Remote != "" {
		params[ParamRemote] = e.Remote
	}
	if e.RequestID != "" {
		params[ParamRequestID] = e.RequestID
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("audit: encode params: %w", err)
	}
	return w.st.InsertAudit(ctx, store.AuditEntry{
		At:       e.At,
		Actor:    e.Actor,
		Role:     e.Role,
		Action:   e.Action,
		GameID:   e.GameID,
		ServerID: e.ServerID,
		Target:   e.Target,
		Params:   string(raw),
		Result:   e.Result,
	})
}

func marshalParams(v any) (map[string]any, error) {
	if v == nil {
		return map[string]any{}, nil
	}
	switch p := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(p))
		for k, v := range p {
			out[k] = v
		}
		return out, nil
	case json.RawMessage:
		var out map[string]any
		if len(p) == 0 {
			return map[string]any{}, nil
		}
		if err := json.Unmarshal(p, &out); err != nil || out == nil {
			return map[string]any{"value": p}, nil
		}
		return out, nil
	case string:
		if strings.TrimSpace(p) == "" {
			return map[string]any{}, nil
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(p), &out); err == nil && out != nil {
			return out, nil
		}
		return map[string]any{"value": p}, nil
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("audit: encode params: %w", err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil || out == nil {
			return map[string]any{"value": json.RawMessage(raw)}, nil
		}
		return out, nil
	}
}

// RemoteHost extracts the host part from r.RemoteAddr (no port).
func RemoteHost(r *http.Request) string {
	if r == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// SplitReserved removes the reserved remote/request_id keys from stored params
// JSON and returns the remaining params value together with the metadata.
func SplitReserved(raw string) (params any, remote, requestID string) {
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}, "", ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil || obj == nil {
		return raw, "", ""
	}
	if v, ok := obj[ParamRemote].(string); ok {
		remote = v
		delete(obj, ParamRemote)
	}
	if v, ok := obj[ParamRequestID].(string); ok {
		requestID = v
		delete(obj, ParamRequestID)
	}
	return obj, remote, requestID
}
