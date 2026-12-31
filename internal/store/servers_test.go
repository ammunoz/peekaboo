package store

import (
	"context"
	"errors"
	"testing"
)

func TestRotateServerKey(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	if err := s.UpsertGame(ctx, "my-game", "My Game", 1000); err != nil {
		t.Fatal(err)
	}
	srv := &Server{
		GameID: "my-game", ServerID: "prod-1", Kind: "dedicated",
		KeyID: "k_old", KeySecret: "old-secret", CreatedAt: 1000,
	}
	if err := s.CreateServer(ctx, srv); err != nil {
		t.Fatal(err)
	}
	other := &Server{
		GameID: "my-game", ServerID: "prod-2", Kind: "dedicated",
		KeyID: "k_other", KeySecret: "other-secret", CreatedAt: 2000,
	}
	if err := s.CreateServer(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertEvents(ctx, "my-game", "prod-1", []Event{{
		RecordID: "r1", OccurredAt: 10, ReceivedAt: 10, Name: "game.start",
	}}); err != nil {
		t.Fatal(err)
	}
	// Operator-edited alert rule must survive; a missing default rule must be healed.
	rule, err := s.GetAlertRule(ctx, "my-game", "prod-1", AlertServerDown)
	if err != nil {
		t.Fatal(err)
	}
	rule.Enabled = false
	rule.HoldS = 99
	if err := s.UpdateAlertRule(ctx, *rule); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx,
		`DELETE FROM alert_rules WHERE game_id = ? AND server_id = ? AND kind = ?`,
		"my-game", "prod-1", AlertMemory); err != nil {
		t.Fatal(err)
	}

	if err := s.RotateServerKey(ctx, "my-game", "prod-1", "k_new", "new-secret"); err != nil {
		t.Fatalf("RotateServerKey: %v", err)
	}
	if _, err := s.GetServerByKeyID(ctx, "my-game", "k_old"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old key lookup err = %v, want ErrNotFound", err)
	}
	got, err := s.GetServerByKeyID(ctx, "my-game", "k_new")
	if err != nil {
		t.Fatalf("new key lookup: %v", err)
	}
	if got.KeySecret != "new-secret" || got.Kind != "dedicated" || got.CreatedAt != 1000 || got.ServerID != "prod-1" {
		t.Fatalf("rotated server = %+v", got)
	}
	stillOther, err := s.GetServer(ctx, "my-game", "prod-2")
	if err != nil {
		t.Fatal(err)
	}
	if stillOther.KeyID != "k_other" || stillOther.KeySecret != "other-secret" {
		t.Fatalf("other server changed: %+v", stillOther)
	}
	events, err := s.CountEvents(ctx, "my-game", "prod-1")
	if err != nil || events != 1 {
		t.Fatalf("events after rotate = %d, %v", events, err)
	}
	rules, err := s.ListAlertRules(ctx, "my-game", "prod-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != len(DefaultAlertRulesFor("dedicated")) {
		t.Fatalf("alert rules = %d, want %d", len(rules), len(DefaultAlertRulesFor("dedicated")))
	}
	for _, r := range rules {
		if r.Kind == AlertServerDown && (r.Enabled || r.HoldS != 99) {
			t.Fatalf("edited alert rule overwritten: %+v", r)
		}
	}

	if err := s.RotateServerKey(ctx, "my-game", "missing", "k_x", "secret"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown server err = %v, want ErrNotFound", err)
	}
	if err := s.RotateServerKey(ctx, "my-game", "prod-1", "", "secret"); err == nil {
		t.Fatal("empty key_id accepted")
	}
}
