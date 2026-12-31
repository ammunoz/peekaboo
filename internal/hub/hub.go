// Package hub keeps the in-memory live state of game servers: connection
// state, health, heartbeats, build identity, gauges, rooms, capabilities and
// declarations. It also broadcasts change events (for SSE) and records crash
// bookkeeping when a server disconnects without saying goodbye.
package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ammunoz/peekaboo/internal/crash"
	"github.com/ammunoz/peekaboo/internal/store"
)

// Health states.
const (
	HealthStarting     = "starting"
	HealthOK           = "ok"
	HealthDegraded     = "degraded"
	HealthUnresponsive = "unresponsive"
	HealthLinkDown     = "link_down"
	HealthDown         = "down"
	HealthUnknown      = "unknown"
)

// Heartbeat thresholds.
const (
	HeartbeatIntervalMS  = 1000
	DegradedAfterMS      = 3000
	UnresponsiveAfterMS  = 7000
	ContainerDownAfterMS = 30000
)

// Key identifies one server process slot.
type Key struct {
	GameID   string
	ServerID string
}

// BuildInfo is the build identity reported in hello.
type BuildInfo struct {
	AppVersion string `json:"app_version"`
	BuildID    string `json:"build_id"`
	Engine     string `json:"engine"`
}

// State is a snapshot of one server's live state.
type State struct {
	GameID   string `json:"game_id"`
	ServerID string `json:"server_id"`
	Kind     string `json:"kind"`
	RunID    string `json:"run_id"`

	Connected      bool                      `json:"connected"`
	Declared       bool                      `json:"declared"`
	Goodbye        bool                      `json:"goodbye"`
	GoodbyeReason  string                    `json:"goodbye_reason,omitempty"`
	EverConnected  bool                      `json:"ever_connected"`
	ConnectedAt    int64                     `json:"connected_at"`
	DisconnectedAt int64                     `json:"disconnected_at"`
	LastHeartbeat  int64                     `json:"last_heartbeat"`
	LastSeen       int64                     `json:"last_seen"`
	HeartbeatSeq   int64                     `json:"heartbeat_seq"`
	Build          BuildInfo                 `json:"build"`
	AddonVersion   string                    `json:"addon_version"`
	AddonCommit    string                    `json:"addon_commit"`
	InstanceID     string                    `json:"instance_id"`
	PID            int                       `json:"pid"`
	PIDStart       int64                     `json:"pid_start"`
	StartedAtMS    int64                     `json:"started_at_ms"`
	Capabilities   map[string]int            `json:"capabilities"`
	Gauges         map[string]float64        `json:"gauges"`
	Rooms          map[string]map[string]any `json:"rooms"`
	ManifestHash   string                    `json:"manifest_hash"`
	SchemaHash     string                    `json:"schema_hash"`
	Commands       []string                  `json:"commands"`
	Handlers       []string                  `json:"handlers"`
}

// Event is broadcast to subscribers (SSE hook).
type Event struct {
	Type     string `json:"type"`
	GameID   string `json:"game_id"`
	ServerID string `json:"server_id"`
	At       int64  `json:"at"`
	Data     any    `json:"data,omitempty"`
}

// RoomChange is one room snapshot update from a batch. Remove deletes the room.
type RoomChange struct {
	RoomID string
	State  map[string]any
	Remove bool
}

// ProcessChecker reports whether a process is alive. known=false means the
// liveness could not be determined.
type ProcessChecker func(pid int, pidStart int64) (alive bool, known bool)

// Option configures a Hub.
type Option func(*Hub)

// WithClock injects a clock (seconds precision irrelevant; ms used).
func WithClock(now func() time.Time) Option {
	return func(h *Hub) {
		if now != nil {
			h.now = now
		}
	}
}

// WithStore attaches a store for run/error persistence on disconnect.
func WithStore(st *store.Store) Option {
	return func(h *Hub) { h.store = st }
}

// WithProcessChecker injects the /proc liveness check.
func WithProcessChecker(fn ProcessChecker) Option {
	return func(h *Hub) {
		if fn != nil {
			h.alive = fn
		}
	}
}

