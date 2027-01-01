package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func openTest(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "peekaboo.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func TestFreshDBMigrates(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	if v, err := userVersion(s.writer); err != nil || v != MaxMigrationVersion() {
		t.Fatalf("user_version = %d, %v; want %d", v, err, MaxMigrationVersion())
	}

	// Every expected table exists.
	tables := []string{
		"games", "servers", "manifests", "activity_rules", "runs", "events",
		"batches", "samples", "matches", "rounds", "round_players", "departures",
		"players", "error_groups", "error_events", "commands", "ops_jobs",
		"audit_log", "alert_rules", "alerts", "agg_hist", "agg_count", "agg_dirty",
		"agg_rollup", "feedback_forms", "feedback_responses", "feedback_answers",
		"feedback_prompts", "feedback_deleted", "installs", "install_days",
		"client_devices",
	}
	for _, tbl := range tables {
		var name string
		err := s.reader.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&name)
		if err != nil {
			t.Errorf("table %s missing: %v", tbl, err)
		}
	}

	// Triggers exist.
	for _, trg := range []string{"audit_log_no_update", "audit_log_no_delete"} {
		var name string
		err := s.reader.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type='trigger' AND name=?`, trg).Scan(&name)
		if err != nil {
			t.Errorf("trigger %s missing: %v", trg, err)
		}
	}

	// WAL and foreign keys are on.
	var mode string
	if err := s.writer.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil || !strings.EqualFold(mode, "wal") {
		t.Errorf("journal_mode = %q, %v; want wal", mode, err)
	}
	var fk int
	if err := s.writer.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys = %d, %v; want 1", fk, err)
	}
}

func TestReopenIsNoOp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "peekaboo.db")
	ctx := context.Background()

	s1, err := Open(path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	if err := s1.UpsertGame(ctx, "example-game", "Example", 100); err != nil {
		t.Fatalf("UpsertGame: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	defer s2.Close()

	g, err := s2.GetGame(ctx, "example-game")
	if err != nil || g.DisplayName != "Example" {
		t.Fatalf("GetGame after reopen = %+v, %v", g, err)
	}
	v, err := userVersion(s2.writer)
	if err != nil || v != MaxMigrationVersion() {
		t.Fatalf("user_version after reopen = %d, %v; want %d", v, err, MaxMigrationVersion())
	}
	// No upgrade happened, so no snapshot was created.
	if matches, _ := filepath.Glob(path + "*.bak*"); len(matches) != 0 {
		t.Fatalf("unexpected snapshot on plain reopen: %v", matches)
	}
}

func TestNewerUserVersionRefused(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "peekaboo.db")
	s1, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s1.writer.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatalf("set user_version: %v", err)
	}
	s1.Close()

	_, err = Open(path)
	if err == nil {
		t.Fatal("Open succeeded on newer user_version, want error")
	}
	if !strings.Contains(err.Error(), "newer") || !strings.Contains(err.Error(), "99") {
		t.Fatalf("error = %v, want clear newer-version error", err)
	}
}

func TestAuditUpdateAndDeleteFail(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	if err := s.InsertAudit(ctx, AuditEntry{
		At: 1234, Actor: "alice", Role: "operator", Action: "game.add",
		GameID: "example-game", Target: "game/example-game", Params: `{"x":1}`, Result: "ok",
	}); err != nil {
		t.Fatalf("InsertAudit: %v", err)
	}

	if _, err := s.writer.ExecContext(ctx, `UPDATE audit_log SET actor = 'mallory' WHERE id = 1`); err == nil {
		t.Fatal("UPDATE audit_log succeeded, want failure")
	}
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM audit_log WHERE id = 1`); err == nil {
		t.Fatal("DELETE audit_log succeeded, want failure")
	}

	var count int
	if err := s.reader.QueryRowContext(ctx, `SELECT count(*) FROM audit_log`).Scan(&count); err != nil {
		t.Fatalf("count audit_log: %v", err)
	}
	if count != 1 {
		t.Fatalf("audit_log count = %d, want 1", count)
	}
	var actor string
	if err := s.reader.QueryRowContext(ctx, `SELECT actor FROM audit_log WHERE id = 1`).Scan(&actor); err != nil || actor != "alice" {
		t.Fatalf("audit row changed: actor=%q err=%v", actor, err)
	}
}

func TestStrictRejectsWrongTypes(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	// Text into an INTEGER column.
	if _, err := s.writer.ExecContext(ctx,
		`INSERT INTO samples (game_id, server_id, metric, ts, value) VALUES ('g','s','m','not-an-int',1.5)`); err == nil {
		t.Fatal("STRICT accepted text in INTEGER column")
	}
	// Text into a REAL column.
	if _, err := s.writer.ExecContext(ctx,
		`INSERT INTO samples (game_id, server_id, metric, ts, value) VALUES ('g','s','m',1,'NaN')`); err == nil {
		t.Fatal("STRICT accepted text in REAL column")
	}
	// Fractional REAL into an INTEGER column.
	if _, err := s.writer.ExecContext(ctx,
		`INSERT INTO games (game_id, display_name, current_manifest_hash, created_at) VALUES ('g', 'X', '', 1.5)`); err == nil {
		t.Fatal("STRICT accepted fractional REAL in INTEGER column")
	}
	// BLOB into a TEXT column.
	if _, err := s.writer.ExecContext(ctx,
		`INSERT INTO games (game_id, display_name, current_manifest_hash, created_at) VALUES ('g', x'0102', '', 1)`); err == nil {
		t.Fatal("STRICT accepted BLOB in TEXT column")
	}
	// Unknown table type is rejected at migration time; invalid CHECK also fails.
	if _, err := s.writer.ExecContext(ctx,
		`INSERT INTO servers (game_id, server_id, kind, created_at) VALUES ('g','s','bogus',1)`); err == nil {
		t.Fatal("CHECK constraint did not reject bad server kind")
	}
}

