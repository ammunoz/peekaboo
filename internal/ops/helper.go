package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

// HelperConfig configures the root helper daemon.
type HelperConfig struct {
	AdaptersDir   string
	AllowedUIDs   []uint32
	Audit         io.Writer
	Now           func() time.Time
	RestartLimit  int
	RestartWindow time.Duration
}

// Helper is the peekaboo-ctl socket daemon.
type Helper struct {
	dir        string
	allowed    map[uint32]bool
	auditOut   io.Writer
	now        func() time.Time
	auditMu    sync.Mutex
	rateMu     sync.Mutex
	restartLog map[AdapterKey][]time.Time
	limit      int
	window     time.Duration
}

// NewHelper creates a Helper. At least one allowed uid should be configured;
// with none, every peer is rejected.
func NewHelper(cfg HelperConfig) *Helper {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	auditOut := cfg.Audit
	if auditOut == nil {
		auditOut = os.Stderr
	}
	limit := cfg.RestartLimit
	if limit <= 0 {
		limit = 3
	}
	window := cfg.RestartWindow
	if window <= 0 {
		window = 5 * time.Minute
	}
	allowed := make(map[uint32]bool, len(cfg.AllowedUIDs))
	for _, u := range cfg.AllowedUIDs {
		allowed[u] = true
	}
	return &Helper{
		dir:        cfg.AdaptersDir,
		allowed:    allowed,
		auditOut:   auditOut,
		now:        now,
		restartLog: map[AdapterKey][]time.Time{},
		limit:      limit,
		window:     window,
	}
}

// Serve accepts connections until ctx is canceled or the listener fails. Each
// connection is handled concurrently.
func (h *Helper) Serve(ctx context.Context, ln net.Listener) error {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go func(c net.Conn) {
			defer c.Close()
			h.HandleConn(c)
		}(conn)
	}
}

// HandleConn serves one request on a Unix-domain connection.
func (h *Helper) HandleConn(conn net.Conn) {
	ucred, err := peerCred(conn)
	if err != nil {
		writeResponse(conn, &Response{OK: false, Error: "forbidden", Message: "peer credentials unavailable"})
		return
	}
	if !h.allowed[ucred.Uid] {
		// Drain the (bounded) request so closing the socket after the refusal
		// does not reset the connection before the peer reads the error.
		_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		_, _ = io.Copy(io.Discard, io.LimitReader(conn, MaxRequestBytes+1))
		writeResponse(conn, &Response{OK: false, Error: "forbidden", Message: "peer uid not allowed"})
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	req, rerr := readOneRequest(conn)
	_ = conn.SetReadDeadline(time.Time{})
	if rerr != nil {
		if rerr.code == "request_too_large" {
			// Drain a bounded amount of the remaining request so the peer's
			// write completes before we send the error and close.
			_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
			_, _ = io.Copy(io.Discard, io.LimitReader(conn, 64*1024))
		}
		writeResponse(conn, &Response{OK: false, Error: rerr.code, Message: rerr.message})
		return
	}
	resp := h.dispatch(ucred.Uid, req)
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	writeResponse(conn, resp)
}

func peerCred(conn net.Conn) (*syscall.Ucred, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return nil, errors.New("not a unix connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return nil, err
	}
	var (
		ucred *syscall.Ucred
		serr  error
	)
	if err := raw.Control(func(fd uintptr) {
		ucred, serr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	if serr != nil {
		return nil, serr
	}
	return ucred, nil
}

type readErr struct {
	code    string
	message string
}

// readOneRequest reads from conn incrementally until one complete strict JSON
// request object is available. It returns as soon as the object is complete
// (the peer need not half-close the socket). More than MaxRequestBytes is
// rejected with request_too_large.
func readOneRequest(conn net.Conn) (*Request, *readErr) {
	data := make([]byte, 0, 256)
	buf := make([]byte, 4096)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			data = append(data, buf[:n]...)
			if len(data) > MaxRequestBytes {
				return nil, &readErr{code: "request_too_large", message: "request exceeds 4 KiB"}
			}
			req, done, derr := tryDecodeRequest(data)
			if done {
				if derr != nil {
					return nil, &readErr{code: "invalid_request", message: derr.Error()}
				}
				return req, nil
			}
		}
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				return nil, &readErr{code: "invalid_request", message: "request read timed out"}
			}
			if errors.Is(err, io.EOF) {
				if len(bytes.TrimSpace(data)) == 0 {
					return nil, &readErr{code: "invalid_request", message: "empty request"}
				}
				// Final attempt on buffered data (e.g. truncated or invalid).
				req, _, derr := tryDecodeRequest(data)
				if req != nil && derr == nil {
					return req, nil
				}
				if derr != nil {
					return nil, &readErr{code: "invalid_request", message: derr.Error()}
				}
				return nil, &readErr{code: "invalid_request", message: "incomplete request"}
			}
			return nil, &readErr{code: "invalid_request", message: "read request: " + err.Error()}
		}
	}
}

