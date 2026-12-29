package aggregate

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// HistFilter narrows agg_hist queries.
type HistFilter struct {
	GameID       string
	Activity     string
	RulesVersion string
	ServerID     string
	Release      string
	PlayerRef    string
	Metric       string
	FromDay      string // inclusive, YYYY-MM-DD
	ToDay        string // inclusive, YYYY-MM-DD
	// PlayerRows includes player_ref != '' aggregate rows. When PlayerRef is
	// set that specific player's rows are returned regardless of PlayerRows.
	PlayerRows bool
}

// HistRow is one agg_hist row, optionally summed across days/servers.
type HistRow struct {
	Day          string
	Activity     string
	RulesVersion string
	Release      string
	PlayerRef    string
	Metric       string
	Bucket       int64
	N            int64
	Sum          float64
	MinV         float64
	MaxV         float64
}

// LoadHist returns raw agg_hist rows matching the filter. Callers merge
// buckets across days/servers/releases with MergeHist.
func LoadHist(ctx context.Context, db *sql.DB, f HistFilter) ([]HistRow, error) {
	if strings.TrimSpace(f.GameID) == "" {
		return nil, fmt.Errorf("aggregate: game_id is required")
	}
	q := `SELECT day, activity, rules_version, release, player_ref, metric, bucket, n, sum, min_v, max_v
		FROM agg_hist WHERE game_id = ?`
	args := []any{f.GameID}
	add := func(cond string, v any) {
		q += " AND " + cond
		args = append(args, v)
	}
	if f.Activity != "" {
		add("activity = ?", f.Activity)
	}
	if f.RulesVersion != "" {
		add("rules_version = ?", f.RulesVersion)
	}
	if f.ServerID != "" {
		add("server_id = ?", f.ServerID)
	}
	if f.Release != "" {
		add("release = ?", f.Release)
	}
	if f.Metric != "" {
		add("metric = ?", f.Metric)
	}
	if f.PlayerRef != "" {
		add("player_ref = ?", f.PlayerRef)
	} else if !f.PlayerRows {
		q += " AND player_ref = ''"
	}
	if f.FromDay != "" {
		add("day >= ?", f.FromDay)
	}
	if f.ToDay != "" {
		add("day <= ?", f.ToDay)
	}
	q += " ORDER BY day, server_id, release, bucket"
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("aggregate: load hist: %w", err)
	}
	defer rows.Close()
	var out []HistRow
	for rows.Next() {
		var r HistRow
		if err := rows.Scan(&r.Day, &r.Activity, &r.RulesVersion, &r.Release, &r.PlayerRef,
			&r.Metric, &r.Bucket, &r.N, &r.Sum, &r.MinV, &r.MaxV); err != nil {
			return nil, fmt.Errorf("aggregate: scan hist: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aggregate: iterate hist: %w", err)
	}
	return out, nil
}

// CountFilter narrows agg_count queries.
type CountFilter struct {
	GameID       string
	ServerID     string
	Family       string
	K1           string
	K2           string
	Activity     string
	RulesVersion string
	Release      string
	FromDay      string
	ToDay        string
}

// CountRow is one agg_count row.
type CountRow struct {
	Day          string
	ServerID     string
	Family       string
	K1           string
	K2           string
	Activity     string
	RulesVersion string
	Release      string
	N            int64
	Sum          float64
}

// LoadCounts returns agg_count rows matching the filter (player_ref=” rows;
// count families are not per-player).
func LoadCounts(ctx context.Context, db *sql.DB, f CountFilter) ([]CountRow, error) {
	if strings.TrimSpace(f.GameID) == "" {
		return nil, fmt.Errorf("aggregate: game_id is required")
	}
	q := `SELECT day, server_id, family, k1, k2, activity, rules_version, release, n, sum
		FROM agg_count WHERE game_id = ? AND player_ref = ''`
	args := []any{f.GameID}
	add := func(cond string, v any) {
		q += " AND " + cond
		args = append(args, v)
	}
	if f.ServerID != "" {
		add("server_id = ?", f.ServerID)
	}
	if f.Family != "" {
		add("family = ?", f.Family)
	}
	if f.K1 != "" {
		add("k1 = ?", f.K1)
	}
	if f.K2 != "" {
		add("k2 = ?", f.K2)
	}
	if f.Activity != "" {
		add("activity = ?", f.Activity)
	}
	if f.RulesVersion != "" {
		add("rules_version = ?", f.RulesVersion)
	}
	if f.Release != "" {
		add("release = ?", f.Release)
	}
	if f.FromDay != "" {
		add("day >= ?", f.FromDay)
	}
	if f.ToDay != "" {
		add("day <= ?", f.ToDay)
	}
	q += " ORDER BY day, server_id, family, k1, k2"
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("aggregate: load counts: %w", err)
	}
	defer rows.Close()
	var out []CountRow
	for rows.Next() {
		var r CountRow
		if err := rows.Scan(&r.Day, &r.ServerID, &r.Family, &r.K1, &r.K2,
			&r.Activity, &r.RulesVersion, &r.Release, &r.N, &r.Sum); err != nil {
			return nil, fmt.Errorf("aggregate: scan counts: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aggregate: iterate counts: %w", err)
	}
	return out, nil
}
