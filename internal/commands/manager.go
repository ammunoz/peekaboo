package commands

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ammunoz/peekaboo/internal/audit"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

const (
	DefaultResendInterval = 2 * time.Second
	DefaultMaxPending     = 16
	DefaultTicker         = 200 * time.Millisecond
	defaultListLimit      = 50
)

// Error is a structured refusal from the command service; Status maps to an
// HTTP status code in the admin API.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return e.Code
	}
	return e.Code + ": " + e.Message
}

func badRequest(code, msg string) *Error { return &Error{Status: 400, Code: code, Message: msg} }
func forbidden(code, msg string) *Error  { return &Error{Status: 403, Code: code, Message: msg} }
func conflict(code, msg string) *Error   { return &Error{Status: 409, Code: code, Message: msg} }
func tooMany(code, msg string) *Error    { return &Error{Status: 429, Code: code, Message: msg} }
func internalErr(msg string) *Error      { return &Error{Status: 500, Code: "internal_error", Message: msg} }

// Transport delivers a command envelope to a game server connection.
type Transport interface {
	SendCommand(gameID, serverID string, msg CommandMessage) error
}

// CommandMessage is the service-to-game command envelope body.
type CommandMessage struct {
	CommandID  string         `json:"command_id"`
	Name       string         `json:"name"`
	Target     map[string]any `json:"target"`
	Args       map[string]any `json:"args"`
	IssuedAtMS int64          `json:"issued_at_ms"`
	DeadlineMS int64          `json:"deadline_ms"`
	TimeoutMS  int            `json:"timeout_ms"`
	Attempt    int            `json:"attempt"`
}

// Result is an inbound command_result from the game agent.
type Result struct {
	CommandID    string          `json:"command_id"`
	Status       string          `json:"status"`
	Code         string          `json:"code"`
	Message      string          `json:"message"`
	Data         json.RawMessage `json:"data,omitempty"`
	FinishedAtMS int64           `json:"finished_at_ms"`
}

// Target identifies the room and/or player a command applies to.
type Target struct {
	RoomID    string `json:"room_id,omitempty"`
	PlayerRef string `json:"player_ref,omitempty"`
}

// InvokeRequest is the POST /commands body after JSON decoding.
type InvokeRequest struct {
	ServerID       string         `json:"server_id,omitempty"`
	Name           string         `json:"name"`
	Target         *Target        `json:"target"`
	Args           map[string]any `json:"args,omitempty"`
	Reason         string         `json:"reason,omitempty"`
	IdempotencyKey string         `json:"idempotency_key,omitempty"`
	Token          string         `json:"token,omitempty"`
}

// Meta carries request identity for audit logging.
type Meta struct {
	Actor     string
	Role      string
	Remote    string
	RequestID string
}

// View is a stored command row as returned by the API.
type View struct {
	CommandID      string         `json:"command_id"`
	GameID         string         `json:"game_id"`
	ServerID       string         `json:"server_id"`
	Name           string         `json:"name"`
	Target         map[string]any `json:"target"`
	Args           map[string]any `json:"args"`
	RequestedBy    string         `json:"requested_by"`
	RequestedAt    int64          `json:"requested_at"`
	State          string         `json:"state"`
	Result         map[string]any `json:"result"`
	CompletedAt    *int64         `json:"completed_at"`
	IdempotencyKey string         `json:"idempotency_key,omitempty"`
}

// ListResult is the GET /commands response payload.
type ListResult struct {
	GameID   string       `json:"game_id"`
	ServerID string       `json:"server_id"`
	Handlers []string     `json:"handlers"`
	Commands []Definition `json:"commands"`
	Recent   []View       `json:"recent"`
}

// Config configures a Manager.
type Config struct {
	Store          *store.Store
	Hub            *hub.Hub
	Transport      Transport
	Now            func() time.Time
	ResendInterval time.Duration
	MaxPending     int
	Ticker         time.Duration
	Audit          *audit.Writer
}

