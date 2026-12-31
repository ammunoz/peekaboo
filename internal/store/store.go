// Package store is the SQLite persistence layer for Peekaboo.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errors.New("store: not found")

// Store owns one writer connection and a small reader pool.
type Store struct {
	path   string
	writer *sql.DB
	reader *sql.DB
}

type migration struct {
	version int
	name    string
	sql     string
}

// Open opens (creating if needed) the database at path, applies pending
// migrations and returns a Store. Opening a database whose user_version is
// newer than this build understands fails.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("store: database path is required")
	}

	writer, err := openPool(path, true)
	if err != nil {
		return nil, err
	}
	writer.SetMaxOpenConns(1)

	if err := migrate(writer, path); err != nil {
		writer.Close()
		return nil, err
	}

	reader, err := openPool(path, false)
	if err != nil {
		writer.Close()
		return nil, err
	}
	reader.SetMaxOpenConns(3)

	return &Store{path: path, writer: writer, reader: reader}, nil
}

// OpenReadOnly opens an existing, already-migrated database without writing:
// no migration, no snapshot, no directory creation, and no new -wal/-shm
// when none exists. With a live writer, SQLite may still create a -shm beside
// the writer's -wal. A missing file or a user_version other than
// MaxMigrationVersion() is an error.
func OpenReadOnly(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("store: database path is required")
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("store: open read-only %s: %w", path, err)
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("store: open read-only %s: is a directory", path)
	}

	// With no -wal file, an immutable read avoids creating -wal/-shm (which
	// fails in a read-only directory). While another process holds the
	// database open, -wal exists and a normal mode=ro connection reads it.
	_, walErr := os.Stat(path + "-wal")
	hasWAL := walErr == nil
	db, err := sql.Open("sqlite", dsnReadOnly(path, !hasWAL))
	if err != nil {
		return nil, fmt.Errorf("store: open read-only %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: open read-only %s: %w", path, err)
	}
	if !hasWAL {
		// A writer may have created its WAL between the stat and the open.
		if _, err := os.Stat(path + "-wal"); err == nil {
			db.Close()
			db, err = sql.Open("sqlite", dsnReadOnly(path, false))
			if err != nil {
				return nil, fmt.Errorf("store: open read-only %s: %w", path, err)
			}
			db.SetMaxOpenConns(1)
			if err := db.Ping(); err != nil {
				db.Close()
				return nil, fmt.Errorf("store: open read-only %s: %w", path, err)
			}
		}
	}

	version, err := userVersion(db)
	if err != nil {
		db.Close()
		return nil, err
	}
	if want := MaxMigrationVersion(); version != want {
		db.Close()
		return nil, fmt.Errorf("store: database %s has user_version %d, want %d", path, version, want)
	}
	// The same read-only pool serves both handles so accidental write calls
	// fail with query_only instead of panicking on a nil writer; Close closes
	// it once.
	return &Store{path: path, writer: db, reader: db}, nil
}

func dsnReadOnly(path string, immutable bool) string {
	q := url.Values{}
	q.Set("mode", "ro")
	if immutable {
		q.Set("immutable", "1")
	}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "query_only(1)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "cache_size(-4000)")
	u := url.URL{Path: path}
	return "file:" + u.EscapedPath() + "?" + q.Encode()
}

func dsn(path string, writer bool) string {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "cache_size(-4000)")
	if writer {
		q.Set("_txlock", "immediate")
	}
	u := url.URL{Path: path}
	return "file:" + u.EscapedPath() + "?" + q.Encode()
}

func openPool(path string, writer bool) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dsn(path, writer))
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	return db, nil
}

// Close closes the writer and reader pools.
func (s *Store) Close() error {
	if s.writer == s.reader {
		return s.reader.Close()
	}
	rerr := s.reader.Close()
	werr := s.writer.Close()
	if werr != nil {
		return werr
	}
	return rerr
}

// Path returns the database file path.
func (s *Store) Path() string { return s.path }

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("store: read migrations: %w", err)
	}
	var out []migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		name := e.Name()
		base, _, ok := strings.Cut(name, "_")
		if !ok {
			return nil, fmt.Errorf("store: migration %q: expected NNNN_name.sql", name)
		}
		v, err := strconv.Atoi(base)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("store: migration %q: bad version prefix", name)
		}
		body, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return nil, fmt.Errorf("store: read migration %q: %w", name, err)
		}
		out = append(out, migration{version: v, name: name, sql: string(body)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i := 1; i < len(out); i++ {
		if out[i].version == out[i-1].version {
			return nil, fmt.Errorf("store: duplicate migration version %d", out[i].version)
		}
	}
	return out, nil
}

func userVersion(db *sql.DB) (int, error) {
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return 0, fmt.Errorf("store: read user_version: %w", err)
	}
	return v, nil
}

