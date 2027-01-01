package aggregate

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

// DayBounds returns the [since, until) Unix-ms bounds of a UTC day string.
func DayBounds(day string) (int64, int64, error) {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return 0, 0, fmt.Errorf("aggregate: invalid day %q: %w", day, err)
	}
	start := t.UTC()
	end := start.Add(24 * time.Hour)
	return start.UnixMilli(), end.UnixMilli(), nil
}

type histKey struct {
	activity, rulesVersion, release, playerRef, metric string
}

type countKey struct {
	family, k1, k2, activity, rulesVersion, release string
}

// Worker periodically recomputes dirty (game, server, day) tuples and purges
// raw rows older than the retention window after their final rollup.
type Worker struct {
	Store               *store.Store
	Interval            time.Duration
	RawDays             int
	FeedbackDays        int
	InstallInactiveDays int
	Now                 func() time.Time
	// OnError, when set, receives non-fatal tick errors.
	OnError func(error)
}

// Run blocks until ctx is done, ticking immediately and then every Interval
// (default 60s).
func (w *Worker) Run(ctx context.Context) {
	interval := w.Interval
	if interval <= 0 {
		interval = 60 * time.Second
	}
	if w.Now == nil {
		w.Now = time.Now
	}
	w.tickOnce(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.tickOnce(ctx)
		}
	}
}

func (w *Worker) tickOnce(ctx context.Context) {
	if _, _, err := w.Tick(ctx); err != nil && w.OnError != nil {
		w.OnError(err)
	}
}

// Tick runs one recompute pass over dirty tuples and one purge pass. It
// returns the number of tuples recomputed and days purged.
func (w *Worker) Tick(ctx context.Context) (recomputed int, purged int, err error) {
	nowMS := w.Now().UnixMilli()
	recomputed, rerr := RecomputeDirty(ctx, w.Store, nowMS)
	rawDays := w.RawDays
	if rawDays <= 0 {
		rawDays = 90
	}
	purged, perr := Purge(ctx, w.Store, nowMS, rawDays)
	feedbackDays := w.FeedbackDays
	if feedbackDays <= 0 {
		feedbackDays = 365
	}
	day := int64(24 * 60 * 60 * 1000)
	tombstoneDays := feedbackDays
	if tombstoneDays < 8 {
		tombstoneDays = 8
	}
	_, ferr := w.Store.PurgeFeedback(ctx, nowMS-int64(feedbackDays)*day, nowMS-int64(tombstoneDays)*day)
	installRetentionDays := rawDays
	if installRetentionDays < 120 {
		installRetentionDays = 120
	}
	var inactiveBefore int64
	if w.InstallInactiveDays > 0 {
		inactiveBefore = nowMS - int64(w.InstallInactiveDays)*day
	}
	aerr := w.Store.PruneAudience(ctx, store.DayOf(nowMS-int64(installRetentionDays)*day), inactiveBefore)
	if rerr != nil {
		return recomputed, purged, rerr
	}
	if perr != nil {
		return recomputed, purged, perr
	}
	if ferr != nil {
		return recomputed, purged, ferr
	}
	return recomputed, purged, aerr
}

// RecomputeDirty recomputes every dirty (game, server, day) tuple, each in its
// own transaction, and clears the dirty marker.
func RecomputeDirty(ctx context.Context, st *store.Store, nowMS int64) (int, error) {
	rows, err := st.ReadDB().QueryContext(ctx, `
		SELECT game_id, server_id, day FROM agg_dirty
		ORDER BY day, game_id, server_id`)
	if err != nil {
		return 0, fmt.Errorf("aggregate: list dirty: %w", err)
	}
	type tuple struct{ game, server, day string }
	var tuples []tuple
	for rows.Next() {
		var t tuple
		if err := rows.Scan(&t.game, &t.server, &t.day); err != nil {
			rows.Close()
			return 0, fmt.Errorf("aggregate: scan dirty: %w", err)
		}
		tuples = append(tuples, t)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("aggregate: iterate dirty: %w", err)
	}
	rows.Close()
	done := 0
	var firstErr error
	for _, t := range tuples {
		if err := ctx.Err(); err != nil {
			return done, err
		}
		if err := RecomputeTuple(ctx, st, t.game, t.server, t.day, nowMS); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		done++
	}
	return done, firstErr
}

