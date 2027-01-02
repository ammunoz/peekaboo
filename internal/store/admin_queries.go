package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ListGames returns every registered game ordered by game_id.
func (s *Store) ListGames(ctx context.Context) ([]Game, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT game_id, display_name, current_manifest_hash, created_at
		FROM games ORDER BY game_id`)
	if err != nil {
		return nil, fmt.Errorf("store: list games: %w", err)
	}
	defer rows.Close()
	var out []Game
	for rows.Next() {
		var g Game
		if err := rows.Scan(&g.GameID, &g.DisplayName, &g.CurrentManifestHash, &g.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: list games: %w", err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list games: %w", err)
	}
	return out, nil
}

// ErrorGroupFilter narrows ListErrorGroupsFiltered.
type ErrorGroupFilter struct {
	GameID   string
	Status   string // "" means all
	ServerID string // "" means all
	Since    int64  // 0 means no cutoff (applied to last_seen)
	Limit    int    // 0 means no limit
}

// ListErrorGroupsFiltered returns error groups for a game matching the filter,
// newest first.
func (s *Store) ListErrorGroupsFiltered(ctx context.Context, f ErrorGroupFilter) ([]ErrorGroup, error) {
	if err := RequireGame(f.GameID); err != nil {
		return nil, err
	}
	query := `SELECT group_id, game_id, server_id, scope, fingerprint, title, status,
		first_seen, last_seen, count, sample
		FROM error_groups WHERE game_id = ?`
	args := []any{f.GameID}
	if f.Status != "" {
		if f.Status != "open" && f.Status != "resolved" && f.Status != "ignored" {
			return nil, fmt.Errorf("store: invalid error status %q", f.Status)
		}
		query += ` AND status = ?`
		args = append(args, f.Status)
	}
	if f.ServerID != "" {
		query += ` AND server_id = ?`
		args = append(args, f.ServerID)
	}
	if f.Since > 0 {
		query += ` AND last_seen >= ?`
		args = append(args, f.Since)
	}
	query += ` ORDER BY last_seen DESC, group_id`
	if f.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list error groups: %w", err)
	}
	defer rows.Close()
	var out []ErrorGroup
	for rows.Next() {
		var g ErrorGroup
		if err := rows.Scan(&g.GroupID, &g.GameID, &g.ServerID, &g.Scope, &g.Fingerprint,
			&g.Title, &g.Status, &g.FirstSeen, &g.LastSeen, &g.Count, &g.Sample); err != nil {
			return nil, fmt.Errorf("store: list error groups: %w", err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list error groups: %w", err)
	}
	return out, nil
}

// GetErrorGroup returns one error group scoped to a game.
func (s *Store) GetErrorGroup(ctx context.Context, gameID, groupID string) (*ErrorGroup, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(groupID) == "" {
		return nil, errors.New("store: group_id is required")
	}
	var g ErrorGroup
	err := s.reader.QueryRowContext(ctx, `
		SELECT group_id, game_id, server_id, scope, fingerprint, title, status,
			first_seen, last_seen, count, sample
		FROM error_groups WHERE game_id = ? AND group_id = ?`, gameID, groupID).
		Scan(&g.GroupID, &g.GameID, &g.ServerID, &g.Scope, &g.Fingerprint, &g.Title,
			&g.Status, &g.FirstSeen, &g.LastSeen, &g.Count, &g.Sample)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get error group: %w", err)
	}
	return &g, nil
}

// ErrorEventRow is an error_events row including its id.
type ErrorEventRow struct {
	ID         int64
	GroupID    string
	GameID     string
	ServerID   string
	RunID      string
	At         int64
	ReceivedAt int64
	Release    string
	Platform   string
	PlayerRef  string
	InstallID  string
	Detail     string
}

// ListErrorEvents returns samples for one error group, newest first.
func (s *Store) ListErrorEvents(ctx context.Context, gameID, groupID string, limit int) ([]ErrorEventRow, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(groupID) == "" {
		return nil, errors.New("store: group_id is required")
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, group_id, game_id, server_id, run_id, at, received_at,
			release, platform, player_ref, install_id, detail
		FROM error_events WHERE game_id = ? AND group_id = ?
		ORDER BY at DESC, id DESC LIMIT ?`, gameID, groupID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list error events: %w", err)
	}
	defer rows.Close()
	var out []ErrorEventRow
	for rows.Next() {
		var e ErrorEventRow
		if err := rows.Scan(&e.ID, &e.GroupID, &e.GameID, &e.ServerID, &e.RunID,
			&e.At, &e.ReceivedAt, &e.Release, &e.Platform, &e.PlayerRef,
			&e.InstallID, &e.Detail); err != nil {
			return nil, fmt.Errorf("store: list error events: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list error events: %w", err)
	}
	return out, nil
}

