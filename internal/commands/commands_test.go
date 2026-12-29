package commands_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/commands"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

const (
	gameID   = "minimal-game"
	otherG   = "other-game"
	serverID = "prod"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock(ms int64) *fakeClock { return &fakeClock{t: time.UnixMilli(ms)} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(ms int64) {
	c.mu.Lock()
	c.t = c.t.Add(time.Duration(ms) * time.Millisecond)
	c.mu.Unlock()
}

type fakeTransport struct {
	mu   sync.Mutex
	msgs []commands.CommandMessage
	fail bool
}

func (f *fakeTransport) SendCommand(gameID, serverID string, msg commands.CommandMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("not connected")
	}
	f.msgs = append(f.msgs, msg)
	return nil
}
func (f *fakeTransport) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.msgs)
}
func (f *fakeTransport) last() commands.CommandMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.msgs[len(f.msgs)-1]
}

type env struct {
	t     *testing.T
	st    *store.Store
	hub   *hub.Hub
	clock *fakeClock
	tr    *fakeTransport
	mgr   *commands.Manager
	hash  string
}

func readExample(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "examples", "minimal-game", "peekaboo.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func putManifest(t *testing.T, st *store.Store, data []byte) string {
	t.Helper()
	m, err := manifest.Parse(data)
	if err != nil {
		t.Fatalf("manifest.Parse: %v", err)
	}
	canon, err := manifest.Canonical(data)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := manifest.Hash(data)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := st.PutManifest(ctx, m.GameID, hash, string(canon), 1000, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertGame(ctx, m.GameID, m.DisplayName, 1000); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCurrentManifest(ctx, m.GameID, hash); err != nil {
		t.Fatal(err)
	}
	return hash
}

var allHandlers = []string{"kick", "message", "close_room", "end_round", "drain", "maintenance", "set_next"}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "peekaboo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	hash := putManifest(t, st, readExample(t))
	other := []byte(`{"manifest_version":1,"game_id":"other-game","display_name":"Other Game","capabilities":["commands"],"commands":[],"standard_commands":["message"]}`)
	putManifest(t, st, other)
	if err := st.CreateServer(ctx, &store.Server{GameID: gameID, ServerID: serverID, Kind: "dedicated", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateServer(ctx, &store.Server{GameID: otherG, ServerID: "other-srv", Kind: "dedicated", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock(1700000000000)
	h := hub.New(hub.WithStore(st), hub.WithClock(clock.Now))
	tr := &fakeTransport{}
	mgr := commands.New(commands.Config{Store: st, Hub: h, Transport: tr, Now: clock.Now})
	e := &env{t: t, st: st, hub: h, clock: clock, tr: tr, mgr: mgr, hash: hash}
	e.markOK(gameID, serverID, "i_1", allHandlers)
	return e
}

func (e *env) markOK(game, server, instance string, handlers []string) {
	e.t.Helper()
	// Ensure an existing disconnected snapshot with a different instance is
	// replaced by a fresh Connect (as a reconnect would).
	e.hub.Connect(game, server, instance, "dedicated")
	e.hub.SetInstance(game, server, instance, 4242, 1700000000000)
	e.hub.SetCapabilities(game, server, map[string]int{"core": 1, "commands": 1, "rooms": 1, "players": 1})
	hash := e.hash
	if game == otherG {
		g, _ := e.st.GetGame(context.Background(), otherG)
		hash = g.CurrentManifestHash
	}
	e.hub.SetDeclared(game, server, hash, hash, nil)
	e.hub.SetHandlers(game, server, handlers)
	e.hub.ApplyRooms(game, server, []hub.RoomChange{
		{RoomID: "r_1", State: map[string]any{"players": []any{map[string]any{"ref": "p1"}}}},
	})
}

func (e *env) heartbeat() {
	e.hub.Heartbeat(gameID, serverID, 1)
}

func targetRoom() *commands.Target   { return &commands.Target{RoomID: "r_1"} }
func targetPlayer() *commands.Target { return &commands.Target{PlayerRef: "p1"} }

func metaMod() commands.Meta { return commands.Meta{Actor: "mod", Role: config.RoleModerator} }
func metaOp() commands.Meta  { return commands.Meta{Actor: "op", Role: config.RoleOperator} }

func wantCode(t *testing.T, err error, code string) *commands.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %q, got nil", code)
	}
	var ce *commands.Error
	if !errors.As(err, &ce) {
		t.Fatalf("error %v is not *commands.Error", err)
	}
	if ce.Code != code {
		t.Fatalf("error code = %q (%v), want %q", ce.Code, ce, code)
	}
	return ce
}

func TestValidationTable(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		meta commands.Meta
		req  commands.InvokeRequest
		code string
		ok   bool
	}{
		{"valid kick", metaMod(), commands.InvokeRequest{Name: "kick", Target: targetPlayer(), Args: map[string]any{"reason": "bye"}}, "", true},
		{"unknown arg kick ban", metaMod(), commands.InvokeRequest{Name: "kick", Target: targetPlayer(), Args: map[string]any{"ban": true}}, "unknown_arg", false},
		{"unknown arg drain ban", metaOp(), commands.InvokeRequest{Name: "drain", Target: &commands.Target{}, Args: map[string]any{"enabled": true, "ban": true}}, "unknown_arg", false},
		{"wrong type drain", metaOp(), commands.InvokeRequest{Name: "drain", Target: &commands.Target{}, Args: map[string]any{"enabled": "yes"}}, "invalid_arg", false},
		{"missing arg message", metaMod(), commands.InvokeRequest{Name: "message", Target: &commands.Target{}, Args: map[string]any{}}, "missing_arg", false},
		{"over length message", metaMod(), commands.InvokeRequest{Name: "message", Target: &commands.Target{}, Args: map[string]any{"text": string(make([]byte, 201))}}, "invalid_arg", false},
		{"unknown arg end_round", metaMod(), commands.InvokeRequest{Name: "end_round", Target: targetRoom(), Args: map[string]any{"x": 1}}, "unknown_arg", false},
		{"missing target", metaMod(), commands.InvokeRequest{Name: "kick", Target: nil}, "invalid_target", false},
		{"kick empty target", metaMod(), commands.InvokeRequest{Name: "kick", Target: &commands.Target{}}, "invalid_target", false},
		{"drain room target", metaOp(), commands.InvokeRequest{Name: "drain", Target: targetRoom(), Args: map[string]any{"enabled": true}}, "invalid_target", false},
		{"close_room player target", metaOp(), commands.InvokeRequest{Name: "close_room", Target: targetPlayer()}, "invalid_target", false},
		{"bad room", metaOp(), commands.InvokeRequest{Name: "close_room", Target: &commands.Target{RoomID: "r_nope"}}, "unknown_room", false},
		{"bad player", metaMod(), commands.InvokeRequest{Name: "kick", Target: &commands.Target{PlayerRef: "p_nope"}}, "unknown_player", false},
		{"bad player room", metaMod(), commands.InvokeRequest{Name: "kick", Target: &commands.Target{RoomID: "r_nope", PlayerRef: "p1"}}, "unknown_room", false},
		{"custom bad enum", metaOp(), commands.InvokeRequest{Name: "set_next", Target: targetRoom(), Args: map[string]any{"activity": "nope"}}, "invalid_arg", false},
		{"custom valid", metaOp(), commands.InvokeRequest{Name: "set_next", Target: targetRoom(), Args: map[string]any{"activity": "gather"}}, "", true},
		{"maintenance missing enabled", metaOp(), commands.InvokeRequest{Name: "maintenance", Target: &commands.Target{}, Args: map[string]any{}}, "missing_arg", false},
		{"maintenance negative ends", metaOp(), commands.InvokeRequest{Name: "maintenance", Target: &commands.Target{}, Args: map[string]any{"enabled": true, "ends_at_ms": -1}}, "invalid_arg", false},
		{"maintenance valid", metaOp(), commands.InvokeRequest{Name: "maintenance", Target: &commands.Target{}, Args: map[string]any{"enabled": true, "message": "soon", "ends_at_ms": 1700000100000}}, "", true},
		{"message to room", metaMod(), commands.InvokeRequest{Name: "message", Target: targetRoom(), Args: map[string]any{"text": "hello"}}, "", true},
		{"message to player", metaMod(), commands.InvokeRequest{Name: "message", Target: targetPlayer(), Args: map[string]any{"text": "hello"}}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			_, _, err := e.mgr.Invoke(ctx, gameID, tc.meta, tc.req)
			if tc.ok {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			wantCode(t, err, tc.code)
		})
	}
}

func TestRoleMatrix(t *testing.T) {
	ctx := context.Background()
	type cmdCase struct {
		name   string
		target *commands.Target
		args   map[string]any
		min    string
	}
	cases := []cmdCase{
		{"kick", targetPlayer(), nil, config.RoleModerator},
		{"message", &commands.Target{}, map[string]any{"text": "hi"}, config.RoleModerator},
		{"end_round", targetRoom(), nil, config.RoleModerator},
		{"close_room", targetRoom(), nil, config.RoleOperator},
		{"drain", &commands.Target{}, map[string]any{"enabled": true}, config.RoleOperator},
		{"maintenance", &commands.Target{}, map[string]any{"enabled": true}, config.RoleOperator},
		{"set_next", targetRoom(), map[string]any{"activity": "gather"}, config.RoleOperator},
	}
	roles := []string{config.RoleViewer, config.RoleModerator, config.RoleOperator, config.RoleOwner}
	for _, cc := range cases {
		for _, role := range roles {
			t.Run(cc.name+"/"+role, func(t *testing.T) {
				e := newEnv(t)
				_, _, err := e.mgr.Invoke(ctx, gameID, commands.Meta{Actor: "u", Role: role}, commands.InvokeRequest{
					Name: cc.name, Target: cc.target, Args: cc.args,
				})
				if config.RoleRank(role) >= config.RoleRank(cc.min) {
					if err != nil {
						t.Fatalf("%s as %s should be allowed: %v", cc.name, role, err)
					}
				} else {
					ce := wantCode(t, err, "forbidden")
					if ce.Status != 403 {
						t.Fatalf("status = %d, want 403", ce.Status)
					}
				}
			})
		}
	}
}

func TestUnavailableHandlerAndHealth(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	// Handler missing for drain.
	e.hub.SetHandlers(gameID, serverID, []string{"kick", "message", "close_room", "end_round", "maintenance", "set_next"})
	_, _, err := e.mgr.Invoke(ctx, gameID, metaOp(), commands.InvokeRequest{Name: "drain", Target: &commands.Target{}, Args: map[string]any{"enabled": true}})
	wantCode(t, err, "command_unavailable")
	// Undeclared command.
	_, _, err = e.mgr.Invoke(ctx, gameID, metaOp(), commands.InvokeRequest{Name: "nope", Target: &commands.Target{}})
	wantCode(t, err, "command_unavailable")
	// Health degraded (heartbeat age > 3s).
	e.clock.Advance(4000)
	_, _, err = e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{Name: "kick", Target: targetPlayer()})
	ce := wantCode(t, err, "server_not_ok")
	if ce.Status != 409 {
		t.Fatalf("health status = %d, want 409", ce.Status)
	}
	// Listing reports unavailable reasons.
	res, err := e.mgr.List(ctx, gameID, serverID)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Commands) == 0 {
		t.Fatal("no commands listed")
	}
	for _, d := range res.Commands {
		if d.Available {
			t.Fatalf("command %s available while health degraded", d.Name)
		}
		if d.Name == "drain" && d.Reason != "no_handler" {
			t.Fatalf("drain reason = %q, want no_handler", d.Reason)
		}
		if d.Name == "kick" && d.Reason != "server_not_ok" {
			t.Fatalf("kick reason = %q, want server_not_ok", d.Reason)
		}
	}
}

