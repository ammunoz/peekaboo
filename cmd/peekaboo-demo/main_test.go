package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

const fixtureManifest = `{
  "manifest_version": 1,
  "game_id": "demo-fixture",
  "display_name": "Demo Fixture",
  "capabilities": ["rooms", "players", "matches", "scores", "participation", "custom_events", "feedback"],
  "player_identity": "seat",
  "labels": {"rooms": "Sessions", "activity": "Mode"},
  "activities": [
    {
      "id": "harvest",
      "label": "Harvest",
      "rules_version": "harvest-2",
      "score_direction": "higher",
      "stats": [
        {"key": "basket_full", "type": "flag"},
        {"key": "chain", "type": "int"}
      ]
    },
    {
      "id": "sprint",
      "label": "Sprint",
      "rules_version": "sprint-1",
      "score_direction": "lower",
      "stats": [
        {"key": "clean_run", "type": "bool"}
      ]
    }
  ],
  "round_flags": [{"key": "bonus_time", "label": "Bonus time"}],
  "metrics": [
    {"key": "sessions.open", "label": "Open sessions", "unit": "count"},
    {"key": "tick.rate", "label": "Tick rate", "unit": "per_second"}
  ],
  "events": [
    {
      "name": "game.boost",
      "version": 1,
      "props": {
        "mode": {"type": "enum", "values": ["dash", "shield"]},
        "power": {"type": "int"}
      }
    }
  ],
  "feedback": [
    {
      "id": "post_round",
      "version": 1,
      "label": "Post-round",
      "headline": "fun",
      "questions": [
        {"key": "fun", "type": "int", "min": 1, "max": 5, "label": "How fun?"},
        {"key": "again", "type": "bool", "label": "Play again?"},
        {"key": "mood", "type": "enum", "values": ["calm", "chaotic"], "label": "Mood?"},
        {"key": "note", "type": "string", "max_len": 200, "label": "Notes"}
      ]
    }
  ]
}`