func TestGameScopedQueriesRejectEmptyGameID(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	if err := RequireGame(""); err == nil {
		t.Fatal("RequireGame(\"\") returned nil")
	}
	if err := RequireGame("   "); err == nil {
		t.Fatal("RequireGame(whitespace) returned nil")
	}
	if err := RequireGame("example-game"); err != nil {
		t.Fatalf("RequireGame valid: %v", err)
	}

	checks := []struct {
		name string
		err  error
	}{
		{"UpsertGame", s.UpsertGame(ctx, "", "X", 1)},
		{"CreateServer", s.CreateServer(ctx, &Server{ServerID: "s", Kind: "dedicated", CreatedAt: 1})},
	}
	for _, c := range checks {
		if c.err == nil {
			t.Errorf("%s accepted empty game_id", c.name)
		}
	}
	if _, err := s.GetGame(ctx, ""); err == nil {
		t.Error("GetGame accepted empty game_id")
	}
	if _, err := s.GetServer(ctx, "", "s"); err == nil {
		t.Error("GetServer accepted empty game_id")
	}
	if _, err := s.GetServerByKeyID(ctx, "", "k1"); err == nil {
		t.Error("GetServerByKeyID accepted empty game_id")
	}
	if _, err := s.PutManifest(ctx, "", "h", "{}", 1, "cli"); err == nil {
		t.Error("PutManifest accepted empty game_id")
	}
	if _, err := s.GetManifest(ctx, "", "h"); err == nil {
		t.Error("GetManifest accepted empty game_id")
	}
	if err := s.SetCurrentManifest(ctx, "", "h"); err == nil {
		t.Error("SetCurrentManifest accepted empty game_id")
	}
}

func TestHelpersRoundTrip(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	if err := s.UpsertGame(ctx, "example-game", "Example Game", 1000); err != nil {
		t.Fatalf("UpsertGame: %v", err)
	}
	if err := s.UpsertGame(ctx, "example-game", "Renamed", 2000); err != nil {
		t.Fatalf("UpsertGame update: %v", err)
	}
	g, err := s.GetGame(ctx, "example-game")
	if err != nil {
		t.Fatalf("GetGame: %v", err)
	}
	if g.DisplayName != "Renamed" || g.CreatedAt != 1000 || g.CurrentManifestHash != "" {
		t.Fatalf("GetGame = %+v", g)
	}
	if _, err := s.GetGame(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetGame missing err = %v, want ErrNotFound", err)
	}

	srv := &Server{
		GameID: "example-game", ServerID: "prod", Kind: "dedicated",
		KeyID: "k1", KeySecret: "c2VjcmV0", CreatedAt: 1000,
	}
	if err := s.CreateServer(ctx, srv); err != nil {
		t.Fatalf("CreateServer: %v", err)
	}
	got, err := s.GetServerByKeyID(ctx, "example-game", "k1")
	if err != nil {
		t.Fatalf("GetServerByKeyID: %v", err)
	}
	if got.ServerID != "prod" || got.KeySecret != "c2VjcmV0" || got.Kind != "dedicated" {
		t.Fatalf("GetServerByKeyID = %+v", got)
	}
	if _, err := s.GetServerByKeyID(ctx, "other-game", "k1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-game key lookup err = %v, want ErrNotFound", err)
	}

	inserted, err := s.PutManifest(ctx, "example-game", "sha256:abc", `{"a":1}`, 3000, "cli")
	if err != nil || !inserted {
		t.Fatalf("PutManifest first = %v, %v; want true, nil", inserted, err)
	}
	inserted, err = s.PutManifest(ctx, "example-game", "sha256:abc", `{"changed":true}`, 4000, "server")
	if err != nil || inserted {
		t.Fatalf("PutManifest duplicate = %v, %v; want false, nil", inserted, err)
	}
	m, err := s.GetManifest(ctx, "example-game", "sha256:abc")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if m.Body != `{"a":1}` || m.RegisteredBy != "cli" || m.RegisteredAt != 3000 {
		t.Fatalf("manifest = %+v", m)
	}
	if err := s.SetCurrentManifest(ctx, "example-game", "sha256:abc"); err != nil {
		t.Fatalf("SetCurrentManifest: %v", err)
	}
	g, err = s.GetGame(ctx, "example-game")
	if err != nil || g.CurrentManifestHash != "sha256:abc" {
		t.Fatalf("current manifest = %q, %v", g.CurrentManifestHash, err)
	}
	if err := s.SetCurrentManifest(ctx, "missing", "sha256:abc"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetCurrentManifest missing = %v, want ErrNotFound", err)
	}
}

func TestWithTxRollsBack(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()

	sentinel := errors.New("boom")
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO games (game_id, display_name, current_manifest_hash, created_at) VALUES ('rolled-back','X','',1)`); err != nil {
			return err
		}
		if err := InsertAuditTx(ctx, tx, AuditEntry{Actor: "a", Role: "owner", Action: "test"}); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("WithTx err = %v, want sentinel", err)
	}
	if _, err := s.GetGame(ctx, "rolled-back"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rolled back game found: %v", err)
	}
	var n int
	if err := s.reader.QueryRowContext(ctx, `SELECT count(*) FROM audit_log`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("audit rows after rollback = %d, %v", n, err)
	}

	if err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO games (game_id, display_name, current_manifest_hash, created_at) VALUES ('committed','X','',1)`)
		return err
	}); err != nil {
		t.Fatalf("WithTx commit: %v", err)
	}
	if _, err := s.GetGame(ctx, "committed"); err != nil {
		t.Fatalf("committed game missing: %v", err)
	}
}
