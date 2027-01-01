package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestTouchInstallIdempotentAndOutOfOrder(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	if err := s.UpsertGame(ctx, "g1", "Game", 1); err != nil {
		t.Fatal(err)
	}
	install := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	later := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC).UnixMilli()
	earlier := later - 2*60*60*1000

	touch := InstallTouch{
		GameID: "g1", InstallID: install, Platform: "windows", Release: "1.4.0", At: later,
	}
	if err := s.TouchInstall(ctx, touch); err != nil {
		t.Fatalf("TouchInstall: %v", err)
	}
	if err := s.TouchInstall(ctx, touch); err != nil {
		t.Fatalf("retry TouchInstall: %v", err)
	}
	var firstSeen, lastSeen int64
	var platform, release string
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT first_seen_at, last_seen_at, platform, release FROM installs
		WHERE game_id = 'g1' AND install_id = ?`, install).
		Scan(&firstSeen, &lastSeen, &platform, &release); err != nil {
		t.Fatal(err)
	}
	if firstSeen != later || lastSeen != later || platform != "windows" || release != "1.4.0" {
		t.Fatalf("after retry = first %d last %d platform %q release %q", firstSeen, lastSeen, platform, release)
	}

	// An older record keeps the newer platform/release and fills in first-seen.
	if err := s.TouchInstall(ctx, InstallTouch{
		GameID: "g1", InstallID: install, Platform: "linux", Release: "1.3.0", At: earlier,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT first_seen_at, last_seen_at, platform, release FROM installs
		WHERE game_id = 'g1' AND install_id = ?`, install).
		Scan(&firstSeen, &lastSeen, &platform, &release); err != nil {
		t.Fatal(err)
	}
	if firstSeen != earlier || lastSeen != later || platform != "windows" || release != "1.4.0" {
		t.Fatalf("after older touch = first %d last %d platform %q release %q", firstSeen, lastSeen, platform, release)
	}
	var dayPlatform, dayRelease string
	var dayFirst, dayLast int64
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT first_at, last_at, platform, release FROM install_days
		WHERE game_id = 'g1' AND install_id = ? AND day = '2026-12-30'`, install).
		Scan(&dayFirst, &dayLast, &dayPlatform, &dayRelease); err != nil {
		t.Fatal(err)
	}
	if dayFirst != earlier || dayLast != later || dayPlatform != "windows" || dayRelease != "1.4.0" {
		t.Fatalf("day row = first %d last %d platform %q release %q", dayFirst, dayLast, dayPlatform, dayRelease)
	}
}

func TestTouchInstallDayBoundaryAndEmptyID(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	if err := s.UpsertGame(ctx, "g1", "Game", 1); err != nil {
		t.Fatal(err)
	}
	install := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	endOfDay := time.Date(2026, 12, 30, 23, 59, 59, 999_000_000, time.UTC).UnixMilli()
	nextDay := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC).UnixMilli()
	if nextDay != endOfDay+1 {
		t.Fatalf("test boundary = %d, %d", endOfDay, nextDay)
	}
	for _, at := range []int64{endOfDay, nextDay} {
		if err := s.TouchInstall(ctx, InstallTouch{
			GameID: "g1", InstallID: install, Platform: "windows", Release: "1.4.0", At: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT count(*) FROM install_days WHERE game_id = 'g1' AND install_id = ?`, install).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("install_days = %d, want 2", n)
	}

	// Empty install id is a no-op.
	if err := s.TouchInstall(ctx, InstallTouch{GameID: "g1", At: endOfDay}); err != nil {
		t.Fatalf("empty install id: %v", err)
	}
	if err := s.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM installs`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("installs after empty id = %d, %v", n, err)
	}
}

func TestPruneAudienceDaysAndInactiveInstalls(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	if err := s.UpsertGame(ctx, "g1", "Game", 1); err != nil {
		t.Fatal(err)
	}
	active := "cccccccccccccccccccccccccccccccc"
	inactive := "dddddddddddddddddddddddddddddddd"
	day := func(y int, m time.Month, d int) int64 {
		return time.Date(y, m, d, 12, 0, 0, 0, time.UTC).UnixMilli()
	}
	// inactive has an old day and a recent enough last_seen to test both filters separately.
	if err := s.TouchInstall(ctx, InstallTouch{GameID: "g1", InstallID: inactive, At: day(2026, 11, 1)}); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchInstall(ctx, InstallTouch{GameID: "g1", InstallID: active, At: day(2026, 12, 20)}); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchInstall(ctx, InstallTouch{GameID: "g1", InstallID: active, At: day(2026, 12, 29)}); err != nil {
		t.Fatal(err)
	}

	// Day prune keeps installs.
	if err := s.PruneAudience(ctx, "2026-12-01", 0); err != nil {
		t.Fatalf("PruneAudience days: %v", err)
	}
	var installs, days int
	if err := s.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM installs`).Scan(&installs); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM install_days`).Scan(&days); err != nil {
		t.Fatal(err)
	}
	if installs != 2 || days != 2 {
		t.Fatalf("after day prune installs=%d days=%d, want 2, 2", installs, days)
	}

	// Inactive prune removes the install whose last_seen_at is before cutoff and all its days.
	cutoff := day(2026, 12, 1)
	if err := s.PruneAudience(ctx, "2000-01-01", cutoff); err != nil {
		t.Fatalf("PruneAudience inactive: %v", err)
	}
	if err := s.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM installs WHERE install_id = ?`, inactive).Scan(&installs); err != nil {
		t.Fatal(err)
	}
	if installs != 0 {
		t.Fatalf("inactive install rows = %d, want 0", installs)
	}
	if err := s.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM install_days WHERE install_id = ?`, inactive).Scan(&days); err != nil {
		t.Fatal(err)
	}
	if days != 0 {
		t.Fatalf("inactive install days = %d, want 0", days)
	}
	if err := s.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM installs WHERE install_id = ?`, active).Scan(&installs); err != nil {
		t.Fatal(err)
	}
	if installs != 1 {
		t.Fatalf("active install rows = %d, want 1", installs)
	}
}

