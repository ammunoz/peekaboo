package store

import (
	"context"
	"errors"
	"math"
	"testing"
)

func TestIngestFunctionsRejectEmptyIDs(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	checks := []struct {
		name string
		err  error
	}{
		{"UpsertRun empty game", s.UpsertRun(ctx, Run{ServerID: "s", RunID: "r", Kind: "server"})},
		{"UpsertRun empty server", s.UpsertRun(ctx, Run{GameID: "g1", RunID: "r", Kind: "server"})},
		{"EndRun empty server", s.EndRun(ctx, "g1", "", "r", 1, "stopped", true)},
		{"InsertEvents empty server", func() error { _, err := s.InsertEvents(ctx, "g1", "", nil); return err }()},
		{"InsertSamples empty server", s.InsertSamples(ctx, "g1", "", nil)},
		{"LookupBatch empty server", func() error { _, _, err := s.LookupBatch(ctx, "g1", "", "b"); return err }()},
		{"SaveBatch empty game", func() error { _, err := s.SaveBatch(ctx, "", "s", "b", "{}", 1); return err }()},
		{"UpsertErrorGroup empty server", func() error {
			_, err := s.UpsertErrorGroup(ctx, ErrorGroup{GameID: "g1", Scope: "server", Fingerprint: "f"})
			return err
		}()},
		{"InsertErrorEvent empty server", s.InsertErrorEvent(ctx, ErrorEvent{GameID: "g1", GroupID: "x"})},
		{"TouchServer empty server", s.TouchServer(ctx, "g1", "", 1)},
		{"GetServerForKey empty server", func() error { _, err := s.GetServerForKey(ctx, "g1", "", "k"); return err }()},
		{"SetServerDrift empty server", s.SetServerDrift(ctx, "g1", "", 1)},
		{"ListServers empty game", func() error { _, err := s.ListServers(ctx, ""); return err }()},
		{"GetActivityRules empty game", func() error { _, err := s.GetActivityRules(ctx, ""); return err }()},
		{"PutActivityRule empty game", func() error { _, err := s.PutActivityRule(ctx, "", "a", "v", "h"); return err }()},
	}
	for _, c := range checks {
		if c.err == nil {
			t.Errorf("%s accepted empty id", c.name)
		}
	}
}

func TestRunsAndEventsAndSamples(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	pid := 4242
	if err := s.UpsertRun(ctx, Run{
		GameID: "g1", ServerID: "s", RunID: "i_1", Kind: "server",
		AppVersion: "1.0", BuildID: "b1", PID: &pid, StartedAt: 1000,
	}); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	// Upsert same run again refreshes without error.
	if err := s.UpsertRun(ctx, Run{
		GameID: "g1", ServerID: "s", RunID: "i_1", Kind: "server",
		AppVersion: "1.1", StartedAt: 1000,
	}); err != nil {
		t.Fatalf("UpsertRun again: %v", err)
	}
	if err := s.EndRun(ctx, "g1", "s", "i_1", 2000, "stopped", true); err != nil {
		t.Fatalf("EndRun: %v", err)
	}
	r, err := s.GetRun(ctx, "g1", "s", "i_1")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if r.AppVersion != "1.1" || r.EndReason != "stopped" || !r.Clean || r.EndedAt == nil || *r.EndedAt != 2000 {
		t.Fatalf("run = %+v", r)
	}
	if _, err := s.GetRun(ctx, "g1", "s", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetRun missing = %v", err)
	}

	events := []Event{
		{RecordID: "b1:0", OccurredAt: 100, ReceivedAt: 200, Name: "player.joined", PlayerRef: "p1"},
		{RecordID: "b1:1", OccurredAt: 101, ReceivedAt: 200, Name: "match.started", MatchID: "m1", Round: nil},
	}
	n, err := s.InsertEvents(ctx, "g1", "s", events)
	if err != nil || n != 2 {
		t.Fatalf("InsertEvents = %d, %v; want 2, nil", n, err)
	}
	n, err = s.InsertEvents(ctx, "g1", "s", events)
	if err != nil || n != 0 {
		t.Fatalf("InsertEvents duplicate = %d, %v; want 0, nil", n, err)
	}
	// Same record_id in another game is allowed.
	n, err = s.InsertEvents(ctx, "g2", "s", events[:1])
	if err != nil || n != 1 {
		t.Fatalf("InsertEvents other game = %d, %v", n, err)
	}

	if err := s.InsertSamples(ctx, "g1", "s", []Sample{{Metric: "rooms.open", TS: 100, Value: 3}}); err != nil {
		t.Fatalf("InsertSamples: %v", err)
	}
	if err := s.InsertSamples(ctx, "g1", "s", []Sample{{Metric: "bad", TS: 100, Value: math.NaN()}}); err == nil {
		t.Fatal("InsertSamples accepted NaN")
	}
}

