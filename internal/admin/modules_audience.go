package admin

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/store"
)

const audienceDayMS int64 = 86400000

func audienceDayStart(ms int64) int64 {
	t := time.UnixMilli(ms).UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).UnixMilli()
}

// parseAudienceRange parses one of the fixed audience ranges into a UTC
// calendar-day window: today-(N-1) through today.
func (s *Server) parseAudienceRange(w http.ResponseWriter, r *http.Request, allowed []string, def string) (raw string, days int, start, endExclusive int64, ok bool) {
	raw = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("range")))
	if raw == "" {
		raw = def
	}
	switch raw {
	case "7d":
		days = 7
	case "30d":
		days = 30
	case "90d":
		days = 90
	default:
		writeError(w, http.StatusBadRequest, "invalid_range")
		return "", 0, 0, 0, false
	}
	valid := false
	for _, a := range allowed {
		if a == raw {
			valid = true
			break
		}
	}
	if !valid {
		writeError(w, http.StatusBadRequest, "invalid_range")
		return "", 0, 0, 0, false
	}
	todayStart := audienceDayStart(s.nowMS())
	start = todayStart - int64(days-1)*audienceDayMS
	endExclusive = todayStart + audienceDayMS
	return raw, days, start, endExclusive, true
}

func (s *Server) handleAudienceInstalls(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "audience.installs"); !ok {
		return
	}
	raw, days, start, _, ok := s.parseAudienceRange(w, r, []string{"7d", "30d", "90d"}, "30d")
	if !ok {
		return
	}
	q := r.URL.Query()
	platform := strings.TrimSpace(q.Get("platform"))
	release := strings.TrimSpace(q.Get("release"))
	ctx := r.Context()
	todayStart := audienceDayStart(s.nowMS())
	fromDay := store.DayOf(start)
	todayDay := store.DayOf(todayStart)
	fail := func(what string, err error) {
		s.logger.Error(what, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
	}

	// Latest install totals and earliest first-seen.
	var totalInstalls int64
	var since sql.NullInt64
	tq := `SELECT COUNT(*), MIN(first_seen_at) FROM installs WHERE game_id = ?`
	targs := []any{gameID}
	if platform != "" {
		tq += ` AND platform = ?`
		targs = append(targs, platform)
	}
	if release != "" {
		tq += ` AND release = ?`
		targs = append(targs, release)
	}
	if err := s.st.ReadDB().QueryRowContext(ctx, tq, targs...).Scan(&totalInstalls, &since); err != nil {
		fail("audience installs totals", err)
		return
	}
	var sinceVal any
	if since.Valid {
		sinceVal = since.Int64
	}

	// Active installs in the selected window.
	activeWindow, err := s.audienceActiveInstallFirstSeen(ctx, gameID, fromDay, todayDay, platform, release)
	if err != nil {
		fail("audience installs active", err)
		return
	}
	newWindow := int64(0)
	for _, first := range activeWindow {
		if first >= start {
			newWindow++
		}
	}
	// Active today.
	activeTodayMap, err := s.audienceActiveInstallFirstSeen(ctx, gameID, todayDay, todayDay, platform, release)
	if err != nil {
		fail("audience installs active today", err)
		return
	}
	newToday := int64(0)
	for _, first := range activeTodayMap {
		if first >= todayStart {
			newToday++
		}
	}
	activeToday := int64(len(activeTodayMap))

	// Always-30-day active and returning share.
	thirtyStart := todayStart - 29*audienceDayMS
	active30Map, err := s.audienceActiveInstallFirstSeen(ctx, gameID, store.DayOf(thirtyStart), todayDay, platform, release)
	if err != nil {
		fail("audience installs active 30d", err)
		return
	}
	new30 := int64(0)
	for _, first := range active30Map {
		if first >= thirtyStart {
			new30++
		}
	}
	active30 := int64(len(active30Map))
	returning30 := active30 - new30
	var returning30Pct any
	if active30 > 0 {
		returning30Pct = round2(float64(returning30) * 100 / float64(active30))
	}

	// New installs in the preceding N-day window, or null when history does
	// not reach its start.
	var newPrior any
	priorStart := start - int64(days)*audienceDayMS
	if since.Valid && since.Int64 <= priorStart {
		pq := `SELECT COUNT(*) FROM installs WHERE game_id = ? AND first_seen_at >= ? AND first_seen_at < ?`
		pargs := []any{gameID, priorStart, start}
		if platform != "" {
			pq += ` AND platform = ?`
			pargs = append(pargs, platform)
		}
		if release != "" {
			pq += ` AND release = ?`
			pargs = append(pargs, release)
		}
		var n int64
		if err := s.st.ReadDB().QueryRowContext(ctx, pq, pargs...).Scan(&n); err != nil {
			fail("audience installs new prior", err)
			return
		}
		newPrior = n
	}

	// Daily new/returning series, zero-filled.
	byDay := map[string]map[string]int64{}
	dq := `SELECT d.day, d.install_id, i.first_seen_at
		FROM install_days d
		JOIN installs i ON i.game_id = d.game_id AND i.install_id = d.install_id
		WHERE d.game_id = ? AND d.day >= ? AND d.day <= ?`
	dargs := []any{gameID, fromDay, todayDay}
	if platform != "" {
		dq += ` AND d.platform = ?`
		dargs = append(dargs, platform)
	}
	if release != "" {
		dq += ` AND d.release = ?`
		dargs = append(dargs, release)
	}
	dq += ` GROUP BY d.day, d.install_id, i.first_seen_at`
	drows, err := s.st.ReadDB().QueryContext(ctx, dq, dargs...)
	if err != nil {
		fail("audience installs daily", err)
		return
	}
	for drows.Next() {
		var day, installID string
		var first int64
		if err := drows.Scan(&day, &installID, &first); err != nil {
			drows.Close()
			fail("audience installs daily scan", err)
			return
		}
		m := byDay[day]
		if m == nil {
			m = map[string]int64{}
			byDay[day] = m
		}
		m[installID] = first
	}
	if err := drows.Err(); err != nil {
		drows.Close()
		fail("audience installs daily iterate", err)
		return
	}
	drows.Close()

	daily := make([]map[string]any, 0, days)
	for i := 0; i < days; i++ {
		day := store.DayOf(start + int64(i)*audienceDayMS)
		var newN, returningN int64
		for _, first := range byDay[day] {
			if store.DayOf(first) == day {
				newN++
			} else {
				returningN++
			}
		}
		daily = append(daily, map[string]any{"day": day, "new": newN, "returning": returningN})
	}

	// Distinct active installs per platform and release in the window.
	byPlatform, err := s.audienceBreakdown(ctx, gameID, fromDay, todayDay, "platform", platform, release)
	if err != nil {
		fail("audience installs by platform", err)
		return
	}
	byRelease, err := s.audienceBreakdown(ctx, gameID, fromDay, todayDay, "release", platform, release)
	if err != nil {
		fail("audience installs by release", err)
		return
	}
	if len(byRelease) > 5 {
		var rest int64
		for _, item := range byRelease[5:] {
			rest += item["installs"].(int64)
		}
		byRelease = append(append([]map[string]any{}, byRelease[:5]...), map[string]any{"key": "other", "installs": rest})
	}

	platforms, err := s.audienceInstallValues(ctx, gameID, fromDay, todayDay, "platform")
	if err != nil {
		fail("audience installs platforms", err)
		return
	}
	releases, err := s.audienceInstallValues(ctx, gameID, fromDay, todayDay, "release")
	if err != nil {
		fail("audience installs releases", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"range":    raw,
		"since_ms": sinceVal,
		"kpis": map[string]any{
			"total_installs":    totalInstalls,
			"new":               newWindow,
			"new_prior":         newPrior,
			"active_today":      activeToday,
			"new_today":         newToday,
			"active_30d":        active30,
			"returning_30d_pct": returning30Pct,
		},
		"daily":       daily,
		"by_platform": byPlatform,
		"by_release":  byRelease,
		"platforms":   platforms,
		"releases":    releases,
	})
}

