package ops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ammunoz/peekaboo/internal/audit"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/store"
)

// Config configures the service-side Operations manager.
type Config struct {
	Store       *store.Store
	Hub         *hub.Hub
	SocketPath  string
	AdaptersDir string
	Now         func() time.Time
	Client      *Client
}

// Manager orchestrates operator actions: adapter availability, previews, job
// records and calls to the root helper.
type Manager struct {
	st          *store.Store
	hub         *hub.Hub
	client      *Client
	adaptersDir string
	now         func() time.Time
	audit       *audit.Writer

	mu         sync.Mutex
	probeCache map[string]ProbeSnapshot
}

// New creates a Manager.
func New(cfg Config) *Manager {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	client := cfg.Client
	if client == nil {
		client = NewClient(cfg.SocketPath)
	}
	return &Manager{
		st:          cfg.Store,
		hub:         cfg.Hub,
		client:      client,
		adaptersDir: cfg.AdaptersDir,
		now:         now,
		audit:       audit.New(cfg.Store).WithClock(now),
		probeCache:  map[string]ProbeSnapshot{},
	}
}

// Meta carries the request identity for audit records.
type Meta struct {
	Actor     string
	Role      string
	Remote    string
	RequestID string
}

func (m *Manager) nowMS() int64 { return m.now().UnixMilli() }

func probeKey(gameID, serverID string) string { return gameID + "\x00" + serverID }

// HelperAvailable reports whether the helper socket can be reached.
func (m *Manager) HelperAvailable(ctx context.Context) bool {
	return m.client != nil && m.client.Available(ctx)
}

// Adapter loads the registered adapter for (game, server), mapping trust and
// validation failures to structured errors.
func (m *Manager) Adapter(gameID, serverID string) (*Adapter, *OpError) {
	if m.adaptersDir == "" {
		return nil, &OpError{Code: "adapter_not_registered", Message: "no adapters directory configured", Status: 409}
	}
	a, err := LoadAdapterSyntax(m.adaptersDir, gameID, serverID)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, &OpError{Code: "adapter_not_registered", Message: "adapter is not registered for this server", Status: 409}
		case errors.Is(err, ErrAdapterUntrusted):
			return nil, &OpError{Code: "adapter_untrusted", Message: err.Error(), Status: 409}
		case errors.Is(err, ErrAdapterInvalid):
			return nil, &OpError{Code: "adapter_invalid", Message: err.Error(), Status: 409}
		default:
			return nil, &OpError{Code: "adapter_invalid", Message: err.Error(), Status: 409}
		}
	}
	return a, nil
}

func (m *Manager) serverKind(ctx context.Context, gameID, serverID string) string {
	if m.st == nil {
		return ""
	}
	srv, err := m.st.GetServer(ctx, gameID, serverID)
	if err == nil && srv.Kind != "" {
		return srv.Kind
	}
	if m.hub != nil {
		if snap, ok := m.hub.Snapshot(gameID, serverID); ok {
			return snap.Kind
		}
	}
	return ""
}

// resolveServer verifies the server exists, is dedicated, and has an adapter.
func (m *Manager) resolveServer(ctx context.Context, gameID, serverID string) (*store.Server, *Adapter, *OpError) {
	if strings.TrimSpace(serverID) == "" {
		return nil, nil, &OpError{Code: "invalid_server", Message: "server_id is required", Status: 400}
	}
	if !ValidServerID(serverID) {
		return nil, nil, &OpError{Code: "invalid_server", Message: "invalid server_id", Status: 400}
	}
	if m.st == nil {
		return nil, nil, &OpError{Code: "internal_error", Message: "store unavailable", Status: 500}
	}
	srv, err := m.st.GetServer(ctx, gameID, serverID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, &OpError{Code: "not_found", Message: "unknown server", Status: 404}
		}
		return nil, nil, &OpError{Code: "internal_error", Message: "load server", Status: 500}
	}
	kind := srv.Kind
	if kind == "" {
		kind = m.serverKind(ctx, gameID, serverID)
		srv.Kind = kind
	}
	if kind != "dedicated" {
		return nil, nil, &OpError{Code: "not_dedicated", Message: "operations require a dedicated server", Status: 409}
	}
	adapter, oerr := m.Adapter(gameID, serverID)
	if oerr != nil {
		return nil, nil, oerr
	}
	return srv, adapter, nil
}

