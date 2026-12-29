package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/ammunoz/peekaboo/internal/aggregate"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

func (s *Server) handlePlayers(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	m, ok := s.authorizeModule(w, r, p, gameID, "players", "players.list")
	if !ok {
		return
	}
	spec, ok := s.parseRangeOr400(w, r, "30d")
	if !ok {
		return
	}
	q := r.URL.Query()
	serverID := strings.TrimSpace(q.Get("server"))
	identity := identityOf(m)
	nowMS := s.nowMS()
	ctx := r.Context()

	type playerAgg struct {
		ref      string
		server   string
		first    int64
		last     int64
		rounds   int64
		activeMS int64
		possMS   int64
		scores   []float64
	}
	byKey := map[string]*playerAgg{}
	get := func(server, ref string) *playerAgg {
		k := server + "\x00" + ref
		a, ok := byKey[k]
		if !ok {
			a = &playerAgg{ref: ref, server: server}
			byKey[k] = a
		}
		return a
	}

	query := `SELECT server_id, player_ref, first_seen, last_seen FROM players WHERE game_id = ?`
	args := []any{gameID}
	if serverID != "" {
		query += ` AND server_id = ?`
		args = append(args, serverID)
	}
	if !spec.All {
		query += ` AND last_seen >= ?`
		args = append(args, spec.Since)
	}
	query += ` ORDER BY last_seen DESC, player_ref`
	rows, err := s.st.ReadDB().QueryContext(ctx, query, args...)
	if err != nil {
		s.logger.Error("players query", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	for rows.Next() {
		var server, ref string
		var first, last int64
		if err := rows.Scan(&server, &ref, &first, &last); err != nil {
			rows.Close()
			s.logger.Error("players scan", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		a := get(server, ref)
		a.first, a.last = first, last
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		s.logger.Error("players iterate", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	rows.Close()

	rpQuery := `SELECT server_id, player_ref, active_ms, possible_ms, score, recorded_at
		FROM round_players WHERE game_id = ? AND recorded_at >= ? AND recorded_at < ?`
	rpArgs := []any{gameID, spec.Since, nowMS + 1}
	if spec.All {
		rpQuery = `SELECT server_id, player_ref, active_ms, possible_ms, score, recorded_at
			FROM round_players WHERE game_id = ?`
		rpArgs = []any{gameID}
	}
	if serverID != "" {
		rpQuery += ` AND server_id = ?`
		rpArgs = append(rpArgs, serverID)
	}
	rpRows, err := s.st.ReadDB().QueryContext(ctx, rpQuery, rpArgs...)
	if err != nil {
		s.logger.Error("players rounds query", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	for rpRows.Next() {
		var server, ref string
		var active, possible, score sql.NullFloat64
		var recorded int64
		if err := rpRows.Scan(&server, &ref, &active, &possible, &score, &recorded); err != nil {
			rpRows.Close()
			s.logger.Error("players rounds scan", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		a := get(server, ref)
		a.rounds++
		if active.Valid {
			a.activeMS += int64(active.Float64)
		}
		if possible.Valid {
			a.possMS += int64(possible.Float64)
		}
		if score.Valid {
			a.scores = append(a.scores, score.Float64)
		}
		if a.first == 0 || recorded < a.first {
			a.first = recorded
		}
		if recorded > a.last {
			a.last = recorded
		}
	}
	if err := rpRows.Err(); err != nil {
		rpRows.Close()
		s.logger.Error("players rounds iterate", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	rpRows.Close()

	list := make([]*playerAgg, 0, len(byKey))
	for _, a := range byKey {
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].last != list[j].last {
			return list[i].last > list[j].last
		}
		if list[i].server != list[j].server {
			return list[i].server < list[j].server
		}
		return list[i].ref < list[j].ref
	})
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		item := map[string]any{
			"player_ref":  a.ref,
			"server_id":   a.server,
			"first_seen":  a.first,
			"last_seen":   a.last,
			"rounds":      a.rounds,
			"active_ms":   a.activeMS,
			"possible_ms": a.possMS,
		}
		if len(a.scores) > 0 {
			item["score_summary"] = summarizeSorted(sortFloatSlice(a.scores))
		} else {
			item["score_summary"] = nil
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":  gameID,
		"identity": identity,
		"source":   "raw",
		"range":    spec.Raw,
		"players":  out,
	})
}

func (s *Server) handlePlayerDetail(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	ref := r.PathValue("ref")
	m, ok := s.authorizeModule(w, r, p, gameID, "players", "players.get")
	if !ok {
		return
	}
	if strings.TrimSpace(ref) == "" {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	spec, ok := s.parseRangeOr400(w, r, "30d")
	if !ok {
		return
	}
	q := r.URL.Query()
	serverID := strings.TrimSpace(q.Get("server"))
	identity := identityOf(m)
	nowMS := s.nowMS()
	ctx := r.Context()

	// Players metadata rows.
	pq := `SELECT server_id, first_seen, last_seen FROM players WHERE game_id = ? AND player_ref = ?`
	pargs := []any{gameID, ref}
	if serverID != "" {
		pq += ` AND server_id = ?`
		pargs = append(pargs, serverID)
	}
	pq += ` ORDER BY server_id`
	prows, err := s.st.ReadDB().QueryContext(ctx, pq, pargs...)
	if err != nil {
		s.logger.Error("player detail metadata", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	playersOut := make([]map[string]any, 0)
	for prows.Next() {
		var server string
		var first, last int64
		if err := prows.Scan(&server, &first, &last); err != nil {
			prows.Close()
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		playersOut = append(playersOut, map[string]any{
			"server_id": server, "first_seen": first, "last_seen": last,
		})
	}
	if err := prows.Err(); err != nil {
		prows.Close()
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	prows.Close()

	// Recent rounds / scores from round_players.
	rq := `SELECT rp.server_id, rp.match_id, rp.round, rp.activity, rp.rules_version,
			rp.score, rp.placement, rp.status, rp.possible_ms, rp.active_ms, rp.actions,
			rp.stats, rp.recorded_at, COALESCE(r.release, '')
		FROM round_players rp
		LEFT JOIN rounds r ON r.game_id = rp.game_id AND r.server_id = rp.server_id
			AND r.match_id = rp.match_id AND r.round = rp.round
		WHERE rp.game_id = ? AND rp.player_ref = ? AND rp.recorded_at >= ? AND rp.recorded_at < ?`
	rargs := []any{gameID, ref, spec.Since, nowMS + 1}
	if spec.All {
		rq = `SELECT rp.server_id, rp.match_id, rp.round, rp.activity, rp.rules_version,
			rp.score, rp.placement, rp.status, rp.possible_ms, rp.active_ms, rp.actions,
			rp.stats, rp.recorded_at, COALESCE(r.release, '')
		FROM round_players rp
		LEFT JOIN rounds r ON r.game_id = rp.game_id AND r.server_id = rp.server_id
			AND r.match_id = rp.match_id AND r.round = rp.round
		WHERE rp.game_id = ? AND rp.player_ref = ?`
		rargs = []any{gameID, ref}
	}
	if serverID != "" {
		rq += ` AND rp.server_id = ?`
		rargs = append(rargs, serverID)
	}
	rq += ` ORDER BY rp.recorded_at DESC LIMIT 50`
	rrows, err := s.st.ReadDB().QueryContext(ctx, rq, rargs...)
	if err != nil {
		s.logger.Error("player detail rounds", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	roundsOut := make([]map[string]any, 0)
	scoresOut := make([]map[string]any, 0)
	for rrows.Next() {
		var server, matchID, activity, rulesVersion, status, statsJSON, release string
		var round int64
		var score, placement, possible, active, actions sql.NullFloat64
		var recorded int64
		if err := rrows.Scan(&server, &matchID, &round, &activity, &rulesVersion,
			&score, &placement, &status, &possible, &active, &actions,
			&statsJSON, &recorded, &release); err != nil {
			rrows.Close()
			s.logger.Error("player detail scan", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		statsVal := map[string]any{}
		if strings.TrimSpace(statsJSON) != "" {
			_ = json.Unmarshal([]byte(statsJSON), &statsVal)
		}
		var placementVal any
		if placement.Valid {
			placementVal = int64(placement.Float64)
		}
		var possibleVal, activeVal, actionsVal any
		if possible.Valid {
			possibleVal = int64(possible.Float64)
		}
		if active.Valid {
			activeVal = int64(active.Float64)
		}
		if actions.Valid {
			actionsVal = int64(actions.Float64)
		}
		roundItem := map[string]any{
			"server_id":     server,
			"match_id":      matchID,
			"round":         round,
			"activity":      activity,
			"rules_version": rulesVersion,
			"release":       release,
			"score":         nullFloatPtr(score),
			"placement":     placementVal,
			"status":        status,
			"possible_ms":   possibleVal,
			"active_ms":     activeVal,
			"actions":       actionsVal,
			"stats":         statsVal,
			"recorded_at":   recorded,
		}
		roundsOut = append(roundsOut, roundItem)
		if score.Valid {
			scoresOut = append(scoresOut, map[string]any{
				"server_id":     server,
				"match_id":      matchID,
				"round":         round,
				"activity":      activity,
				"rules_version": rulesVersion,
				"release":       release,
				"score":         score.Float64,
				"placement":     placementVal,
				"stats":         statsVal,
				"recorded_at":   recorded,
			})
		}
	}
	if err := rrows.Err(); err != nil {
		rrows.Close()
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	rrows.Close()

	// Recent departures.
	dq := `SELECT server_id, room_id, match_id, round, at, reason, standing, away_ms, release
		FROM departures WHERE game_id = ? AND player_ref = ? AND at >= ? AND at < ?`
	dargs := []any{gameID, ref, spec.Since, nowMS + 1}
	if spec.All {
		dq = `SELECT server_id, room_id, match_id, round, at, reason, standing, away_ms, release
			FROM departures WHERE game_id = ? AND player_ref = ?`
		dargs = []any{gameID, ref}
	}
	if serverID != "" {
		dq += ` AND server_id = ?`
		dargs = append(dargs, serverID)
	}
	dq += ` ORDER BY at DESC LIMIT 50`
	drows, err := s.st.ReadDB().QueryContext(ctx, dq, dargs...)
	if err != nil {
		s.logger.Error("player detail departures", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	depsOut := make([]map[string]any, 0)
	for drows.Next() {
		var server, roomID, matchID, reason, standing, release string
		var round, awayMS sql.NullInt64
		var at int64
		if err := drows.Scan(&server, &roomID, &matchID, &round, &at, &reason, &standing, &awayMS, &release); err != nil {
			drows.Close()
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		var standingVal any = map[string]any{}
		if strings.TrimSpace(standing) != "" {
			var mm map[string]any
			if json.Unmarshal([]byte(standing), &mm) == nil {
				standingVal = mm
			}
		}
		var roundVal any
		if round.Valid {
			roundVal = round.Int64
		}
		depsOut = append(depsOut, map[string]any{
			"server_id": server,
			"room_id":   roomID,
			"match_id":  matchID,
			"round":     roundVal,
			"at":        at,
			"reason":    reason,
			"standing":  standingVal,
			"away_ms":   nullIntPtr(awayMS),
			"release":   release,
		})
	}
	if err := drows.Err(); err != nil {
		drows.Close()
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	drows.Close()

	// Participation status counts.
	paq := `SELECT activity, rules_version, status, count(*) FROM round_players
		WHERE game_id = ? AND player_ref = ? AND recorded_at >= ? AND recorded_at < ? AND status != ''`
	paargs := []any{gameID, ref, spec.Since, nowMS + 1}
	if spec.All {
		paq = `SELECT activity, rules_version, status, count(*) FROM round_players
			WHERE game_id = ? AND player_ref = ? AND status != ''`
		paargs = []any{gameID, ref}
	}
	if serverID != "" {
		paq += ` AND server_id = ?`
		paargs = append(paargs, serverID)
	}
	paq += ` GROUP BY activity, rules_version, status ORDER BY activity, rules_version, status`
	parows, err := s.st.ReadDB().QueryContext(ctx, paq, paargs...)
	if err != nil {
		s.logger.Error("player detail participation", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	partOut := make([]map[string]any, 0)
	for parows.Next() {
		var activity, rulesVersion, status string
		var n int64
		if err := parows.Scan(&activity, &rulesVersion, &status, &n); err != nil {
			parows.Close()
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		partOut = append(partOut, map[string]any{
			"activity": activity, "rules_version": rulesVersion, "status": status, "count": n,
		})
	}
	if err := parows.Err(); err != nil {
		parows.Close()
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	parows.Close()

	if len(playersOut) == 0 && len(roundsOut) == 0 && len(depsOut) == 0 {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":       gameID,
		"identity":      identity,
		"player_ref":    ref,
		"source":        "raw",
		"range":         spec.Raw,
		"players":       playersOut,
		"rounds":        roundsOut,
		"participation": partOut,
		"departures":    depsOut,
		"scores":        scoresOut,
	})
}

func (s *Server) handleEngagement(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	m, ok := s.authorizeModule(w, r, p, gameID, "players", "engagement.get")
	if !ok {
		return
	}
	spec, ok := s.parseRangeOr400(w, r, "7d")
	if !ok {
		return
	}
	serverID := strings.TrimSpace(r.URL.Query().Get("server"))
	nowMS := s.nowMS()
	ctx := r.Context()
	useAgg := rawOrAgg(spec, 90)

	funnel := s.engagementFunnel(ctx, gameID, serverID, spec, m)

	bucketMS := int64(86400000)
	if !spec.All && (spec.Days*24 <= 48) {
		bucketMS = 3600000
	}

	departures := []map[string]any{}
	activity := []map[string]any{}
	if !useAgg {
		dq := `SELECT (at / ?) * ? AS b, count(*) FROM departures
			WHERE game_id = ? AND at >= ? AND at < ?`
		dargs := []any{bucketMS, bucketMS, gameID, spec.Since, nowMS + 1}
		if serverID != "" {
			dq += ` AND server_id = ?`
			dargs = append(dargs, serverID)
		}
		dq += ` GROUP BY b ORDER BY b`
		if rows, err := s.st.ReadDB().QueryContext(ctx, dq, dargs...); err == nil {
			for rows.Next() {
				var ts, n int64
				if err := rows.Scan(&ts, &n); err == nil {
					departures = append(departures, map[string]any{"ts": ts, "count": n})
				}
			}
			rows.Close()
		}
		aq := `SELECT (recorded_at / ?) * ? AS b, COALESCE(sum(active_ms), 0) FROM round_players
			WHERE game_id = ? AND recorded_at >= ? AND recorded_at < ?`
		aargs := []any{bucketMS, bucketMS, gameID, spec.Since, nowMS + 1}
		if serverID != "" {
			aq += ` AND server_id = ?`
			aargs = append(aargs, serverID)
		}
		aq += ` GROUP BY b ORDER BY b`
		if rows, err := s.st.ReadDB().QueryContext(ctx, aq, aargs...); err == nil {
			for rows.Next() {
				var ts int64
				var ms float64
				if err := rows.Scan(&ts, &ms); err == nil {
					activity = append(activity, map[string]any{"ts": ts, "active_ms": int64(ms)})
				}
			}
			rows.Close()
		}
	} else {
		fromDay := ""
		if !spec.All {
			fromDay = store.DayOf(spec.Since)
		}
		toDay := store.DayOf(nowMS)
		if rows, err := aggregate.LoadCounts(ctx, s.st.ReadDB(), aggregate.CountFilter{
			GameID: gameID, ServerID: serverID, Family: "departure",
			FromDay: fromDay, ToDay: toDay,
		}); err == nil {
			byDay := map[string]int64{}
			for _, row := range rows {
				byDay[row.Day] += row.N
			}
			departures = sortedDayCounts(byDay, "count")
		}
		if rows, err := aggregate.LoadCounts(ctx, s.st.ReadDB(), aggregate.CountFilter{
			GameID: gameID, ServerID: serverID, Family: "active",
			FromDay: fromDay, ToDay: toDay,
		}); err == nil {
			byDay := map[string]float64{}
			for _, row := range rows {
				byDay[row.Day] += row.Sum
			}
			activity = sortedDaySum(byDay, "active_ms")
		}
	}

	source := "raw"
	if useAgg {
		source = "mixed"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":    gameID,
		"source":     source,
		"range":      spec.Raw,
		"bucket_ms":  bucketMS,
		"funnel":     funnel,
		"departures": departures,
		"activity":   activity,
	})
}

func sortedDayCounts(byDay map[string]int64, field string) []map[string]any {
	days := make([]string, 0, len(byDay))
	for d := range byDay {
		days = append(days, d)
	}
	sort.Strings(days)
	out := make([]map[string]any, 0, len(days))
	for _, d := range days {
		since, _, err := aggregate.DayBounds(d)
		if err != nil {
			continue
		}
		out = append(out, map[string]any{"ts": since, field: byDay[d]})
	}
	return out
}

func sortedDaySum(byDay map[string]float64, field string) []map[string]any {
	days := make([]string, 0, len(byDay))
	for d := range byDay {
		days = append(days, d)
	}
	sort.Strings(days)
	out := make([]map[string]any, 0, len(days))
	for _, d := range days {
		since, _, err := aggregate.DayBounds(d)
		if err != nil {
			continue
		}
		out = append(out, map[string]any{"ts": since, field: int64(byDay[d])})
	}
	return out
}

func (s *Server) engagementFunnel(ctx context.Context, gameID, serverID string, spec rangeSpec, m *manifest.Manifest) []map[string]any {
	// Declared funnel over client funnel_step events, when present.
	if m != nil && m.Client != nil && len(m.Client.Funnel) > 0 {
		query := `SELECT payload FROM events WHERE game_id = ? AND name IN ('client.funnel_step', 'funnel_step') AND occurred_at >= ? AND occurred_at < ?`
		args := []any{gameID, spec.Since, s.nowMS() + 1}
		if serverID != "" {
			query += ` AND server_id = ?`
			args = append(args, serverID)
		}
		counts := map[string]int64{}
		rows, err := s.st.ReadDB().QueryContext(ctx, query, args...)
		if err == nil {
			for rows.Next() {
				var payload string
				if err := rows.Scan(&payload); err != nil {
					continue
				}
				step := extractStep(payload)
				if step != "" {
					counts[step]++
				}
			}
			rows.Close()
		}
		if len(counts) > 0 {
			out := make([]map[string]any, 0, len(m.Client.Funnel))
			for _, step := range m.Client.Funnel {
				out = append(out, map[string]any{"step": step, "count": counts[step]})
			}
			return out
		}
	}
	// Match/round funnel from core events.
	coreSteps := []string{"match.started", "player.joined", "round.started", "round.finished", "match.ended"}
	query := `SELECT name, count(*) FROM events
		WHERE game_id = ? AND occurred_at >= ? AND occurred_at < ?
		  AND name IN ('match.started','player.joined','round.started','round.finished','match.ended')`
	args := []any{gameID, spec.Since, s.nowMS() + 1}
	if serverID != "" {
		query += ` AND server_id = ?`
		args = append(args, serverID)
	}
	query += ` GROUP BY name`
	counts := map[string]int64{}
	if rows, err := s.st.ReadDB().QueryContext(ctx, query, args...); err == nil {
		for rows.Next() {
			var name string
			var n int64
			if err := rows.Scan(&name, &n); err == nil {
				counts[name] = n
			}
		}
		rows.Close()
	}
	out := make([]map[string]any, 0, len(coreSteps))
	for _, step := range coreSteps {
		out = append(out, map[string]any{"step": step, "count": counts[step]})
	}
	return out
}

func extractStep(payload string) string {
	var m map[string]any
	if json.Unmarshal([]byte(payload), &m) != nil {
		return ""
	}
	for _, path := range []string{"props", "data"} {
		if sub, ok := m[path].(map[string]any); ok {
			if s, ok := sub["step"].(string); ok {
				return s
			}
		}
	}
	if s, ok := m["step"].(string); ok {
		return s
	}
	return ""
}