type delivery struct {
	commandID  string
	gameID     string
	serverID   string
	name       string
	target     map[string]any
	args       map[string]any
	timeoutMS  int
	issuedAt   int64
	deadline   int64
	nextResend int64
	attempt    int
	instanceID string
	sent       bool
}

// Manager validates, stores, delivers and tracks commands.
type Manager struct {
	cfg     Config
	st      *store.Store
	hub     *hub.Hub
	now     func() time.Time
	audit   *audit.Writer
	resend  time.Duration
	maxPend int

	mu         sync.Mutex
	deliveries map[string]*delivery

	startMu sync.Mutex
	cancel  context.CancelFunc
	stopped bool
}

// New creates a Manager. Call Start to run background resend/deadline ticks.
func New(cfg Config) *Manager {
	if cfg.Now == nil {
		if cfg.Hub != nil {
			cfg.Now = cfg.Hub.Clock()
		} else {
			cfg.Now = time.Now
		}
	}
	if cfg.ResendInterval <= 0 {
		cfg.ResendInterval = DefaultResendInterval
	}
	if cfg.MaxPending <= 0 {
		cfg.MaxPending = DefaultMaxPending
	}
	if cfg.Ticker <= 0 {
		cfg.Ticker = DefaultTicker
	}
	m := &Manager{
		cfg: cfg, st: cfg.Store, hub: cfg.Hub, now: cfg.Now,
		resend: cfg.ResendInterval, maxPend: cfg.MaxPending,
		deliveries: make(map[string]*delivery),
	}
	if cfg.Audit != nil {
		m.audit = cfg.Audit
	} else if cfg.Store != nil {
		m.audit = audit.New(cfg.Store).WithClock(cfg.Now)
	}
	return m
}

func (m *Manager) nowMS() int64 { return m.now().UnixMilli() }

// SetTransport sets or replaces the delivery transport.
func (m *Manager) SetTransport(t Transport) {
	m.mu.Lock()
	m.cfg.Transport = t
	m.mu.Unlock()
}

// Start begins the background deadline/resend loop. It is idempotent.
func (m *Manager) Start() {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if m.cancel != nil || m.stopped {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	go func() {
		t := time.NewTicker(m.cfg.Ticker)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.Tick(context.Background(), m.nowMS())
			}
		}
	}()
}

// Close stops the background loop.
func (m *Manager) Close() {
	m.startMu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.stopped = true
	m.startMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *Manager) auditWrite(ctx context.Context, e audit.Entry) {
	if m.audit == nil {
		return
	}
	if e.At == 0 {
		e.At = m.nowMS()
	}
	_ = m.audit.Write(ctx, e)
}

func (m *Manager) auditInvoke(ctx context.Context, gameID, serverID string, meta Meta, req InvokeRequest, target, result, reason string, params map[string]any) {
	if params == nil {
		params = map[string]any{}
	}
	if req.Name != "" {
		params["name"] = req.Name
	}
	if req.Reason != "" {
		params["reason"] = req.Reason
	}
	if reason != "" {
		params["message"] = reason
	}
	if req.IdempotencyKey != "" {
		params["idempotency_key"] = req.IdempotencyKey
	}
	actor := meta.Actor
	if actor == "" {
		actor = "anonymous"
	}
	role := meta.Role
	if role == "" {
		role = "none"
	}
	tgt := target
	if tgt == "" {
		tgt = req.Name
	}
	m.auditWrite(ctx, audit.Entry{
		At: m.nowMS(), Actor: actor, Role: role, Action: "command.request",
		GameID: gameID, ServerID: serverID, Target: tgt, Params: params,
		Result: result, Remote: meta.Remote, RequestID: meta.RequestID,
	})
}

func (m *Manager) failInvoke(ctx context.Context, gameID, serverID string, meta Meta, req InvokeRequest, e *Error) (View, bool, error) {
	if e == nil {
		e = internalErr("command failed")
	}
	res := "error"
	if e.Code == "forbidden" || e.Status == 403 {
		res = "denied"
	}
	m.auditInvoke(ctx, gameID, serverID, meta, req, "", res, e.Message, map[string]any{"error": e.Code})
	return View{}, false, e
}

