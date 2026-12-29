package admin_test

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/admin"
	"github.com/ammunoz/peekaboo/internal/commands"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/store"
	"github.com/ammunoz/peekaboo/web"
)

func newTestServer(t *testing.T, srv *admin.Server) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts
}

type recordingTransport struct {
	mu   sync.Mutex
	msgs []commands.CommandMessage
}

func (r *recordingTransport) SendCommand(gameID, serverID string, msg commands.CommandMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, msg)
	return nil
}
func (r *recordingTransport) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.msgs)
}

func commandHarness(t *testing.T, grants config.Grants) (*harness, *commands.Manager, *recordingTransport) {
	t.Helper()
	st, h, hash := seed(t)
	h.Connect(gameA, serverA, "i_1", "dedicated")
	h.SetInstance(gameA, serverA, "i_1", 4242, 1700000000000)
	h.SetCapabilities(gameA, serverA, map[string]int{"core": 1, "commands": 1, "rooms": 1, "players": 1})
	h.SetDeclared(gameA, serverA, hash, hash, nil)
	h.SetHandlers(gameA, serverA, []string{"kick", "message", "close_room", "end_round", "drain", "maintenance", "set_next"})
	h.ApplyRooms(gameA, serverA, []hub.RoomChange{
		{RoomID: "r_1", State: map[string]any{"players": []any{map[string]any{"ref": "p1"}}}},
	})
	tr := &recordingTransport{}
	mgr := commands.New(commands.Config{Store: st, Hub: h, Transport: tr})
	srv := admin.New(admin.Config{
		Store: st, Hub: h, TailscaleHost: tsHost, Grants: grants, UI: web.FS(),
		Heartbeat: 30 * time.Millisecond, Commands: mgr,
	})
	t.Cleanup(srv.Close)
	ts := newTestServer(t, srv)
	hs := &harness{t: t, st: st, hub: h, srv: srv, ts: ts, now: time.Now(), grants: grants}
	return hs, mgr, tr
}

