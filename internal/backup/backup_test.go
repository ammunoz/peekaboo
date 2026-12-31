package backup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/store"
)

func testDB(t *testing.T) string {
	t.Helper()
	db := filepath.Join(t.TempDir(), "peekaboo.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertGame(context.Background(), "game-a", "Game A", 1000); err != nil {
		t.Fatal(err)
	}
	st.Close()
	return db
}

// A finished backup leaves only the archive and its sidecar, nothing with a
// temp name, both mode 0600 and verifying. (The publish order is enforced by
// CreateBackup: temp archive, sidecar rename, archive rename.)
func TestCreateBackupPublishesCompleteFilesOnly(t *testing.T) {
	dir := t.TempDir()
	backups := filepath.Join(dir, "backups")
	db := testDB(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cfg := Config{DBPath: db, Dir: backups, KeepDaily: 5, Now: func() time.Time { return now }}

	first, err := CreateBackup(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	second, err := CreateBackup(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("same-second backups reused %q", first)
	}
	entries, err := os.ReadDir(backups)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
		seen[e.Name()] = true
	}
	for _, archive := range []string{first, second} {
		if !seen[filepath.Base(archive)] || !seen[filepath.Base(archive)+".sha256"] {
			t.Fatalf("missing archive or sidecar for %s: %v", archive, seen)
		}
		for _, p := range []string{archive, archive + ".sha256"} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode = %o, want 600", filepath.Base(p), info.Mode().Perm())
			}
		}
		res, err := VerifyBackup(context.Background(), archive)
		if err != nil || !res.OK {
			t.Fatalf("verify %s: %+v %v", archive, res, err)
		}
	}
}

// Interrupted backups leave dot temps or a sidecar without an archive. rotate
// removes only leftovers older than an hour and never touches live backups.
func TestRotateSweepsOldOrphansOnly(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	fresh := time.Now()
	mk := func(name string, when time.Time) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
		return p
	}
	keepArchive := mk("peekaboo-20261230T000000Z.db.zst", old)
	keepSidecar := mk("peekaboo-20261230T000000Z.db.zst.sha256", old)
	oldTemp := mk(".peekaboo-backup-123.db.zst", old)
	oldSidecarTemp := mk(".peekaboo-sidecar-123", old)
	oldVacuum := mk(".peekaboo-vacuum-123.db", old)
	freshTemp := mk(".peekaboo-backup-456.db.zst", fresh)
	oldOrphanSidecar := mk("peekaboo-20261229T000000Z.db.zst.sha256", old)
	freshOrphanSidecar := mk("peekaboo-20261229T000001Z.db.zst.sha256", fresh)
	preDir := filepath.Join(dir, "pre-update")
	if err := os.Mkdir(preDir, 0o750); err != nil {
		t.Fatal(err)
	}
	preFile := filepath.Join(preDir, ".peekaboo-vacuum-old.db")
	if err := os.WriteFile(preFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(preFile, old, old); err != nil {
		t.Fatal(err)
	}

	if err := rotate(dir, 14); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{oldTemp, oldSidecarTemp, oldVacuum, oldOrphanSidecar} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s should have been removed", filepath.Base(gone))
		}
	}
	for _, kept := range []string{keepArchive, keepSidecar, freshTemp, freshOrphanSidecar, preFile} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s should be kept: %v", filepath.Base(kept), err)
		}
	}
}

// Rotation still removes the oldest archives and their sidecars.
func TestRotateKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	names := []string{
		"peekaboo-20261201T000000Z.db.zst",
		"peekaboo-20261202T000000Z.db.zst",
		"peekaboo-20261203T000000Z.db.zst",
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n+".sha256"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := rotate(dir, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, names[0])); !os.IsNotExist(err) {
		t.Fatal("oldest archive was kept")
	}
	if _, err := os.Stat(filepath.Join(dir, names[0]+".sha256")); !os.IsNotExist(err) {
		t.Fatal("oldest sidecar was kept")
	}
	for _, n := range names[1:] {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Fatalf("%s removed: %v", n, err)
		}
	}
}