func viewFromRow(row *store.CommandRow) View {
	var target, args, result map[string]any
	_ = json.Unmarshal([]byte(row.Target), &target)
	_ = json.Unmarshal([]byte(row.Args), &args)
	_ = json.Unmarshal([]byte(row.Result), &result)
	if target == nil {
		target = map[string]any{}
	}
	if args == nil {
		args = map[string]any{}
	}
	if result == nil {
		result = map[string]any{}
	}
	return View{
		CommandID: row.CommandID, GameID: row.GameID, ServerID: row.ServerID,
		Name: row.Name, Target: target, Args: args,
		RequestedBy: row.RequestedBy, RequestedAt: row.RequestedAt,
		State: row.State, Result: result, CompletedAt: row.CompletedAt,
		IdempotencyKey: row.IdempotencyKey,
	}
}

func (m *Manager) publish(gameID, serverID, commandID string) {
	if m.hub == nil {
		return
	}
	var data any = map[string]any{"command_id": commandID}
	if m.st != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if row, err := m.st.GetCommand(ctx, gameID, commandID); err == nil {
			data = viewFromRow(row)
		}
		cancel()
	}
	m.hub.Publish(hub.Event{Type: "command", GameID: gameID, ServerID: serverID, At: m.nowMS(), Data: data})
}

func randomCommandID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("cmd_%d", time.Now().UnixNano())
	}
	return "cmd_" + hex.EncodeToString(b)
}

func (m *Manager) serverIDs(ctx context.Context, gameID string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	if m.st != nil {
		servers, err := m.st.ListServers(ctx, gameID)
		if err != nil {
			return nil, err
		}
		for _, srv := range servers {
			if !seen[srv.ServerID] {
				seen[srv.ServerID] = true
				out = append(out, srv.ServerID)
			}
		}
	}
	if m.hub != nil {
		for _, snap := range m.hub.ListGame(gameID) {
			if !seen[snap.ServerID] {
				seen[snap.ServerID] = true
				out = append(out, snap.ServerID)
			}
		}
	}
	return out, nil
}

