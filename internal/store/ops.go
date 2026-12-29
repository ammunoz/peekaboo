package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// OpsJobRow is one row of the ops_jobs table.
type OpsJobRow struct {
	JobID          string
	GameID         string
	ServerID       string
	Action         string
	Force          bool
	Reason         string
	RequestedBy    string
	State          string
	Result         string
	RequestedAt    int64
	CompletedAt    *int64
	IdempotencyKey string
}

const opsJobColumns = `job_id, game_id, server_id, action, force, reason,
	requested_by, state, result, requested_at, completed_at, idempotency_key`

func scanOpsJob(row interface{ Scan(...any) error }) (*OpsJobRow, error) {
	var j OpsJobRow
	var force int
	if err := row.Scan(&j.JobID, &j.GameID, &j.ServerID, &j.Action, &force, &j.Reason,
		&j.RequestedBy, &j.State, &j.Result, &j.RequestedAt, &j.CompletedAt, &j.IdempotencyKey); err != nil {
		return nil, err
	}
	j.Force = force != 0
	return &j, nil
}

// InsertOpsJob inserts a new ops job row. A duplicate non-empty idempotency
// key for (game_id, server_id) is rejected by the partial unique index.
func (s *Store) InsertOpsJob(ctx context.Context, j OpsJobRow) error {
	if err := RequireGame(j.GameID); err != nil {
		return err
	}
	if j.JobID == "" || j.ServerID == "" || j.Action == "" {
		return errors.New("store: ops job requires job_id, server_id and action")
	}
	if j.State == "" {
		j.State = "pending"
	}
	if j.Result == "" {
		j.Result = "{}"
	}
	force := 0
	if j.Force {
		force = 1
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO ops_jobs (job_id, game_id, server_id, action, force, reason,
			requested_by, state, result, requested_at, completed_at, idempotency_key)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.JobID, j.GameID, j.ServerID, j.Action, force, j.Reason,
		j.RequestedBy, j.State, j.Result, j.RequestedAt, j.CompletedAt, j.IdempotencyKey)
	if err != nil {
		return fmt.Errorf("store: insert ops job: %w", err)
	}
	return nil
}

// GetOpsJob returns one job scoped to gameID.
func (s *Store) GetOpsJob(ctx context.Context, gameID, jobID string) (*OpsJobRow, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	row := s.reader.QueryRowContext(ctx,
		`SELECT `+opsJobColumns+` FROM ops_jobs WHERE game_id = ? AND job_id = ?`,
		gameID, jobID)
	j, err := scanOpsJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get ops job: %w", err)
	}
	return j, nil
}

// GetOpsJobByIdempotency returns an existing job for the idempotency key.
func (s *Store) GetOpsJobByIdempotency(ctx context.Context, gameID, serverID, key string) (*OpsJobRow, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	if key == "" {
		return nil, ErrNotFound
	}
	row := s.reader.QueryRowContext(ctx,
		`SELECT `+opsJobColumns+` FROM ops_jobs
		 WHERE game_id = ? AND server_id = ? AND idempotency_key = ? LIMIT 1`,
		gameID, serverID, key)
	j, err := scanOpsJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get ops job by idempotency: %w", err)
	}
	return j, nil
}

// ListOpsJobs returns recent jobs for a game (optionally one server), newest
// first.
func (s *Store) ListOpsJobs(ctx context.Context, gameID, serverID string, limit int) ([]OpsJobRow, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	query := `SELECT ` + opsJobColumns + ` FROM ops_jobs WHERE game_id = ?`
	args := []any{gameID}
	if serverID != "" {
		query += ` AND server_id = ?`
		args = append(args, serverID)
	}
	query += ` ORDER BY requested_at DESC, job_id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list ops jobs: %w", err)
	}
	defer rows.Close()
	out := make([]OpsJobRow, 0)
	for rows.Next() {
		j, err := scanOpsJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan ops job: %w", err)
		}
		out = append(out, *j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list ops jobs: %w", err)
	}
	return out, nil
}

// UpdateOpsJobState updates a job's state and result, optionally setting
// completed_at. Only pending/running rows can be updated.
func (s *Store) UpdateOpsJobState(ctx context.Context, gameID, jobID, state, result string, completedAt *int64) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	if result == "" {
		result = "{}"
	}
	res, err := s.writer.ExecContext(ctx, `
		UPDATE ops_jobs SET state = ?, result = ?, completed_at = ?
		WHERE game_id = ? AND job_id = ? AND state IN ('pending', 'running')`,
		state, result, completedAt, gameID, jobID)
	if err != nil {
		return fmt.Errorf("store: update ops job: %w", err)
	}
	if _, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("store: update ops job rows: %w", err)
	}
	return nil
}

// FinishOpsJob writes a terminal state for a job. Result wins only for jobs
// that are not already terminal (pending/running).
func (s *Store) FinishOpsJob(ctx context.Context, gameID, jobID, state, result string, completedAt int64) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	switch state {
	case "succeeded", "failed", "rejected":
	default:
		return fmt.Errorf("store: invalid ops job state %q", state)
	}
	if result == "" {
		result = "{}"
	}
	_, err := s.writer.ExecContext(ctx, `
		UPDATE ops_jobs SET state = ?, result = ?, completed_at = ?
		WHERE game_id = ? AND job_id = ? AND state IN ('pending', 'running')`,
		state, result, completedAt, gameID, jobID)
	if err != nil {
		return fmt.Errorf("store: finish ops job: %w", err)
	}
	return nil
}
