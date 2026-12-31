// Package backup implements SQLite online backups, verification and restore
// for Peekaboo.
package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "modernc.org/sqlite"

	"github.com/ammunoz/peekaboo/internal/store"
)

// ErrLocked is returned when another process holds the database lock.
var ErrLocked = errors.New("backup: database is locked by another process")

// Lock is an exclusive advisory lock on <db>.lock.
type Lock struct {
	file *os.File
}

// LockPath returns the lock file path next to the database.
func LockPath(dbPath string) string { return dbPath + ".lock" }

// AcquireLock takes a non-blocking exclusive lock next to the database.
func AcquireLock(dbPath string) (*Lock, error) {
	p := LockPath(dbPath)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("backup: open lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("backup: lock database: %w", err)
	}
	return &Lock{file: f}, nil
}

// Release releases the lock.
func (l *Lock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}

// Config configures CreateBackup.
type Config struct {
	DBPath    string
	Dir       string
	KeepDaily int
	Now       func() time.Time
}

// CheckIntegrity opens path read-only and runs PRAGMA integrity_check.
func CheckIntegrity(path string) (int, error) {
	u := url.URL{Path: path}
	q := url.Values{}
	q.Add("mode", "ro")
	q.Add("_pragma", "busy_timeout(5000)")
	db, err := sql.Open("sqlite", "file:"+u.EscapedPath()+"?"+q.Encode())
	if err != nil {
		return 0, fmt.Errorf("backup: open %s: %w", path, err)
	}
	defer db.Close()
	rows, err := db.Query(`PRAGMA integrity_check`)
	if err != nil {
		return 0, fmt.Errorf("backup: integrity_check: %w", err)
	}
	var results []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			rows.Close()
			return 0, fmt.Errorf("backup: integrity_check scan: %w", err)
		}
		results = append(results, s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("backup: integrity_check: %w", err)
	}
	rows.Close()
	if len(results) != 1 || results[0] != "ok" {
		return 0, fmt.Errorf("backup: integrity check failed: %s", strings.Join(results, "; "))
	}
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return 0, fmt.Errorf("backup: read user_version: %w", err)
	}
	return v, nil
}

