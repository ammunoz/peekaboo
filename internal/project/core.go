package project

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/ammunoz/peekaboo/internal/manifest"
)

func init() {
	Register("player.joined", projectPlayerJoined)
	Register("player.departed", projectPlayerDeparted)
	Register("match.started", projectMatchStarted)
	Register("match.ended", projectMatchEnded)
	Register("round.started", projectRoundStarted)
	Register("round.finished", projectRoundFinished)
	Register("scores.recorded", projectScoresRecorded)
	Register("player.round", projectPlayerRound)
}

func projectPlayerJoined(ctx context.Context, tx *sql.Tx, ev *Event) error {
	// players upsert already happens centrally for every event with a player_ref.
	return nil
}

// releaseOfRun returns app_version + "+" + build_id for a run, falling back to
// the event's release (app version) when the run row is missing.
func releaseOfRun(ctx context.Context, tx *sql.Tx, ev *Event) string {
	fallback := strings.TrimSpace(ev.Store.Release)
	if ev.Store.RunID != "" {
		var app, build string
		err := tx.QueryRowContext(ctx, `
			SELECT app_version, build_id FROM runs
			WHERE game_id = ? AND server_id = ? AND run_id = ?`,
			ev.GameID, ev.ServerID, ev.Store.RunID).Scan(&app, &build)
		if err == nil {
			return formatRelease(app, build, fallback)
		}
	}
	return fallback
}

func formatRelease(app, build, fallback string) string {
	app = strings.TrimSpace(app)
	if app == "" {
		app = fallback
	}
	build = strings.TrimSpace(build)
	if build != "" {
		if app == "" {
			return build
		}
		return app + "+" + build
	}
	return app
}

// manifestForRun loads the manifest hash recorded for the event's run, falling
// back to the game's current manifest. It returns nil when none is available.
func manifestForRun(ctx context.Context, tx *sql.Tx, ev *Event) *manifest.Manifest {
	hash := ""
	if ev.Store.RunID != "" {
		_ = tx.QueryRowContext(ctx, `
			SELECT manifest_hash FROM runs
			WHERE game_id = ? AND server_id = ? AND run_id = ?`,
			ev.GameID, ev.ServerID, ev.Store.RunID).Scan(&hash)
	}
	if strings.TrimSpace(hash) == "" {
		_ = tx.QueryRowContext(ctx, `
			SELECT current_manifest_hash FROM games WHERE game_id = ?`,
			ev.GameID).Scan(&hash)
	}
	if strings.TrimSpace(hash) == "" {
		return nil
	}
	var body string
	if err := tx.QueryRowContext(ctx, `
		SELECT body FROM manifests WHERE game_id = ? AND hash = ?`,
		ev.GameID, hash).Scan(&body); err != nil {
		return nil
	}
	m, err := manifest.Parse([]byte(body))
	if err != nil {
		return nil
	}
	return m
}

func rulesVersionFor(ctx context.Context, tx *sql.Tx, ev *Event, activity string) string {
	m := manifestForRun(ctx, tx, ev)
	if m == nil {
		return ""
	}
	for _, a := range m.Activities {
		if a.ID == activity {
			return a.RulesVersion
		}
	}
	return ""
}

func projectPlayerDeparted(ctx context.Context, tx *sql.Tx, ev *Event) error {
	reason, _ := ev.Props["reason"].(string)
	if reason == "" {
		return nil
	}
	standing := "{}"
	if raw, ok := ev.Props["standing"]; ok && raw != nil {
		if b, err := json.Marshal(raw); err == nil {
			standing = string(b)
		}
	}
	var awayMS any
	if v, ok := floatProp(ev.Props, "away_ms"); ok && v >= 0 {
		awayMS = int64(v)
	}
	var roundVal any
	if ev.Store.Round != nil {
		roundVal = *ev.Store.Round
	}
	release := releaseOfRun(ctx, tx, ev)
	at := ev.At()
	// Idempotent on (game, server, player_ref, at, reason): a retried event
	// does not create a duplicate departure row (departures has no record_id).
	_, err := tx.ExecContext(ctx, `
		INSERT INTO departures (game_id, server_id, player_ref, room_id, match_id, round, at, reason, standing, away_ms, release)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		WHERE NOT EXISTS (
			SELECT 1 FROM departures
			WHERE game_id = ? AND server_id = ? AND player_ref = ? AND at = ? AND reason = ?
		)`,
		ev.GameID, ev.ServerID, ev.Store.PlayerRef, ev.Store.RoomID, ev.Store.MatchID, roundVal,
		at, reason, standing, awayMS, release,
		ev.GameID, ev.ServerID, ev.Store.PlayerRef, at, reason)
	if err != nil {
		return err
	}
	return nil
}