func TestCommandsListAndRoleMatrix(t *testing.T) {
	st, h, hash := seed(t)
	_ = st
	h.Connect(gameA, serverA, "i_1", "dedicated")
	h.SetInstance(gameA, serverA, "i_1", 4242, 1700000000000)
	h.SetDeclared(gameA, serverA, hash, hash, nil)
	h.SetHandlers(gameA, serverA, []string{"kick", "message", "close_room", "end_round", "drain", "maintenance", "set_next"})
	h.ApplyRooms(gameA, serverA, []hub.RoomChange{
		{RoomID: "r_1", State: map[string]any{"players": []any{map[string]any{"ref": "p1"}}}},
	})
	tr := &recordingTransport{}
	mgr := commands.New(commands.Config{Store: st, Hub: h, Transport: tr})
	srv := admin.New(admin.Config{
		Store: st, Hub: h, TailscaleHost: tsHost,
		Grants: config.Grants{
			{Login: "viewer", Game: gameA, Role: config.RoleViewer},
			{Login: "mod", Game: gameA, Role: config.RoleModerator},
			{Login: "op", Game: gameA, Role: config.RoleOperator},
			{Login: "owner", Game: "*", Role: config.RoleOwner},
		},
		UI: web.FS(), Commands: mgr,
	})
	t.Cleanup(srv.Close)
	hs := &harness{t: t, st: st, hub: h, srv: srv, ts: newTestServer(t, srv), now: time.Now()}

	// GET list as viewer.
	code, out := getJSON(hs, "/api/v1/games/"+gameA+"/commands", "viewer")
	if code != 200 {
		t.Fatalf("GET commands = %d %v", code, out)
	}
	if out["server_id"] != serverA {
		t.Fatalf("server_id = %v", out["server_id"])
	}
	cmds := out["commands"].([]any)
	if len(cmds) != 7 {
		t.Fatalf("commands count = %d, want 7", len(cmds))
	}
	byName := map[string]map[string]any{}
	for _, c := range cmds {
		cm := c.(map[string]any)
		byName[cm["name"].(string)] = cm
	}
	kick := byName["kick"]
	if kick["available"] != true || kick["source"] != "standard" || kick["scope"] != "player" || kick["role"] != "moderator" || kick["danger"] != "high" {
		t.Fatalf("kick entry = %v", kick)
	}
	closeRoom := byName["close_room"]
	if closeRoom["role"] != "operator" || closeRoom["available"] != true {
		t.Fatalf("close_room entry = %v", closeRoom)
	}
	setNext := byName["set_next"]
	if setNext["source"] != "custom" || setNext["role"] != "operator" || setNext["timeout_ms"].(float64) != 5000 {
		t.Fatalf("set_next entry = %v", setNext)
	}

	post := func(login, body string) (int, map[string]any) {
		return postJSON(hs, "/api/v1/games/"+gameA+"/commands", login, body)
	}
	validKick := `{"server_id":"prod","name":"kick","target":{"player_ref":"p1"},"args":{"reason":"bye"}}`
	validClose := `{"server_id":"prod","name":"close_room","target":{"room_id":"r_1"},"args":{"reason":"empty"}}`
	validDrain := `{"server_id":"prod","name":"drain","target":{},"args":{"enabled":true}}`
	validDiag := `{"server_id":"prod","name":"end_round","target":{"room_id":"r_1"},"args":{}}`

	if code, out := post("viewer", validKick); code != 403 {
		t.Fatalf("viewer kick = %d %v, want 403", code, out)
	}
	if code, out := post("mod", validKick); code != 200 {
		t.Fatalf("mod kick = %d %v", code, out)
	}
	if code, out := post("mod", validDiag); code != 200 {
		t.Fatalf("mod end_round = %d %v", code, out)
	}
	if code, _ := post("mod", validClose); code != 403 {
		t.Fatalf("mod close_room = %d, want 403", code)
	}
	if code, out := post("op", validClose); code != 200 {
		t.Fatalf("op close_room = %d %v", code, out)
	}
	if code, out := post("op", validDrain); code != 200 {
		t.Fatalf("op drain = %d %v", code, out)
	}
	if code, out := post("owner", `{"server_id":"prod","name":"maintenance","target":{},"args":{"enabled":true,"message":"up"}}`); code != 200 {
		t.Fatalf("owner maintenance = %d %v", code, out)
	}
	if tr.count() != 5 {
		t.Fatalf("delivered %d commands, want 5", tr.count())
	}

	// GET detail and unknown id.
	firstCode, first := post("mod", validKick)
	if firstCode != 200 {
		t.Fatalf("first kick = %d %v", firstCode, first)
	}
	id := first["command"].(map[string]any)["command_id"].(string)
	code, detail := getJSON(hs, "/api/v1/games/"+gameA+"/commands/"+id, "viewer")
	if code != 200 || detail["command"].(map[string]any)["command_id"] != id {
		t.Fatalf("GET detail = %d %v", code, detail)
	}
	if code, _ := getJSON(hs, "/api/v1/games/"+gameA+"/commands/cmd_missing", "viewer"); code != 404 {
		t.Fatalf("GET missing = %d, want 404", code)
	}
	// gameB has no commands capability.
	if code, _ := getJSON(hs, "/api/v1/games/"+gameB+"/commands", "owner"); code != 404 {
		t.Fatalf("GET commands on plain game = %d, want 404", code)
	}
}

