package agentws_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/agentws"
)

func TestHelloHandlersAndHandlersMessage(t *testing.T) {
	clockMS := int64(1766966400000)
	env := newTestEnv(t, clockMS)
	addServer(t, env.st, testGame, "prod", "k1", newSecret(), clockMS)
	// Use the stored server's actual secret.
	srv, err := env.st.GetServer(t.Context(), testGame, "prod")
	if err != nil {
		t.Fatal(err)
	}
	c := dial(t, env.ts, testGame, "prod", "k1", secretBytes(t, srv.KeySecret))
	c.auth("")
	if err := c.send("hello", agentws.HelloBody{
		Build:        agentws.BuildBody{AppVersion: "1.0.0", BuildID: "b1", Engine: "godot-4.5"},
		Addon:        agentws.AddonBody{Version: "1.0.0"},
		Instance:     agentws.InstanceBody{ID: "i_1", PID: 1234, StartedAtMS: clockMS},
		Capabilities: fullCaps(),
		Handlers:     []string{"kick", "message"},
	}); err != nil {
		t.Fatal(err)
	}
	var hok agentws.HelloOKBody
	c.expectType("hello_ok", &hok)
	if err := c.send("declarations", json.RawMessage(manifestMap(t, testGame, nil))); err != nil {
		t.Fatal(err)
	}
	var dok agentws.DeclarationsOKBody
	c.expectType("declarations_ok", &dok)
	snap, ok := env.hub.Snapshot(testGame, "prod")
	if !ok || len(snap.Handlers) != 2 || snap.Handlers[0] != "kick" || snap.Handlers[1] != "message" {
		t.Fatalf("handlers after hello = %v", snap.Handlers)
	}
	if err := c.send("handlers", map[string]any{"names": []string{"kick"}, "future": true}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		snap, _ = env.hub.Snapshot(testGame, "prod")
		if len(snap.Handlers) == 1 && snap.Handlers[0] == "kick" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("handlers message not applied: %v", snap.Handlers)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOldAddonWithoutHandlersOffersNone(t *testing.T) {
	clockMS := int64(1766966400000)
	env := newTestEnv(t, clockMS)
	addServer(t, env.st, testGame, "prod", "k1", newSecret(), clockMS)
	srv, _ := env.st.GetServer(t.Context(), testGame, "prod")
	c := dial(t, env.ts, testGame, "prod", "k1", secretBytes(t, srv.KeySecret))
	c.auth("")
	c.helloAndDeclare(manifestMap(t, testGame, nil), fullCaps(), "i_old")
	snap, ok := env.hub.Snapshot(testGame, "prod")
	if !ok || len(snap.Handlers) != 0 {
		t.Fatalf("old addon handlers = %v, want empty", snap.Handlers)
	}
}

func TestSendCommandAndResultCallback(t *testing.T) {
	clockMS := int64(1766966400000)
	resultCh := make(chan agentws.CommandResultBody, 1)
	helloCh := make(chan string, 2)
	env := newTestEnv(t, clockMS, func(cfg *agentws.Config) {
		cfg.OnCommandResult = func(gameID, serverID string, body agentws.CommandResultBody) {
			resultCh <- body
		}
		cfg.OnHello = func(gameID, serverID, instanceID string) {
			helloCh <- instanceID
		}
	})
	addServer(t, env.st, testGame, "prod", "k1", newSecret(), clockMS)
	srv, _ := env.st.GetServer(t.Context(), testGame, "prod")
	c := dial(t, env.ts, testGame, "prod", "k1", secretBytes(t, srv.KeySecret))
	c.auth("")
	c.helloAndDeclare(manifestMap(t, testGame, nil), fullCaps(), "i_cmd")
	select {
	case id := <-helloCh:
		if id != "i_cmd" {
			t.Fatalf("OnHello instance = %q", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnHello not called")
	}
	body := agentws.CommandBody{
		CommandID: "cmd_1", Name: "kick",
		Target: map[string]any{"player_ref": "p1"}, Args: map[string]any{"reason": "x"},
		IssuedAtMS: clockMS, DeadlineMS: clockMS + 10000, TimeoutMS: 10000, Attempt: 1,
	}
	if err := env.srv.SendCommand(testGame, "prod", body); err != nil {
		t.Fatalf("SendCommand: %v", err)
	}
	var got agentws.CommandBody
	c.expectType("command", &got)
	if got.CommandID != "cmd_1" || got.Name != "kick" || got.Target["player_ref"] != "p1" || got.Attempt != 1 || got.TimeoutMS != 10000 {
		t.Fatalf("command body = %+v", got)
	}
	if err := c.send("command_result", agentws.CommandResultBody{
		CommandID: "cmd_1", Status: "ok", Code: "done", Message: "ok",
		Data: json.RawMessage(`{"n":1}`), FinishedAtMS: clockMS + 100,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-resultCh:
		if res.CommandID != "cmd_1" || res.Status != "ok" || res.Code != "done" || string(res.Data) != `{"n":1}` {
			t.Fatalf("callback result = %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnCommandResult not called")
	}
	if err := env.srv.SendCommand("missing-game", "prod", body); err == nil {
		t.Fatal("SendCommand to unknown server succeeded")
	}
}