func (m *Manager) serverExists(ctx context.Context, gameID, serverID string) (bool, error) {
	if !opaqueIDRe.MatchString(serverID) {
		return false, nil
	}
	if m.hub != nil {
		if snap, ok := m.hub.Snapshot(gameID, serverID); ok && snap.GameID == gameID {
			return true, nil
		}
	}
	if m.st != nil {
		_, err := m.st.GetServer(ctx, gameID, serverID)
		if err == nil {
			return true, nil
		}
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return false, nil
}

func (m *Manager) parseStoredManifest(ctx context.Context, gameID, hash string) (*manifest.Manifest, error) {
	if hash == "" || m.st == nil {
		return nil, nil
	}
	sm, err := m.st.GetManifest(ctx, gameID, hash)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	parsed, err := manifest.Parse([]byte(sm.Body))
	if err != nil {
		return nil, nil
	}
	return parsed, nil
}

// manifestForServer prefers the server's declared manifest hash, falling back
// to the game's current manifest.
func (m *Manager) manifestForServer(ctx context.Context, gameID, serverID string) (*manifest.Manifest, hub.State, bool, error) {
	var snap hub.State
	hasSnap := false
	if serverID != "" && m.hub != nil {
		snap, hasSnap = m.hub.Snapshot(gameID, serverID)
	}
	if hasSnap && snap.ManifestHash != "" {
		parsed, err := m.parseStoredManifest(ctx, gameID, snap.ManifestHash)
		if err != nil {
			return nil, snap, hasSnap, err
		}
		if parsed != nil {
			return parsed, snap, hasSnap, nil
		}
	}
	if m.st == nil {
		return nil, snap, hasSnap, nil
	}
	game, err := m.st.GetGame(ctx, gameID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, snap, hasSnap, nil
	}
	if err != nil {
		return nil, snap, hasSnap, err
	}
	parsed, err := m.parseStoredManifest(ctx, gameID, game.CurrentManifestHash)
	if err != nil {
		return nil, snap, hasSnap, err
	}
	return parsed, snap, hasSnap, nil
}

func handlerSet(names []string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out
}

func (m *Manager) definitionsForList(defs []Definition, handlers map[string]bool, snap hub.State, hasSnap bool, serverSelected bool, healthOK bool) []Definition {
	out := make([]Definition, len(defs))
	copy(out, defs)
	for i := range out {
		switch {
		case !serverSelected:
			out[i].Available = false
			out[i].Reason = "server_required"
		case !handlers[out[i].Name]:
			out[i].Available = false
			out[i].Reason = "no_handler"
		case !hasSnap || !healthOK:
			out[i].Available = false
			out[i].Reason = "server_not_ok"
		default:
			out[i].Available = true
			out[i].Reason = ""
		}
	}
	return out
}

func (m *Manager) healthFor(snap hub.State, hasSnap bool) bool {
	if !hasSnap || m.hub == nil {
		return false
	}
	return m.hub.HealthOf(snap) == hub.HealthOK
}

// List returns the command catalog and recent commands for a game, optionally
// for one selected server.
func (m *Manager) List(ctx context.Context, gameID, serverID string) (ListResult, error) {
	res := ListResult{GameID: gameID, Handlers: []string{}, Commands: []Definition{}, Recent: []View{}}
	if serverID == "" {
		ids, err := m.serverIDs(ctx, gameID)
		if err != nil {
			return res, internalErr(err.Error())
		}
		if len(ids) == 1 {
			serverID = ids[0]
		}
	} else {
		ok, err := m.serverExists(ctx, gameID, serverID)
		if err != nil {
			return res, internalErr(err.Error())
		}
		if !ok {
			return res, badRequest("unknown_server", fmt.Sprintf("server %q does not belong to game %q", serverID, gameID))
		}
	}
	res.ServerID = serverID
	serverSelected := serverID != ""
	mf, snap, hasSnap, err := m.manifestForServer(ctx, gameID, serverID)
	if err != nil {
		return res, internalErr(err.Error())
	}
	if mf == nil {
		return res, nil
	}
	defs := DeclaredDefinitions(mf)
	handlers := map[string]bool{}
	if hasSnap {
		handlers = handlerSet(snap.Handlers)
		res.Handlers = append([]string(nil), snap.Handlers...)
	}
	healthOK := m.healthFor(snap, hasSnap)
	res.Commands = m.definitionsForList(defs, handlers, snap, hasSnap, serverSelected, healthOK)
	if m.st != nil {
		rows, err := m.st.ListCommands(ctx, gameID, serverID, defaultListLimit)
		if err != nil {
			return res, internalErr(err.Error())
		}
		for i := range rows {
			res.Recent = append(res.Recent, viewFromRow(&rows[i]))
		}
	}
	return res, nil
}

// Get returns one command scoped to a game.
func (m *Manager) Get(ctx context.Context, gameID, commandID string) (View, error) {
	if m.st == nil {
		return View{}, internalErr("no store")
	}
	row, err := m.st.GetCommand(ctx, gameID, commandID)
	if errors.Is(err, store.ErrNotFound) {
		return View{}, &Error{Status: 404, Code: "not_found", Message: "command not found"}
	}
	if err != nil {
		return View{}, internalErr(err.Error())
	}
	return viewFromRow(row), nil
}

var idempotencyKeyRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// Invoke validates and creates a command, then attempts its first delivery.
func (m *Manager) Invoke(ctx context.Context, gameID string, meta Meta, req InvokeRequest) (View, bool, error) {
	if m.st == nil {
		return View{}, false, internalErr("no store")
	}
	if strings.TrimSpace(req.Name) == "" {
		return m.failInvoke(ctx, gameID, req.ServerID, meta, req, badRequest("invalid_command", "name is required"))
	}
	// Resolve the server.
	serverID := strings.TrimSpace(req.ServerID)
	if serverID == "" {
		ids, err := m.serverIDs(ctx, gameID)
		if err != nil {
			return View{}, false, internalErr(err.Error())
		}
		if len(ids) != 1 {
			return m.failInvoke(ctx, gameID, "", meta, req, badRequest("server_required", "server_id is required"))
		}
		serverID = ids[0]
	} else {
		ok, err := m.serverExists(ctx, gameID, serverID)
		if err != nil {
			return View{}, false, internalErr(err.Error())
		}
		if !ok {
			return m.failInvoke(ctx, gameID, serverID, meta, req, badRequest("unknown_server", fmt.Sprintf("server %q does not belong to game %q", serverID, gameID)))
		}
	}
	if req.Reason != "" && len([]rune(req.Reason)) > 500 {
		return m.failInvoke(ctx, gameID, serverID, meta, req, badRequest("invalid_reason", "reason must be at most 500 characters"))
	}
	mf, snap, hasSnap, err := m.manifestForServer(ctx, gameID, serverID)
	if err != nil {
		return View{}, false, internalErr(err.Error())
	}
	if mf == nil || !mf.HasCapability("commands") {
		return m.failInvoke(ctx, gameID, serverID, meta, req, badRequest("command_unavailable", "this game does not declare the commands capability"))
	}
	def, ok := findDefinition(DeclaredDefinitions(mf), req.Name)
	if !ok {
		return m.failInvoke(ctx, gameID, serverID, meta, req, badRequest("command_unavailable", fmt.Sprintf("command %q is not declared by the server", req.Name)))
	}
	// Role: never viewer, and never below the command's declared minimum.
	if config.RoleRank(meta.Role) < config.RoleRank(config.RoleModerator) ||
		config.RoleRank(meta.Role) < config.RoleRank(def.Role) {
		return m.failInvoke(ctx, gameID, serverID, meta, req, forbidden("forbidden", fmt.Sprintf("command %q requires role %s", def.Name, def.Role)))
	}
	// Health must be ok.
	if !hasSnap || m.hub == nil || m.hub.HealthOf(snap) != hub.HealthOK {
		health := hub.HealthUnknown
		if hasSnap && m.hub != nil {
			health = m.hub.HealthOf(snap)
		}
		return m.failInvoke(ctx, gameID, serverID, meta, req, conflict("server_not_ok", fmt.Sprintf("server health is %s; commands are only sent when health is ok", health)))
	}
	// Handler must be registered.
	handlers := handlerSet(snap.Handlers)
	if !handlers[def.Name] {
		return m.failInvoke(ctx, gameID, serverID, meta, req, badRequest("command_unavailable", fmt.Sprintf("no handler is registered for command %q", def.Name)))
	}
	// Arguments.
	normArgs, aerr := validateArgs(def, req.Args)
	if aerr != nil {
		return m.failInvoke(ctx, gameID, serverID, meta, req, aerr)
	}
	// Target.
	target, terr := m.validateTarget(ctx, gameID, serverID, def, req.Target, snap, hasSnap)
	if terr != nil {
		return m.failInvoke(ctx, gameID, serverID, meta, req, terr)
	}
	// Idempotency key validation.
	if req.IdempotencyKey != "" && !idempotencyKeyRe.MatchString(req.IdempotencyKey) {
		return m.failInvoke(ctx, gameID, serverID, meta, req, badRequest("invalid_idempotency_key", "idempotency_key must match [A-Za-z0-9_.:-]{1,128}"))
	}
	// Idempotent replay returns the existing command.
	if req.IdempotencyKey != "" {
		existing, err := m.st.GetCommandByIdempotency(ctx, gameID, serverID, req.IdempotencyKey)
		if err == nil {
			m.auditInvoke(ctx, gameID, serverID, meta, req, existing.CommandID, "ok", "", map[string]any{"idempotent": true})
			return viewFromRow(existing), true, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return View{}, false, internalErr(err.Error())
		}
	}
	// Pending cap per server.
	m.mu.Lock()
	pending := 0
	for _, d := range m.deliveries {
		if d.gameID == gameID && d.serverID == serverID {
			pending++
		}
	}
	m.mu.Unlock()
	if pending >= m.maxPend {
		return m.failInvoke(ctx, gameID, serverID, meta, req, tooMany("too_many_pending", "too many commands are pending for this server"))
	}

	targetJSON, _ := json.Marshal(target)
	argsJSON, _ := json.Marshal(normArgs)
	if normArgs == nil {
		argsJSON = []byte("{}")
	}
	now := m.nowMS()
	commandID := randomCommandID()
	actor := meta.Actor
	row := store.CommandRow{
		CommandID: commandID, GameID: gameID, ServerID: serverID, Name: def.Name,
		Target: string(targetJSON), Args: string(argsJSON), RequestedBy: actor,
		RequestedAt: now, State: "pending", Result: "{}",
		IdempotencyKey: req.IdempotencyKey,
	}
	if err := m.st.InsertCommand(ctx, row); err != nil {
		// A concurrent request may have won the idempotency race.
		if req.IdempotencyKey != "" {
			if existing, lerr := m.st.GetCommandByIdempotency(ctx, gameID, serverID, req.IdempotencyKey); lerr == nil {
				return viewFromRow(existing), true, nil
			}
		}
		return View{}, false, internalErr(err.Error())
	}
	m.auditInvoke(ctx, gameID, serverID, meta, req, commandID, "ok", "", map[string]any{
		"target": target, "args": normArgs,
	})
	d := &delivery{
		commandID: commandID, gameID: gameID, serverID: serverID, name: def.Name,
		target: target, args: normArgs, timeoutMS: def.TimeoutMS,
		issuedAt: now, deadline: now + int64(def.TimeoutMS),
		nextResend: now, instanceID: snap.InstanceID,
	}
	m.mu.Lock()
	m.deliveries[commandID] = d
	if m.healthFor(snap, hasSnap) && m.cfg.Transport != nil {
		m.attemptLocked(ctx, d, now, snap)
	}
	m.mu.Unlock()

	updated, err := m.st.GetCommand(ctx, gameID, commandID)
	if err == nil {
		return viewFromRow(updated), false, nil
	}
	return View{CommandID: commandID, GameID: gameID, ServerID: serverID, Name: def.Name, Target: target, Args: normArgs, RequestedBy: actor, RequestedAt: now, State: "pending", Result: map[string]any{}}, false, nil
}

func (m *Manager) validateTarget(ctx context.Context, gameID, serverID string, def Definition, t *Target, snap hub.State, hasSnap bool) (map[string]any, *Error) {
	if t == nil {
		return nil, badRequest("invalid_target", "target is required")
	}
	room := t.RoomID
	player := t.PlayerRef
	if room != "" && !opaqueIDRe.MatchString(room) {
		return nil, badRequest("invalid_target", "room_id is not a valid opaque id")
	}
	if player != "" && !opaqueIDRe.MatchString(player) {
		return nil, badRequest("invalid_target", "player_ref is not a valid opaque id")
	}
	kind := "server"
	if player != "" {
		kind = "player"
	} else if room != "" {
		kind = "room"
	}
	allowed := false
	for _, s := range scopesFor(def) {
		if s == kind {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, badRequest("invalid_target", fmt.Sprintf("command %q does not target a %s", def.Name, kind))
	}
	switch kind {
	case "server":
		return map[string]any{}, nil
	case "room":
		if room == "" {
			return nil, badRequest("invalid_target", "room_id is required")
		}
		if !hasSnap || !roomExists(snap, room) {
			return nil, badRequest("unknown_room", fmt.Sprintf("room %q does not exist on this server", room))
		}
		return map[string]any{"room_id": room}, nil
	case "player":
		if player == "" {
			return nil, badRequest("invalid_target", "player_ref is required")
		}
		if room != "" && (!hasSnap || !roomExists(snap, room)) {
			return nil, badRequest("unknown_room", fmt.Sprintf("room %q does not exist on this server", room))
		}
		known, err := m.playerKnown(ctx, gameID, serverID, player, room, snap, hasSnap)
		if err != nil {
			return nil, internalErr(err.Error())
		}
		if !known {
			return nil, badRequest("unknown_player", fmt.Sprintf("player %q is not in a room or known on this server", player))
		}
		out := map[string]any{"player_ref": player}
		if room != "" {
			out["room_id"] = room
		}
		return out, nil
	}
	return nil, badRequest("invalid_target", "invalid target")
}

func roomExists(snap hub.State, roomID string) bool {
	if snap.Rooms == nil {
		return false
	}
	_, ok := snap.Rooms[roomID]
	return ok
}

func roomHasPlayer(state map[string]any, ref string) bool {
	if state == nil {
		return false
	}
	raw, ok := state["players"]
	if !ok {
		return false
	}
	check := func(item any) bool {
		switch m := item.(type) {
		case map[string]any:
			for _, key := range []string{"ref", "player_ref"} {
				if v, ok := m[key].(string); ok && v == ref {
					return true
				}
			}
		}
		return false
	}
	switch arr := raw.(type) {
	case []any:
		for _, item := range arr {
			if check(item) {
				return true
			}
		}
	case []map[string]any:
		for _, item := range arr {
			if check(item) {
				return true
			}
		}
	}
	return false
}

func (m *Manager) playerKnown(ctx context.Context, gameID, serverID, ref, roomID string, snap hub.State, hasSnap bool) (bool, error) {
	if hasSnap {
		if roomID != "" && roomHasPlayer(snap.Rooms[roomID], ref) {
			return true, nil
		}
		for _, st := range snap.Rooms {
			if roomHasPlayer(st, ref) {
				return true, nil
			}
		}
	}
	if m.st != nil {
		return m.st.CommandPlayerKnown(ctx, gameID, serverID, ref)
	}
	return false, nil
}

func (m *Manager) attemptLocked(ctx context.Context, d *delivery, now int64, snap hub.State) {
	if m.cfg.Transport == nil {
		d.nextResend = now + m.resend.Milliseconds()
		return
	}
	if snap.InstanceID != "" {
		if d.instanceID == "" {
			d.instanceID = snap.InstanceID
		} else if d.instanceID != snap.InstanceID {
			m.unconfirmLocked(ctx, d, now, "new_instance", "server instance changed before the command completed")
			return
		}
	}
	d.attempt++
	msg := CommandMessage{
		CommandID: d.commandID, Name: d.name, Target: d.target, Args: d.args,
		IssuedAtMS: d.issuedAt, DeadlineMS: d.deadline, TimeoutMS: d.timeoutMS,
		Attempt: d.attempt,
	}
	d.nextResend = now + m.resend.Milliseconds()
	if err := m.cfg.Transport.SendCommand(d.gameID, d.serverID, msg); err != nil {
		return
	}
	if !d.sent {
		d.sent = true
		if m.st != nil {
			_ = m.st.MarkCommandSent(ctx, d.gameID, d.commandID)
		}
		m.publish(d.gameID, d.serverID, d.commandID)
	}
}

func (m *Manager) unconfirmLocked(ctx context.Context, d *delivery, at int64, code, msg string) {
	delete(m.deliveries, d.commandID)
	result, _ := json.Marshal(map[string]any{
		"status": "unconfirmed", "code": code, "message": msg, "finished_at_ms": at,
	})
	changed := false
	if m.st != nil {
		changed, _ = m.st.MarkCommandUnconfirmed(ctx, d.gameID, d.commandID, string(result), at)
	}
	if changed {
		m.auditWrite(ctx, audit.Entry{
			At: at, Actor: "peekaboo", Role: "system", Action: "command.result",
			GameID: d.gameID, ServerID: d.serverID, Target: d.commandID,
			Params: map[string]any{"name": d.name, "state": "unconfirmed", "code": code},
			Result: "ok",
		})
	}
	m.publish(d.gameID, d.serverID, d.commandID)
}

// Tick advances resends and deadlines to nowMS. The background loop calls it
// periodically; tests may call it directly with a fake clock.
func (m *Manager) Tick(ctx context.Context, nowMS int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.deliveries {
		if nowMS >= d.deadline {
			m.unconfirmLocked(ctx, d, nowMS, "deadline_exceeded", "command deadline exceeded")
			continue
		}
		if nowMS < d.nextResend {
			continue
		}
		if m.hub == nil {
			continue
		}
		snap, ok := m.hub.Snapshot(d.gameID, d.serverID)
		if !ok || m.hub.HealthOf(snap) != hub.HealthOK {
			d.nextResend = nowMS + m.resend.Milliseconds()
			continue
		}
		if snap.InstanceID != "" && d.instanceID != "" && snap.InstanceID != d.instanceID {
			m.unconfirmLocked(ctx, d, nowMS, "new_instance", "server instance changed before the command completed")
			continue
		}
		m.attemptLocked(ctx, d, nowMS, snap)
	}
}

// OnInstance is called when a server reports an instance id in hello. Any
// in-flight command issued to a different instance becomes unconfirmed.
func (m *Manager) OnInstance(ctx context.Context, gameID, serverID, instanceID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.nowMS()
	for _, d := range m.deliveries {
		if d.gameID != gameID || d.serverID != serverID || instanceID == "" {
			continue
		}
		if d.instanceID != "" && d.instanceID != instanceID {
			delete(m.deliveries, d.commandID)
			result, _ := json.Marshal(map[string]any{
				"status": "unconfirmed", "code": "new_instance",
				"message": "server instance changed before the command completed", "finished_at_ms": now,
			})
			changed := false
			if m.st != nil {
				changed, _ = m.st.MarkCommandUnconfirmed(ctx, d.gameID, d.commandID, string(result), now)
			}
			if changed {
				m.auditWrite(ctx, audit.Entry{
					At: now, Actor: "peekaboo", Role: "system", Action: "command.result",
					GameID: d.gameID, ServerID: d.serverID, Target: d.commandID,
					Params: map[string]any{"name": d.name, "state": "unconfirmed", "code": "new_instance"},
					Result: "ok",
				})
			}
			m.publish(d.gameID, d.serverID, d.commandID)
		}
	}
}

// HandleResult applies an inbound command_result. Unknown ids, wrong-server
// ids and results for already-terminal commands are ignored.
func (m *Manager) HandleResult(ctx context.Context, gameID, serverID string, res Result) {
	if m.st == nil || res.CommandID == "" {
		return
	}
	var newState string
	switch res.Status {
	case "ok":
		newState = "succeeded"
	case "error":
		newState = "failed"
	case "rejected":
		newState = "rejected"
	default:
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	row, err := m.st.GetCommand(ctx, gameID, res.CommandID)
	if err != nil || row.ServerID != serverID {
		return
	}
	switch row.State {
	case "succeeded", "failed", "rejected":
		return
	}
	now := m.nowMS()
	finished := res.FinishedAtMS
	if finished <= 0 {
		finished = now
	}
	out := map[string]any{
		"status": res.Status, "code": res.Code, "message": res.Message,
		"finished_at_ms": finished,
	}
	if len(res.Data) > 0 && string(res.Data) != "null" {
		var data any
		if json.Unmarshal(res.Data, &data) == nil {
			out["data"] = data
		}
	}
	raw, _ := json.Marshal(out)
	changed, err := m.st.FinishCommand(ctx, gameID, res.CommandID, newState, string(raw), finished)
	if err != nil {
		// Keep the delivery so the resend/deadline loop can retry the write.
		return
	}
	delete(m.deliveries, res.CommandID)
	if !changed {
		return
	}
	auditRes := "ok"
	if newState != "succeeded" {
		auditRes = "error"
	}
	m.auditWrite(ctx, audit.Entry{
		At: now, Actor: "server:" + serverID, Role: "server", Action: "command.result",
		GameID: gameID, ServerID: serverID, Target: res.CommandID,
		Params: map[string]any{"name": row.Name, "state": newState, "status": res.Status, "code": res.Code},
		Result: auditRes,
	})
	m.publish(gameID, serverID, res.CommandID)
}