func migrate(writer *sql.DB, path string) error {
	migrations, err := loadMigrations()
	if err != nil {
		return err
	}
	var maxVersion int
	if len(migrations) > 0 {
		maxVersion = migrations[len(migrations)-1].version
	}
	current, err := userVersion(writer)
	if err != nil {
		return err
	}
	if current > maxVersion {
		return fmt.Errorf("store: database %s has user_version %d, newer than supported version %d", path, current, maxVersion)
	}
	if current == maxVersion {
		return nil
	}

	// Snapshot before upgrading a database that already has a schema version.
	if current > 0 {
		if _, err := snapshot(writer, path, current); err != nil {
			return err
		}
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		tx, err := writer.Begin()
		if err != nil {
			return fmt.Errorf("store: begin migration %s: %w", m.name, err)
		}
		if _, err := tx.Exec(m.sql); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: apply migration %s: %w", m.name, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", m.version)); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: set user_version %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit migration %s: %w", m.name, err)
		}
	}
	return nil
}

// MaxMigrationVersion returns the highest migration version embedded in this build.
func MaxMigrationVersion() int {
	migrations, err := loadMigrations()
	if err != nil || len(migrations) == 0 {
		return 0
	}
	return migrations[len(migrations)-1].version
}

// VacuumInto writes a consistent, standalone copy of the database to dst.
func (s *Store) VacuumInto(ctx context.Context, dst string) error {
	if strings.TrimSpace(dst) == "" {
		return errors.New("store: vacuum destination is required")
	}
	if _, err := s.writer.ExecContext(ctx, `VACUUM INTO ?`, dst); err != nil {
		return fmt.Errorf("store: vacuum into: %w", err)
	}
	return nil
}

// snapshot writes a consistent copy of the database next to it with VACUUM INTO.
func snapshot(writer *sql.DB, path string, version int) (string, error) {
	stamp := time.Now().UTC().Format("20060102T150405Z")
	base := fmt.Sprintf("%s.v%d.%s.bak", path, version, stamp)
	dst := base
	for i := 1; ; i++ {
		if _, err := os.Stat(dst); os.IsNotExist(err) {
			break
		}
		dst = fmt.Sprintf("%s.%d", base, i)
	}
	if _, err := writer.Exec("VACUUM INTO ?", dst); err != nil {
		return "", fmt.Errorf("store: snapshot before upgrade: %w", err)
	}
	return dst, nil
}

// WithTx runs fn in a transaction on the writer connection.
func (s *Store) WithTx(ctx context.Context, fn func(tx *sql.Tx) error) (err error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin transaction: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			tx.Rollback()
			panic(p)
		}
		if err != nil {
			tx.Rollback()
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("store: commit transaction: %w", err)
	}
	return nil
}

// RequireGame rejects an empty game id. Every game-scoped function calls it.
var gameIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

func RequireGame(gameID string) error {
	if strings.TrimSpace(gameID) == "" {
		return errors.New("store: game_id is required")
	}
	if !gameIDPattern.MatchString(gameID) {
		return fmt.Errorf("store: invalid game_id %q", gameID)
	}
	return nil
}

// Game is a row of the games table.
type Game struct {
	GameID              string
	DisplayName         string
	CurrentManifestHash string
	CreatedAt           int64
}