// UpdateErrorGroupStatus sets the status of a game's error group.
func (s *Store) UpdateErrorGroupStatus(ctx context.Context, gameID, groupID, status string) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	switch status {
	case "open", "resolved", "ignored":
	default:
		return fmt.Errorf("store: invalid error status %q", status)
	}
	res, err := s.writer.ExecContext(ctx, `
		UPDATE error_groups SET status = ? WHERE game_id = ? AND group_id = ?`,
		status, gameID, groupID)
	if err != nil {
		return fmt.Errorf("store: update error group status: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update error group status: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountRunsSince counts server/client runs started at or after since.
func (s *Store) CountRunsSince(ctx context.Context, gameID string, since int64) (int64, error) {
	if err := RequireGame(gameID); err != nil {
		return 0, err
	}
	var n int64
	err := s.reader.QueryRowContext(ctx, `
		SELECT count(*) FROM runs WHERE game_id = ? AND started_at >= ?`, gameID, since).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count runs: %w", err)
	}
	return n, nil
}

// CountErrorEventsSince counts error occurrences at or after since.
func (s *Store) CountErrorEventsSince(ctx context.Context, gameID string, since int64) (int64, error) {
	if err := RequireGame(gameID); err != nil {
		return 0, err
	}
	var n int64
	err := s.reader.QueryRowContext(ctx, `
		SELECT count(*) FROM error_events WHERE game_id = ? AND at >= ?`, gameID, since).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: count error events: %w", err)
	}
	return n, nil
}

// ListRuns returns runs for a game, newest first.
func (s *Store) ListRuns(ctx context.Context, gameID string, limit int) ([]Run, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT game_id, server_id, run_id, kind, app_version, build_id, platform,
			manifest_hash, install_id, pid, pid_start, started_at, ended_at, end_reason, clean
		FROM runs WHERE game_id = ? ORDER BY started_at DESC, run_id DESC LIMIT ?`, gameID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list runs: %w", err)
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		var pid, pidStart, endedAt sql.NullInt64
		var clean int
		if err := rows.Scan(&r.GameID, &r.ServerID, &r.RunID, &r.Kind, &r.AppVersion,
			&r.BuildID, &r.Platform, &r.ManifestHash, &r.InstallID, &pid, &pidStart,
			&r.StartedAt, &endedAt, &r.EndReason, &clean); err != nil {
			return nil, fmt.Errorf("store: list runs: %w", err)
		}
		if pid.Valid {
			v := int(pid.Int64)
			r.PID = &v
		}
		if pidStart.Valid {
			v := pidStart.Int64
			r.PIDStart = &v
		}
		if endedAt.Valid {
			v := endedAt.Int64
			r.EndedAt = &v
		}
		r.Clean = clean != 0
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list runs: %w", err)
	}
	return out, nil
}

// ErrorBucket is a time bucket of error occurrence counts.
type ErrorBucket struct {
	TS    int64
	Count int64
}

// ErrorCountSeries groups error_events for a game (optionally one server) into
// fixed-width buckets between since (inclusive) and until (exclusive).
func (s *Store) ErrorCountSeries(ctx context.Context, gameID, serverID string, since, until, bucketMS int64) ([]ErrorBucket, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	if bucketMS <= 0 {
		return nil, errors.New("store: bucket size must be positive")
	}
	query := `SELECT (at / ?) * ? AS bucket, count(*) FROM error_events
		WHERE game_id = ? AND at >= ? AND at < ?`
	args := []any{bucketMS, bucketMS, gameID, since, until}
	if serverID != "" {
		query += ` AND server_id = ?`
		args = append(args, serverID)
	}
	query += ` GROUP BY bucket ORDER BY bucket`
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: error series: %w", err)
	}
	defer rows.Close()
	var out []ErrorBucket
	for rows.Next() {
		var b ErrorBucket
		if err := rows.Scan(&b.TS, &b.Count); err != nil {
			return nil, fmt.Errorf("store: error series: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: error series: %w", err)
	}
	return out, nil
}

// AuditRow is an audit_log row including its id.
type AuditRow struct {
	ID       int64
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

// AuditFilter narrows ListAuditRows. When All is false and GameID is empty,
// only global rows (game_id = ”) are returned.
type AuditFilter struct {
	GameID string
	All    bool
	Limit  int
}

// ListAuditRows lists audit rows newest first.
func (s *Store) ListAuditRows(ctx context.Context, f AuditFilter) ([]AuditRow, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	query := `SELECT id, at, actor, role, action, game_id, server_id, target, params, result FROM audit_log`
	var args []any
	if !f.All {
		query += ` WHERE game_id = ?`
		args = append(args, f.GameID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list audit rows: %w", err)
	}
	defer rows.Close()
	var out []AuditRow
	for rows.Next() {
		var r AuditRow
		if err := rows.Scan(&r.ID, &r.At, &r.Actor, &r.Role, &r.Action, &r.GameID,
			&r.ServerID, &r.Target, &r.Params, &r.Result); err != nil {
			return nil, fmt.Errorf("store: list audit rows: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list audit rows: %w", err)
	}
	return out, nil
}

// EarliestRunStart returns the earliest run start time for a game.
func (s *Store) EarliestRunStart(ctx context.Context, gameID string) (int64, bool, error) {
	var oldest sql.NullInt64
	if err := s.reader.QueryRowContext(ctx,
		`SELECT MIN(started_at) FROM runs WHERE game_id = ?`, gameID).Scan(&oldest); err != nil {
		return 0, false, fmt.Errorf("store: earliest run: %w", err)
	}
	return oldest.Int64, oldest.Valid, nil
}