// WithContainerizedGames marks games whose PIDs cannot be checked via /proc.
func WithContainerizedGames(fn func(gameID string) bool) Option {
	return func(h *Hub) {
		if fn != nil {
			h.containerized = fn
		}
	}
}

// Hub is the concurrency-safe live-state registry.
type Hub struct {
	mu            sync.RWMutex
	now           func() time.Time
	servers       map[Key]*State
	store         *store.Store
	alive         ProcessChecker
	containerized func(gameID string) bool

	hooksMu sync.RWMutex
	hooks   map[int]func(Event)
	nextID  int
}

// New creates a Hub.
func New(opts ...Option) *Hub {
	h := &Hub{
		now:     time.Now,
		servers: make(map[Key]*State),
		alive:   DefaultProcessChecker,
		hooks:   make(map[int]func(Event)),
	}
	for _, o := range opts {
		o(h)
	}
	return h
}

// Now returns the hub clock in Unix milliseconds.
func (h *Hub) Now() int64 { return h.now().UnixMilli() }

// Clock returns the hub's time function.
func (h *Hub) Clock() func() time.Time { return h.now }

// Subscribe registers a listener for live-state events and returns an id for
// Unsubscribe.
func (h *Hub) Subscribe(fn func(Event)) int {
	if fn == nil {
		return 0
	}
	h.hooksMu.Lock()
	defer h.hooksMu.Unlock()
	h.nextID++
	id := h.nextID
	h.hooks[id] = fn
	return id
}

// Unsubscribe removes a listener.
func (h *Hub) Unsubscribe(id int) {
	h.hooksMu.Lock()
	delete(h.hooks, id)
	h.hooksMu.Unlock()
}

func (h *Hub) emit(ev Event) {
	h.hooksMu.RLock()
	fns := make([]func(Event), 0, len(h.hooks))
	for _, fn := range h.hooks {
		fns = append(fns, fn)
	}
	h.hooksMu.RUnlock()
	for _, fn := range fns {
		fn(ev)
	}
}

func cloneState(s *State) State {
	c := *s
	c.Capabilities = cloneIntMap(s.Capabilities)
	c.Gauges = cloneFloatMap(s.Gauges)
	c.Rooms = cloneRooms(s.Rooms)
	c.Commands = append([]string(nil), s.Commands...)
	c.Handlers = append([]string(nil), s.Handlers...)
	return c
}