// UpsertGame creates the game or updates its display name.
func (s *Store) UpsertGame(ctx context.Context, gameID, displayName string, atMS int64) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO games (game_id, display_name, current_manifest_hash, created_at)
		VALUES (?, ?, '', ?)
		ON CONFLICT(game_id) DO UPDATE SET display_name = excluded.display_name`,
		gameID, displayName, atMS)
	if err != nil {
		return fmt.Errorf("store: upsert game: %w", err)
	}
	return nil
}

// GetGame returns one game.
func (s *Store) GetGame(ctx context.Context, gameID string) (*Game, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	var g Game
	err := s.reader.QueryRowContext(ctx, `
		SELECT game_id, display_name, current_manifest_hash, created_at
		FROM games WHERE game_id = ?`, gameID).
		Scan(&g.GameID, &g.DisplayName, &g.CurrentManifestHash, &g.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get game: %w", err)
	}
	return &g, nil
}

// Server is a row of the servers table. KeySecret is the base64url secret.
type Server struct {
	GameID     string
	ServerID   string
	Kind       string
	KeyID      string
	KeySecret  string
	CreatedAt  int64
	LastSeenAt *int64
	Drift      int
}

// CreateServer inserts a server row.
func (s *Store) CreateServer(ctx context.Context, srv *Server) error {
	if srv == nil {
		return errors.New("store: server is required")
	}
	if err := RequireGame(srv.GameID); err != nil {
		return err
	}
	if srv.ServerID == "" {
		return errors.New("store: server_id is required")
	}
	if srv.Kind != "dedicated" && srv.Kind != "client" {
		return fmt.Errorf("store: server kind %q must be dedicated or client", srv.Kind)
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO servers (game_id, server_id, kind, key_id, key_secret, created_at, last_seen_at, drift)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		srv.GameID, srv.ServerID, srv.Kind, srv.KeyID, srv.KeySecret, srv.CreatedAt, srv.LastSeenAt, srv.Drift)
	if err != nil {
		return fmt.Errorf("store: create server: %w", err)
	}
	if err := s.SeedAlertRules(ctx, srv.GameID, srv.ServerID, srv.Kind); err != nil {
		return err
	}
	return nil
}

// GetServer returns one server by (game_id, server_id).
func (s *Store) GetServer(ctx context.Context, gameID, serverID string) (*Server, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	return s.getServer(ctx, "game_id = ? AND server_id = ?", gameID, serverID)
}

// GetServerByKeyID returns the server for (game_id, key_id).
func (s *Store) GetServerByKeyID(ctx context.Context, gameID, keyID string) (*Server, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	if keyID == "" {
		return nil, errors.New("store: key_id is required")
	}
	return s.getServer(ctx, "game_id = ? AND key_id = ?", gameID, keyID)
}

func (s *Store) getServer(ctx context.Context, where string, args ...any) (*Server, error) {
	var srv Server
	err := s.reader.QueryRowContext(ctx, `
		SELECT game_id, server_id, kind, key_id, key_secret, created_at, last_seen_at, drift
		FROM servers WHERE `+where, args...).
		Scan(&srv.GameID, &srv.ServerID, &srv.Kind, &srv.KeyID, &srv.KeySecret,
			&srv.CreatedAt, &srv.LastSeenAt, &srv.Drift)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get server: %w", err)
	}
	return &srv, nil
}

// StoredManifest is a row of the manifests table.
type StoredManifest struct {
	GameID       string
	Hash         string
	Body         string
	RegisteredAt int64
	RegisteredBy string
}

// PutManifest stores a manifest immutably. If (game_id, hash) already exists
// it returns inserted=false and the existing row is left untouched.
func (s *Store) PutManifest(ctx context.Context, gameID, hash, body string, atMS int64, by string) (inserted bool, err error) {
	if err := RequireGame(gameID); err != nil {
		return false, err
	}
	if hash == "" {
		return false, errors.New("store: manifest hash is required")
	}
	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO manifests (game_id, hash, body, registered_at, registered_by)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(game_id, hash) DO NOTHING`,
		gameID, hash, body, atMS, by)
	if err != nil {
		return false, fmt.Errorf("store: put manifest: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: put manifest: %w", err)
	}
	return n > 0, nil
}

// GetManifest returns one stored manifest by hash.
func (s *Store) GetManifest(ctx context.Context, gameID, hash string) (*StoredManifest, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	var m StoredManifest
	err := s.reader.QueryRowContext(ctx, `
		SELECT game_id, hash, body, registered_at, registered_by
		FROM manifests WHERE game_id = ? AND hash = ?`, gameID, hash).
		Scan(&m.GameID, &m.Hash, &m.Body, &m.RegisteredAt, &m.RegisteredBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get manifest: %w", err)
	}
	return &m, nil
}

// SetCurrentManifest points the game's current manifest at hash.
func (s *Store) SetCurrentManifest(ctx context.Context, gameID, hash string) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	if hash == "" {
		return errors.New("store: manifest hash is required")
	}
	res, err := s.writer.ExecContext(ctx,
		`UPDATE games SET current_manifest_hash = ? WHERE game_id = ?`, hash, gameID)
	if err != nil {
		return fmt.Errorf("store: set current manifest: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set current manifest: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// AuditEntry is one append-only audit_log row.
type AuditEntry struct {
	At       int64
	Actor    string
	Role     string
	Action   string
	GameID   string
	ServerID string
	Target   string
	Params   string
	Result   string
}

// InsertAudit appends an audit_log row. GameID and ServerID may be empty for
// global events.
func (s *Store) InsertAudit(ctx context.Context, e AuditEntry) error {
	return insertAudit(ctx, s.writer, e)
}

// InsertAuditTx appends an audit_log row inside an existing transaction.
func InsertAuditTx(ctx context.Context, tx *sql.Tx, e AuditEntry) error {
	return insertAudit(ctx, tx, e)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insertAudit(ctx context.Context, db execer, e AuditEntry) error {
	if e.Result == "" {
		e.Result = "ok"
	}
	if e.At == 0 {
		e.At = time.Now().UnixMilli()
	}
	if e.Params == "" {
		e.Params = "{}"
	}
	if e.Action == "" || e.Actor == "" || e.Role == "" {
		return errors.New("store: audit entry requires actor, role and action")
	}
	_, err := db.ExecContext(ctx, `
		INSERT INTO audit_log (at, actor, role, action, game_id, server_id, target, params, result)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.At, e.Actor, e.Role, e.Action, e.GameID, e.ServerID, e.Target, e.Params, e.Result)
	if err != nil {
		return fmt.Errorf("store: insert audit: %w", err)
	}
	return nil
}