// ChooseServer picks the first dedicated server with a working adapter,
// otherwise returns the first broken adapter's error.
func (m *Manager) ChooseServer(ctx context.Context, gameID string) (string, *OpError) {
	if m.st == nil {
		return "", &OpError{Code: "internal_error", Message: "store unavailable", Status: 500}
	}
	servers, err := m.st.ListServers(ctx, gameID)
	if err != nil {
		return "", &OpError{Code: "internal_error", Message: "list servers", Status: 500}
	}
	var broken *OpError
	for _, srv := range servers {
		kind := srv.Kind
		if kind == "" {
			kind = m.serverKind(ctx, gameID, srv.ServerID)
		}
		if kind != "dedicated" {
			continue
		}
		if _, oerr := m.Adapter(gameID, srv.ServerID); oerr == nil {
			return srv.ServerID, nil
		} else if broken == nil && oerr.Code != "adapter_not_registered" {
			broken = oerr
		}
	}
	if broken != nil {
		return "", broken
	}
	return "", &OpError{Code: "adapter_not_registered", Message: "no dedicated server has a registered adapter", Status: 409}
}

func (m *Manager) adapterFileExists(gameID, serverID string) bool {
	if m.adaptersDir == "" {
		return false
	}
	_, err := os.Lstat(AdapterPath(m.adaptersDir, gameID, serverID))
	return err == nil
}

// HasDedicatedAdapter reports whether a game has any dedicated server with an
// adapter file, even if that file fails to load (used for /nav Operations
// screen visibility).
func (m *Manager) HasDedicatedAdapter(ctx context.Context, gameID string) bool {
	if m.st == nil {
		return false
	}
	servers, err := m.st.ListServers(ctx, gameID)
	if err != nil {
		return false
	}
	for _, srv := range servers {
		kind := srv.Kind
		if kind == "" {
			kind = m.serverKind(ctx, gameID, srv.ServerID)
		}
		if kind != "dedicated" {
			continue
		}
		if m.adapterFileExists(gameID, srv.ServerID) {
			return true
		}
	}
	return false
}

// holdState reads the hold state through the helper status action when the
// helper is reachable, then falls back to a local read-only check. An older
// helper answers unknown_action, which uses the same local fallback. A local
// check whose folder is not visible reports Unknown rather than "not held".
func (m *Manager) holdState(ctx context.Context, adapter *Adapter, gameID, serverID, actor string) HoldState {
	if adapter == nil || !adapter.HoldCapable() {
		return HoldState{}
	}
	if m.client != nil && m.client.Available(ctx) {
		cctx, cancel := context.WithTimeout(ctx, StatusTimeout)
		resp, err := m.client.Status(cctx, gameID, serverID, actor)
		cancel()
		if err == nil && resp != nil {
			if resp.OK && resp.Result != nil && resp.Result.HoldSupported != nil {
				st := HoldState{
					Supported: *resp.Result.HoldSupported,
					Held:      resp.Result.Hold,
					Unknown:   resp.Result.HoldUnknown,
					Error:     resp.Result.HoldError,
					Actor:     resp.Result.HoldActor,
					Reason:    resp.Result.HoldReason,
					At:        resp.Result.HoldAt,
				}
				if !st.Supported {
					st.Held = nil
				}
				return st
			}
			if !resp.OK && resp.Error != "unknown_action" {
				msg := resp.Message
				if msg == "" {
					msg = resp.Error
				}
				return HoldState{Supported: true, Unknown: true, Error: msg}
			}
		}
	}
	return ReadHoldState(adapter)
}