func cloneIntMap(m map[string]int) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneFloatMap(m map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneRooms(m map[string]map[string]any) map[string]map[string]any {
	out := make(map[string]map[string]any, len(m))
	for k, v := range m {
		if v == nil {
			out[k] = nil
			continue
		}
		cp := make(map[string]any, len(v))
		for kk, vv := range v {
			cp[kk] = vv
		}
		out[k] = cp
	}
	return out
}

// Connect marks the server connected at the start of an authenticated session.
// It resets per-session live fields.
func (h *Hub) Connect(gameID, serverID, runID, kind string) {
	at := h.Now()
	key := Key{gameID, serverID}
	h.mu.Lock()
	st := &State{
		GameID:        gameID,
		ServerID:      serverID,
		Kind:          kind,
		RunID:         runID,
		Connected:     true,
		EverConnected: true,
		ConnectedAt:   at,
		LastSeen:      at,
		Capabilities:  map[string]int{},
		Gauges:        map[string]float64{},
		Rooms:         map[string]map[string]any{},
	}
	h.servers[key] = st
	snap := cloneState(st)
	h.mu.Unlock()
	h.emit(Event{Type: "connected", GameID: gameID, ServerID: serverID, At: at, Data: snap})
}

func (h *Hub) update(gameID, serverID string, fn func(*State, int64) bool) (State, bool, int64) {
	at := h.Now()
	key := Key{gameID, serverID}
	h.mu.Lock()
	st, ok := h.servers[key]
	if !ok {
		st = &State{
			GameID: gameID, ServerID: serverID,
			Capabilities: map[string]int{},
			Gauges:       map[string]float64{},
			Rooms:        map[string]map[string]any{},
		}
		h.servers[key] = st
	}
	changed := fn(st, at)
	snap := cloneState(st)
	h.mu.Unlock()
	return snap, changed, at
}

// SetBuild records build/addon identity from hello.
func (h *Hub) SetBuild(gameID, serverID string, build BuildInfo, addonVersion, addonCommit string) {
	snap, _, at := h.update(gameID, serverID, func(s *State, _ int64) bool {
		s.Build = build
		s.AddonVersion = addonVersion
		s.AddonCommit = addonCommit
		return true
	})
	h.emit(Event{Type: "hello", GameID: gameID, ServerID: serverID, At: at, Data: snap})
}

// SetInstance records instance identity from hello.
func (h *Hub) SetInstance(gameID, serverID, instanceID string, pid int, startedAtMS int64) {
	snap, _, at := h.update(gameID, serverID, func(s *State, _ int64) bool {
		s.InstanceID = instanceID
		s.RunID = instanceID
		s.PID = pid
		s.StartedAtMS = startedAtMS
		return true
	})
	h.emit(Event{Type: "hello", GameID: gameID, ServerID: serverID, At: at, Data: snap})
}

// SetCapabilities records the negotiated capabilities.
func (h *Hub) SetCapabilities(gameID, serverID string, caps map[string]int) {
	snap, _, at := h.update(gameID, serverID, func(s *State, _ int64) bool {
		s.Capabilities = cloneIntMap(caps)
		return true
	})
	h.emit(Event{Type: "hello", GameID: gameID, ServerID: serverID, At: at, Data: snap})
}

// SetHandlers records the command handler names reported by the addon.
func (h *Hub) SetHandlers(gameID, serverID string, names []string) {
	clean := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		clean = append(clean, n)
	}
	if len(clean) > 128 {
		clean = clean[:128]
	}
	sort.Strings(clean)
	snap, _, at := h.update(gameID, serverID, func(s *State, _ int64) bool {
		s.Handlers = clean
		return true
	})
	h.emit(Event{Type: "handlers", GameID: gameID, ServerID: serverID, At: at, Data: append([]string(nil), snap.Handlers...)})
}

// Publish broadcasts an event to hub subscribers (used by the command service
// for command state changes on the SSE stream).
func (h *Hub) Publish(ev Event) {
	if ev.At == 0 {
		ev.At = h.Now()
	}
	h.emit(ev)
}

// SetDeclared records a successful declarations exchange.
func (h *Hub) SetDeclared(gameID, serverID, manifestHash, schemaHash string, commands []string) {
	snap, _, at := h.update(gameID, serverID, func(s *State, at int64) bool {
		s.Declared = true
		s.ManifestHash = manifestHash
		s.SchemaHash = schemaHash
		s.Commands = append([]string(nil), commands...)
		if s.LastHeartbeat == 0 {
			s.LastHeartbeat = at
		}
		return true
	})
	h.emit(Event{Type: "declarations", GameID: gameID, ServerID: serverID, At: at, Data: snap})
}

// Heartbeat records a heartbeat and its seq.
func (h *Hub) Heartbeat(gameID, serverID string, seq int64) {
	snap, _, at := h.update(gameID, serverID, func(s *State, at int64) bool {
		s.LastHeartbeat = at
		s.LastSeen = at
		s.HeartbeatSeq = seq
		return true
	})
	h.emit(Event{Type: "heartbeat", GameID: gameID, ServerID: serverID, At: at, Data: map[string]any{"seq": seq, "state": snap}})
}

// Touch updates last activity time (not the heartbeat clock).
func (h *Hub) Touch(gameID, serverID string) {
	snap, _, at := h.update(gameID, serverID, func(s *State, at int64) bool {
		s.LastSeen = at
		return true
	})
	h.emit(Event{Type: "batch", GameID: gameID, ServerID: serverID, At: at, Data: snap})
}