// tryDecodeRequest attempts to decode exactly one strict JSON request from
// data. done is true when data contains a complete JSON value (valid or
// syntactically invalid); err is non-nil for invalid input. If data is a valid
// prefix of a JSON object, done is false.
func tryDecodeRequest(data []byte) (req *Request, done bool, err error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var r Request
	if err := dec.Decode(&r); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, false, nil
		}
		var syn *json.SyntaxError
		if errors.As(err, &syn) {
			// A syntax error at the very end may just mean truncated input.
			if int(syn.Offset) >= len(trimmed) {
				return nil, false, nil
			}
			return nil, true, err
		}
		// Type errors or unknown fields are definitive once the value is
		// structurally complete; but a truncated token may also yield these.
		if strings.Contains(err.Error(), "unexpected end of JSON input") {
			return nil, false, nil
		}
		// Could be an incomplete string/number; check if JSON is balanced.
		if !jsonBalanced(trimmed) {
			return nil, false, nil
		}
		return nil, true, err
	}
	// Ensure only whitespace follows the first value in what we have read.
	rest := trimmed[dec.InputOffset():]
	if len(bytes.TrimSpace(rest)) > 0 {
		return nil, true, errors.New("trailing data after request")
	}
	return &r, true, nil
}

// jsonBalanced reports whether b's first JSON object/array is closed.
func jsonBalanced(b []byte) bool {
	depth := 0
	inStr := false
	esc := false
	started := false
	for _, c := range b {
		if inStr {
			if esc {
				esc = false
				continue
			}
			if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{', '[':
			depth++
			started = true
		case '}', ']':
			depth--
			if started && depth == 0 {
				return true
			}
		}
	}
	return false
}

func writeResponse(conn net.Conn, resp *Response) {
	raw, err := json.Marshal(resp)
	if err != nil {
		raw = []byte(`{"ok":false,"error":"internal_error"}`)
	}
	raw = append(raw, '\n')
	_, _ = conn.Write(raw)
}

// auditEntry is one structured helper audit line.
type auditEntry struct {
	Time     string `json:"time"`
	ID       string `json:"id,omitempty"`
	GameID   string `json:"game_id,omitempty"`
	ServerID string `json:"server_id,omitempty"`
	Action   string `json:"action,omitempty"`
	Force    bool   `json:"force,omitempty"`
	Actor    string `json:"actor,omitempty"`
	Reason   string `json:"reason,omitempty"`
	PeerUID  uint32 `json:"peer_uid"`
	Result   string `json:"result"`
	Error    string `json:"error,omitempty"`
}

// AuditPrefix is the journald-style prefix of helper audit lines.
const AuditPrefix = "peekaboo-audit "

func (h *Helper) audit(e auditEntry) error {
	e.Time = h.now().UTC().Format(time.RFC3339Nano)
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	h.auditMu.Lock()
	defer h.auditMu.Unlock()
	_, err = fmt.Fprintf(h.auditOut, "%s%s\n", AuditPrefix, raw)
	return err
}

func auditForReq(req *Request, uid uint32, result, errCode string) auditEntry {
	return auditEntry{
		ID:       req.ID,
		GameID:   req.GameID,
		ServerID: req.ServerID,
		Action:   req.Action,
		Force:    req.Force,
		Actor:    req.Actor,
		Reason:   req.Reason,
		PeerUID:  uid,
		Result:   result,
		Error:    errCode,
	}
}

func validateRequest(req *Request) *Response {
	if req.ID == "" || len(req.ID) > 64 {
		return &Response{ID: req.ID, OK: false, Error: "invalid_request", Message: "id must be 1..64 characters"}
	}
	if !ValidGameID(req.GameID) {
		return &Response{ID: req.ID, OK: false, Error: "invalid_request", Message: "invalid game_id"}
	}
	if !ValidServerID(req.ServerID) {
		return &Response{ID: req.ID, OK: false, Error: "invalid_request", Message: "invalid server_id"}
	}
	if !ValidAction(req.Action) {
		return &Response{ID: req.ID, Action: req.Action, OK: false, Error: "unknown_action", Message: "unknown action"}
	}
	if len(req.Reason) > 500 {
		return &Response{ID: req.ID, Action: req.Action, OK: false, Error: "invalid_request", Message: "reason too long"}
	}
	if len(req.Actor) > 128 {
		return &Response{ID: req.ID, Action: req.Action, OK: false, Error: "invalid_request", Message: "actor too long"}
	}
	return nil
}

func (h *Helper) dispatch(uid uint32, req *Request) *Response {
	if v := validateRequest(req); v != nil {
		_ = h.audit(auditForReq(req, uid, "refused", v.Error))
		return v
	}
	refuse := func(code, msg string, blockers []string) *Response {
		_ = h.audit(auditForReq(req, uid, "refused", code))
		return &Response{
			ID: req.ID, Action: req.Action, OK: false,
			Error: code, Message: msg, Blockers: blockers,
		}
	}
	adapter, err := LoadAdapter(h.dir, req.GameID, req.ServerID)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return refuse("adapter_not_found", "no adapter registered for this game/server", nil)
		case errors.Is(err, ErrAdapterUntrusted):
			return refuse("adapter_untrusted", err.Error(), nil)
		default:
			return refuse("adapter_invalid", err.Error(), nil)
		}
	}
	allowedAudit := func() *Response {
		if aerr := h.audit(auditForReq(req, uid, "allowed", "")); aerr != nil {
			return &Response{ID: req.ID, Action: req.Action, OK: false, Error: "audit_failed", Message: "audit log is not writable"}
		}
		return nil
	}
	outcomeAudit := func(resp *Response) {
		result := "ok"
		code := ""
		if !resp.OK {
			result = "error"
			code = resp.Error
		}
		_ = h.audit(auditForReq(req, uid, result, code))
	}

	switch req.Action {
	case ActionStatus:
		if a := allowedAudit(); a != nil {
			return a
		}
		st := ReadHoldState(adapter)
		supported := st.Supported
		resp := &Response{ID: req.ID, Action: req.Action, OK: true, Result: &Result{
			Hold: st.Held, HoldSupported: &supported, HoldUnknown: st.Unknown,
			HoldError: st.Error, HoldActor: st.Actor, HoldReason: st.Reason, HoldAt: st.At,
		}}
		outcomeAudit(resp)
		return resp

	case ActionProbe:
		if len(adapter.Probe) == 0 {
			return refuse("unsupported_action", "probe is not configured", []string{"unsupported"})
		}
		if a := allowedAudit(); a != nil {
			return a
		}
		p, raw, oerr := RunProbeForAdapter(adapter)
		if oerr != nil {
			resp := &Response{ID: req.ID, Action: req.Action, OK: false, Error: oerr.Code, Message: oerr.Message}
			if raw != nil {
				resp.Result = &Result{
					ExitCode: raw.ExitCode, Stdout: raw.Stdout, Stderr: raw.Stderr,
					Truncated: raw.Truncated, DurationMS: raw.DurationMS,
				}
			}
			outcomeAudit(resp)
			return resp
		}
		resp := &Response{ID: req.ID, Action: req.Action, OK: true, Result: &Result{
			ExitCode: raw.ExitCode, Stdout: raw.Stdout, Stderr: raw.Stderr,
			Truncated: raw.Truncated, DurationMS: raw.DurationMS, Probe: p,
		}}
		outcomeAudit(resp)
		return resp

	case ActionHoldSet, ActionHoldClear:
		if !adapter.HoldCapable() {
			return refuse("hold_unsupported", "hold is not configured for this adapter", []string{"hold_unsupported"})
		}
		if a := allowedAudit(); a != nil {
			return a
		}
		var herr error
		held := req.Action == ActionHoldSet
		if held {
			herr = SetHold(adapter, req.Actor, req.Reason, h.now())
		} else {
			herr = ClearHold(adapter)
			held = false
		}
		if herr != nil {
			resp := &Response{ID: req.ID, Action: req.Action, OK: false, Error: "hold_failed", Message: herr.Error()}
			outcomeAudit(resp)
			return resp
		}
		resp := &Response{ID: req.ID, Action: req.Action, OK: true, Result: &Result{Hold: &held}}
		outcomeAudit(resp)
		return resp
	}

	// Registered adapter actions: logs and mutating actions.
	act, ok := adapter.Actions[req.Action]
	if !ok {
		blocker := "unsupported"
		return refuse("unsupported_action", "action is not configured for this adapter", []string{blocker})
	}

	if req.Action == ActionLogs {
		if a := allowedAudit(); a != nil {
			return a
		}
		resp := h.runConfiguredAction(req, act, MaxLogLines)
		outcomeAudit(resp)
		return resp
	}

	// Mutating actions: preconditions.
	blockers := []string{}
	if req.Force && !act.AllowForce {
		blockers = append(blockers, "force_not_allowed")
	}
	if act.NeedsHold {
		if !adapter.HoldCapable() {
			blockers = append(blockers, "hold_unsupported")
		} else if !holdFileExists(adapter) {
			blockers = append(blockers, "hold_not_set")
		}
	}
	needProbe := act.RequiresNoPending || (act.NeedsDrained && !(req.Force && act.AllowForce))
	var probe *Probe
	if needProbe {
		if len(adapter.Probe) == 0 {
			blockers = append(blockers, "probe_required")
		} else {
			p, _, oerr := RunProbeForAdapter(adapter)
			if oerr != nil {
				return refuse("probe_failed", oerr.Message, nil)
			}
			probe = p
			if act.RequiresNoPending && PendingNonEmpty(probe.Pending) {
				blockers = append(blockers, "pending")
			}
			if act.NeedsDrained && !(req.Force && act.AllowForce) && !probe.Drained {
				blockers = append(blockers, "not_drained")
			}
		}
	}
	if len(blockers) > 0 {
		human := make([]string, 0, len(blockers))
		for _, b := range blockers {
			switch b {
			case "probe_required":
				human = append(human, "probe required")
			case "hold_not_set":
				human = append(human, "hold is not set")
			case "not_drained":
				human = append(human, "server is not drained")
			case "pending":
				human = append(human, "a pending release exists")
			case "force_not_allowed":
				human = append(human, "force is not allowed for this action")
			default:
				human = append(human, strings.ReplaceAll(b, "_", " "))
			}
		}
		return refuse("preconditions_failed", "preconditions failed: "+strings.Join(human, "; "), blockers)
	}
	if req.Action == ActionRestart {
		if !h.takeRestart(AdapterKey{req.GameID, req.ServerID}) {
			return refuse("rate_limited", "restart limit exceeded (3 per 5 minutes)", []string{"rate_limited"})
		}
	}
	if a := allowedAudit(); a != nil {
		return a
	}
	resp := h.runConfiguredAction(req, act, 0)
	outcomeAudit(resp)
	return resp
}

