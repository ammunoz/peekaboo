package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// EnsureClientServer creates the synthetic kind "client" server row for a game
// if it does not exist. Existing rows (including provisioned keys) are never
// overwritten.
func (s *Store) EnsureClientServer(ctx context.Context, gameID string, atMS int64) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO servers (game_id, server_id, kind, key_id, key_secret, created_at, last_seen_at, drift)
		VALUES (?, 'client', 'client', '', '', ?, NULL, 0)
		ON CONFLICT(game_id, server_id) DO NOTHING`,
		gameID, atMS)
	if err != nil {
		return fmt.Errorf("store: ensure client server: %w", err)
	}
	if err := s.SeedAlertRules(ctx, gameID, "client", "client"); err != nil {
		return err
	}
	return nil
}

// StartClientRun inserts a client run if it does not exist yet. Retried
// run_start records leave an already-started or already-ended run untouched.
func (s *Store) StartClientRun(ctx context.Context, r Run) error {
	if err := requireServer(r.GameID, r.ServerID); err != nil {
		return err
	}
	if strings.TrimSpace(r.RunID) == "" {
		return errors.New("store: run_id is required")
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO runs (game_id, server_id, run_id, kind, app_version, build_id, platform,
			manifest_hash, install_id, pid, pid_start, started_at, ended_at, end_reason, clean)
		VALUES (?, ?, ?, 'client', ?, ?, ?, ?, ?, NULL, NULL, ?, NULL, 'unknown', 0)
		ON CONFLICT(game_id, server_id, run_id) DO NOTHING`,
		r.GameID, r.ServerID, r.RunID, r.AppVersion, r.BuildID, r.Platform,
		r.ManifestHash, r.InstallID, r.StartedAt)
	if err != nil {
		return fmt.Errorf("store: start client run: %w", err)
	}
	_ = s.MarkDirty(ctx, r.GameID, r.ServerID, r.StartedAt)
	return nil
}

// ClientErrorInput describes one deduplicated client error occurrence.
type ClientErrorInput struct {
	RecordID    string
	GameID      string
	ServerID    string
	Scope       string
	Fingerprint string
	Title       string
	FirstSeen   int64
	LastSeen    int64
	Count       int64
	Sample      string
	RunID       string
	At          int64
	ReceivedAt  int64
	Release     string
	Platform    string
	InstallID   string
	Detail      string
}