// SetGauges replaces the live gauge values.
func (h *Hub) SetGauges(gameID, serverID string, gauges map[string]float64) {
	snap, _, at := h.update(gameID, serverID, func(s *State, _ int64) bool {
		for k, v := range gauges {
			s.Gauges[k] = v
		}
		return true
	})
	h.emit(Event{Type: "gauges", GameID: gameID, ServerID: serverID, At: at, Data: cloneFloatMap(snap.Gauges)})
}

// ApplyRooms applies room snapshot updates: a nil state (or Remove) removes
// the room, otherwise its state replaces the previous snapshot.
func (h *Hub) ApplyRooms(gameID, serverID string, changes []RoomChange) {
	if len(changes) == 0 {
		return
	}
	snap, _, at := h.update(gameID, serverID, func(s *State, _ int64) bool {
		for _, c := range changes {
			if c.Remove || c.State == nil {
				delete(s.Rooms, c.RoomID)
				continue
			}
			cp := make(map[string]any, len(c.State))
			for k, v := range c.State {
				cp[k] = v
			}
			s.Rooms[c.RoomID] = cp
		}
		return true
	})
	h.emit(Event{Type: "rooms", GameID: gameID, ServerID: serverID, At: at, Data: cloneRooms(snap.Rooms)})
}

// Disconnect handles the end of a connection. A clean disconnect (goodbye)
// ends the run as stopped/clean; an unclean disconnect ends it as crashed and
// creates a server error group. The store errors are returned but live state is
// always updated first.
func (h *Hub) Disconnect(gameID, serverID string, clean bool, reason string) error {
	now := h.now()
	at := now.UnixMilli()
	key := Key{gameID, serverID}
	h.mu.Lock()
	st, ok := h.servers[key]
	var runID, kind string
	var pid int
	if ok {
		st.Connected = false
		st.DisconnectedAt = at
		st.Goodbye = clean
		st.GoodbyeReason = reason
		runID, kind, pid = st.RunID, st.Kind, st.PID
	}
	var snap State
	if ok {
		snap = cloneState(st)
	}
	h.mu.Unlock()

	evType := "disconnect"
	if clean {
		evType = "goodbye"
	}
	if ok {
		h.emit(Event{Type: evType, GameID: gameID, ServerID: serverID, At: at, Data: snap})
	}

	if h.store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var firstErr error
	if runID != "" && kind != "client" {
		endReason := "crashed"
		if clean {
			endReason = "stopped"
		}
		if err := h.store.EndRun(ctx, gameID, serverID, runID, at, endReason, clean); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if !clean && kind != "client" && runID != "" {
		fp := crash.Fingerprint("server", "server_exit", nil, "server exited without goodbye")
		sample, _ := json.Marshal(map[string]any{
			"server_id": serverID, "run_id": runID, "pid": pid, "reason": reason,
		})
		groupID, err := h.store.UpsertErrorGroup(ctx, store.ErrorGroup{
			GameID: gameID, ServerID: serverID, Scope: "server",
			Fingerprint: fp, Title: "server exited without goodbye",
			FirstSeen: at, LastSeen: at, Count: 1, Sample: string(sample),
		})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			detail, _ := json.Marshal(map[string]any{
				"kind": "server_exit", "message": "server exited without goodbye",
				"run_id": runID, "pid": pid, "reason": reason, "fingerprint": fp,
			})
			if err := h.store.InsertErrorEvent(ctx, store.ErrorEvent{
				GroupID: groupID, GameID: gameID, ServerID: serverID, RunID: runID,
				At: at, ReceivedAt: at, Detail: string(detail),
			}); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// Snapshot returns a copy of one server's state.
func (h *Hub) Snapshot(gameID, serverID string) (State, bool) {
	h.mu.RLock()
	st, ok := h.servers[Key{gameID, serverID}]
	if !ok {
		h.mu.RUnlock()
		return State{}, false
	}
	snap := cloneState(st)
	h.mu.RUnlock()
	return snap, true
}

// List returns snapshots of all servers ordered by game_id, server_id.
func (h *Hub) List() []State {
	h.mu.RLock()
	out := make([]State, 0, len(h.servers))
	for _, st := range h.servers {
		out = append(out, cloneState(st))
	}
	h.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].GameID != out[j].GameID {
			return out[i].GameID < out[j].GameID
		}
		return out[i].ServerID < out[j].ServerID
	})
	return out
}