func projectMatchStarted(ctx context.Context, tx *sql.Tx, ev *Event) error {
	if ev.Store.MatchID == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO matches (game_id, server_id, match_id, room_id, started_at, ended_at, reason)
		VALUES (?, ?, ?, ?, ?, NULL, '')
		ON CONFLICT(game_id, server_id, match_id) DO UPDATE SET
			room_id = CASE WHEN excluded.room_id != '' THEN excluded.room_id ELSE matches.room_id END,
			started_at = MIN(matches.started_at, excluded.started_at)`,
		ev.GameID, ev.ServerID, ev.Store.MatchID, ev.Store.RoomID, ev.At())
	if err != nil {
		return err
	}
	return nil
}

func projectMatchEnded(ctx context.Context, tx *sql.Tx, ev *Event) error {
	if ev.Store.MatchID == "" {
		return nil
	}
	reason, _ := ev.Props["reason"].(string)
	at := ev.At()
	_, err := tx.ExecContext(ctx, `
		INSERT INTO matches (game_id, server_id, match_id, room_id, started_at, ended_at, reason)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(game_id, server_id, match_id) DO UPDATE SET
			room_id = CASE WHEN excluded.room_id != '' THEN excluded.room_id ELSE matches.room_id END,
			ended_at = CASE
				WHEN matches.ended_at IS NULL OR excluded.ended_at > matches.ended_at THEN excluded.ended_at
				ELSE matches.ended_at END,
			reason = excluded.reason`,
		ev.GameID, ev.ServerID, ev.Store.MatchID, ev.Store.RoomID, at, at, reason)
	if err != nil {
		return err
	}
	return nil
}

func projectRoundStarted(ctx context.Context, tx *sql.Tx, ev *Event) error {
	if ev.Store.MatchID == "" || ev.Store.Round == nil {
		return nil
	}
	activity, _ := ev.Props["activity"].(string)
	rv := rulesVersionFor(ctx, tx, ev, activity)
	release := releaseOfRun(ctx, tx, ev)
	_, err := tx.ExecContext(ctx, `
		INSERT INTO rounds (game_id, server_id, match_id, round, room_id, activity, rules_version,
			release, started_at, ended_at, duration_ms, end_reason, flags)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, '', '[]')
		ON CONFLICT(game_id, server_id, match_id, round) DO UPDATE SET
			room_id = CASE WHEN excluded.room_id != '' THEN excluded.room_id ELSE rounds.room_id END,
			activity = CASE WHEN excluded.activity != '' THEN excluded.activity ELSE rounds.activity END,
			rules_version = CASE WHEN excluded.rules_version != '' THEN excluded.rules_version ELSE rounds.rules_version END,
			release = CASE WHEN excluded.release != '' THEN excluded.release ELSE rounds.release END,
			started_at = MIN(rounds.started_at, excluded.started_at)`,
		ev.GameID, ev.ServerID, ev.Store.MatchID, *ev.Store.Round, ev.Store.RoomID,
		activity, rv, release, ev.At())
	if err != nil {
		return err
	}
	return nil
}

func projectRoundFinished(ctx context.Context, tx *sql.Tx, ev *Event) error {
	if ev.Store.MatchID == "" || ev.Store.Round == nil {
		return nil
	}
	activity, _ := ev.Props["activity"].(string)
	endReason, _ := ev.Props["end_reason"].(string)
	duration := int64(0)
	if v, ok := floatProp(ev.Props, "duration_ms"); ok && v >= 0 {
		duration = int64(v)
	}
	flagsJSON := "[]"
	if raw, ok := ev.Props["flags"]; ok && raw != nil {
		if arr, ok := raw.([]any); ok {
			flags := make([]string, 0, len(arr))
			for _, f := range arr {
				if s, ok := f.(string); ok {
					flags = append(flags, s)
				}
			}
			if b, err := json.Marshal(flags); err == nil {
				flagsJSON = string(b)
			}
		}
	}
	rv := rulesVersionFor(ctx, tx, ev, activity)
	release := releaseOfRun(ctx, tx, ev)
	at := ev.At()
	started := at - duration
	if started < 0 {
		started = 0
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO rounds (game_id, server_id, match_id, round, room_id, activity, rules_version,
			release, started_at, ended_at, duration_ms, end_reason, flags)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(game_id, server_id, match_id, round) DO UPDATE SET
			room_id = CASE WHEN excluded.room_id != '' THEN excluded.room_id ELSE rounds.room_id END,
			activity = CASE WHEN excluded.activity != '' THEN excluded.activity ELSE rounds.activity END,
			rules_version = CASE WHEN excluded.rules_version != '' THEN excluded.rules_version ELSE rounds.rules_version END,
			release = CASE WHEN excluded.release != '' THEN excluded.release ELSE rounds.release END,
			ended_at = excluded.ended_at,
			duration_ms = excluded.duration_ms,
			end_reason = excluded.end_reason,
			flags = excluded.flags`,
		ev.GameID, ev.ServerID, ev.Store.MatchID, *ev.Store.Round, ev.Store.RoomID,
		activity, rv, release, started, at, duration, endReason, flagsJSON)
	if err != nil {
		return err
	}
	return nil
}

