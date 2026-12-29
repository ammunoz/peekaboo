package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// ReadDB exposes the read-only connection pool for query packages
// (internal/aggregate, admin module handlers). It never writes.
func (s *Store) ReadDB() *sql.DB { return s.reader }

// DayOf returns the UTC YYYY-MM-DD day string for a Unix-ms timestamp.
func DayOf(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02")
}

// MarkDirty records that (game_id, server_id, day) needs aggregate recompute.
func (s *Store) MarkDirty(ctx context.Context, gameID, serverID string, atMS int64) error {
	if err := requireServer(gameID, serverID); err != nil {
		return err
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO agg_dirty (game_id, server_id, day, marked_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(game_id, server_id, day) DO NOTHING`,
		gameID, serverID, DayOf(atMS), time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("store: mark dirty: %w", err)
	}
	return nil
}