// ListGame returns snapshots for one game ordered by server_id.
func (h *Hub) ListGame(gameID string) []State {
	all := h.List()
	out := all[:0]
	for _, st := range all {
		if st.GameID == gameID {
			out = append(out, st)
		}
	}
	return out
}

// Health derives the health state of a server using the hub clock and the
// injected process checker.
func (h *Hub) Health(gameID, serverID string) string {
	snap, ok := h.Snapshot(gameID, serverID)
	if !ok {
		return HealthUnknown
	}
	return h.HealthOf(snap)
}

// HealthOf derives health for an already-copied state.
func (h *Hub) HealthOf(s State) string {
	now := h.Now()
	if !s.EverConnected && s.ConnectedAt == 0 {
		return HealthUnknown
	}
	if s.Connected {
		if !s.Declared {
			return HealthStarting
		}
		last := s.LastHeartbeat
		if last == 0 {
			last = s.ConnectedAt
		}
		age := now - last
		switch {
		case age <= DegradedAfterMS:
			return HealthOK
		case age <= UnresponsiveAfterMS:
			return HealthDegraded
		default:
			return HealthUnresponsive
		}
	}
	// Socket is closed.
	if s.Kind == "client" {
		return HealthUnknown
	}
	if h.containerized != nil && h.containerized(s.GameID) {
		if s.DisconnectedAt == 0 {
			return HealthUnknown
		}
		if now-s.DisconnectedAt <= ContainerDownAfterMS {
			return HealthLinkDown
		}
		return HealthDown
	}
	if s.PID <= 0 {
		return HealthUnknown
	}
	alive, known := h.alive(s.PID, s.PIDStart)
	if !known {
		return HealthUnknown
	}
	if alive {
		return HealthLinkDown
	}
	return HealthDown
}

// ProcessStartTicks reads the process start time (field 22) from
// /proc/<pid>/stat. The value identifies one process boot and detects PID reuse.
func ProcessStartTicks(pid int) (int64, error) {
	if pid <= 0 {
		return 0, fmt.Errorf("hub: invalid pid %d", pid)
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	s := string(data)
	// comm may contain spaces and parentheses; fields after the last ')' are
	// space-separated starting at field 3 (state). starttime is field 22.
	idx := strings.LastIndexByte(s, ')')
	if idx < 0 || idx+2 >= len(s) {
		return 0, fmt.Errorf("hub: malformed /proc/%d/stat", pid)
	}
	fields := strings.Fields(s[idx+2:])
	const startField = 22
	// fields[0] is field 3; field 22 is fields[19].
	if len(fields) <= startField-3 {
		return 0, fmt.Errorf("hub: short /proc/%d/stat", pid)
	}
	v, err := strconv.ParseInt(fields[startField-3], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("hub: parse starttime for pid %d: %w", pid, err)
	}
	return v, nil
}

// DefaultProcessChecker checks /proc/<pid>/stat liveness and, when pidStart is
// non-zero, compares the process start ticks to detect PID reuse.
func DefaultProcessChecker(pid int, pidStart int64) (alive bool, known bool) {
	if pid <= 0 {
		return false, false
	}
	start, err := ProcessStartTicks(pid)
	if err != nil {
		if os.IsNotExist(err) {
			return false, true
		}
		// A process can exit between getpid and stat read; treat ENOENT-like
		// failures as gone only when the proc entry is missing.
		if _, statErr := os.Stat(fmt.Sprintf("/proc/%d", pid)); os.IsNotExist(statErr) {
			return false, true
		}
		return false, false
	}
	if pidStart > 0 && start != pidStart {
		return false, true
	}
	// Zombie processes are no longer running.
	if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		s := string(data)
		if idx := strings.LastIndexByte(s, ')'); idx >= 0 && idx+2 < len(s) {
			fields := strings.Fields(s[idx+2:])
			if len(fields) > 0 && fields[0] == "Z" {
				return false, true
			}
		}
	}
	return true, true
}
