package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// CommandRow is one row of the commands table.
type CommandRow struct {
	CommandID      string
	GameID         string
	ServerID       string
	Name           string
	Target         string
	Args           string
	RequestedBy    string
	RequestedAt    int64
	State          string
	Result         string
	CompletedAt    *int64
	IdempotencyKey string
}

// InsertCommand inserts a new command row. The partial unique index on
// (game_id, server_id, idempotency_key) rejects duplicate non-empty keys.
func (s *Store) InsertCommand(ctx context.Context, c CommandRow) error {
	if err := RequireGame(c.GameID); err != nil {
		return err
	}
	if c.CommandID == "" || c.ServerID == "" || c.Name == "" {
		return errors.New("store: command requires command_id, server_id and name")
	}
	if c.Target == "" {
		c.Target = "{}"
	}
	if c.Args == "" {
		c.Args = "{}"
	}
	if c.State == "" {
		c.State = "pending"
	}
	if c.Result == "" {
		c.Result = "{}"
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO commands (command_id, game_id, server_id, name, target, args,
			requested_by, requested_at, state, result, completed_at, idempotency_key)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.CommandID, c.GameID, c.ServerID, c.Name, c.Target, c.Args,
		c.RequestedBy, c.RequestedAt, c.State, c.Result, c.CompletedAt, c.IdempotencyKey)
	if err != nil {
		return fmt.Errorf("store: insert command: %w", err)
	}
	return nil
}

const commandColumns = `command_id, game_id, server_id, name, target, args,
	requested_by, requested_at, state, result, completed_at, idempotency_key`

func scanCommand(row interface{ Scan(...any) error }) (*CommandRow, error) {
	var c CommandRow
	if err := row.Scan(&c.CommandID, &c.GameID, &c.ServerID, &c.Name, &c.Target, &c.Args,
		&c.RequestedBy, &c.RequestedAt, &c.State, &c.Result, &c.CompletedAt, &c.IdempotencyKey); err != nil {
		return nil, err
	}
	return &c, nil
}

// GetCommand returns one command scoped to gameID.
func (s *Store) GetCommand(ctx context.Context, gameID, commandID string) (*CommandRow, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	row := s.reader.QueryRowContext(ctx,
		`SELECT `+commandColumns+` FROM commands WHERE game_id = ? AND command_id = ?`,
		gameID, commandID)
	c, err := scanCommand(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get command: %w", err)
	}
	return c, nil
}

// GetCommandByIdempotency returns an existing command for the key.
func (s *Store) GetCommandByIdempotency(ctx context.Context, gameID, serverID, key string) (*CommandRow, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	if key == "" {
		return nil, ErrNotFound
	}
	row := s.reader.QueryRowContext(ctx,
		`SELECT `+commandColumns+` FROM commands
		 WHERE game_id = ? AND server_id = ? AND idempotency_key = ? LIMIT 1`,
		gameID, serverID, key)
	c, err := scanCommand(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get command by idempotency: %w", err)
	}
	return c, nil
}

// ListCommands returns recent commands for a game (optionally one server),
// newest first.
func (s *Store) ListCommands(ctx context.Context, gameID, serverID string, limit int) ([]CommandRow, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	query := `SELECT ` + commandColumns + ` FROM commands WHERE game_id = ?`
	args := []any{gameID}
	if serverID != "" {
		query += ` AND server_id = ?`
		args = append(args, serverID)
	}
	query += ` ORDER BY requested_at DESC, command_id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list commands: %w", err)
	}
	defer rows.Close()
	out := make([]CommandRow, 0)
	for rows.Next() {
		c, err := scanCommand(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan command: %w", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list commands: %w", err)
	}
	return out, nil
}

// MarkCommandSent moves a pending command to sent without touching its result.
func (s *Store) MarkCommandSent(ctx context.Context, gameID, commandID string) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	_, err := s.writer.ExecContext(ctx, `
		UPDATE commands SET state = 'sent'
		WHERE game_id = ? AND command_id = ? AND state = 'pending'`,
		gameID, commandID)
	if err != nil {
		return fmt.Errorf("store: mark command sent: %w", err)
	}
	return nil
}

// FinishCommand writes a terminal result if the command is not already in a
// terminal state (succeeded, failed, rejected). The first terminal result
// wins. It reports whether the row changed.
func (s *Store) FinishCommand(ctx context.Context, gameID, commandID, state, result string, completedAt int64) (bool, error) {
	if err := RequireGame(gameID); err != nil {
		return false, err
	}
	switch state {
	case "succeeded", "failed", "rejected", "unconfirmed":
	default:
		return false, fmt.Errorf("store: invalid command state %q", state)
	}
	if result == "" {
		result = "{}"
	}
	res, err := s.writer.ExecContext(ctx, `
		UPDATE commands SET state = ?, result = ?, completed_at = ?
		WHERE game_id = ? AND command_id = ?
		  AND state IN ('pending', 'sent', 'unconfirmed')`,
		state, result, completedAt, gameID, commandID)
	if err != nil {
		return false, fmt.Errorf("store: finish command: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: finish command: %w", err)
	}
	return n > 0, nil
}

// MarkCommandUnconfirmed moves a non-terminal command to unconfirmed (deadline
// or a new server instance). Terminal results are never overwritten.
func (s *Store) MarkCommandUnconfirmed(ctx context.Context, gameID, commandID, result string, at int64) (bool, error) {
	if err := RequireGame(gameID); err != nil {
		return false, err
	}
	if result == "" {
		result = "{}"
	}
	res, err := s.writer.ExecContext(ctx, `
		UPDATE commands SET state = 'unconfirmed', result = ?, completed_at = ?
		WHERE game_id = ? AND command_id = ? AND state IN ('pending', 'sent')`,
		result, at, gameID, commandID)
	if err != nil {
		return false, fmt.Errorf("store: unconfirm command: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: unconfirm command: %w", err)
	}
	return n > 0, nil
}

// CommandPlayerKnown reports whether player_ref is known in the players table
// for (game_id, server_id).
func (s *Store) CommandPlayerKnown(ctx context.Context, gameID, serverID, playerRef string) (bool, error) {
	if err := RequireGame(gameID); err != nil {
		return false, err
	}
	var one int
	err := s.reader.QueryRowContext(ctx, `
		SELECT 1 FROM players WHERE game_id = ? AND server_id = ? AND player_ref = ? LIMIT 1`,
		gameID, serverID, playerRef).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: check player: %w", err)
	}
	return true, nil
}
