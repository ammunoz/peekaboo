package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// FeedbackFormRow is one registered form definition.
type FeedbackFormRow struct {
	FormID      string
	Version     int
	Hash        string
	Definition  string
	FirstSeenAt int64
}

// FeedbackContext is the stored context shared by feedback responses and prompts.
type FeedbackContext struct {
	GameID      string
	ServerID    string
	RecordID    string
	FormID      string
	FormVersion int
	Source      string
	RunID       string
	InstallID   string
	PlayerRef   string
	RoomID      string
	MatchID     string
	Round       *int
	Activity    string
	Release     string
	Platform    string
	PromptID    string
	OccurredAt  int64
	ReceivedAt  int64
}

// FeedbackAnswer is one stored answer value: numbers and bools in Num, enums
// and strings in Text.
type FeedbackAnswer struct {
	Key  string
	Num  *float64
	Text *string
}

// FeedbackResponse is one stored feedback.submitted record.
type FeedbackResponse struct {
	FeedbackContext
	HasComment bool
	Answers    []FeedbackAnswer
}

// FeedbackPrompt is one stored feedback.shown record.
type FeedbackPrompt struct {
	FeedbackContext
}

// ErrFeedbackFormConflict is returned when a form version is registered with a
// different definition than the one already stored.
var ErrFeedbackFormConflict = errors.New("store: feedback form version already registered with a different definition")

