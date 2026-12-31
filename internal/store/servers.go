package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// RotateServerKey replaces one server's key id and secret. It leaves history,
// other servers and existing alert rules unchanged, and idempotently restores
// any missing default alert rules for a half-finished registration. Any
// returned error means the stored key was not changed.
func (s *Store) RotateServerKey(ctx context.Context, gameID, serverID, keyID, keySecret string) error {
	if err := requireServer(gameID, serverID); err != nil {
		return err
	}
	if strings.TrimSpace(keyID) == "" {
		return errors.New("store: key_id is required")
	}
	if strings.TrimSpace(keySecret) == "" {
		return errors.New("store: key_secret is required")
	}
	srv, err := s.GetServer(ctx, gameID, serverID)
	if err != nil {
		return err
	}
	if err := s.SeedAlertRules(ctx, gameID, serverID, srv.Kind); err != nil {
		return err
	}
	// The UPDATE is the last fallible step, so any error above leaves the old
	// key in effect.
	res, err := s.writer.ExecContext(ctx, `
		UPDATE servers SET key_id = ?, key_secret = ?
		WHERE game_id = ? AND server_id = ?`,
		keyID, keySecret, gameID, serverID)
	if err != nil {
		return fmt.Errorf("store: rotate server key: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: rotate server key rows: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