func writeFixture(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "peekaboo.json")
	if err := os.WriteFile(p, []byte(fixtureManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func openTestStore(t *testing.T, dir string) (*store.Store, string) {
	t.Helper()
	p := filepath.Join(dir, "peekaboo.db")
	st, err := store.Open(p)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st, p
}

func registerGame(t *testing.T, st *store.Store, data []byte) *manifest.Manifest {
	t.Helper()
	ctx := context.Background()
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
	if err := st.UpsertGame(ctx, m.GameID, m.DisplayName, 1000); err != nil {
		t.Fatal(err)
	}
	if len(m.Feedback) > 0 {
		rows := make([]store.FeedbackFormRow, 0, len(m.Feedback))
		for _, f := range m.Feedback {
			def, defHash, err := manifest.FeedbackDefinition(f)
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, store.FeedbackFormRow{
				FormID: f.ID, Version: f.Version, Hash: defHash,
				Definition: def, FirstSeenAt: 1000,
			})
		}
		if err := st.RegisterFeedbackForms(ctx, m.GameID, rows); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.PutManifest(ctx, m.GameID, hash, string(canon), 1000, "test"); err != nil {
		t.Fatal(err)
	}
	for _, a := range m.Activities {
		h, err := manifest.ActivityDefinitionHash(a)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.PutActivityRule(ctx, m.GameID, a.ID, a.RulesVersion, h); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetCurrentManifest(ctx, m.GameID, hash); err != nil {
		t.Fatal(err)
	}
	return m
}

func countInt(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := st.ReadDB().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return n
}

func TestSeederFillsDatabaseAndRefusesSecondRun(t *testing.T) {
	dir := t.TempDir()
	manifestPath := writeFixture(t, dir)
	st, dbPath := openTestStore(t, dir)
	ctx := context.Background()
	m := registerGame(t, st, []byte(fixtureManifest))

	// An unrelated registered game must not trigger the refusal check.
	if err := st.UpsertGame(ctx, "other-game", "Other Game", 1000); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateServer(ctx, &store.Server{
		GameID: m.GameID, ServerID: "dev", Kind: "dedicated",
		KeyID: "dev-key", KeySecret: "secret", CreatedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}

	fixedNow := time.Date(2026, 6, 15, 12, 34, 56, 0, time.UTC)
	o := opts{
		DBPath: dbPath, ManifestPath: manifestPath,
		GameID: m.GameID, ServerID: "dev",
		Now: func() time.Time { return fixedNow }, RandSeed: 1,
	}
	if err := run(o); err != nil {
		t.Fatalf("run: %v", err)
	}

	// Every expected table has data for the target game/server.
	for _, table := range []string{
		"events", "runs", "samples", "error_groups", "error_events",
		"feedback_responses", "feedback_prompts", "feedback_answers",
		"players", "matches", "rounds", "round_players", "departures",
		"agg_hist", "agg_count", "agg_rollup",
	} {
		q := "SELECT count(*) FROM " + table
		var args []any
		if table != "feedback_answers" {
			q += " WHERE game_id = ?"
			args = append(args, m.GameID)
		} else {
			q = "SELECT count(*) FROM feedback_answers a JOIN feedback_responses r ON r.id = a.response_id WHERE r.game_id = ?"
			args = append(args, m.GameID)
		}
		if n := countInt(t, st, q, args...); n == 0 {
			t.Errorf("%s has no rows", table)
		}
	}
	if n := countInt(t, st, "SELECT count(*) FROM audit_log WHERE game_id = ? AND action = 'demo.seed' AND actor = 'demo-seeder' AND role = 'demo'", m.GameID); n < 2 {
		t.Errorf("audit_log demo.seed rows = %d, want >= 2", n)
	}

	// No client server was registered, so the seeder must not create one.
	if n := countInt(t, st, "SELECT count(*) FROM servers WHERE game_id = ?", m.GameID); n != 1 {
		t.Errorf("servers for game = %d, want 1 (seeder must not create server rows)", n)
	}
	if n := countInt(t, st, "SELECT count(*) FROM runs WHERE game_id = ? AND server_id = 'dev' AND kind = 'server'", m.GameID); n < 20 {
		t.Errorf("server runs = %d, want server runs across the window", n)
	}
	if n := countInt(t, st, "SELECT count(DISTINCT app_version) FROM runs WHERE game_id = ? AND server_id = 'dev'", m.GameID); n < 2 {
		t.Errorf("distinct app versions = %d, want >= 2", n)
	}
	if n := countInt(t, st, "SELECT count(*) FROM runs WHERE game_id = ? AND server_id = 'dev' AND ended_at IS NULL", m.GameID); n != 0 {
		t.Errorf("unfinished runs = %d, want 0", n)
	}

	// Manifest-derived custom events, metrics and feedback forms.
	for _, decl := range m.Events {
		if n := countInt(t, st, "SELECT count(*) FROM events WHERE game_id = ? AND server_id = 'dev' AND name = ?", m.GameID, decl.Name); n == 0 {
			t.Errorf("custom event %q missing", decl.Name)
		}
	}
	for _, metric := range m.Metrics {
		if n := countInt(t, st, "SELECT count(*) FROM samples WHERE game_id = ? AND server_id = 'dev' AND metric = ?", m.GameID, metric.Key); n == 0 {
			t.Errorf("metric %q has no samples", metric.Key)
		}
	}
	for _, f := range m.Feedback {
		if n := countInt(t, st, "SELECT count(*) FROM feedback_responses WHERE game_id = ? AND server_id = 'dev' AND form_id = ? AND form_version = ? AND source = 'server'", m.GameID, f.ID, f.Version); n == 0 {
			t.Errorf("feedback form %s v%d has no responses", f.ID, f.Version)
		}
	}
	if n := countInt(t, st, "SELECT count(*) FROM feedback_responses WHERE game_id = ?", m.GameID); n != 200 {
		t.Errorf("feedback responses = %d, want 200", n)
	}
	if n := countInt(t, st, "SELECT count(*) FROM feedback_responses WHERE game_id = ? AND reviewed_at IS NOT NULL", m.GameID); n != 0 {
		t.Errorf("reviewed seeded responses = %d, want 0", n)
	}
	if n := countInt(t, st, "SELECT count(*) FROM feedback_responses WHERE game_id = ? AND has_comment = 1", m.GameID); n == 0 {
		t.Errorf("no feedback responses with comments")
	}
	if n := countInt(t, st, "SELECT count(*) FROM feedback_prompts WHERE game_id = ? AND source = 'server'", m.GameID); n < 150 {
		t.Errorf("feedback prompts = %d, want >= 150", n)
	}
	if n := countInt(t, st, `SELECT count(*) FROM feedback_responses r
		WHERE r.game_id = ? AND (r.prompt_id = '' OR NOT EXISTS (
			SELECT 1 FROM feedback_prompts p WHERE p.game_id = r.game_id AND p.prompt_id = r.prompt_id))`, m.GameID); n != 0 {
		t.Errorf("responses without matching prompt = %d", n)
	}
	if n := countInt(t, st, `SELECT count(*) FROM feedback_responses r
		WHERE r.game_id = ? AND NOT EXISTS (
			SELECT 1 FROM players p WHERE p.game_id = r.game_id AND p.player_ref = r.player_ref)`, m.GameID); n != 0 {
		t.Errorf("responses with unknown player_ref = %d", n)
	}
	if n := countInt(t, st, `SELECT count(*) FROM feedback_answers a
		LEFT JOIN feedback_responses r ON r.id = a.response_id WHERE r.id IS NULL`); n != 0 {
		t.Errorf("orphan feedback answers = %d", n)
	}
	if n := countInt(t, st, `SELECT count(*) FROM feedback_responses r
		WHERE r.game_id = ? AND r.has_comment = 1 AND NOT EXISTS (
			SELECT 1 FROM feedback_answers a
			WHERE a.response_id = r.id AND a.text IS NOT NULL AND a.text != '')`, m.GameID); n != 0 {
		t.Errorf("has_comment without comment text = %d", n)
	}
	if n := countInt(t, st, `SELECT count(*) FROM feedback_responses r
		WHERE r.game_id = ? AND r.has_comment = 0 AND EXISTS (
			SELECT 1 FROM feedback_answers a
			WHERE a.response_id = r.id AND a.text IS NOT NULL AND a.text != '' AND a.question_key = 'note')`, m.GameID); n != 0 {
		t.Errorf("comment text without has_comment = %d", n)
	}

	// Error groups: scope server, varied statuses, events linked to runs.
	if n := countInt(t, st, "SELECT count(*) FROM error_groups WHERE game_id = ? AND server_id = 'dev' AND scope = 'server'", m.GameID); n < 3 {
		t.Errorf("error groups = %d, want >= 3", n)
	}
	if n := countInt(t, st, "SELECT count(DISTINCT status) FROM error_groups WHERE game_id = ? AND server_id = 'dev'", m.GameID); n < 2 {
		t.Errorf("distinct error group statuses = %d, want >= 2", n)
	}
	if n := countInt(t, st, `SELECT count(*) FROM error_events e
		WHERE e.game_id = ? AND e.server_id = 'dev' AND NOT EXISTS (
			SELECT 1 FROM runs r WHERE r.game_id = e.game_id AND r.server_id = e.server_id AND r.run_id = e.run_id)`, m.GameID); n != 0 {
		t.Errorf("error events with unknown run = %d", n)
	}

	// Release consistency: events match their run's app_version+build_id and
	// aggregate rows carry multiple releases.
	if n := countInt(t, st, `SELECT count(*) FROM events e
		JOIN runs r ON r.game_id = e.game_id AND r.server_id = e.server_id AND r.run_id = e.run_id
		WHERE e.game_id = ? AND e.server_id = 'dev'
		  AND e.release != (r.app_version || '+' || r.build_id)`, m.GameID); n != 0 {
		t.Errorf("events with mismatched release = %d", n)
	}
	if n := countInt(t, st, "SELECT count(DISTINCT release) FROM agg_count WHERE game_id = ? AND server_id = 'dev' AND release != ''", m.GameID); n < 2 {
		t.Errorf("distinct aggregate releases = %d, want >= 2", n)
	}
	if n := countInt(t, st, "SELECT count(*) FROM events WHERE game_id = ? AND server_id = 'dev' AND release = ''", m.GameID); n != 0 {
		t.Errorf("events with empty release = %d", n)
	}
	// All-time rollup rows exist with raw_finalized_at left NULL.
	if n := countInt(t, st, "SELECT count(*) FROM agg_rollup WHERE game_id = ? AND server_id = 'dev' AND raw_finalized_at IS NULL", m.GameID); n == 0 {
		t.Errorf("no unfinalized agg_rollup rows")
	}

	// Server health metadata.
	srv, err := st.GetServer(ctx, m.GameID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if srv.LastSeenAt == nil || *srv.LastSeenAt > fixedNow.UnixMilli() || *srv.LastSeenAt < fixedNow.Add(-5*time.Minute).UnixMilli() {
		t.Errorf("last_seen_at = %v, want recent and <= now", srv.LastSeenAt)
	}
	if srv.Drift != 0 {
		t.Errorf("drift = %d, want 0", srv.Drift)
	}

	// All seeded timestamps lie in [now-30d, now].
	lower := fixedNow.Add(-30 * 24 * time.Hour).UnixMilli()
	upper := fixedNow.UnixMilli()
	checkWindow := func(name string, minQ, maxQ string, args ...any) {
		t.Helper()
		minV := countInt(t, st, minQ, args...)
		maxV := countInt(t, st, maxQ, args...)
		if minV < lower || maxV > upper {
			t.Errorf("%s window = [%d, %d], want within [%d, %d]", name, minV, maxV, lower, upper)
		}
	}
	checkWindow("events",
		"SELECT COALESCE(MIN(occurred_at), 0) FROM events WHERE game_id = ? AND server_id = 'dev'",
		"SELECT COALESCE(MAX(received_at), 0) FROM events WHERE game_id = ? AND server_id = 'dev'", m.GameID)
	checkWindow("runs",
		"SELECT COALESCE(MIN(started_at), 0) FROM runs WHERE game_id = ? AND server_id = 'dev'",
		"SELECT COALESCE(MAX(ended_at), 0) FROM runs WHERE game_id = ? AND server_id = 'dev'", m.GameID)
	checkWindow("samples",
		"SELECT COALESCE(MIN(ts), 0) FROM samples WHERE game_id = ? AND server_id = 'dev'",
		"SELECT COALESCE(MAX(ts), 0) FROM samples WHERE game_id = ? AND server_id = 'dev'", m.GameID)
	checkWindow("error_events",
		"SELECT COALESCE(MIN(at), 0) FROM error_events WHERE game_id = ? AND server_id = 'dev'",
		"SELECT COALESCE(MAX(received_at), 0) FROM error_events WHERE game_id = ? AND server_id = 'dev'", m.GameID)
	checkWindow("feedback_responses",
		"SELECT COALESCE(MIN(occurred_at), 0) FROM feedback_responses WHERE game_id = ?",
		"SELECT COALESCE(MAX(received_at), 0) FROM feedback_responses WHERE game_id = ?", m.GameID)
	checkWindow("feedback_prompts",
		"SELECT COALESCE(MIN(occurred_at), 0) FROM feedback_prompts WHERE game_id = ?",
		"SELECT COALESCE(MAX(received_at), 0) FROM feedback_prompts WHERE game_id = ?", m.GameID)
	checkWindow("audit_log",
		"SELECT COALESCE(MIN(at), 0) FROM audit_log WHERE game_id = ?",
		"SELECT COALESCE(MAX(at), 0) FROM audit_log WHERE game_id = ?", m.GameID)
	if n := countInt(t, st, "SELECT count(*) FROM events WHERE game_id = ? AND received_at < occurred_at", m.GameID); n != 0 {
		t.Errorf("events received before occurred = %d", n)
	}
	if n := countInt(t, st, "SELECT count(*) FROM rounds WHERE game_id = ? AND (ended_at IS NULL OR ended_at < started_at)", m.GameID); n != 0 {
		t.Errorf("incoherent round timestamps = %d", n)
	}

	// A second run must refuse and leave the data untouched.
	before := map[string]int64{
		"events":             countInt(t, st, "SELECT count(*) FROM events"),
		"runs":               countInt(t, st, "SELECT count(*) FROM runs"),
		"feedback_responses": countInt(t, st, "SELECT count(*) FROM feedback_responses"),
		"error_groups":       countInt(t, st, "SELECT count(*) FROM error_groups"),
		"audit_log":          countInt(t, st, "SELECT count(*) FROM audit_log"),
	}
	if err := run(o); err == nil {
		t.Fatal("second run succeeded, want refusal")
	} else if !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("second run error = %q, want refusal", err)
	}
	for table, want := range before {
		if got := countInt(t, st, "SELECT count(*) FROM "+table); got != want {
			t.Errorf("second run changed %s count: got %d, want %d", table, got, want)
		}
	}
}

func TestSeederRefusesMissingGameOrServer(t *testing.T) {
	dir := t.TempDir()
	manifestPath := writeFixture(t, dir)

	t.Run("missing game", func(t *testing.T) {
		st, dbPath := openTestStore(t, t.TempDir())
		fixedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		err := run(opts{
			DBPath: dbPath, ManifestPath: manifestPath,
			GameID: "demo-fixture", ServerID: "dev",
			Now: func() time.Time { return fixedNow }, RandSeed: 1,
		})
		if err == nil || !strings.Contains(err.Error(), "not registered") {
			t.Fatalf("run error = %v, want unregistered game error", err)
		}
		if n := countInt(t, st, "SELECT count(*) FROM events"); n != 0 {
			t.Fatalf("events seeded despite missing game: %d", n)
		}
	})

	t.Run("missing server", func(t *testing.T) {
		st, dbPath := openTestStore(t, t.TempDir())
		registerGame(t, st, []byte(fixtureManifest))
		fixedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		err := run(opts{
			DBPath: dbPath, ManifestPath: manifestPath,
			GameID: "demo-fixture", ServerID: "dev",
			Now: func() time.Time { return fixedNow }, RandSeed: 1,
		})
		if err == nil || !strings.Contains(err.Error(), "server") {
			t.Fatalf("run error = %v, want unregistered server error", err)
		}
		if n := countInt(t, st, "SELECT count(*) FROM events"); n != 0 {
			t.Fatalf("events seeded despite missing server: %d", n)
		}
	})
}

func TestSeederSeedsClientRunsOnlyWhenClientServerExists(t *testing.T) {
	dir := t.TempDir()
	manifestPath := writeFixture(t, dir)
	st, dbPath := openTestStore(t, dir)
	ctx := context.Background()
	m := registerGame(t, st, []byte(fixtureManifest))
	if err := st.CreateServer(ctx, &store.Server{
		GameID: m.GameID, ServerID: "dev", Kind: "dedicated",
		KeyID: "dev-key", KeySecret: "secret", CreatedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateServer(ctx, &store.Server{
		GameID: m.GameID, ServerID: "client", Kind: "client",
		CreatedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	fixedNow := time.Date(2026, 6, 15, 3, 0, 0, 0, time.UTC)
	if err := run(opts{
		DBPath: dbPath, ManifestPath: manifestPath,
		GameID: m.GameID, ServerID: "dev",
		Now: func() time.Time { return fixedNow }, RandSeed: 7,
	}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if n := countInt(t, st, "SELECT count(*) FROM runs WHERE game_id = ? AND server_id = 'client' AND kind = 'client'", m.GameID); n == 0 {
		t.Errorf("client runs = 0, want seeded client runs when client server exists")
	}
	if n := countInt(t, st, "SELECT count(*) FROM installs WHERE game_id = ?", m.GameID); n < 10 {
		t.Errorf("installs = %d, want >= 10 seeded installs", n)
	}
	if n := countInt(t, st, "SELECT count(*) FROM install_days WHERE game_id = ?", m.GameID); n == 0 {
		t.Errorf("install_days = 0, want seeded install days")
	}
	if n := countInt(t, st, "SELECT count(DISTINCT platform) FROM installs WHERE game_id = ?", m.GameID); n < 2 {
		t.Errorf("install platforms = %d, want >= 2", n)
	}
	if n := countInt(t, st, "SELECT count(DISTINCT release) FROM install_days WHERE game_id = ?", m.GameID); n < 2 {
		t.Errorf("install-day releases = %d, want >= 2", n)
	}
	if n := countInt(t, st, `SELECT count(*) FROM samples
		WHERE game_id = ? AND server_id = 'client' AND metric IN ('client.frame_rate.p50', 'client.frame_rate.p95')`, m.GameID); n == 0 {
		t.Errorf("client frame-rate samples = 0, want seeded samples")
	}
	if n := countInt(t, st, `SELECT count(*) FROM samples
		WHERE game_id = ? AND server_id = 'client' AND metric = 'client.frame_rate.p95' AND value < 30`, m.GameID); n == 0 {
		t.Errorf("no slow-end samples under 30 FPS")
	}
	if n := countInt(t, st, `SELECT count(*) FROM runs
		WHERE game_id = ? AND server_id = 'client' AND kind = 'client' AND started_at < ?`, m.GameID, fixedNow.Add(-30*24*time.Hour).UnixMilli()); n == 0 {
		t.Errorf("client runs older than 30 days = 0, want ~60 days of install history")
	}
	var n int64
	if err := st.ReadDB().QueryRowContext(ctx, "SELECT COALESCE(MAX(ended_at), 0) FROM runs WHERE game_id = ?", m.GameID).Scan(&n); err != nil || n > fixedNow.UnixMilli() {
		t.Errorf("client run end = %d, err=%v, want <= now", n, err)
	}
	// Verify no client run timestamp exceeds the fixed clock.
	if err := st.ReadDB().QueryRowContext(ctx, "SELECT count(*) FROM runs WHERE game_id = ? AND (started_at > ? OR (ended_at IS NOT NULL AND ended_at > ?))", m.GameID, fixedNow.UnixMilli(), fixedNow.UnixMilli()).Scan(&n); err != nil {
		t.Fatalf("query client runs: %v", err)
	} else if n != 0 {
		t.Errorf("runs after now = %d", n)
	}
}