func (m *Manager) probeViaHelper(ctx context.Context, adapter *Adapter, gameID, serverID, actor string) (*Probe, *OpError) {
	if len(adapter.Probe) == 0 {
		return nil, &OpError{Code: "unsupported_action", Message: "probe is not configured"}
	}
	if m.client == nil || !m.client.Available(ctx) {
		return nil, &OpError{Code: "helper_unavailable", Message: "helper socket is not available", Status: 503}
	}
	if actor == "" {
		actor = "peekaboo"
	}
	req := Request{
		ID:       "probe-" + randomHex(8),
		GameID:   gameID,
		ServerID: serverID,
		Action:   ActionProbe,
		Actor:    actor,
	}
	cctx, cancel := context.WithTimeout(ctx, ProbeTimeout+5*time.Second)
	defer cancel()
	resp, err := m.client.SendRequest(cctx, req)
	if err != nil {
		var oe *OpError
		if errors.As(err, &oe) {
			return nil, oe
		}
		return nil, &OpError{Code: "helper_unavailable", Message: err.Error(), Status: 503}
	}
	if !resp.OK {
		return nil, &OpError{Code: resp.Error, Message: resp.Message, Blockers: resp.Blockers}
	}
	if resp.Result == nil || resp.Result.Probe == nil {
		return nil, &OpError{Code: "probe_failed", Message: "helper returned no probe result"}
	}
	m.storeProbe(gameID, serverID, *resp.Result.Probe)
	return resp.Result.Probe, nil
}

func (m *Manager) storeProbe(gameID, serverID string, p Probe) {
	m.mu.Lock()
	m.probeCache[probeKey(gameID, serverID)] = ProbeSnapshot{At: m.nowMS(), Probe: p}
	m.mu.Unlock()
}

func (m *Manager) cachedProbe(gameID, serverID string) *ProbeSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	if snap, ok := m.probeCache[probeKey(gameID, serverID)]; ok {
		return &snap
	}
	return nil
}

func probeSnapshotJSON(snap *ProbeSnapshot) any {
	if snap == nil {
		return nil
	}
	return map[string]any{
		"at":       snap.At,
		"unit":     snap.Probe.Unit,
		"version":  snap.Probe.Version,
		"drained":  snap.Probe.Drained,
		"pending":  snap.Probe.Pending,
		"previous": snap.Probe.Previous,
		"detail":   snap.Probe.Detail,
	}
}

// --- overview ---

// Overview is the GET /ops response payload.
type Overview struct {
	GameID          string       `json:"game_id"`
	ServerID        string       `json:"server_id"`
	HelperAvailable bool         `json:"helper_available"`
	Capabilities    Capabilities `json:"capabilities"`
	Hold            *bool        `json:"hold"`
	HoldUnknown     bool         `json:"hold_unknown,omitempty"`
	HoldError       string       `json:"hold_error,omitempty"`
	HoldActor       string       `json:"hold_actor,omitempty"`
	HoldReason      string       `json:"hold_reason,omitempty"`
	HoldAt          int64        `json:"hold_at,omitempty"`
	LastProbe       any          `json:"last_probe"`
	RecentJobs      []JobView    `json:"recent_jobs"`
}

// GetOverview builds the Operations state for one server.
func (m *Manager) GetOverview(ctx context.Context, gameID, serverID string) (*Overview, *OpError) {
	if serverID == "" {
		picked, oerr := m.ChooseServer(ctx, gameID)
		if oerr != nil {
			return nil, oerr
		}
		serverID = picked
	}
	_, adapter, oerr := m.resolveServer(ctx, gameID, serverID)
	if oerr != nil {
		return nil, oerr
	}
	available := m.HelperAvailable(ctx)
	hold := m.holdState(ctx, adapter, gameID, serverID, "peekaboo")
	if available && len(adapter.Probe) > 0 {
		_, _ = m.probeViaHelper(ctx, adapter, gameID, serverID, "peekaboo")
	}
	out := &Overview{
		GameID:          gameID,
		ServerID:        serverID,
		HelperAvailable: available,
		Capabilities:    adapter.Capabilities(),
		Hold:            hold.Held,
		HoldUnknown:     hold.Unknown,
		HoldError:       hold.Error,
		HoldActor:       hold.Actor,
		HoldReason:      hold.Reason,
		HoldAt:          hold.At,
		LastProbe:       probeSnapshotJSON(m.cachedProbe(gameID, serverID)),
		RecentJobs:      []JobView{},
	}
	if m.st != nil {
		rows, err := m.st.ListOpsJobs(ctx, gameID, serverID, 20)
		if err == nil {
			for _, r := range rows {
				out.RecentJobs = append(out.RecentJobs, jobViewFromRow(r))
			}
		}
	}
	return out, nil
}