// InsertClientError stores an error occurrence and updates its group in one
// transaction, deduplicating on (game_id, record_id) when RecordID is set. It
// returns inserted=false for a duplicate record_id.
func (s *Store) InsertClientError(ctx context.Context, in ClientErrorInput) (bool, error) {
	if err := requireServer(in.GameID, in.ServerID); err != nil {
		return false, err
	}
	if in.Scope == "" {
		in.Scope = "client"
	}
	if in.Scope != "server" && in.Scope != "client" {
		return false, fmt.Errorf("store: error scope %q invalid", in.Scope)
	}
	if strings.TrimSpace(in.Fingerprint) == "" {
		return false, errors.New("store: error fingerprint is required")
	}
	if strings.TrimSpace(in.Title) == "" {
		in.Title = "error"
	}
	if in.Sample == "" {
		in.Sample = "{}"
	}
	if in.Detail == "" {
		in.Detail = "{}"
	}
	if in.FirstSeen == 0 {
		in.FirstSeen = in.At
	}
	if in.LastSeen == 0 {
		in.LastSeen = in.At
	}
	add := in.Count
	if add <= 0 {
		add = 1
	}
	groupID := "eg_" + hashHex(in.GameID + "\x00" + in.ServerID + "\x00" + in.Scope + "\x00" + in.Fingerprint)[:16]

	inserted := false
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if in.RecordID != "" {
			var one int
			err := tx.QueryRowContext(ctx, `
				SELECT 1 FROM error_events WHERE game_id = ? AND record_id = ? LIMIT 1`,
				in.GameID, in.RecordID).Scan(&one)
			if err == nil {
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("store: check error record: %w", err)
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO error_groups (group_id, game_id, server_id, scope, fingerprint,
				title, status, first_seen, last_seen, count, sample)
			VALUES (?, ?, ?, ?, ?, ?, 'open', ?, ?, ?, ?)
			ON CONFLICT(game_id, server_id, scope, fingerprint) DO UPDATE SET
				title = excluded.title,
				last_seen = MAX(last_seen, excluded.last_seen),
				first_seen = MIN(first_seen, excluded.first_seen),
				count = count + excluded.count,
				sample = excluded.sample`,
			groupID, in.GameID, in.ServerID, in.Scope, in.Fingerprint,
			in.Title, in.FirstSeen, in.LastSeen, add, in.Sample)
		if err != nil {
			return fmt.Errorf("store: upsert client error group: %w", err)
		}
		if err := tx.QueryRowContext(ctx, `
			SELECT group_id FROM error_groups
			WHERE game_id = ? AND server_id = ? AND scope = ? AND fingerprint = ?`,
			in.GameID, in.ServerID, in.Scope, in.Fingerprint).Scan(&groupID); err != nil {
			return fmt.Errorf("store: select client error group: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO error_events (group_id, game_id, server_id, run_id, at, received_at,
				release, platform, player_ref, install_id, detail, record_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?)`,
			groupID, in.GameID, in.ServerID, in.RunID, in.At, in.ReceivedAt,
			in.Release, in.Platform, in.InstallID, in.Detail, in.RecordID); err != nil {
			return fmt.Errorf("store: insert client error event: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agg_dirty (game_id, server_id, day, marked_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(game_id, server_id, day) DO NOTHING`,
			in.GameID, in.ServerID, DayOf(in.At), in.ReceivedAt); err != nil {
			return fmt.Errorf("store: mark client error dirty: %w", err)
		}
		inserted = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return inserted, nil
}

func hashHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// InsertClientSamples stores client samples deduplicated by
// (game_id, record_id, metric).
func (s *Store) InsertClientSamples(ctx context.Context, gameID, serverID, recordID string, samples []Sample) error {
	if err := requireServer(gameID, serverID); err != nil {
		return err
	}
	if len(samples) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT OR IGNORE INTO samples (game_id, server_id, run_id, metric, ts, value, record_id)
			VALUES (?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("store: prepare client samples: %w", err)
		}
		defer stmt.Close()
		for i, smp := range samples {
			if strings.TrimSpace(smp.Metric) == "" {
				return fmt.Errorf("store: sample %d: metric is required", i)
			}
			if math.IsNaN(smp.Value) || math.IsInf(smp.Value, 0) {
				return fmt.Errorf("store: sample %d: value must be finite", i)
			}
			if _, err := stmt.ExecContext(ctx, gameID, serverID, smp.RunID, smp.Metric, smp.TS, smp.Value, recordID); err != nil {
				return fmt.Errorf("store: insert client sample %d: %w", i, err)
			}
		}
		return nil
	})
}

// HasDeviceInfoEvent reports whether a client.device_info event was already
// stored for an install.
func (s *Store) HasDeviceInfoEvent(ctx context.Context, gameID, installID string) (bool, error) {
	if err := RequireGame(gameID); err != nil {
		return false, err
	}
	var n int
	err := s.reader.QueryRowContext(ctx, `
		SELECT count(*) FROM events
		WHERE game_id = ? AND name = 'client.device_info'
		  AND json_valid(payload)
		  AND json_extract(payload, '$.install_id') = ?`, gameID, installID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("store: has device info: %w", err)
	}
	return n > 0, nil
}

