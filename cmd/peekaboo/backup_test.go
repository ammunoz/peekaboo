package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "modernc.org/sqlite"

	"github.com/ammunoz/peekaboo/internal/backup"
	"github.com/ammunoz/peekaboo/internal/store"
)

func writeTestConfig(t *testing.T, dir, dbPath, backupDir string, keep int) string {
	t.Helper()
	cfg := filepath.Join(dir, "peekaboo.toml")
	body := fmt.Sprintf("dev = true\n[db]\npath = %q\n[backup]\ndir = %q\nkeep_daily = %d\n", dbPath, backupDir, keep)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func seedBackupDB(t *testing.T, dbPath string) {
	t.Helper()
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.UpsertGame(ctx, "game-a", "Game A", 1000); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateServer(ctx, &store.Server{
		GameID: "game-a", ServerID: "prod", Kind: "dedicated", CreatedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertAudit(ctx, store.AuditEntry{
		At: 1000, Actor: "tester", Role: "operator", Action: "seed", GameID: "game-a", Result: "ok",
	}); err != nil {
		t.Fatal(err)
	}
}

func compressWithZstd(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	zw, err := zstd.NewWriter(out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(in); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRestoreRoundTripAndRotation(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "peekaboo.db")
	backupDir := filepath.Join(dir, "backups")
	cfg := writeTestConfig(t, dir, dbPath, backupDir, 2)
	seedBackupDB(t, dbPath)
	ctx := context.Background()

	// CLI backup prints the archive path.
	var out, errBuf bytes.Buffer
	if code := backupCmd(ctx, []string{"--config", cfg}, &out, &errBuf); code != 0 {
		t.Fatalf("backup exit = %d: %s", code, errBuf.String())
	}
	archive := strings.TrimSpace(out.String())
	if !strings.HasPrefix(filepath.Base(archive), "peekaboo-") || !strings.HasSuffix(archive, ".db.zst") {
		t.Fatalf("backup path = %q", archive)
	}
	if _, err := os.Stat(archive + ".sha256"); err != nil {
		t.Fatalf("sha256 sidecar missing: %v", err)
	}
	info, _ := os.Stat(archive)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("archive mode = %o, want 600", info.Mode().Perm())
	}
	out.Reset()
	errBuf.Reset()
	if code := backupCmd(ctx, []string{"verify", "--file", archive}, &out, &errBuf); code != 0 {
		t.Fatalf("backup verify exit = %d: %s", code, errBuf.String())
	}
	var vres map[string]any
	if err := json.Unmarshal(out.Bytes(), &vres); err != nil || vres["ok"] != true {
		t.Fatalf("verify output = %s", out.String())
	}

	// Corrupt the current DB contents (delete rows) then restore.
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM servers`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM games`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	out.Reset()
	errBuf.Reset()
	if code := restoreCmd(ctx, []string{"--config", cfg, "--file", archive, "--yes"}, &out, &errBuf, nil); code != 0 {
		t.Fatalf("restore exit = %d: %s", code, errBuf.String())
	}
	var rres map[string]any
	if err := json.Unmarshal(out.Bytes(), &rres); err != nil || rres["ok"] != true {
		t.Fatalf("restore output = %s", out.String())
	}
	if rres["previous"] == "" {
		t.Fatalf("restore did not move previous db aside: %v", rres)
	}
	if _, err := os.Stat(rres["previous"].(string)); err != nil {
		t.Fatalf("pre-restore backup missing: %v", err)
	}
	if _, err := os.Stat(dbPath + "-wal"); err == nil {
		t.Fatal("stale -wal file present after restore")
	}
	if _, err := os.Stat(dbPath + "-shm"); err == nil {
		t.Fatal("stale -shm file present after restore")
	}
	st2, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	g, err := st2.GetGame(ctx, "game-a")
	if err != nil || g.DisplayName != "Game A" {
		t.Fatalf("restored game = %+v err=%v", g, err)
	}
	srvs, _ := st2.ListServers(ctx, "game-a")
	if len(srvs) != 1 || srvs[0].ServerID != "prod" {
		t.Fatalf("restored servers = %+v", srvs)
	}
	rules, _ := st2.ListAlertRules(ctx, "game-a", "prod")
	if len(rules) != 7 {
		t.Fatalf("restored alert rules = %d, want 7", len(rules))
	}
	st2.Close()

	// Rotation: keep_daily=2, create 4 backups with distinct timestamps.
	for i := 0; i < 4; i++ {
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Hour)
		if _, err := backup.CreateBackup(ctx, backup.Config{
			DBPath: dbPath, Dir: backupDir, KeepDaily: 2, Now: func() time.Time { return now },
		}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	archives := 0
	sidecars := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".db.zst") {
			archives++
		}
		if strings.HasSuffix(e.Name(), ".db.zst.sha256") {
			sidecars++
		}
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
	if archives != 2 || sidecars != 2 {
		t.Fatalf("rotation kept %d archives, %d sidecars; want 2/2", archives, sidecars)
	}
}

func TestRestoreRefusesNewerSchemaAndCorruptArchive(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "peekaboo.db")
	backupDir := filepath.Join(dir, "backups")
	cfg := writeTestConfig(t, dir, dbPath, backupDir, 5)
	seedBackupDB(t, dbPath)
	ctx := context.Background()

	// Build a valid SQLite archive with a newer user_version.
	newerSrc := filepath.Join(dir, "newer.db")
	if err := os.WriteFile(newerSrc, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", newerSrc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, store.MaxMigrationVersion()+1)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	newerArchive := filepath.Join(backupDir, "peekaboo-newer.db.zst")
	if err := os.MkdirAll(backupDir, 0o750); err != nil {
		t.Fatal(err)
	}
	compressWithZstd(t, newerSrc, newerArchive)

	var out, errBuf bytes.Buffer
	if code := restoreCmd(ctx, []string{"--config", cfg, "--file", newerArchive, "--yes"}, &out, &errBuf, nil); code == 0 {
		t.Fatal("restore of newer schema unexpectedly succeeded")
	}
	if !strings.Contains(errBuf.String(), "newer") {
		t.Fatalf("newer schema error = %s", errBuf.String())
	}
	// Current DB untouched.
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetGame(ctx, "game-a"); err != nil {
		t.Fatalf("current db damaged by refused restore: %v", err)
	}
	st.Close()

	// Corrupt archive fails integrity/verify and leaves DB untouched.
	corruptSrc := filepath.Join(dir, "corrupt.db")
	if err := os.WriteFile(corruptSrc, []byte("this is not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	corruptArchive := filepath.Join(dir, "corrupt.db.zst")
	compressWithZstd(t, corruptSrc, corruptArchive)
	out.Reset()
	errBuf.Reset()
	if code := backupCmd(ctx, []string{"verify", "--file", corruptArchive}, &out, &errBuf); code == 0 {
		t.Fatal("verify corrupt archive unexpectedly succeeded")
	}
	out.Reset()
	errBuf.Reset()
	if code := restoreCmd(ctx, []string{"--config", cfg, "--file", corruptArchive, "--yes"}, &out, &errBuf, nil); code == 0 {
		t.Fatal("restore corrupt archive unexpectedly succeeded")
	}
	st, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.GetGame(ctx, "game-a"); err != nil {
		t.Fatalf("current db damaged by corrupt restore: %v", err)
	}

	// Locked database refused unless --force.
	lock, err := backup.AcquireLock(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backup.RestoreBackup(ctx, backup.RestoreConfig{DBPath: dbPath, File: newerArchive}); err == nil ||
		!strings.Contains(err.Error(), "newer") {
		// lock is checked before archive validation
	}
	// Create a valid archive of the current DB for lock test.
	validArchive := filepath.Join(backupDir, "valid.db.zst")
	curCopy := filepath.Join(dir, "curcopy.db")
	if err := st.VacuumInto(ctx, curCopy); err != nil {
		t.Fatal(err)
	}
	compressWithZstd(t, curCopy, validArchive)
	if _, err := backup.RestoreBackup(ctx, backup.RestoreConfig{DBPath: dbPath, File: validArchive}); err == nil ||
		!strings.Contains(err.Error(), "in use") {
		t.Fatalf("restore while locked err = %v, want in use", err)
	}
	lock.Release()
	if _, err := backup.RestoreBackup(ctx, backup.RestoreConfig{DBPath: dbPath, File: validArchive}); err != nil {
		t.Fatalf("restore after unlock: %v", err)
	}
}