// CreateBackup takes a consistent online copy of DBPath, verifies it,
// compresses it to <Dir>/peekaboo-<UTC>.db.zst with a .sha256 sidecar and
// rotates old backups keeping KeepDaily.
func CreateBackup(ctx context.Context, cfg Config) (string, error) {
	if strings.TrimSpace(cfg.DBPath) == "" {
		return "", errors.New("backup: db path is required")
	}
	if strings.TrimSpace(cfg.Dir) == "" {
		return "", errors.New("backup: backup dir is required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.KeepDaily <= 0 {
		cfg.KeepDaily = 14
	}
	if _, err := os.Stat(cfg.DBPath); err != nil {
		return "", fmt.Errorf("backup: database: %w", err)
	}
	if err := os.MkdirAll(cfg.Dir, 0o750); err != nil {
		return "", fmt.Errorf("backup: create dir: %w", err)
	}
	tmp, err := os.CreateTemp(cfg.Dir, ".peekaboo-vacuum-*.db")
	if err != nil {
		return "", fmt.Errorf("backup: temp file: %w", err)
	}
	tmpPath := tmp.Name()
	tmp.Close()
	os.Remove(tmpPath)
	defer os.Remove(tmpPath)

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return "", fmt.Errorf("backup: open database: %w", err)
	}
	err = st.VacuumInto(ctx, tmpPath)
	st.Close()
	if err != nil {
		return "", err
	}
	if _, err := CheckIntegrity(tmpPath); err != nil {
		return "", err
	}

	stamp := cfg.Now().UTC().Format("20060102T150405Z")
	final := filepath.Join(cfg.Dir, fmt.Sprintf("peekaboo-%s.db.zst", stamp))
	for i := 1; ; i++ {
		if _, err := os.Stat(final); os.IsNotExist(err) {
			break
		}
		final = filepath.Join(cfg.Dir, fmt.Sprintf("peekaboo-%s-%d.db.zst", stamp, i))
	}
	// Write under dot-prefixed temp names and rename into place only when
	// complete: readers (rotate, the Compose freshness check, the backup hook)
	// treat any visible peekaboo-*.db.zst as a finished archive. The sidecar
	// goes first so a visible archive always has its checksum beside it.
	archTmp, err := os.CreateTemp(cfg.Dir, ".peekaboo-backup-*.db.zst")
	if err != nil {
		return "", fmt.Errorf("backup: create archive temp: %w", err)
	}
	archTmpPath := archTmp.Name()
	archTmp.Close()
	os.Remove(archTmpPath) // reopen with exact mode below
	sidecarTmpPath := ""
	cleanup := func() {
		os.Remove(archTmpPath)
		os.Remove(sidecarTmpPath)
	}
	out, err := os.OpenFile(archTmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("backup: create archive: %w", err)
	}
	if err := compressFile(tmpPath, out); err != nil {
		out.Close()
		os.Remove(archTmpPath)
		return "", err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(archTmpPath)
		return "", fmt.Errorf("backup: sync archive: %w", err)
	}
	if err := out.Close(); err != nil {
		os.Remove(archTmpPath)
		return "", fmt.Errorf("backup: close archive: %w", err)
	}
	sum, err := fileSHA256(archTmpPath)
	if err != nil {
		os.Remove(archTmpPath)
		return "", err
	}
	sidecar := final + ".sha256"
	sc, err := os.CreateTemp(cfg.Dir, ".peekaboo-sidecar-*")
	if err != nil {
		os.Remove(archTmpPath)
		return "", fmt.Errorf("backup: create sidecar temp: %w", err)
	}
	sidecarTmpPath = sc.Name()
	if _, err := sc.WriteString(sum + "  " + filepath.Base(final) + "\n"); err != nil {
		sc.Close()
		cleanup()
		return "", fmt.Errorf("backup: write sidecar: %w", err)
	}
	if err := sc.Sync(); err != nil {
		sc.Close()
		cleanup()
		return "", fmt.Errorf("backup: sync sidecar: %w", err)
	}
	if err := sc.Close(); err != nil {
		cleanup()
		return "", fmt.Errorf("backup: close sidecar: %w", err)
	}
	if err := os.Chmod(sidecarTmpPath, 0o600); err != nil {
		cleanup()
		return "", fmt.Errorf("backup: chmod sidecar: %w", err)
	}
	if err := os.Rename(sidecarTmpPath, sidecar); err != nil {
		cleanup()
		return "", fmt.Errorf("backup: publish sidecar: %w", err)
	}
	sidecarTmpPath = ""
	if err := os.Rename(archTmpPath, final); err != nil {
		os.Remove(archTmpPath)
		return "", fmt.Errorf("backup: publish archive: %w", err)
	}
	archTmpPath = ""
	// Best effort: the files are already published and durable; a sync
	// failure here must not report a finished backup as failed.
	_ = syncDir(cfg.Dir)
	if err := rotate(cfg.Dir, cfg.KeepDaily); err != nil {
		return "", err
	}
	return final, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func compressFile(src string, dst io.Writer) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("backup: open temp db: %w", err)
	}
	defer in.Close()
	zw, err := zstd.NewWriter(dst)
	if err != nil {
		return fmt.Errorf("backup: zstd: %w", err)
	}
	if _, err := io.Copy(zw, in); err != nil {
		zw.Close()
		return fmt.Errorf("backup: compress: %w", err)
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("backup: compress close: %w", err)
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("backup: hash open: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("backup: hash: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func rotate(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("backup: rotate read dir: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if strings.HasPrefix(n, "peekaboo-") && strings.HasSuffix(n, ".db.zst") {
			names = append(names, n)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	if len(names) > keep {
		for _, n := range names[keep:] {
			p := filepath.Join(dir, n)
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("backup: rotate remove %s: %w", n, err)
			}
			_ = os.Remove(p + ".sha256")
		}
	}
	sweepOrphans(dir, entries)
	return nil
}

// sweepOrphans removes leftovers from an interrupted backup: dot-prefixed
// temp files and sidecars without an archive. Only files an hour old are
// touched, so a backup running in another process is never disturbed.
func sweepOrphans(dir string, entries []os.DirEntry) {
	present := make(map[string]bool, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			present[e.Name()] = true
		}
	}
	cutoff := time.Now().Add(-time.Hour)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		isTemp := strings.HasPrefix(n, ".peekaboo-")
		isOrphanSidecar := strings.HasSuffix(n, ".db.zst.sha256") &&
			strings.HasPrefix(n, "peekaboo-") && !present[strings.TrimSuffix(n, ".sha256")]
		if !isTemp && !isOrphanSidecar {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, n))
	}
}

// VerifyResult describes a verified archive.
type VerifyResult struct {
	OK          bool   `json:"ok"`
	File        string `json:"file"`
	UserVersion int    `json:"user_version"`
	SHA256      string `json:"sha256"`
	SizeBytes   int64  `json:"size_bytes"`
}

func verifySidecar(file string) (string, error) {
	data, err := os.ReadFile(file + ".sha256")
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("backup: read sidecar: %w", err)
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 || len(fields[0]) != 64 {
		return "", errors.New("backup: malformed sha256 sidecar")
	}
	want := strings.ToLower(fields[0])
	got, err := fileSHA256(file)
	if err != nil {
		return "", err
	}
	if got != want {
		return "", fmt.Errorf("backup: sha256 mismatch: got %s want %s", got, want)
	}
	return got, nil
}

func decompressTo(file, dst string) error {
	in, err := os.Open(file)
	if err != nil {
		return fmt.Errorf("backup: open archive: %w", err)
	}
	defer in.Close()
	zr, err := zstd.NewReader(in)
	if err != nil {
		return fmt.Errorf("backup: zstd reader: %w", err)
	}
	defer zr.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("backup: create temp db: %w", err)
	}
	if _, err := io.Copy(out, zr); err != nil {
		out.Close()
		return fmt.Errorf("backup: decompress: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("backup: close temp db: %w", err)
	}
	return nil
}

