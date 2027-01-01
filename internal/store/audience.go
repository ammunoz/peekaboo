package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// InstallTouch is one diagnostics record that counts an install as active.
type InstallTouch struct {
	GameID    string
	InstallID string
	Platform  string
	Release   string
	At        int64 // record time, ms (not receive time)
}

// TouchInstall upserts the install and its UTC day row in one transaction.
// Retried records are idempotent; out-of-order records keep the older
// first-seen and newer platform/release.
func (s *Store) TouchInstall(ctx context.Context, t InstallTouch) error {
	if strings.TrimSpace(t.InstallID) == "" {
		return nil
	}
	if err := RequireGame(t.GameID); err != nil {
		return err
	}
	day := DayOf(t.At)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO installs (game_id, install_id, first_seen_at, last_seen_at, platform, release)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(game_id, install_id) DO UPDATE SET
				first_seen_at = MIN(first_seen_at, excluded.first_seen_at),
				last_seen_at = MAX(last_seen_at, excluded.last_seen_at),
				platform = CASE WHEN excluded.last_seen_at >= last_seen_at THEN excluded.platform ELSE platform END,
				release = CASE WHEN excluded.last_seen_at >= last_seen_at THEN excluded.release ELSE release END`,
			t.GameID, t.InstallID, t.At, t.At, t.Platform, t.Release); err != nil {
			return fmt.Errorf("store: upsert install: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO install_days (game_id, install_id, day, platform, release, first_at, last_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(game_id, install_id, day) DO UPDATE SET
				first_at = MIN(first_at, excluded.first_at),
				last_at = MAX(last_at, excluded.last_at),
				platform = CASE WHEN excluded.last_at >= last_at THEN excluded.platform ELSE platform END,
				release = CASE WHEN excluded.last_at >= last_at THEN excluded.release ELSE release END`,
			t.GameID, t.InstallID, day, t.Platform, t.Release, t.At, t.At); err != nil {
			return fmt.Errorf("store: upsert install day: %w", err)
		}
		return nil
	})
}

// ClientDevice is the latest hardware snapshot reported by an install.
type ClientDevice struct {
	GameID     string
	InstallID  string
	RecordID   string
	ReportedAt int64
	Payload    string
}

// UpsertClientDevice stores the install's latest hardware snapshot. A snapshot
// with the same or a newer reported_at replaces the stored one; an older one
// is ignored.
func (s *Store) UpsertClientDevice(ctx context.Context, d ClientDevice) error {
	if strings.TrimSpace(d.InstallID) == "" {
		return nil
	}
	if err := RequireGame(d.GameID); err != nil {
		return err
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO client_devices (game_id, install_id, record_id, reported_at, payload)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(game_id, install_id) DO UPDATE SET
				record_id = excluded.record_id,
				reported_at = excluded.reported_at,
				payload = excluded.payload
			WHERE excluded.reported_at >= client_devices.reported_at`,
			d.GameID, d.InstallID, d.RecordID, d.ReportedAt, d.Payload)
		if err != nil {
			return fmt.Errorf("store: upsert client device: %w", err)
		}
		return nil
	})
}

// PruneAudience removes install day rows before dayCutoff and, when
// inactiveBefore > 0, removes installs and their day rows whose last_seen_at
// is before inactiveBefore.
func (s *Store) PruneAudience(ctx context.Context, dayCutoff string, inactiveBefore int64) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM install_days WHERE day < ?`, dayCutoff); err != nil {
			return fmt.Errorf("store: prune install days: %w", err)
		}
		if inactiveBefore > 0 {
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM install_days WHERE EXISTS (
					SELECT 1 FROM installs i
					WHERE i.game_id = install_days.game_id
					  AND i.install_id = install_days.install_id
					  AND i.last_seen_at < ?
				)`, inactiveBefore); err != nil {
				return fmt.Errorf("store: prune inactive install days: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM client_devices WHERE EXISTS (
					SELECT 1 FROM installs i
					WHERE i.game_id = client_devices.game_id
					  AND i.install_id = client_devices.install_id
					  AND i.last_seen_at < ?
				)`, inactiveBefore); err != nil {
				return fmt.Errorf("store: prune inactive client devices: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM installs WHERE last_seen_at < ?`, inactiveBefore); err != nil {
				return fmt.Errorf("store: prune inactive installs: %w", err)
			}
		}
		return nil
	})
}