func TestCommandsValidationHTTP(t *testing.T) {
	hs, _, _ := commandHarness(t, config.Grants{
		{Login: "mod", Game: gameA, Role: config.RoleModerator},
		{Login: "op", Game: gameA, Role: config.RoleOperator},
	})
	post := func(login, body string) (int, map[string]any) {
		return postJSON(hs, "/api/v1/games/"+gameA+"/commands", login, body)
	}
	bad := []string{
		`{"server_id":"prod","name":"kick","target":{"player_ref":"p1"},"args":{"ban":true}}`,
		`{"server_id":"prod","name":"kick","target":{"player_ref":"p1"},"args":{"reason":123}}`,
		`{"server_id":"prod","name":"message","target":{},"args":{"text":"` + string(make([]byte, 201)) + `"}}`,
		`{"server_id":"prod","name":"kick","args":{}}`,
		`{"server_id":"prod","name":"close_room","target":{"room_id":"r_missing"},"args":{}}`,
		`{"server_id":"prod","name":"kick","target":{"player_ref":"p_missing"},"args":{}}`,
		`{"server_id":"prod","name":"drain","target":{},"args":{"enabled":"yes"}}`,
		`{"server_id":"client","name":"kick","target":{"player_ref":"p1"},"args":{}}`,
		`{"server_id":"prod","name":"kick","target":{"player_ref":"p1"},"args":{},"bogus":1}`,
		`{"server_id":"prod","name":"nope","target":{},"args":{}}`,
		`not json`,
	}
	for _, body := range bad {
		code, out := post("op", body)
		if code != 400 {
			t.Fatalf("POST %s = %d %v, want 400", body, code, out)
		}
		if out["error"] == nil || out["error"] == "" {
			t.Fatalf("POST %s missing error code: %v", body, out)
		}
	}
	// Missing handler -> unavailable.
	hs.hub.SetHandlers(gameA, serverA, []string{"kick"})
	code, out := post("op", `{"server_id":"prod","name":"drain","target":{},"args":{"enabled":true}}`)
	if code != 400 || out["error"] != "command_unavailable" {
		t.Fatalf("unavailable handler = %d %v", code, out)
	}
	code, out = getJSON(hs, "/api/v1/games/"+gameA+"/commands", "op")
	if code != 200 {
		t.Fatalf("list = %d", code)
	}
	for _, c := range out["commands"].([]any) {
		cm := c.(map[string]any)
		if cm["name"] == "drain" && (cm["available"] != false || cm["reason"] != "no_handler") {
			t.Fatalf("drain availability = %v", cm)
		}
	}
}

func TestCommandsHealthIdempotencyAndAudit(t *testing.T) {
	hs, _, tr := commandHarness(t, config.Grants{
		{Login: "mod", Game: gameA, Role: config.RoleModerator},
	})
	body := `{"server_id":"prod","name":"kick","target":{"player_ref":"p1"},"args":{"reason":"x"},"idempotency_key":"k1"}`
	code1, out1 := postJSON(hs, "/api/v1/games/"+gameA+"/commands", "mod", body)
	if code1 != 200 {
		t.Fatalf("first POST = %d %v", code1, out1)
	}
	code2, out2 := postJSON(hs, "/api/v1/games/"+gameA+"/commands", "mod", body)
	if code2 != 200 || out2["idempotent"] != true {
		t.Fatalf("second POST = %d %v", code2, out2)
	}
	id1 := out1["command"].(map[string]any)["command_id"]
	id2 := out2["command"].(map[string]any)["command_id"]
	if id1 != id2 || tr.count() != 1 {
		t.Fatalf("idempotency broken: ids %v %v deliveries %d", id1, id2, tr.count())
	}
	// Audit request row.
	rows, err := hs.st.ListAuditRows(context.Background(), store.AuditFilter{GameID: gameA, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.Action == "command.request" && r.Result == "ok" && r.Target == id1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("command.request audit row missing: %+v", rows)
	}
	// Health not ok -> 409 with clear code.
	hs.hub.Disconnect(gameA, serverA, true, "test")
	code, out := postJSON(hs, "/api/v1/games/"+gameA+"/commands", "mod",
		`{"server_id":"prod","name":"message","target":{},"args":{"text":"hi"}}`)
	if code != 409 || out["error"] != "server_not_ok" {
		t.Fatalf("unhealthy POST = %d %v, want 409 server_not_ok", code, out)
	}
}