// VerifyBackup checks the sidecar if present, decompresses the archive and
// runs an integrity check on the result.
func VerifyBackup(ctx context.Context, file string) (*VerifyResult, error) {
	info, err := os.Stat(file)
	if err != nil {
		return nil, fmt.Errorf("backup: archive: %w", err)
	}
	sum, err := verifySidecar(file)
	if err != nil {
		return nil, err
	}
	if sum == "" {
		sum, err = fileSHA256(file)
		if err != nil {
			return nil, err
		}
	}
	tmp, err := os.CreateTemp("", "peekaboo-verify-*.db")
	if err != nil {
		return nil, fmt.Errorf("backup: temp file: %w", err)
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)
	if err := decompressTo(file, tmpPath); err != nil {
		return nil, err
	}
	version, err := CheckIntegrity(tmpPath)
	if err != nil {
		return nil, err
	}
	return &VerifyResult{
		OK:          true,
		File:        file,
		UserVersion: version,
		SHA256:      sum,
		SizeBytes:   info.Size(),
	}, nil
}

// RestoreConfig configures RestoreBackup.
type RestoreConfig struct {
	DBPath string
	File   string
	Force  bool
	Now    func() time.Time
}

// RestoreResult describes a completed restore.
type RestoreResult struct {
	OK          bool   `json:"ok"`
	DBPath      string `json:"db_path"`
	Previous    string `json:"previous"`
	UserVersion int    `json:"user_version"`
}

// RestoreBackup verifies the archive, refuses newer schemas, moves the current
// database aside and installs the restored copy with no stale WAL/SHM files.
func RestoreBackup(ctx context.Context, cfg RestoreConfig) (*RestoreResult, error) {
	if strings.TrimSpace(cfg.DBPath) == "" {
		return nil, errors.New("backup: db path is required")
	}
	if strings.TrimSpace(cfg.File) == "" {
		return nil, errors.New("backup: archive path is required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	dir := filepath.Dir(cfg.DBPath)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("backup: create db dir: %w", err)
	}
	lock, lerr := AcquireLock(cfg.DBPath)
	if lerr != nil {
		if errors.Is(lerr, ErrLocked) && !cfg.Force {
			return nil, errors.New("backup: database is in use; stop the service or pass --force")
		}
		if !errors.Is(lerr, ErrLocked) {
			return nil, lerr
		}
	} else {
		defer lock.Release()
	}

	sum, err := verifySidecar(cfg.File)
	if err != nil {
		return nil, err
	}
	if sum == "" {
		if _, err := fileSHA256(cfg.File); err != nil {
			return nil, err
		}
	}
	tmp, err := os.CreateTemp(dir, ".peekaboo-restore-*.db")
	if err != nil {
		return nil, fmt.Errorf("backup: temp file: %w", err)
	}
	tmpPath := tmp.Name()
	tmp.Close()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			os.Remove(tmpPath)
		}
	}()
	if err := decompressTo(cfg.File, tmpPath); err != nil {
		return nil, err
	}
	version, err := CheckIntegrity(tmpPath)
	if err != nil {
		return nil, err
	}
	maxVersion := store.MaxMigrationVersion()
	if version > maxVersion {
		return nil, fmt.Errorf("backup: archive user_version %d is newer than supported version %d", version, maxVersion)
	}

	stamp := cfg.Now().UTC().Format("20060102T150405Z")
	prev := fmt.Sprintf("%s.pre-restore-%s", cfg.DBPath, stamp)
	for i := 1; ; i++ {
		if _, err := os.Stat(prev); os.IsNotExist(err) {
			break
		}
		prev = fmt.Sprintf("%s.pre-restore-%s-%d", cfg.DBPath, stamp, i)
	}
	if _, err := os.Stat(cfg.DBPath); err == nil {
		if err := os.Rename(cfg.DBPath, prev); err != nil {
			return nil, fmt.Errorf("backup: move current database aside: %w", err)
		}
	} else {
		prev = ""
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(cfg.DBPath + suffix); err == nil {
			if prev != "" {
				_ = os.Rename(cfg.DBPath+suffix, prev+suffix)
			} else {
				_ = os.Remove(cfg.DBPath + suffix)
			}
		}
	}
	if err := os.Rename(tmpPath, cfg.DBPath); err != nil {
		// Try to put the previous database back.
		if prev != "" {
			_ = os.Rename(prev, cfg.DBPath)
		}
		return nil, fmt.Errorf("backup: install restored database: %w", err)
	}
	cleanupTmp = false
	_ = os.Chmod(cfg.DBPath, 0o640)
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(cfg.DBPath + suffix); err == nil {
			return nil, fmt.Errorf("backup: stale %s file still present after restore", suffix)
		}
	}
	_ = ctx
	return &RestoreResult{OK: true, DBPath: cfg.DBPath, Previous: prev, UserVersion: version}, nil
}