func (h *Helper) runConfiguredAction(req *Request, act Action, maxLines int) *Response {
	res, startErr := RunArgv(act.Argv, act.Timeout, MaxOutputBytes, maxLines)
	result := &Result{
		ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr,
		Truncated: res.Truncated, DurationMS: res.DurationMS,
	}
	if maxLines > 0 {
		if trimmed, cut := trimLogOutput(result.Stdout); cut {
			result.Stdout = trimmed
			result.Truncated = true
		}
	}
	if startErr != nil {
		return &Response{ID: req.ID, Action: req.Action, OK: false,
			Error: "exec_failed", Message: fmt.Sprintf("start action: %v", startErr), Result: result}
	}
	if res.TimedOut {
		return &Response{ID: req.ID, Action: req.Action, OK: false,
			Error: "timeout", Message: fmt.Sprintf("action timed out after %s", act.Timeout), Result: result}
	}
	if res.ExitCode != 0 {
		return &Response{ID: req.ID, Action: req.Action, OK: false,
			Error: "exec_failed", Message: fmt.Sprintf("action exited with code %d", res.ExitCode), Result: result}
	}
	return &Response{ID: req.ID, Action: req.Action, OK: true, Result: result}
}

func (h *Helper) takeRestart(key AdapterKey) bool {
	h.rateMu.Lock()
	defer h.rateMu.Unlock()
	now := h.now()
	cutoff := now.Add(-h.window)
	times := h.restartLog[key]
	kept := times[:0]
	for _, t := range times {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= h.limit {
		h.restartLog[key] = kept
		return false
	}
	kept = append(kept, now)
	h.restartLog[key] = kept
	return true
}