// --- preview ---

// WillSummary is the argv-free summary of what a previewed action would do.
type WillSummary struct {
	Action            string `json:"action"`
	Mutating          bool   `json:"mutating"`
	Force             bool   `json:"force"`
	NeedsHold         bool   `json:"needs_hold"`
	NeedsDrained      bool   `json:"needs_drained"`
	RequiresNoPending bool   `json:"requires_no_pending"`
	RequiresProbe     bool   `json:"requires_probe"`
	TimeoutMS         int64  `json:"timeout_ms"`
}

// PreviewResult is the side-effect-free POST /ops/preview response.
type PreviewResult struct {
	GameID               string      `json:"game_id"`
	ServerID             string      `json:"server_id"`
	Action               string      `json:"action"`
	Force                bool        `json:"force"`
	Allowed              bool        `json:"allowed"`
	Blockers             []string    `json:"blockers"`
	Probe                *Probe      `json:"probe"`
	Will                 WillSummary `json:"will"`
	RequiresConfirmation string      `json:"requires_confirmation"`
	ConfirmPhrase        string      `json:"confirm_phrase"`
}

func (m *Manager) auditDenied(meta Meta, action, gameID, serverID, target string, params map[string]any, code string) {
	if params == nil {
		params = map[string]any{}
	}
	if code != "" {
		params["reason"] = code
	}
	_ = m.audit.Write(context.Background(), audit.Entry{
		Actor:     firstNonEmpty(meta.Actor, "unknown"),
		Role:      firstNonEmpty(meta.Role, "none"),
		Action:    action,
		GameID:    gameID,
		ServerID:  serverID,
		Target:    target,
		Params:    params,
		Result:    "denied",
		Remote:    meta.Remote,
		RequestID: meta.RequestID,
	})
}

func (m *Manager) auditEvent(meta Meta, action, gameID, serverID, target string, params map[string]any, result string) {
	if params == nil {
		params = map[string]any{}
	}
	_ = m.audit.Write(context.Background(), audit.Entry{
		Actor:     firstNonEmpty(meta.Actor, "unknown"),
		Role:      firstNonEmpty(meta.Role, "none"),
		Action:    action,
		GameID:    gameID,
		ServerID:  serverID,
		Target:    target,
		Params:    params,
		Result:    result,
		Remote:    meta.Remote,
		RequestID: meta.RequestID,
	})
}