func TestBatchesIdempotent(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	if _, found, err := s.LookupBatch(ctx, "g1", "s", "b_1"); err != nil || found {
		t.Fatalf("LookupBatch missing = %v, %v", found, err)
	}
	ok, err := s.SaveBatch(ctx, "g1", "s", "b_1", `{"accepted":true}`, 100)
	if err != nil || !ok {
		t.Fatalf("SaveBatch first = %v, %v", ok, err)
	}
	ok, err = s.SaveBatch(ctx, "g1", "s", "b_1", `{"accepted":false}`, 200)
	if err != nil || ok {
		t.Fatalf("SaveBatch duplicate = %v, %v", ok, err)
	}
	ack, found, err := s.LookupBatch(ctx, "g1", "s", "b_1")
	if err != nil || !found || ack != `{"accepted":true}` {
		t.Fatalf("LookupBatch = %q, %v, %v", ack, found, err)
	}
}

func TestErrorGroupsAndEvents(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	g1, err := s.UpsertErrorGroup(ctx, ErrorGroup{
		GameID: "g1", ServerID: "s", Scope: "server", Fingerprint: "abc123",
		Title: "TypeError", FirstSeen: 100, LastSeen: 100, Count: 1, Sample: `{"a":1}`,
	})
	if err != nil {
		t.Fatalf("UpsertErrorGroup: %v", err)
	}
	g2, err := s.UpsertErrorGroup(ctx, ErrorGroup{
		GameID: "g1", ServerID: "s", Scope: "server", Fingerprint: "abc123",
		Title: "TypeError2", FirstSeen: 200, LastSeen: 200, Count: 2, Sample: `{"a":2}`,
	})
	if err != nil || g1 != g2 {
		t.Fatalf("UpsertErrorGroup second = %q, %q, %v", g2, g1, err)
	}
	var count int64
	var lastSeen int64
	var title string
	if err := s.reader.QueryRowContext(ctx,
		`SELECT count, last_seen, title FROM error_groups WHERE group_id = ?`, g1).
		Scan(&count, &lastSeen, &title); err != nil {
		t.Fatal(err)
	}
	if count != 3 || lastSeen != 200 || title != "TypeError2" {
		t.Fatalf("group count=%d last=%d title=%q", count, lastSeen, title)
	}
	if err := s.InsertErrorEvent(ctx, ErrorEvent{
		GroupID: g1, GameID: "g1", ServerID: "s", At: 200, ReceivedAt: 201, Detail: `{"x":1}`,
	}); err != nil {
		t.Fatalf("InsertErrorEvent: %v", err)
	}
	if _, err := s.UpsertErrorGroup(ctx, ErrorGroup{GameID: "g1", ServerID: "s", Scope: "bogus", Fingerprint: "f"}); err == nil {
		t.Fatal("bad scope accepted")
	}
}

func TestServerLookupTouchDriftAndActivityRules(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	for _, srv := range []*Server{
		{GameID: "g1", ServerID: "a", Kind: "dedicated", KeyID: "k1", KeySecret: "x", CreatedAt: 1},
		{GameID: "g1", ServerID: "b", Kind: "dedicated", KeyID: "k2", KeySecret: "y", CreatedAt: 1},
	} {
		if err := s.CreateServer(ctx, srv); err != nil {
			t.Fatal(err)
		}
	}
	srv, err := s.GetServerForKey(ctx, "g1", "b", "k2")
	if err != nil || srv.ServerID != "b" {
		t.Fatalf("GetServerForKey = %+v, %v", srv, err)
	}
	// Key of b must not resolve for a.
	if _, err := s.GetServerForKey(ctx, "g1", "a", "k2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetServerForKey wrong server = %v", err)
	}
	if err := s.TouchServer(ctx, "g1", "a", 500); err != nil {
		t.Fatalf("TouchServer: %v", err)
	}
	if err := s.TouchServer(ctx, "g1", "missing", 500); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TouchServer missing = %v", err)
	}
	if err := s.SetServerDrift(ctx, "g1", "b", 1); err != nil {
		t.Fatalf("SetServerDrift: %v", err)
	}
	if err := s.SetServerDrift(ctx, "g1", "b", 2); err == nil {
		t.Fatal("bad drift accepted")
	}
	list, err := s.ListServers(ctx, "g1")
	if err != nil || len(list) != 2 || list[1].Drift != 1 || list[0].LastSeenAt == nil || *list[0].LastSeenAt != 500 {
		t.Fatalf("ListServers = %+v, %v", list, err)
	}

	ok, err := s.PutActivityRule(ctx, "g1", "gather", "v1", "hash1")
	if err != nil || !ok {
		t.Fatalf("PutActivityRule = %v, %v", ok, err)
	}
	ok, err = s.PutActivityRule(ctx, "g1", "gather", "v1", "hash2")
	if err != nil || ok {
		t.Fatalf("PutActivityRule duplicate = %v, %v", ok, err)
	}
	rules, err := s.GetActivityRules(ctx, "g1")
	if err != nil || rules["gather@v1"] != "hash1" {
		t.Fatalf("GetActivityRules = %v, %v", rules, err)
	}
}