func isPersistentIdentity(ctx context.Context, tx *sql.Tx, gameID string) bool {
	var hash string
	if err := tx.QueryRowContext(ctx, `SELECT current_manifest_hash FROM games WHERE game_id = ?`, gameID).Scan(&hash); err != nil || hash == "" {
		return false
	}
	var body string
	if err := tx.QueryRowContext(ctx, `SELECT body FROM manifests WHERE game_id = ? AND hash = ?`, gameID, hash).Scan(&body); err != nil {
		return false
	}
	m, err := manifest.Parse([]byte(body))
	if err != nil {
		return false
	}
	return m.PlayerIdentity == "persistent"
}

// RecomputeTuple deletes and rebuilds agg_hist/agg_count for one
// (game, server, UTC day) in a single transaction, then marks the rollup.
func RecomputeTuple(ctx context.Context, st *store.Store, gameID, serverID, day string, nowMS int64) error {
	since, until, err := DayBounds(day)
	if err != nil {
		return err
	}
	return st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM agg_hist WHERE day = ? AND game_id = ? AND server_id = ?`,
			day, gameID, serverID); err != nil {
			return fmt.Errorf("aggregate: clear hist: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM agg_count WHERE day = ? AND game_id = ? AND server_id = ?`,
			day, gameID, serverID); err != nil {
			return fmt.Errorf("aggregate: clear count: %w", err)
		}

		persistent := isPersistentIdentity(ctx, tx, gameID)
		hist := map[histKey]map[int64]*Bucket{}
		counts := map[countKey]int64{}
		sums := map[countKey]float64{}
		addHist := func(key histKey, v float64) {
			h, ok := hist[key]
			if !ok {
				h = map[int64]*Bucket{}
				hist[key] = h
			}
			AddToHist(h, v)
		}
		addCount := func(key countKey, n int64, sum float64) {
			counts[key] += n
			sums[key] += sum
		}

		// round_players: score, stats, participation and active time.
		rpRows, err := tx.QueryContext(ctx, `
			SELECT rp.activity, rp.rules_version, rp.score, rp.status, rp.active_ms, rp.stats, rp.player_ref,
				COALESCE(r.release, COALESCE((
					SELECT e.release FROM events e
					WHERE e.game_id = rp.game_id AND e.server_id = rp.server_id
					  AND e.name = 'scores.recorded' AND e.occurred_at = rp.recorded_at
					  AND e.activity = rp.activity
					LIMIT 1), '')) AS release
			FROM round_players rp
			LEFT JOIN rounds r ON r.game_id = rp.game_id AND r.server_id = rp.server_id
				AND r.match_id = rp.match_id AND r.round = rp.round
			WHERE rp.game_id = ? AND rp.server_id = ? AND rp.recorded_at >= ? AND rp.recorded_at < ?`,
			gameID, serverID, since, until)
		if err != nil {
			return fmt.Errorf("aggregate: query round_players: %w", err)
		}
		type rpRow struct {
			activity, rules, status, stats, playerRef, release string
			score                                              sql.NullFloat64
			active                                             sql.NullInt64
		}
		var rps []rpRow
		for rpRows.Next() {
			var r rpRow
			if err := rpRows.Scan(&r.activity, &r.rules, &r.score, &r.status, &r.active,
				&r.stats, &r.playerRef, &r.release); err != nil {
				rpRows.Close()
				return fmt.Errorf("aggregate: scan round_players: %w", err)
			}
			rps = append(rps, r)
		}
		if err := rpRows.Err(); err != nil {
			rpRows.Close()
			return fmt.Errorf("aggregate: iterate round_players: %w", err)
		}
		rpRows.Close()

		for _, r := range rps {
			if r.score.Valid {
				addHist(histKey{r.activity, r.rules, r.release, "", "score"}, r.score.Float64)
				if persistent && r.playerRef != "" {
					addHist(histKey{r.activity, r.rules, r.release, r.playerRef, "score"}, r.score.Float64)
				}
			}
			mergeStats := func(stats string, withPlayer bool) {
				var m map[string]any
				if strings.TrimSpace(stats) == "" || json.Unmarshal([]byte(stats), &m) != nil {
					return
				}
				for k, v := range m {
					var val float64
					switch x := v.(type) {
					case bool:
						if x {
							val = 1
						} else {
							val = 0
						}
					case float64:
						val = x
					case int:
						val = float64(x)
					default:
						continue
					}
					metric := "stat:" + k
					addHist(histKey{r.activity, r.rules, r.release, "", metric}, val)
					if withPlayer && r.playerRef != "" {
						addHist(histKey{r.activity, r.rules, r.release, r.playerRef, metric}, val)
					}
				}
			}
			mergeStats(r.stats, persistent)
			if r.status != "" {
				addCount(countKey{"participation", r.status, "", r.activity, r.rules, r.release}, 1, 0)
			}
			if r.active.Valid {
				addCount(countKey{"active", "", "", r.activity, r.rules, r.release}, 1, float64(r.active.Int64))
			}
		}

		// rounds + round flags.
		rRows, err := tx.QueryContext(ctx, `
			SELECT activity, rules_version, release, end_reason, COALESCE(duration_ms, 0), flags
			FROM rounds WHERE game_id = ? AND server_id = ? AND started_at >= ? AND started_at < ?`,
			gameID, serverID, since, until)
		if err != nil {
			return fmt.Errorf("aggregate: query rounds: %w", err)
		}
		type roundRow struct {
			activity, rules, release, endReason, flags string
			duration                                   int64
		}
		var rounds []roundRow
		for rRows.Next() {
			var r roundRow
			if err := rRows.Scan(&r.activity, &r.rules, &r.release, &r.endReason, &r.duration, &r.flags); err != nil {
				rRows.Close()
				return fmt.Errorf("aggregate: scan rounds: %w", err)
			}
			rounds = append(rounds, r)
		}
		if err := rRows.Err(); err != nil {
			rRows.Close()
			return fmt.Errorf("aggregate: iterate rounds: %w", err)
		}
		rRows.Close()
		for _, r := range rounds {
			addCount(countKey{"rounds", r.endReason, "", r.activity, r.rules, r.release}, 1, float64(r.duration))
			var flags []string
			if json.Unmarshal([]byte(r.flags), &flags) == nil {
				for _, f := range flags {
					addCount(countKey{"round_flag", f, "", r.activity, r.rules, r.release}, 1, 0)
				}
			}
		}

		// departures.
		dRows, err := tx.QueryContext(ctx, `
			SELECT reason, standing, release FROM departures
			WHERE game_id = ? AND server_id = ? AND at >= ? AND at < ?`,
			gameID, serverID, since, until)
		if err != nil {
			return fmt.Errorf("aggregate: query departures: %w", err)
		}
		type depRow struct{ reason, standing, release string }
		var deps []depRow
		for dRows.Next() {
			var r depRow
			if err := dRows.Scan(&r.reason, &r.standing, &r.release); err != nil {
				dRows.Close()
				return fmt.Errorf("aggregate: scan departures: %w", err)
			}
			deps = append(deps, r)
		}
		if err := dRows.Err(); err != nil {
			dRows.Close()
			return fmt.Errorf("aggregate: iterate departures: %w", err)
		}
		dRows.Close()
		for _, r := range deps {
			addCount(countKey{"departure", r.reason, StandingBand(r.standing), "", "", r.release}, 1, 0)
		}

		// runs clean/unclean.
		runRows, err := tx.QueryContext(ctx, `
			SELECT clean FROM runs
			WHERE game_id = ? AND server_id = ? AND started_at >= ? AND started_at < ?`,
			gameID, serverID, since, until)
		if err != nil {
			return fmt.Errorf("aggregate: query runs: %w", err)
		}
		for runRows.Next() {
			var clean int
			if err := runRows.Scan(&clean); err != nil {
				runRows.Close()
				return fmt.Errorf("aggregate: scan runs: %w", err)
			}
			k1 := "unclean"
			if clean != 0 {
				k1 = "clean"
			}
			addCount(countKey{"runs", k1, "", "", "", ""}, 1, 0)
		}
		if err := runRows.Err(); err != nil {
			runRows.Close()
			return fmt.Errorf("aggregate: iterate runs: %w", err)
		}
		runRows.Close()

		// errors by group.
		eRows, err := tx.QueryContext(ctx, `
			SELECT group_id, count(*) FROM error_events
			WHERE game_id = ? AND server_id = ? AND at >= ? AND at < ?
			GROUP BY group_id`, gameID, serverID, since, until)
		if err != nil {
			return fmt.Errorf("aggregate: query error_events: %w", err)
		}
		for eRows.Next() {
			var gid string
			var n int64
			if err := eRows.Scan(&gid, &n); err != nil {
				eRows.Close()
				return fmt.Errorf("aggregate: scan error_events: %w", err)
			}
			addCount(countKey{"errors", gid, "", "", "", ""}, n, 0)
		}
		if err := eRows.Err(); err != nil {
			eRows.Close()
			return fmt.Errorf("aggregate: iterate error_events: %w", err)
		}
		eRows.Close()

		// Bulk insert aggregated histograms.
		hStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO agg_hist (day, game_id, server_id, activity, rules_version, release,
				player_ref, metric, bucket, n, sum, min_v, max_v)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("aggregate: prepare hist insert: %w", err)
		}
		for k, buckets := range hist {
			for _, b := range buckets {
				if _, err := hStmt.ExecContext(ctx, day, gameID, serverID, k.activity,
					k.rulesVersion, k.release, k.playerRef, k.metric, b.Bucket, b.N, b.Sum, b.MinV, b.MaxV); err != nil {
					hStmt.Close()
					return fmt.Errorf("aggregate: insert hist: %w", err)
				}
			}
		}
		hStmt.Close()

		cStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO agg_count (day, game_id, server_id, family, k1, k2, activity,
				rules_version, release, player_ref, n, sum)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?)`)
		if err != nil {
			return fmt.Errorf("aggregate: prepare count insert: %w", err)
		}
		for k, n := range counts {
			if _, err := cStmt.ExecContext(ctx, day, gameID, serverID, k.family, k.k1, k.k2,
				k.activity, k.rulesVersion, k.release, n, sums[k]); err != nil {
				cStmt.Close()
				return fmt.Errorf("aggregate: insert count: %w", err)
			}
		}
		cStmt.Close()

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO agg_rollup (game_id, server_id, day, rolled_up_at, raw_finalized_at)
			VALUES (?, ?, ?, ?, NULL)
			ON CONFLICT(game_id, server_id, day) DO UPDATE SET rolled_up_at = excluded.rolled_up_at`,
			gameID, serverID, day, nowMS); err != nil {
			return fmt.Errorf("aggregate: mark rollup: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM agg_dirty WHERE game_id = ? AND server_id = ? AND day = ?`,
			gameID, serverID, day); err != nil {
			return fmt.Errorf("aggregate: clear dirty: %w", err)
		}
		return nil
	})
}