func firstNonEmpty(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func dedupBlockers(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, b := range in {
		if b == "" || seen[b] {
			continue
		}
		seen[b] = true
		out = append(out, b)
	}
	return out
}

// Preview evaluates blockers and confirmation requirements without changing
// state. It runs the adapter probe via the helper when configured.
func (m *Manager) Preview(ctx context.Context, meta Meta, gameID, serverID, action string, force bool) (*PreviewResult, *OpError) {
	deny := func(oe *OpError) (*PreviewResult, *OpError) {
		m.auditDenied(meta, "ops.preview", gameID, serverID, action, map[string]any{
			"action": action, "force": force, "blockers": oe.Blockers,
		}, oe.Code)
		oe.Audited = true
		return nil, oe
	}
	if !ValidAction(action) {
		return deny(&OpError{Code: "invalid_action", Message: "unknown action", Status: 400})
	}
	_, adapter, oerr := m.resolveServer(ctx, gameID, serverID)
	if oerr != nil {
		return deny(oerr)
	}
	if !m.HelperAvailable(ctx) {
		return deny(&OpError{Code: "helper_unavailable", Message: "helper socket is not available", Status: 503})
	}
	res := &PreviewResult{
		GameID:   gameID,
		ServerID: serverID,
		Action:   action,
		Force:    force,
		Blockers: []string{},
		Will: WillSummary{
			Action:   action,
			Mutating: IsMutating(action),
			Force:    force,
		},
	}
	blockers := []string{}
	var act Action
	haveAct := false
	switch action {
	case ActionProbe:
		if len(adapter.Probe) == 0 {
			blockers = append(blockers, "unsupported")
		}
		res.Will.TimeoutMS = ProbeTimeout.Milliseconds()
	case ActionHoldSet, ActionHoldClear:
		if !adapter.HoldCapable() {
			blockers = append(blockers, "hold_unsupported")
		}
	default:
		if a, ok := adapter.Actions[action]; ok {
			act = a
			haveAct = true
		} else {
			blockers = append(blockers, "unsupported")
		}
	}
	if haveAct {
		res.Will.NeedsHold = act.NeedsHold
		res.Will.NeedsDrained = act.NeedsDrained
		res.Will.RequiresNoPending = act.RequiresNoPending
		res.Will.TimeoutMS = act.Timeout.Milliseconds()
		if force && !act.AllowForce {
			blockers = append(blockers, "force_not_allowed")
		}
		if act.NeedsHold {
			if !adapter.HoldCapable() {
				blockers = append(blockers, "hold_unsupported")
			} else {
				st := m.holdState(ctx, adapter, gameID, serverID, firstNonEmpty(meta.Actor, "peekaboo"))
				if st.Unknown {
					blockers = append(blockers, "hold_unknown")
				} else if st.Held == nil || !*st.Held {
					blockers = append(blockers, "hold_not_set")
				}
			}
		}
	}
	needProbe := false
	if haveAct {
		needProbe = act.RequiresNoPending || (act.NeedsDrained && !(force && act.AllowForce))
	}
	if needProbe && len(adapter.Probe) == 0 {
		blockers = append(blockers, "probe_required")
	}
	res.Will.RequiresProbe = needProbe || action == ActionProbe
	if len(adapter.Probe) > 0 {
		p, perr := m.probeViaHelper(ctx, adapter, gameID, serverID, firstNonEmpty(meta.Actor, "peekaboo"))
		if perr != nil {
			if perr.Code == "helper_unavailable" {
				return deny(perr)
			}
			if needProbe || action == ActionProbe {
				blockers = append(blockers, "probe_failed")
			}
		} else if p != nil {
			res.Probe = p
			if needProbe {
				if act.RequiresNoPending && PendingNonEmpty(p.Pending) {
					blockers = append(blockers, "pending")
				}
				if act.NeedsDrained && !(force && act.AllowForce) && !p.Drained {
					blockers = append(blockers, "not_drained")
				}
			}
		}
	}
	res.Blockers = dedupBlockers(blockers)
	res.Allowed = len(res.Blockers) == 0
	phrase := ConfirmPhrase(action, force)
	if phrase != "" {
		res.RequiresConfirmation = "typed"
		res.ConfirmPhrase = phrase
	} else {
		res.RequiresConfirmation = "none"
	}
	if !res.Allowed {
		m.auditDenied(meta, "ops.preview", gameID, serverID, action, map[string]any{
			"action": action, "force": force, "blockers": res.Blockers,
		}, "blocked")
	}
	return res, nil
}

// --- jobs ---

// JobView is the JSON representation of an ops job row.
type JobView struct {
	JobID          string `json:"job_id"`
	GameID         string `json:"game_id"`
	ServerID       string `json:"server_id"`
	Action         string `json:"action"`
	Force          bool   `json:"force"`
	Reason         string `json:"reason"`
	RequestedBy    string `json:"requested_by"`
	State          string `json:"state"`
	Result         any    `json:"result"`
	Error          string `json:"error,omitempty"`
	RequestedAt    int64  `json:"requested_at"`
	CompletedAt    *int64 `json:"completed_at"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

func jobViewFromRow(r store.OpsJobRow) JobView {
	res := any(map[string]any{})
	if strings.TrimSpace(r.Result) != "" {
		var v any
		if err := json.Unmarshal([]byte(r.Result), &v); err == nil {
			res = v
		} else {
			res = map[string]any{"raw": r.Result}
		}
	}
	errCode := ""
	if m, ok := res.(map[string]any); ok {
		if s, ok := m["error"].(string); ok {
			errCode = s
		}
	}
	return JobView{
		JobID:          r.JobID,
		GameID:         r.GameID,
		ServerID:       r.ServerID,
		Action:         r.Action,
		Force:          r.Force,
		Reason:         r.Reason,
		RequestedBy:    r.RequestedBy,
		State:          r.State,
		Result:         res,
		Error:          errCode,
		RequestedAt:    r.RequestedAt,
		CompletedAt:    r.CompletedAt,
		IdempotencyKey: r.IdempotencyKey,
	}
}

// GetJob returns one job row for a game.
func (m *Manager) GetJob(ctx context.Context, gameID, jobID string) (JobView, *OpError) {
	if m.st == nil {
		return JobView{}, &OpError{Code: "internal_error", Message: "store unavailable", Status: 500}
	}
	row, err := m.st.GetOpsJob(ctx, gameID, jobID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return JobView{}, &OpError{Code: "not_found", Message: "job not found", Status: 404}
		}
		return JobView{}, &OpError{Code: "internal_error", Message: "load job", Status: 500}
	}
	return jobViewFromRow(*row), nil
}

// ExecuteRequest is the POST /ops body after decoding.
type ExecuteRequest struct {
	ServerID       string
	Action         string
	Force          bool
	Reason         string
	ConfirmPhrase  string
	IdempotencyKey string
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func actionTimeout(a *Adapter, action string) time.Duration {
	switch action {
	case ActionProbe:
		return ProbeTimeout
	case ActionHoldSet, ActionHoldClear:
		return 10 * time.Second
	}
	if a != nil {
		if act, ok := a.Actions[action]; ok && act.Timeout > 0 {
			return act.Timeout
		}
	}
	return DefaultTimeout
}

// Execute validates an operator action, records the job, calls the helper
// synchronously and stores/audits the outcome.
func (m *Manager) Execute(ctx context.Context, meta Meta, gameID string, req ExecuteRequest) (JobView, bool, *OpError) {
	deny := func(oe *OpError) (JobView, bool, *OpError) {
		m.auditDenied(meta, "ops.action", gameID, req.ServerID, req.Action, map[string]any{
			"action": req.Action, "force": req.Force, "reason": req.Reason,
			"idempotency_key": req.IdempotencyKey,
		}, oe.Code)
		oe.Audited = true
		return JobView{}, false, oe
	}
	if !ValidAction(req.Action) {
		return deny(&OpError{Code: "invalid_action", Message: "unknown action", Status: 400})
	}
	if !ValidServerID(strings.TrimSpace(req.ServerID)) {
		return deny(&OpError{Code: "invalid_server", Message: "invalid server_id", Status: 400})
	}
	reason := strings.TrimSpace(req.Reason)
	if IsMutating(req.Action) {
		if reason == "" {
			return deny(&OpError{Code: "reason_required", Message: "a reason is required for this action", Status: 400})
		}
		if utf8.RuneCountInString(reason) > 200 {
			return deny(&OpError{Code: "invalid_reason", Message: "reason must be at most 200 characters", Status: 400})
		}
	} else if utf8.RuneCountInString(reason) > 200 {
		return deny(&OpError{Code: "invalid_reason", Message: "reason must be at most 200 characters", Status: 400})
	}
	if phrase := ConfirmPhrase(req.Action, req.Force); phrase != "" && req.ConfirmPhrase != phrase {
		return deny(&OpError{Code: "confirmation_required", Message: "confirm_phrase must equal " + phrase, Status: 400})
	}
	if len(req.IdempotencyKey) > 128 {
		return deny(&OpError{Code: "invalid_idempotency_key", Message: "idempotency_key is too long", Status: 400})
	}
	_, adapter, oerr := m.resolveServer(ctx, gameID, req.ServerID)
	if oerr != nil {
		return deny(oerr)
	}
	if req.IdempotencyKey != "" && m.st != nil {
		if existing, err := m.st.GetOpsJobByIdempotency(ctx, gameID, req.ServerID, req.IdempotencyKey); err == nil {
			return jobViewFromRow(*existing), true, nil
		}
	}
	// Adapter capability check.
	blockers := []string{}
	switch req.Action {
	case ActionProbe:
		if len(adapter.Probe) == 0 {
			blockers = append(blockers, "unsupported")
		}
	case ActionHoldSet, ActionHoldClear:
		if !adapter.HoldCapable() {
			blockers = append(blockers, "hold_unsupported")
		}
	default:
		if _, ok := adapter.Actions[req.Action]; !ok {
			blockers = append(blockers, "unsupported")
		}
	}
	if len(blockers) > 0 {
		return deny(&OpError{Code: "preconditions_failed", Message: "action is not available for this adapter",
			Blockers: blockers, Status: 409})
	}
	if !m.HelperAvailable(ctx) {
		return deny(&OpError{Code: "helper_unavailable", Message: "helper socket is not available", Status: 503})
	}

	nowMS := m.nowMS()
	jobID := "job_" + randomHex(8)
	row := store.OpsJobRow{
		JobID: jobID, GameID: gameID, ServerID: req.ServerID, Action: req.Action,
		Force: req.Force, Reason: reason, RequestedBy: meta.Actor,
		State: "pending", Result: "{}", RequestedAt: nowMS,
		IdempotencyKey: req.IdempotencyKey,
	}
	if err := m.st.InsertOpsJob(ctx, row); err != nil {
		if req.IdempotencyKey != "" && strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
			if existing, gerr := m.st.GetOpsJobByIdempotency(ctx, gameID, req.ServerID, req.IdempotencyKey); gerr == nil {
				return jobViewFromRow(*existing), true, nil
			}
		}
		return deny(&OpError{Code: "internal_error", Message: "create job", Status: 500})
	}
	m.auditEvent(meta, "ops.request", gameID, req.ServerID, jobID, map[string]any{
		"job_id": jobID, "action": req.Action, "force": req.Force, "reason": reason,
		"idempotency_key": req.IdempotencyKey,
	}, "ok")
	m.publishJob(ctx, row, "pending")
	_ = m.st.UpdateOpsJobState(ctx, gameID, jobID, "running", "{}", nil)
	row.State = "running"
	m.publishJob(ctx, row, "running")

	timeout := actionTimeout(adapter, req.Action) + 5*time.Second
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	bgctx := context.WithoutCancel(ctx)
	resp, err := m.client.SendRequest(cctx, Request{
		ID: jobID, GameID: gameID, ServerID: req.ServerID, Action: req.Action,
		Force: req.Force, Reason: reason, Actor: meta.Actor,
	})
	if err != nil {
		oe := &OpError{Code: "helper_unavailable", Message: err.Error(), Status: 503}
		var e *OpError
		if errors.As(err, &e) {
			oe.Code, oe.Message, oe.Status = e.Code, e.Message, e.Status
		}
		if oe.Code == "helper_timeout" {
			oe.Status = 504
		}
		resultJSON, _ := json.Marshal(map[string]any{"ok": false, "error": oe.Code, "message": oe.Message})
		m.finishJob(bgctx, gameID, jobID, "failed", string(resultJSON))
		m.auditEvent(meta, "ops.outcome", gameID, req.ServerID, jobID, map[string]any{
			"job_id": jobID, "action": req.Action, "state": "failed", "error": oe.Code,
		}, "error")
		oe.Audited = true
		view, _ := m.GetJob(bgctx, gameID, jobID)
		return view, false, oe
	}

	if resp.OK {
		resultMap := map[string]any{"ok": true}
		if resp.Result != nil {
			resultMap["result"] = resp.Result
		}
		resultJSON, _ := json.Marshal(resultMap)
		m.finishJob(bgctx, gameID, jobID, "succeeded", string(resultJSON))
		m.auditEvent(meta, "ops.outcome", gameID, req.ServerID, jobID, map[string]any{
			"job_id": jobID, "action": req.Action, "state": "succeeded",
		}, "ok")
		if resp.Result != nil && resp.Result.Probe != nil {
			m.storeProbe(gameID, req.ServerID, *resp.Result.Probe)
		}
		view, _ := m.GetJob(bgctx, gameID, jobID)
		return view, false, nil
	}

	// Helper refused or failed the action.
	resultMap := map[string]any{
		"ok": false, "error": resp.Error, "message": resp.Message,
	}
	if len(resp.Blockers) > 0 {
		resultMap["blockers"] = resp.Blockers
	}
	if resp.Result != nil {
		resultMap["result"] = resp.Result
	}
	resultJSON, _ := json.Marshal(resultMap)
	m.finishJob(bgctx, gameID, jobID, "failed", string(resultJSON))
	auditResult := "error"
	oe := &OpError{Code: resp.Error, Message: resp.Message, Blockers: resp.Blockers}
	switch resp.Error {
	case "preconditions_failed":
		oe.Status = 409
		auditResult = "denied"
	case "unsupported_action":
		oe.Code = "preconditions_failed"
		oe.Status = 409
		if len(oe.Blockers) == 0 {
			oe.Blockers = []string{"unsupported"}
		}
		auditResult = "denied"
	case "hold_unsupported":
		oe.Code = "preconditions_failed"
		oe.Status = 409
		if len(oe.Blockers) == 0 {
			oe.Blockers = []string{"hold_unsupported"}
		}
		auditResult = "denied"
	case "rate_limited":
		oe.Status = 429
		auditResult = "denied"
	case "adapter_not_found", "adapter_invalid", "adapter_untrusted":
		oe.Status = 409
		auditResult = "denied"
	case "audit_failed":
		oe.Status = 500
		auditResult = "error"
	default:
		// timeout, exec_failed, probe_failed, hold_failed: action executed and failed.
		oe.Status = 200
		auditResult = "error"
	}
	m.auditEvent(meta, "ops.outcome", gameID, req.ServerID, jobID, map[string]any{
		"job_id": jobID, "action": req.Action, "state": "failed", "error": resp.Error,
		"blockers": resp.Blockers,
	}, auditResult)
	oe.Audited = true
	view, _ := m.GetJob(bgctx, gameID, jobID)
	return view, false, oe
}

func (m *Manager) finishJob(ctx context.Context, gameID, jobID, state, result string) {
	_ = m.st.FinishOpsJob(ctx, gameID, jobID, state, result, m.nowMS())
	if view, oerr := m.GetJob(ctx, gameID, jobID); oerr == nil {
		m.publishJob(ctx, store.OpsJobRow{
			JobID: view.JobID, GameID: view.GameID, ServerID: view.ServerID,
			Action: view.Action, Force: view.Force, Reason: view.Reason,
			RequestedBy: view.RequestedBy, State: view.State, RequestedAt: view.RequestedAt,
			CompletedAt: view.CompletedAt,
		}, view.State)
	}
}

func (m *Manager) publishJob(_ context.Context, row store.OpsJobRow, state string) {
	if m.hub == nil {
		return
	}
	m.hub.Publish(hub.Event{
		Type:     "ops",
		GameID:   row.GameID,
		ServerID: row.ServerID,
		At:       m.nowMS(),
		Data: map[string]any{
			"job_id": row.JobID, "game_id": row.GameID, "server_id": row.ServerID,
			"action": row.Action, "force": row.Force, "reason": row.Reason,
			"requested_by": row.RequestedBy, "state": state, "requested_at": row.RequestedAt,
		},
	})
}