func TestAvailabilityList(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	res, err := e.mgr.List(ctx, gameID, serverID)
	if err != nil {
		t.Fatal(err)
	}
	if res.ServerID != serverID {
		t.Fatalf("server_id = %q", res.ServerID)
	}
	byName := map[string]commands.Definition{}
	for _, d := range res.Commands {
		byName[d.Name] = d
	}
	if len(res.Commands) != len(allHandlers) {
		t.Fatalf("listed %d commands, want %d", len(res.Commands), len(allHandlers))
	}
	if d, ok := byName["kick"]; !ok || !d.Available || d.Source != "standard" || d.Scope != "player" || d.Role != "moderator" {
		t.Fatalf("kick definition wrong: %+v", d)
	}
	if d, ok := byName["set_next"]; !ok || !d.Available || d.Source != "custom" || d.Scope != "room" || d.Role != "operator" || d.TimeoutMS != 5000 {
		t.Fatalf("set_next definition wrong: %+v", d)
	}
	if d := byName["message"]; d.Available == false || len(d.Scopes) != 3 {
		t.Fatalf("message definition wrong: %+v", d)
	}
	// Missing handler is unavailable with reason.
	e.hub.SetHandlers(gameID, serverID, []string{"kick"})
	res, err = e.mgr.List(ctx, gameID, serverID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range res.Commands {
		if d.Name == "kick" {
			if !d.Available {
				t.Fatal("kick unavailable despite handler")
			}
		} else if d.Available || d.Reason != "no_handler" {
			t.Fatalf("command %s should be unavailable/no_handler: %+v", d.Name, d)
		}
	}
	// Multiple servers and no server param -> server_required.
	ctx2 := context.Background()
	if err := e.st.CreateServer(ctx2, &store.Server{GameID: gameID, ServerID: "prod2", Kind: "dedicated", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	res, err = e.mgr.List(ctx2, gameID, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.ServerID != "" || len(res.Commands) == 0 {
		t.Fatalf("multi-server list wrong: %+v", res)
	}
	for _, d := range res.Commands {
		if d.Available || d.Reason != "server_required" {
			t.Fatalf("command %s should be server_required: %+v", d.Name, d)
		}
	}
}

func TestServerSelectionAndCrossGame(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	// Absent server_id with exactly one server works.
	v, _, err := e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{Name: "kick", Target: targetPlayer()})
	if err != nil {
		t.Fatalf("auto server selection: %v", err)
	}
	if v.ServerID != serverID {
		t.Fatalf("server_id = %q, want %q", v.ServerID, serverID)
	}
	// Cross-game server id rejected.
	_, _, err = e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{ServerID: "other-srv", Name: "kick", Target: targetPlayer()})
	wantCode(t, err, "unknown_server")
	// Unknown server rejected.
	_, _, err = e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{ServerID: "nope", Name: "kick", Target: targetPlayer()})
	wantCode(t, err, "unknown_server")
	// Add a second server for the game; absent server_id now ambiguous.
	if err := e.st.CreateServer(ctx, &store.Server{GameID: gameID, ServerID: "prod2", Kind: "dedicated", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{Name: "kick", Target: targetPlayer()})
	wantCode(t, err, "server_required")
}

func TestIdempotency(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	req := commands.InvokeRequest{Name: "kick", Target: targetPlayer(), Args: map[string]any{"reason": "x"}, IdempotencyKey: "key-1"}
	v1, idem1, err := e.mgr.Invoke(ctx, gameID, metaMod(), req)
	if err != nil || idem1 {
		t.Fatalf("first invoke: %v idem=%v", err, idem1)
	}
	v2, idem2, err := e.mgr.Invoke(ctx, gameID, metaMod(), req)
	if err != nil || !idem2 {
		t.Fatalf("second invoke: %v idem=%v", err, idem2)
	}
	if v1.CommandID != v2.CommandID {
		t.Fatalf("idempotent command ids differ: %s vs %s", v1.CommandID, v2.CommandID)
	}
	if e.tr.count() != 1 {
		t.Fatalf("delivered %d times, want 1", e.tr.count())
	}
	// Bad key rejected.
	_, _, err = e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{Name: "kick", Target: targetPlayer(), IdempotencyKey: "bad key!"})
	wantCode(t, err, "invalid_idempotency_key")
}

func TestDeliveryResendDeadlineAndNewInstance(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	v, _, err := e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{Name: "message", Target: &commands.Target{}, Args: map[string]any{"text": "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if e.tr.count() != 1 {
		t.Fatalf("first delivery count = %d", e.tr.count())
	}
	msg1 := e.tr.last()
	if msg1.CommandID != v.CommandID || msg1.Attempt != 1 || msg1.Name != "message" || msg1.TimeoutMS != 10000 || msg1.DeadlineMS != msg1.IssuedAtMS+10000 {
		t.Fatalf("first delivery body wrong: %+v", msg1)
	}
	row, err := e.st.GetCommand(ctx, gameID, v.CommandID)
	if err != nil || row.State != "sent" {
		t.Fatalf("row state = %v err=%v, want sent", row, err)
	}
	// Resend at +2s, same command_id, attempt increments.
	e.clock.Advance(2000)
	e.heartbeat()
	e.mgr.Tick(ctx, e.clock.Now().UnixMilli())
	if e.tr.count() != 2 {
		t.Fatalf("after tick count = %d, want 2", e.tr.count())
	}
	msg2 := e.tr.last()
	if msg2.CommandID != msg1.CommandID || msg2.Attempt != 2 {
		t.Fatalf("resend body wrong: %+v", msg2)
	}
	// New instance before completion -> unconfirmed/new_instance.
	e.markOK(gameID, serverID, "i_2", allHandlers)
	e.mgr.OnInstance(ctx, gameID, serverID, "i_2")
	row, _ = e.st.GetCommand(ctx, gameID, v.CommandID)
	if row.State != "unconfirmed" {
		t.Fatalf("new instance state = %q, want unconfirmed", row.State)
	}
	var res map[string]any
	_ = json.Unmarshal([]byte(row.Result), &res)
	if res["status"] != "unconfirmed" || res["code"] != "new_instance" {
		t.Fatalf("new instance result = %v", res)
	}

	// Deadline expiry -> unconfirmed, never failed.
	v2, _, err := e.mgr.Invoke(ctx, gameID, metaOp(), commands.InvokeRequest{Name: "drain", Target: &commands.Target{}, Args: map[string]any{"enabled": true}})
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(10000)
	e.mgr.Tick(ctx, e.clock.Now().UnixMilli())
	row, _ = e.st.GetCommand(ctx, gameID, v2.CommandID)
	if row.State != "unconfirmed" {
		t.Fatalf("deadline state = %q, want unconfirmed", row.State)
	}
	_ = json.Unmarshal([]byte(row.Result), &res)
	if res["code"] != "deadline_exceeded" {
		t.Fatalf("deadline result = %v", res)
	}
}

func TestResultHandling(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	v, _, err := e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{Name: "kick", Target: targetPlayer()})
	if err != nil {
		t.Fatal(err)
	}
	// Unknown id ignored.
	e.mgr.HandleResult(ctx, gameID, serverID, commands.Result{CommandID: "cmd_nope", Status: "ok"})
	// Wrong server ignored.
	e.mgr.HandleResult(ctx, gameID, "other-srv", commands.Result{CommandID: v.CommandID, Status: "ok"})
	// Wrong game ignored.
	e.mgr.HandleResult(ctx, otherG, serverID, commands.Result{CommandID: v.CommandID, Status: "ok"})
	row, _ := e.st.GetCommand(ctx, gameID, v.CommandID)
	if row.State != "sent" {
		t.Fatalf("state changed by unknown/wrong-server result: %s", row.State)
	}
	// First terminal result wins.
	e.mgr.HandleResult(ctx, gameID, serverID, commands.Result{
		CommandID: v.CommandID, Status: "ok", Code: "kicked", Message: "done",
		Data: json.RawMessage(`{"left":2}`), FinishedAtMS: e.clock.Now().UnixMilli() + 50,
	})
	row, _ = e.st.GetCommand(ctx, gameID, v.CommandID)
	if row.State != "succeeded" || row.CompletedAt == nil {
		t.Fatalf("after ok: state=%s completed=%v", row.State, row.CompletedAt)
	}
	var res map[string]any
	_ = json.Unmarshal([]byte(row.Result), &res)
	if res["status"] != "ok" || res["code"] != "kicked" || res["data"].(map[string]any)["left"].(float64) != 2 {
		t.Fatalf("result json wrong: %v", res)
	}
	e.mgr.HandleResult(ctx, gameID, serverID, commands.Result{CommandID: v.CommandID, Status: "error", Code: "late"})
	row, _ = e.st.GetCommand(ctx, gameID, v.CommandID)
	if row.State != "succeeded" {
		t.Fatalf("second result overwrote terminal state: %s", row.State)
	}
	// Error -> failed, rejected -> rejected.
	v2, _, _ := e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{Name: "message", Target: &commands.Target{}, Args: map[string]any{"text": "x"}})
	e.mgr.HandleResult(ctx, gameID, serverID, commands.Result{CommandID: v2.CommandID, Status: "error", Code: "boom", Message: "no"})
	row, _ = e.st.GetCommand(ctx, gameID, v2.CommandID)
	if row.State != "failed" {
		t.Fatalf("error status gave %s", row.State)
	}
	v3, _, _ := e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{Name: "end_round", Target: targetRoom()})
	e.mgr.HandleResult(ctx, gameID, serverID, commands.Result{CommandID: v3.CommandID, Status: "rejected", Code: "no_round"})
	row, _ = e.st.GetCommand(ctx, gameID, v3.CommandID)
	if row.State != "rejected" {
		t.Fatalf("rejected status gave %s", row.State)
	}
}