func projectScoresRecorded(ctx context.Context, tx *sql.Tx, ev *Event) error {
	activity, _ := stringProp(ev.Props, "activity")
	rulesVersion, _ := stringProp(ev.Props, "rules_version")
	if activity == "" || rulesVersion == "" {
		return nil
	}
	resultsRaw, ok := ev.Props["results"].([]any)
	if !ok {
		return nil
	}
	// Rounds are optional. When scores.recorded carries no match context
	// (persistent-world style games), each event gets a deterministic synthetic
	// match_id derived from its record_id and round=0, with no rounds row. The
	// schema has no foreign key from round_players to rounds. Deriving the key
	// from record_id keeps projection idempotent on retries while still storing
	// every distinct score event (a single shared '' match_id would collapse a
	// player's whole score history into one row).
	roundNum := 0
	if ev.Store.Round != nil {
		roundNum = *ev.Store.Round
	}
	matchID := ev.Store.MatchID
	if matchID == "" {
		roundNum = 0
		seed := ev.Store.RecordID
		if seed == "" {
			seed = fmt.Sprintf("%d\x00%s", ev.At(), ev.Store.RunID)
		}
		sum := sha256.Sum256([]byte("score\x00" + ev.GameID + "\x00" + ev.ServerID + "\x00" + seed))
		matchID = "s_" + hex.EncodeToString(sum[:8])
	}
	for _, item := range resultsRaw {
		rm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ref, _ := stringProp(rm, "player_ref")
		if ref == "" {
			continue
		}
		var score any
		if v, ok := floatProp(rm, "score"); ok && !math.IsNaN(v) && !math.IsInf(v, 0) {
			score = v
		}
		var placement any
		if v, ok := floatProp(rm, "placement"); ok && v >= 0 && v == math.Trunc(v) {
			placement = int64(v)
		}
		statsJSON := "{}"
		if raw, ok := rm["stats"]; ok && raw != nil {
			if b, err := json.Marshal(raw); err == nil {
				statsJSON = string(b)
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO round_players (game_id, server_id, match_id, round, player_ref, activity,
				rules_version, score, placement, status, possible_ms, active_ms, actions, stats, recorded_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', NULL, NULL, NULL, ?, ?)
			ON CONFLICT(game_id, server_id, match_id, round, player_ref) DO UPDATE SET
				activity = excluded.activity,
				rules_version = excluded.rules_version,
				score = excluded.score,
				placement = excluded.placement,
				stats = excluded.stats,
				recorded_at = excluded.recorded_at`,
			ev.GameID, ev.ServerID, matchID, roundNum, ref, activity, rulesVersion,
			score, placement, statsJSON, ev.At())
		if err != nil {
			return err
		}
		if err := touchPlayer(ctx, tx, ev, ref); err != nil {
			return err
		}
	}
	return nil
}

func projectPlayerRound(ctx context.Context, tx *sql.Tx, ev *Event) error {
	if ev.Store.MatchID == "" || ev.Store.Round == nil || ev.Store.PlayerRef == "" {
		return nil
	}
	activity, _ := stringProp(ev.Props, "activity")
	status, _ := stringProp(ev.Props, "status")
	if status == "" {
		return nil
	}
	rulesVersion := ""
	_ = tx.QueryRowContext(ctx, `
		SELECT rules_version FROM rounds
		WHERE game_id = ? AND server_id = ? AND match_id = ? AND round = ?`,
		ev.GameID, ev.ServerID, ev.Store.MatchID, *ev.Store.Round).Scan(&rulesVersion)
	if rulesVersion == "" {
		rulesVersion = rulesVersionFor(ctx, tx, ev, activity)
	}
	var possible, active, actions any
	if v, ok := floatProp(ev.Props, "possible_ms"); ok {
		possible = int64(v)
	}
	if v, ok := floatProp(ev.Props, "active_ms"); ok {
		active = int64(v)
	}
	if v, ok := floatProp(ev.Props, "actions"); ok {
		actions = int64(v)
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO round_players (game_id, server_id, match_id, round, player_ref, activity,
			rules_version, score, placement, status, possible_ms, active_ms, actions, stats, recorded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?, ?, ?, '{}', ?)
		ON CONFLICT(game_id, server_id, match_id, round, player_ref) DO UPDATE SET
			activity = CASE WHEN excluded.activity != '' THEN excluded.activity ELSE round_players.activity END,
			rules_version = CASE WHEN excluded.rules_version != '' THEN excluded.rules_version ELSE round_players.rules_version END,
			status = excluded.status,
			possible_ms = excluded.possible_ms,
			active_ms = excluded.active_ms,
			actions = excluded.actions,
			recorded_at = excluded.recorded_at`,
		ev.GameID, ev.ServerID, ev.Store.MatchID, *ev.Store.Round, ev.Store.PlayerRef,
		activity, rulesVersion, status, possible, active, actions, ev.At())
	if err != nil {
		return err
	}
	return nil
}

func stringProp(props map[string]any, key string) (string, bool) {
	v, ok := props[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func floatProp(props map[string]any, key string) (float64, bool) {
	v, ok := props[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}