func (s *Server) audienceActiveInstallFirstSeen(ctx context.Context, gameID, fromDay, toDay, platform, release string) (map[string]int64, error) {
	query := `SELECT d.install_id, i.first_seen_at
		FROM install_days d
		JOIN installs i ON i.game_id = d.game_id AND i.install_id = d.install_id
		WHERE d.game_id = ? AND d.day >= ? AND d.day <= ?`
	args := []any{gameID, fromDay, toDay}
	if platform != "" {
		query += ` AND d.platform = ?`
		args = append(args, platform)
	}
	if release != "" {
		query += ` AND d.release = ?`
		args = append(args, release)
	}
	query += ` GROUP BY d.install_id, i.first_seen_at`
	rows, err := s.st.ReadDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var installID string
		var first int64
		if err := rows.Scan(&installID, &first); err != nil {
			return nil, err
		}
		out[installID] = first
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) audienceBreakdown(ctx context.Context, gameID, fromDay, toDay, column, platform, release string) ([]map[string]any, error) {
	if column != "platform" && column != "release" {
		return nil, fmt.Errorf("audience: bad breakdown column %q", column)
	}
	query := fmt.Sprintf(`SELECT d.%s, COUNT(DISTINCT d.install_id)
		FROM install_days d
		WHERE d.game_id = ? AND d.day >= ? AND d.day <= ? AND d.%s != ''`, column, column)
	args := []any{gameID, fromDay, toDay}
	if platform != "" {
		query += ` AND d.platform = ?`
		args = append(args, platform)
	}
	if release != "" {
		query += ` AND d.release = ?`
		args = append(args, release)
	}
	query += fmt.Sprintf(` GROUP BY d.%s ORDER BY COUNT(DISTINCT d.install_id) DESC, d.%s ASC`, column, column)
	rows, err := s.st.ReadDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var key string
		var n int64
		if err := rows.Scan(&key, &n); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"key": key, "installs": n})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) audienceInstallValues(ctx context.Context, gameID, fromDay, toDay, column string) ([]string, error) {
	if column != "platform" && column != "release" {
		return nil, fmt.Errorf("audience: bad values column %q", column)
	}
	query := fmt.Sprintf(`SELECT DISTINCT %s FROM install_days
		WHERE game_id = ? AND day >= ? AND day <= ? AND %s != ''
		ORDER BY %s`, column, column, column)
	rows, err := s.st.ReadDB().QueryContext(ctx, query, gameID, fromDay, toDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

type audienceInstallMedians struct {
	p50 *float64
	p95 *float64
}

type audienceMedianRow struct {
	key     string
	install string
	metric  string
	median  float64
}

func (s *Server) audiencePerInstallMedians(ctx context.Context, gameID string, start, end int64, keyExpr, platform, release string) ([]audienceMedianRow, error) {
	query := fmt.Sprintf(`
		WITH s AS (
			SELECT %s AS k, r.install_id AS i, sm.metric AS m, sm.value AS v
			FROM samples sm
			JOIN runs r ON r.game_id = sm.game_id AND r.server_id = sm.server_id AND r.run_id = sm.run_id
			LEFT JOIN client_devices d ON d.game_id = r.game_id AND d.install_id = r.install_id
			WHERE sm.game_id = ? AND r.kind = 'client'
			  AND sm.metric IN ('client.frame_rate.p50', 'client.frame_rate.p95')
			  AND sm.value > 0 AND sm.ts >= ? AND sm.ts < ?
			  AND r.install_id != ''`, keyExpr)
	args := []any{gameID, start, end}
	if platform != "" {
		query += ` AND r.platform = ?`
		args = append(args, platform)
	}
	if release != "" {
		query += ` AND r.app_version = ?`
		args = append(args, release)
	}
	query += `
		),
		ranked AS (
			SELECT k, i, m, v,
			  ROW_NUMBER() OVER (PARTITION BY k, i, m ORDER BY v) AS rn,
			  COUNT(*) OVER (PARTITION BY k, i, m) AS n
			FROM s
		)
		SELECT k, i, m, AVG(v) FROM ranked
		WHERE rn IN ((n+1)/2, (n+2)/2)
		GROUP BY k, i, m`
	rows, err := s.st.ReadDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]audienceMedianRow, 0)
	for rows.Next() {
		var row audienceMedianRow
		if err := rows.Scan(&row.key, &row.install, &row.metric, &row.median); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func collectAudienceMedians(rows []audienceMedianRow) map[string]map[string]*audienceInstallMedians {
	out := map[string]map[string]*audienceInstallMedians{}
	for _, row := range rows {
		byInstall := out[row.key]
		if byInstall == nil {
			byInstall = map[string]*audienceInstallMedians{}
			out[row.key] = byInstall
		}
		m := byInstall[row.install]
		if m == nil {
			m = &audienceInstallMedians{}
			byInstall[row.install] = m
		}
		v := row.median
		switch row.metric {
		case "client.frame_rate.p50":
			m.p50 = &v
		case "client.frame_rate.p95":
			m.p95 = &v
		}
	}
	return out
}

func audienceMedianValues(byInstall map[string]*audienceInstallMedians) (p50, p95 []float64, under30, p95Count int) {
	for _, m := range byInstall {
		if m.p50 != nil {
			p50 = append(p50, *m.p50)
		}
		if m.p95 != nil {
			p95 = append(p95, *m.p95)
			p95Count++
			if *m.p95 < 30 {
				under30++
			}
		}
	}
	return p50, p95, under30, p95Count
}

func audienceMedianOrNil(values []float64) any {
	if len(values) == 0 {
		return nil
	}
	sort.Float64s(values)
	v, _ := quantileSorted(values, 0.5)
	return round2(v)
}

func (s *Server) handleAudiencePerformance(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "audience.performance"); !ok {
		return
	}
	raw, _, start, end, ok := s.parseAudienceRange(w, r, []string{"7d", "30d"}, "30d")
	if !ok {
		return
	}
	q := r.URL.Query()
	platform := strings.TrimSpace(q.Get("platform"))
	release := strings.TrimSpace(q.Get("release"))
	groupBy := strings.ToLower(strings.TrimSpace(q.Get("group_by")))
	if groupBy == "" {
		groupBy = "platform"
	}
	if groupBy != "platform" && groupBy != "release" && groupBy != "gpu" && groupBy != "os_version" {
		writeValidationError(w, "unsupported_group_by", "group_by must be platform, release, gpu or os_version")
		return
	}
	ctx := r.Context()
	fail := func(what string, err error) {
		s.logger.Error(what, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
	}

	sampleKeyExpr := "r.platform"
	runKeyExpr := "r.platform"
	switch groupBy {
	case "release":
		sampleKeyExpr = "r.app_version"
		runKeyExpr = "r.app_version"
	case "gpu":
		sampleKeyExpr = "COALESCE(NULLIF(json_extract(d.payload, '$.gpu_name'), ''), 'unknown')"
		runKeyExpr = sampleKeyExpr
	case "os_version":
		sampleKeyExpr = "COALESCE(NULLIF(json_extract(d.payload, '$.os_version'), ''), 'unknown')"
		runKeyExpr = sampleKeyExpr
	}

	kpiRows, err := s.audiencePerInstallMedians(ctx, gameID, start, end, "''", platform, release)
	if err != nil {
		fail("audience performance kpis", err)
		return
	}
	kpiMedians := collectAudienceMedians(kpiRows)
	kpiP50, kpiP95, kpiUnder30, kpiP95Count := audienceMedianValues(kpiMedians[""])
	var kpiPctUnder30 any
	if kpiP95Count > 0 {
		kpiPctUnder30 = round2(float64(kpiUnder30) * 100 / float64(kpiP95Count))
	}

	groupRows, err := s.audiencePerInstallMedians(ctx, gameID, start, end, sampleKeyExpr, platform, release)
	if err != nil {
		fail("audience performance groups", err)
		return
	}
	groupMedians := collectAudienceMedians(groupRows)

	rq := fmt.Sprintf(`SELECT %s, COUNT(*),
		COALESCE(SUM(CASE WHEN r.end_reason = 'crashed' THEN 1 ELSE 0 END), 0)
		FROM runs r
		LEFT JOIN client_devices d ON d.game_id = r.game_id AND d.install_id = r.install_id
		WHERE r.game_id = ? AND r.kind = 'client' AND r.started_at >= ? AND r.started_at < ?`, runKeyExpr)
	rargs := []any{gameID, start, end}
	if platform != "" {
		rq += ` AND r.platform = ?`
		rargs = append(rargs, platform)
	}
	if release != "" {
		rq += ` AND r.app_version = ?`
		rargs = append(rargs, release)
	}
	rq += fmt.Sprintf(` GROUP BY %s`, runKeyExpr)
	runRows, err := s.st.ReadDB().QueryContext(ctx, rq, rargs...)
	if err != nil {
		fail("audience performance runs", err)
		return
	}
	type runCounts struct {
		runs    int64
		crashes int64
	}
	byRunKey := map[string]runCounts{}
	for runRows.Next() {
		var key string
		var rc runCounts
		if err := runRows.Scan(&key, &rc.runs, &rc.crashes); err != nil {
			runRows.Close()
			fail("audience performance runs scan", err)
			return
		}
		byRunKey[key] = rc
	}
	if err := runRows.Err(); err != nil {
		runRows.Close()
		fail("audience performance runs iterate", err)
		return
	}
	runRows.Close()

	keys := make([]string, 0, len(groupMedians))
	for k := range groupMedians {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ni, nj := len(groupMedians[keys[i]]), len(groupMedians[keys[j]])
		if ni != nj {
			return ni > nj
		}
		return keys[i] < keys[j]
	})
	groups := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		byInstall := groupMedians[key]
		p50, p95, _, _ := audienceMedianValues(byInstall)
		rc := byRunKey[key]
		var crashRate any
		if rc.runs > 0 {
			crashRate = pct(rc.crashes, rc.runs)
		}
		groups = append(groups, map[string]any{
			"key":            key,
			"installs":       int64(len(byInstall)),
			"median_fps":     audienceMedianOrNil(p50),
			"slow_end_fps":   audienceMedianOrNil(p95),
			"runs":           rc.runs,
			"crashes":        rc.crashes,
			"crash_rate_pct": crashRate,
		})
	}

	platforms, err := s.audienceRunValues(ctx, gameID, start, end, "platform")
	if err != nil {
		fail("audience performance platforms", err)
		return
	}
	releases, err := s.audienceRunValues(ctx, gameID, start, end, "app_version")
	if err != nil {
		fail("audience performance releases", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"range":    raw,
		"group_by": groupBy,
		"kpis": map[string]any{
			"installs_reporting": int64(len(kpiMedians[""])),
			"median_fps":         audienceMedianOrNil(kpiP50),
			"slow_end_fps":       audienceMedianOrNil(kpiP95),
			"pct_under_30":       kpiPctUnder30,
		},
		"groups":    groups,
		"platforms": platforms,
		"releases":  releases,
	})
}

func (s *Server) audienceRunValues(ctx context.Context, gameID string, start, end int64, column string) ([]string, error) {
	if column != "platform" && column != "app_version" {
		return nil, fmt.Errorf("audience: bad run values column %q", column)
	}
	query := fmt.Sprintf(`SELECT DISTINCT %s FROM runs
		WHERE game_id = ? AND kind = 'client' AND started_at >= ? AND started_at < ? AND %s != ''
		ORDER BY %s`, column, column, column)
	rows, err := s.st.ReadDB().QueryContext(ctx, query, gameID, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