// RegisterFeedbackForms stores new form versions. An existing (game, form,
// version) must have the same definition hash; any conflict rolls back the
// whole batch.
func (s *Store) RegisterFeedbackForms(ctx context.Context, gameID string, forms []FeedbackFormRow) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	if len(forms) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		for _, f := range forms {
			if strings.TrimSpace(f.FormID) == "" {
				return errors.New("store: feedback form id is required")
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO feedback_forms (game_id, form_id, version, definition_hash, definition, first_seen_at)
				VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(game_id, form_id, version) DO NOTHING`,
				gameID, f.FormID, f.Version, f.Hash, f.Definition, f.FirstSeenAt); err != nil {
				return fmt.Errorf("store: register feedback form %q version %d: %w", f.FormID, f.Version, err)
			}
			var hash string
			if err := tx.QueryRowContext(ctx, `
				SELECT definition_hash FROM feedback_forms
				WHERE game_id = ? AND form_id = ? AND version = ?`,
				gameID, f.FormID, f.Version).Scan(&hash); err != nil {
				return fmt.Errorf("store: read feedback form %q version %d: %w", f.FormID, f.Version, err)
			}
			if hash != f.Hash {
				return fmt.Errorf("%w: form %q version %d", ErrFeedbackFormConflict, f.FormID, f.Version)
			}
		}
		return nil
	})
}

// GetFeedbackForm returns one registered form version.
func (s *Store) GetFeedbackForm(ctx context.Context, gameID, formID string, version int) (*FeedbackFormRow, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	var f FeedbackFormRow
	err := s.reader.QueryRowContext(ctx, `
		SELECT form_id, version, definition_hash, definition, first_seen_at
		FROM feedback_forms
		WHERE game_id = ? AND form_id = ? AND version = ?`,
		gameID, formID, version).
		Scan(&f.FormID, &f.Version, &f.Hash, &f.Definition, &f.FirstSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get feedback form: %w", err)
	}
	return &f, nil
}

// ListFeedbackForms returns every registered form version for a game.
func (s *Store) ListFeedbackForms(ctx context.Context, gameID string) ([]FeedbackFormRow, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT form_id, version, definition_hash, definition, first_seen_at
		FROM feedback_forms
		WHERE game_id = ?
		ORDER BY form_id, version`, gameID)
	if err != nil {
		return nil, fmt.Errorf("store: list feedback forms: %w", err)
	}
	defer rows.Close()
	var out []FeedbackFormRow
	for rows.Next() {
		var f FeedbackFormRow
		if err := rows.Scan(&f.FormID, &f.Version, &f.Hash, &f.Definition, &f.FirstSeenAt); err != nil {
			return nil, fmt.Errorf("store: scan feedback form: %w", err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list feedback forms: %w", err)
	}
	return out, nil
}

// InsertFeedbackResponses stores feedback responses and their answers,
// skipping records with a deletion tombstone. It returns the number of new
// responses inserted.
func (s *Store) InsertFeedbackResponses(ctx context.Context, rs []FeedbackResponse) (int, error) {
	if len(rs) == 0 {
		return 0, nil
	}
	inserted := 0
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		for i, r := range rs {
			if err := requireServer(r.GameID, r.ServerID); err != nil {
				return fmt.Errorf("store: feedback response %d: %w", i, err)
			}
			if strings.TrimSpace(r.RecordID) == "" {
				return fmt.Errorf("store: feedback response %d: record_id is required", i)
			}
			if strings.TrimSpace(r.FormID) == "" {
				return fmt.Errorf("store: feedback response %d: form_id is required", i)
			}
			deleted, err := feedbackTombstoned(ctx, tx, r.GameID, r.RecordID)
			if err != nil {
				return err
			}
			if deleted {
				continue
			}
			var round any
			if r.Round != nil {
				round = *r.Round
			}
			res, err := tx.ExecContext(ctx, `
				INSERT INTO feedback_responses (
					game_id, server_id, record_id, form_id, form_version, source,
					run_id, install_id, player_ref, room_id, match_id, round,
					activity, release, platform, prompt_id, has_comment,
					occurred_at, received_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(game_id, record_id) DO NOTHING`,
				r.GameID, r.ServerID, r.RecordID, r.FormID, r.FormVersion, r.Source,
				r.RunID, r.InstallID, r.PlayerRef, r.RoomID, r.MatchID, round,
				r.Activity, r.Release, r.Platform, r.PromptID, boolInt(r.HasComment),
				r.OccurredAt, r.ReceivedAt)
			if err != nil {
				return fmt.Errorf("store: insert feedback response %d: %w", i, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("store: insert feedback response %d: %w", i, err)
			}
			if n == 0 {
				continue
			}
			responseID, err := res.LastInsertId()
			if err != nil {
				return fmt.Errorf("store: feedback response %d id: %w", i, err)
			}
			for j, a := range r.Answers {
				var num any
				if a.Num != nil {
					num = *a.Num
				}
				var text any
				if a.Text != nil {
					text = *a.Text
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO feedback_answers (response_id, question_key, num, text)
					VALUES (?, ?, ?, ?)`,
					responseID, a.Key, num, text); err != nil {
					return fmt.Errorf("store: insert feedback answer %d.%d: %w", i, j, err)
				}
			}
			inserted++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return inserted, nil
}

// InsertFeedbackPrompts stores feedback prompts, skipping records with a
// deletion tombstone. It returns the number of new prompts inserted.
func (s *Store) InsertFeedbackPrompts(ctx context.Context, ps []FeedbackPrompt) (int, error) {
	if len(ps) == 0 {
		return 0, nil
	}
	inserted := 0
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		for i, p := range ps {
			if err := requireServer(p.GameID, p.ServerID); err != nil {
				return fmt.Errorf("store: feedback prompt %d: %w", i, err)
			}
			if strings.TrimSpace(p.RecordID) == "" {
				return fmt.Errorf("store: feedback prompt %d: record_id is required", i)
			}
			if strings.TrimSpace(p.FormID) == "" {
				return fmt.Errorf("store: feedback prompt %d: form_id is required", i)
			}
			deleted, err := feedbackTombstoned(ctx, tx, p.GameID, p.RecordID)
			if err != nil {
				return err
			}
			if deleted {
				continue
			}
			var round any
			if p.Round != nil {
				round = *p.Round
			}
			res, err := tx.ExecContext(ctx, `
				INSERT INTO feedback_prompts (
					game_id, server_id, record_id, form_id, form_version, source,
					run_id, install_id, player_ref, room_id, match_id, round,
					activity, release, platform, prompt_id, occurred_at, received_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(game_id, record_id) DO NOTHING`,
				p.GameID, p.ServerID, p.RecordID, p.FormID, p.FormVersion, p.Source,
				p.RunID, p.InstallID, p.PlayerRef, p.RoomID, p.MatchID, round,
				p.Activity, p.Release, p.Platform, p.PromptID, p.OccurredAt, p.ReceivedAt)
			if err != nil {
				return fmt.Errorf("store: insert feedback prompt %d: %w", i, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("store: insert feedback prompt %d: %w", i, err)
			}
			inserted += int(n)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return inserted, nil
}

func feedbackTombstoned(ctx context.Context, tx *sql.Tx, gameID, recordID string) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx, `
		SELECT 1 FROM feedback_deleted
		WHERE game_id = ? AND record_id = ? LIMIT 1`,
		gameID, recordID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: check feedback tombstone: %w", err)
	}
	return true, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// FeedbackRoundActivity returns the stored activity for a match round. For the
// synthetic client server it uses the match across servers only when exactly
// one distinct activity matches.
func (s *Store) FeedbackRoundActivity(ctx context.Context, gameID, serverID, matchID string, round int) (string, error) {
	if err := RequireGame(gameID); err != nil {
		return "", err
	}
	if serverID != "client" {
		var activity string
		err := s.reader.QueryRowContext(ctx, `
			SELECT activity FROM rounds
			WHERE game_id = ? AND server_id = ? AND match_id = ? AND round = ?`,
			gameID, serverID, matchID, round).Scan(&activity)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("store: feedback round activity: %w", err)
		}
		return activity, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT DISTINCT activity FROM rounds
		WHERE game_id = ? AND match_id = ? AND round = ?`,
		gameID, matchID, round)
	if err != nil {
		return "", fmt.Errorf("store: feedback round activity: %w", err)
	}
	defer rows.Close()
	var activities []string
	for rows.Next() {
		var activity string
		if err := rows.Scan(&activity); err != nil {
			return "", fmt.Errorf("store: scan feedback round activity: %w", err)
		}
		activities = append(activities, activity)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("store: feedback round activity: %w", err)
	}
	if len(activities) != 1 {
		return "", nil
	}
	return activities[0], nil
}

// FeedbackPlayerKnown reports whether a player_ref exists for the game.
func (s *Store) FeedbackPlayerKnown(ctx context.Context, gameID, playerRef string) (bool, error) {
	if err := RequireGame(gameID); err != nil {
		return false, err
	}
	var one int
	err := s.reader.QueryRowContext(ctx, `
		SELECT 1 FROM players WHERE game_id = ? AND player_ref = ? LIMIT 1`,
		gameID, playerRef).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: check feedback player: %w", err)
	}
	return true, nil
}

// CountFeedbackToReview counts responses with a comment that has not been
// reviewed yet.
func (s *Store) CountFeedbackToReview(ctx context.Context, gameID string) (int64, error) {
	if err := RequireGame(gameID); err != nil {
		return 0, err
	}
	var n int64
	if err := s.reader.QueryRowContext(ctx, `
		SELECT count(*) FROM feedback_responses
		WHERE game_id = ? AND has_comment = 1 AND reviewed_at IS NULL`,
		gameID).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count feedback to review: %w", err)
	}
	return n, nil
}

// SetFeedbackReviewed sets or clears a response's review state and records the
// audit entry in the same transaction.
func (s *Store) SetFeedbackReviewed(ctx context.Context, gameID string, id int64, reviewed bool, by string, at int64, a AuditEntry) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var res sql.Result
		var err error
		if reviewed {
			res, err = tx.ExecContext(ctx, `
				UPDATE feedback_responses SET reviewed_at = ?, reviewed_by = ?
				WHERE game_id = ? AND id = ?`, at, by, gameID, id)
		} else {
			res, err = tx.ExecContext(ctx, `
				UPDATE feedback_responses SET reviewed_at = NULL, reviewed_by = ''
				WHERE game_id = ? AND id = ?`, gameID, id)
		}
		if err != nil {
			return fmt.Errorf("store: set feedback reviewed: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: set feedback reviewed: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		return InsertAuditTx(ctx, tx, a)
	})
}

// DeleteFeedbackResponse deletes one response of the game and its matching
// prompts, leaving tombstones so retries cannot restore them, and records the
// audit entry in the same transaction.
func (s *Store) DeleteFeedbackResponse(ctx context.Context, gameID string, id, at int64, a AuditEntry) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var recordID, promptID string
		err := tx.QueryRowContext(ctx, `
			SELECT record_id, prompt_id FROM feedback_responses
			WHERE game_id = ? AND id = ?`, gameID, id).Scan(&recordID, &promptID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: get feedback response: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO feedback_deleted (game_id, record_id, deleted_at)
			VALUES (?, ?, ?)
			ON CONFLICT(game_id, record_id) DO NOTHING`,
			gameID, recordID, at); err != nil {
			return fmt.Errorf("store: tombstone feedback response: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM feedback_responses WHERE game_id = ? AND id = ?`,
			gameID, id); err != nil {
			return fmt.Errorf("store: delete feedback response: %w", err)
		}
		if promptID != "" {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO feedback_deleted (game_id, record_id, deleted_at)
				SELECT game_id, record_id, ? FROM feedback_prompts
				WHERE game_id = ? AND prompt_id = ?
				ON CONFLICT (game_id, record_id) DO NOTHING`,
				at, gameID, promptID); err != nil {
				return fmt.Errorf("store: tombstone feedback prompts: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM feedback_prompts WHERE game_id = ? AND prompt_id = ?`,
				gameID, promptID); err != nil {
				return fmt.Errorf("store: delete feedback prompts: %w", err)
			}
		}
		return InsertAuditTx(ctx, tx, a)
	})
}

// PurgeFeedback deletes responses and prompts older than beforeMS and
// tombstones older than tombstonesBeforeMS. It returns the number of responses
// and prompts removed.
func (s *Store) PurgeFeedback(ctx context.Context, beforeMS, tombstonesBeforeMS int64) (int64, error) {
	var purged int64
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			DELETE FROM feedback_responses WHERE occurred_at < ?`, beforeMS)
		if err != nil {
			return fmt.Errorf("store: purge feedback responses: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: purge feedback responses: %w", err)
		}
		purged += n
		res, err = tx.ExecContext(ctx, `
			DELETE FROM feedback_prompts WHERE occurred_at < ?`, beforeMS)
		if err != nil {
			return fmt.Errorf("store: purge feedback prompts: %w", err)
		}
		n, err = res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: purge feedback prompts: %w", err)
		}
		purged += n
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM feedback_deleted WHERE deleted_at < ?`, tombstonesBeforeMS); err != nil {
			return fmt.Errorf("store: purge feedback tombstones: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return purged, nil
}