func TestMigration0008BackfillsInstallsFromClientRunsAndSamples(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "peekaboo.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.version > 7 {
			continue
		}
		if _, err := raw.Exec(m.sql); err != nil {
			t.Fatalf("apply %s: %v", m.name, err)
		}
	}
	if _, err := raw.Exec(`PRAGMA user_version = 7`); err != nil {
		t.Fatal(err)
	}

	install := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	errorInstall := "ffffffffffffffffffffffffffffffff"
	day1 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC).UnixMilli()
	day2 := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC).UnixMilli()
	day3 := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC).UnixMilli()
	if _, err := raw.Exec(`
		INSERT INTO runs (game_id, server_id, run_id, kind, app_version, platform, install_id, started_at)
		VALUES ('g1', 'client', 'r1', 'client', '1.4.0', 'windows', ?, ?)`,
		install, day1); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`
		INSERT INTO samples (game_id, server_id, run_id, metric, ts, value)
		VALUES ('g1', 'client', 'r1', 'client.frame_rate.p50', ?, 60), ('g1', 'client', 'r1', 'client.frame_rate.p95', ?, 55)`,
		day1+1000, day2); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`
		INSERT INTO error_groups (group_id, game_id, server_id, scope, fingerprint, title, first_seen, last_seen)
		VALUES ('grp1', 'g1', 'client', 'client', 'fp', 'err', ?, ?)`, day3, day3); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`
		INSERT INTO error_events (group_id, game_id, server_id, at, received_at, release, platform, install_id)
		VALUES ('grp1', 'g1', 'client', ?, ?, '1.5.0', 'linux', ?)`,
		day3, day3, errorInstall); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open after migration: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	var installs, days int
	if err := s.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM installs`).Scan(&installs); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM install_days`).Scan(&days); err != nil {
		t.Fatal(err)
	}
	if installs != 2 || days != 3 {
		t.Fatalf("backfill installs=%d days=%d, want 2, 3", installs, days)
	}
	var firstSeen, lastSeen int64
	var platform, release string
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT first_seen_at, last_seen_at, platform, release FROM installs
		WHERE game_id = 'g1' AND install_id = ?`, install).
		Scan(&firstSeen, &lastSeen, &platform, &release); err != nil {
		t.Fatal(err)
	}
	if firstSeen != day1 || lastSeen != day2 || platform != "windows" || release != "1.4.0" {
		t.Fatalf("backfill install = first %d last %d platform %q release %q", firstSeen, lastSeen, platform, release)
	}
	var d1First, d1Last, d2First, d2Last int64
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT first_at, last_at FROM install_days WHERE install_id = ? AND day = '2026-12-28'`, install).
		Scan(&d1First, &d1Last); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT first_at, last_at FROM install_days WHERE install_id = ? AND day = '2026-12-29'`, install).
		Scan(&d2First, &d2Last); err != nil {
		t.Fatal(err)
	}
	if d1First != day1 || d1Last != day1+1000 || d2First != day2 || d2Last != day2 {
		t.Fatalf("backfill days = d1 %d-%d d2 %d-%d", d1First, d1Last, d2First, d2Last)
	}
}

func TestUpsertClientDeviceNewerWinsAndDeletion(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	if err := s.UpsertGame(ctx, "g1", "Game", 1); err != nil {
		t.Fatal(err)
	}
	install := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	base := int64(1000)
	upsert := func(recordID string, at int64, payload string) {
		t.Helper()
		if err := s.UpsertClientDevice(ctx, ClientDevice{
			GameID: "g1", InstallID: install, RecordID: recordID, ReportedAt: at, Payload: payload,
		}); err != nil {
			t.Fatalf("UpsertClientDevice: %v", err)
		}
	}
	upsert("r1", base, `{"gpu_name":"GPU 1"}`)
	if err := s.TouchInstall(ctx, InstallTouch{GameID: "g1", InstallID: install, At: base}); err != nil {
		t.Fatal(err)
	}
	// Older snapshot is ignored.
	upsert("r0", base-1, `{"gpu_name":"Old"}`)
	var recID, payload string
	var reported int64
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT record_id, reported_at, payload FROM client_devices
		WHERE game_id = 'g1' AND install_id = ?`, install).Scan(&recID, &reported, &payload); err != nil {
		t.Fatal(err)
	}
	if recID != "r1" || reported != base || payload != `{"gpu_name":"GPU 1"}` {
		t.Fatalf("after older = %q %d %q", recID, reported, payload)
	}
	// Equal or newer replaces.
	upsert("r2", base+1, `{"gpu_name":"GPU 2"}`)
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT record_id FROM client_devices WHERE game_id = 'g1' AND install_id = ?`, install).Scan(&recID); err != nil {
		t.Fatal(err)
	}
	if recID != "r2" {
		t.Fatalf("after newer record_id = %q", recID)
	}
	upsert("r3", base+1, `{"gpu_name":"GPU 3"}`)
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT record_id FROM client_devices WHERE game_id = 'g1' AND install_id = ?`, install).Scan(&recID); err != nil {
		t.Fatal(err)
	}
	if recID != "r3" {
		t.Fatalf("after equal record_id = %q", recID)
	}

	// DeleteInstall removes the device row.
	if err := s.DeleteInstall(ctx, "g1", install, false); err != nil {
		t.Fatalf("DeleteInstall: %v", err)
	}
	var n int
	if err := s.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM client_devices`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("client_devices after delete = %d, %v", n, err)
	}

	// Inactive prune also removes the device row; active stays.
	active := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	inactive := "cccccccccccccccccccccccccccccccc"
	for _, id := range []string{active, inactive} {
		if err := s.TouchInstall(ctx, InstallTouch{GameID: "g1", InstallID: id, At: base}); err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertClientDevice(ctx, ClientDevice{
			GameID: "g1", InstallID: id, RecordID: "rec-" + id, ReportedAt: base, Payload: `{}`,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Move active forward so only inactive is before cutoff.
	if err := s.TouchInstall(ctx, InstallTouch{GameID: "g1", InstallID: active, At: base + 10_000}); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneAudience(ctx, "2000-01-01", base+5000); err != nil {
		t.Fatalf("PruneAudience: %v", err)
	}
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT count(*) FROM client_devices WHERE install_id = ?`, inactive).Scan(&n); err != nil || n != 0 {
		t.Fatalf("inactive device rows = %d, %v", n, err)
	}
	if err := s.ReadDB().QueryRowContext(ctx, `
		SELECT count(*) FROM client_devices WHERE install_id = ?`, active).Scan(&n); err != nil || n != 1 {
		t.Fatalf("active device rows = %d, %v", n, err)
	}
}