// StandingBand maps a departure standing JSON value to the 1 / 2-3 / 4+ / none
// placement band.
func StandingBand(standing string) string {
	var s struct {
		Placement *int `json:"placement"`
	}
	if strings.TrimSpace(standing) == "" || json.Unmarshal([]byte(standing), &s) != nil || s.Placement == nil {
		return "none"
	}
	switch p := *s.Placement; {
	case p == 1:
		return "1"
	case p >= 2 && p <= 3:
		return "2-3"
	case p >= 4:
		return "4+"
	default:
		return "none"
	}
}

// Purge deletes raw rows for days older than rawDays once their final rollup
// exists (rolled up and not dirty). Aggregates are kept forever.
func Purge(ctx context.Context, st *store.Store, nowMS int64, rawDays int) (int, error) {
	if rawDays <= 0 {
		rawDays = 90
	}
	cutoffDay := store.DayOf(nowMS - int64(rawDays)*86400000)
	rows, err := st.ReadDB().QueryContext(ctx, `
		SELECT r.game_id, r.server_id, r.day FROM agg_rollup r
		WHERE r.day < ? AND r.raw_finalized_at IS NULL
		  AND NOT EXISTS (
			SELECT 1 FROM agg_dirty d
			WHERE d.game_id = r.game_id AND d.server_id = r.server_id AND d.day = r.day
		  )
		ORDER BY r.day, r.game_id, r.server_id`, cutoffDay)
	if err != nil {
		return 0, fmt.Errorf("aggregate: list purge candidates: %w", err)
	}
	type tuple struct{ game, server, day string }
	var tuples []tuple
	for rows.Next() {
		var t tuple
		if err := rows.Scan(&t.game, &t.server, &t.day); err != nil {
			rows.Close()
			return 0, fmt.Errorf("aggregate: scan purge candidate: %w", err)
		}
		tuples = append(tuples, t)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("aggregate: iterate purge candidates: %w", err)
	}
	rows.Close()

	purged := 0
	for _, t := range tuples {
		since, until, err := DayBounds(t.day)
		if err != nil {
			continue
		}
		err = st.WithTx(ctx, func(tx *sql.Tx) error {
			stmts := []struct {
				q    string
				args []any
			}{
				{`DELETE FROM events WHERE game_id = ? AND server_id = ? AND occurred_at >= ? AND occurred_at < ?`, []any{t.game, t.server, since, until}},
				{`DELETE FROM samples WHERE game_id = ? AND server_id = ? AND ts >= ? AND ts < ?`, []any{t.game, t.server, since, until}},
				{`DELETE FROM batches WHERE game_id = ? AND server_id = ? AND received_at >= ? AND received_at < ?`, []any{t.game, t.server, since, until}},
				{`DELETE FROM matches WHERE game_id = ? AND server_id = ? AND started_at >= ? AND started_at < ?`, []any{t.game, t.server, since, until}},
				{`DELETE FROM rounds WHERE game_id = ? AND server_id = ? AND started_at >= ? AND started_at < ?`, []any{t.game, t.server, since, until}},
				{`DELETE FROM round_players WHERE game_id = ? AND server_id = ? AND recorded_at >= ? AND recorded_at < ?`, []any{t.game, t.server, since, until}},
				{`DELETE FROM departures WHERE game_id = ? AND server_id = ? AND at >= ? AND at < ?`, []any{t.game, t.server, since, until}},
				{`DELETE FROM error_events WHERE game_id = ? AND server_id = ? AND at >= ? AND at < ?`, []any{t.game, t.server, since, until}},
				{`DELETE FROM runs WHERE game_id = ? AND server_id = ? AND started_at >= ? AND started_at < ?`, []any{t.game, t.server, since, until}},
			}
			for _, s := range stmts {
				if _, err := tx.ExecContext(ctx, s.q, s.args...); err != nil {
					return err
				}
			}
			_, err := tx.ExecContext(ctx, `
				UPDATE agg_rollup SET raw_finalized_at = ?
				WHERE game_id = ? AND server_id = ? AND day = ?`,
				nowMS, t.game, t.server, t.day)
			return err
		})
		if err != nil {
			return purged, fmt.Errorf("aggregate: purge %s/%s/%s: %w", t.game, t.server, t.day, err)
		}
		purged++
	}
	return purged, nil
}