// DeleteInstall removes client telemetry for one install and, when the game
// uses persistent identity, server rows whose player_ref is the install_id.
// It is idempotent.
func (s *Store) DeleteInstall(ctx context.Context, gameID, installID string, persistent bool) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	if strings.TrimSpace(installID) == "" {
		return errors.New("store: install_id is required")
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		// Collect every (server, time) the deletion touches BEFORE deleting,
		// so the affected aggregate days are recomputed from the remaining
		// raw rows. Without this, aggregates (which outlive raw data) would
		// keep the deleted install's contributions forever.
		type stamp struct {
			serverID string
			at       int64
		}
		var stamps []stamp
		collect := func(query string, args ...any) error {
			rows, err := tx.QueryContext(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var st stamp
				if err := rows.Scan(&st.serverID, &st.at); err != nil {
					return err
				}
				stamps = append(stamps, st)
			}
			return rows.Err()
		}
		queries := []struct {
			q    string
			args []any
		}{
			{`SELECT server_id, occurred_at FROM events WHERE game_id = ? AND (
				run_id IN (SELECT run_id FROM runs WHERE game_id = ? AND install_id = ?)
				OR (json_valid(payload) AND json_extract(payload, '$.install_id') = ?))`,
				[]any{gameID, gameID, installID, installID}},
			{`SELECT server_id, started_at FROM runs WHERE game_id = ? AND install_id = ?`,
				[]any{gameID, installID}},
			{`SELECT server_id, at FROM error_events WHERE game_id = ? AND install_id = ?`,
				[]any{gameID, installID}},
			{`SELECT server_id, ts FROM samples WHERE game_id = ? AND
				run_id IN (SELECT run_id FROM runs WHERE game_id = ? AND install_id = ?)`,
				[]any{gameID, gameID, installID}},
		}
		if persistent {
			queries = append(queries,
				struct {
					q    string
					args []any
				}{`SELECT server_id, occurred_at FROM events WHERE game_id = ? AND (
					player_ref = ? OR (json_valid(payload) AND json_extract(payload, '$.player_ref') = ?))`,
					[]any{gameID, installID, installID}},
				struct {
					q    string
					args []any
				}{`SELECT rp.server_id, rp.recorded_at FROM round_players rp
					WHERE rp.game_id = ? AND rp.player_ref = ?`,
					[]any{gameID, installID}},
				struct {
					q    string
					args []any
				}{`SELECT server_id, at FROM departures WHERE game_id = ? AND player_ref = ?`,
					[]any{gameID, installID}},
			)
		}
		for _, q := range queries {
			if err := collect(q.q, q.args...); err != nil {
				return fmt.Errorf("store: delete install (collect days): %w", err)
			}
		}
		stmts := []struct {
			q    string
			args []any
		}{
			{`DELETE FROM events WHERE game_id = ? AND (
				run_id IN (SELECT run_id FROM runs WHERE game_id = ? AND install_id = ?)
				OR (json_valid(payload) AND json_extract(payload, '$.install_id') = ?))`,
				[]any{gameID, gameID, installID, installID}},
			{`DELETE FROM samples WHERE game_id = ? AND
				run_id IN (SELECT run_id FROM runs WHERE game_id = ? AND install_id = ?)`,
				[]any{gameID, gameID, installID}},
			{`DELETE FROM error_events WHERE game_id = ? AND install_id = ?`,
				[]any{gameID, installID}},
			{`UPDATE error_groups SET count = (
				SELECT count(*) FROM error_events e WHERE e.group_id = error_groups.group_id)
				WHERE game_id = ? AND scope = 'client'`,
				[]any{gameID}},
			{`DELETE FROM runs WHERE game_id = ? AND install_id = ?`,
				[]any{gameID, installID}},
			{`DELETE FROM feedback_responses WHERE game_id = ? AND install_id = ?`,
				[]any{gameID, installID}},
			{`DELETE FROM feedback_prompts WHERE game_id = ? AND install_id = ?`,
				[]any{gameID, installID}},
			{`DELETE FROM install_days WHERE game_id = ? AND install_id = ?`,
				[]any{gameID, installID}},
			{`DELETE FROM installs WHERE game_id = ? AND install_id = ?`,
				[]any{gameID, installID}},
			{`DELETE FROM client_devices WHERE game_id = ? AND install_id = ?`,
				[]any{gameID, installID}},
		}
		if persistent {
			stmts = append(stmts,
				struct {
					q    string
					args []any
				}{`DELETE FROM events WHERE game_id = ? AND (
					player_ref = ?
					OR (json_valid(payload) AND json_extract(payload, '$.player_ref') = ?))`,
					[]any{gameID, installID, installID}},
				struct {
					q    string
					args []any
				}{`DELETE FROM round_players WHERE game_id = ? AND player_ref = ?`,
					[]any{gameID, installID}},
				struct {
					q    string
					args []any
				}{`DELETE FROM departures WHERE game_id = ? AND player_ref = ?`,
					[]any{gameID, installID}},
				struct {
					q    string
					args []any
				}{`DELETE FROM players WHERE game_id = ? AND player_ref = ?`,
					[]any{gameID, installID}},
				struct {
					q    string
					args []any
				}{`DELETE FROM feedback_responses WHERE game_id = ? AND player_ref = ?`,
					[]any{gameID, installID}},
				struct {
					q    string
					args []any
				}{`DELETE FROM feedback_prompts WHERE game_id = ? AND player_ref = ?`,
					[]any{gameID, installID}},
			)
		}
		// Leave deletion tombstones for feedback responses and prompts so a
		// queued retry cannot bring deleted text back.
		nowMS := time.Now().UnixMilli()
		tombstones := []struct {
			q    string
			args []any
		}{
			{`INSERT INTO feedback_deleted (game_id, record_id, deleted_at)
				SELECT game_id, record_id, ? FROM feedback_responses
				WHERE game_id = ? AND install_id = ?
				ON CONFLICT (game_id, record_id) DO NOTHING`,
				[]any{nowMS, gameID, installID}},
			{`INSERT INTO feedback_deleted (game_id, record_id, deleted_at)
				SELECT game_id, record_id, ? FROM feedback_prompts
				WHERE game_id = ? AND install_id = ?
				ON CONFLICT (game_id, record_id) DO NOTHING`,
				[]any{nowMS, gameID, installID}},
		}
		if persistent {
			tombstones = append(tombstones,
				struct {
					q    string
					args []any
				}{`INSERT INTO feedback_deleted (game_id, record_id, deleted_at)
					SELECT game_id, record_id, ? FROM feedback_responses
					WHERE game_id = ? AND player_ref = ?
					ON CONFLICT (game_id, record_id) DO NOTHING`,
					[]any{nowMS, gameID, installID}},
				struct {
					q    string
					args []any
				}{`INSERT INTO feedback_deleted (game_id, record_id, deleted_at)
					SELECT game_id, record_id, ? FROM feedback_prompts
					WHERE game_id = ? AND player_ref = ?
					ON CONFLICT (game_id, record_id) DO NOTHING`,
					[]any{nowMS, gameID, installID}},
			)
		}
		for _, st := range tombstones {
			if _, err := tx.ExecContext(ctx, st.q, st.args...); err != nil {
				return fmt.Errorf("store: delete install feedback tombstones: %w", err)
			}
		}
		for _, st := range stmts {
			if _, err := tx.ExecContext(ctx, st.q, st.args...); err != nil {
				return fmt.Errorf("store: delete install: %w", err)
			}
		}
		if persistent {
			// Per-player aggregate rows keyed to the deleted identity go now;
			// the day rebuild below handles the shared rows.
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM agg_hist WHERE game_id = ? AND player_ref = ?`, gameID, installID); err != nil {
				return fmt.Errorf("store: delete install aggregates: %w", err)
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM agg_count WHERE game_id = ? AND player_ref = ?`, gameID, installID); err != nil {
				return fmt.Errorf("store: delete install aggregates: %w", err)
			}
		}
		seen := map[string]bool{}
		for _, st := range stamps {
			day := DayOf(st.at)
			key := st.serverID + "\x00" + day
			if seen[key] {
				continue
			}
			seen[key] = true
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO agg_dirty (game_id, server_id, day, marked_at) VALUES (?, ?, ?, ?)
				 ON CONFLICT(game_id, server_id, day) DO UPDATE SET marked_at = excluded.marked_at`,
				gameID, st.serverID, day, time.Now().UnixMilli()); err != nil {
				return fmt.Errorf("store: delete install dirty: %w", err)
			}
		}
		return nil
	})
}