func TestPendingCap(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	for i := 0; i < 16; i++ {
		if _, _, err := e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{Name: "kick", Target: targetPlayer()}); err != nil {
			t.Fatalf("command %d: %v", i, err)
		}
	}
	_, _, err := e.mgr.Invoke(ctx, gameID, metaMod(), commands.InvokeRequest{Name: "kick", Target: targetPlayer()})
	ce := wantCode(t, err, "too_many_pending")
	if ce.Status != 429 {
		t.Fatalf("status = %d, want 429", ce.Status)
	}
}

func TestAuditAndGet(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	v, _, err := e.mgr.Invoke(ctx, gameID, commands.Meta{Actor: "alice", Role: config.RoleModerator, Remote: "127.0.0.1", RequestID: "rq_1"}, commands.InvokeRequest{
		Name: "kick", Target: targetPlayer(), Args: map[string]any{"reason": "bye"}, Reason: "spam",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Denied role is audited.
	_, _, err = e.mgr.Invoke(ctx, gameID, commands.Meta{Actor: "vic", Role: config.RoleViewer}, commands.InvokeRequest{Name: "kick", Target: targetPlayer()})
	wantCode(t, err, "forbidden")
	// Successful result is audited.
	e.mgr.HandleResult(ctx, gameID, serverID, commands.Result{CommandID: v.CommandID, Status: "ok", Code: "done"})
	rows, err := e.st.ListAuditRows(ctx, store.AuditFilter{GameID: gameID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var reqOK, reqDenied, resultOK bool
	for _, r := range rows {
		if r.Action == "command.request" && r.Result == "ok" && r.Target == v.CommandID && r.Actor == "alice" {
			reqOK = true
		}
		if r.Action == "command.request" && r.Result == "denied" && r.Actor == "vic" {
			reqDenied = true
		}
		if r.Action == "command.result" && r.Result == "ok" && r.Target == v.CommandID {
			resultOK = true
		}
	}
	if !reqOK || !reqDenied || !resultOK {
		t.Fatalf("audit rows missing: reqOK=%v reqDenied=%v resultOK=%v", reqOK, reqDenied, resultOK)
	}
	// Get scoped to game.
	got, err := e.mgr.Get(ctx, gameID, v.CommandID)
	if err != nil || got.CommandID != v.CommandID || got.State != "succeeded" {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if _, err := e.mgr.Get(ctx, otherG, v.CommandID); err == nil {
		t.Fatal("cross-game Get succeeded")
	}
}
