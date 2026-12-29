package admin

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/ammunoz/peekaboo/internal/aggregate"
	"github.com/ammunoz/peekaboo/internal/store"
)

var participationStatuses = []string{"active", "partly_active", "idle", "no_chance", "disconnected", "not_reported"}

func (s *Server) handleParticipation(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeModule(w, r, p, gameID, "participation", "participation.get"); !ok {
		return
	}
	spec, ok := s.parseRangeOr400(w, r, "30d")
	if !ok {
		return
	}
	q := r.URL.Query()
	activityFilter := strings.TrimSpace(q.Get("activity"))
	rulesFilter := strings.TrimSpace(q.Get("rules_version"))
	if rulesFilter == "" {
		rulesFilter = strings.TrimSpace(q.Get("rules"))
	}
	serverID := strings.TrimSpace(q.Get("server"))
	release := strings.TrimSpace(q.Get("release"))
	useAgg := rawOrAgg(spec, 90)
	nowMS := s.nowMS()
	ctx := r.Context()

	type bucket struct {
		counts map[string]int64
		total  int64
	}
	newBucket := func() *bucket {
		c := map[string]int64{}
		for _, st := range participationStatuses {
			c[st] = 0
		}
		return &bucket{counts: c}
	}
	overall := newBucket()
	byAct := map[string]*bucket{}
	byActMeta := map[string][2]string{}
	add := func(activity, rv, status string, n int64) {
		if status == "" {
			status = "not_reported"
		}
		overall.counts[status] += n
		overall.total += n
		key := activity + "\x00" + rv
		b, ok := byAct[key]
		if !ok {
			b = newBucket()
			byAct[key] = b
			byActMeta[key] = [2]string{activity, rv}
		}
		b.counts[status] += n
		b.total += n
	}

	if !useAgg {
		query := `SELECT rp.status, rp.activity, rp.rules_version,
			COALESCE(r.release, '') AS release
			FROM round_players rp
			LEFT JOIN rounds r ON r.game_id = rp.game_id AND r.server_id = rp.server_id
				AND r.match_id = rp.match_id AND r.round = rp.round
			WHERE rp.game_id = ? AND rp.recorded_at >= ? AND rp.recorded_at < ?`
		args := []any{gameID, spec.Since, nowMS + 1}
		if serverID != "" {
			query += ` AND rp.server_id = ?`
			args = append(args, serverID)
		}
		if activityFilter != "" {
			query += ` AND rp.activity = ?`
			args = append(args, activityFilter)
		}
		if rulesFilter != "" {
			query += ` AND rp.rules_version = ?`
			args = append(args, rulesFilter)
		}
		rows, err := s.st.ReadDB().QueryContext(ctx, query, args...)
		if err != nil {
			s.logger.Error("participation query", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		type row struct{ status, activity, rules, release string }
		var list []row
		for rows.Next() {
			var rr row
			if err := rows.Scan(&rr.status, &rr.activity, &rr.rules, &rr.release); err != nil {
				rows.Close()
				s.logger.Error("participation scan", "err", err)
				writeError(w, http.StatusInternalServerError, "internal_error")
				return
			}
			list = append(list, rr)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			s.logger.Error("participation iterate", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		rows.Close()
		for _, rr := range list {
			if release != "" && rr.release != release {
				continue
			}
			add(rr.activity, rr.rules, rr.status, 1)
		}
	} else {
		fromDay := ""
		if !spec.All {
			fromDay = store.DayOf(spec.Since)
		}
		rows, err := aggregate.LoadCounts(ctx, s.st.ReadDB(), aggregate.CountFilter{
			GameID:       gameID,
			ServerID:     serverID,
			Family:       "participation",
			Activity:     activityFilter,
			RulesVersion: rulesFilter,
			Release:      release,
			FromDay:      fromDay,
			ToDay:        store.DayOf(nowMS),
		})
		if err != nil {
			s.logger.Error("participation agg", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		for _, row := range rows {
			add(row.Activity, row.RulesVersion, row.K1, row.N)
		}
	}

	pctMap := func(b *bucket) map[string]float64 {
		out := map[string]float64{}
		for _, st := range participationStatuses {
			out[st] = pct(b.counts[st], b.total)
		}
		return out
	}
	actKeys := make([]string, 0, len(byAct))
	for k := range byAct {
		actKeys = append(actKeys, k)
	}
	sort.Strings(actKeys)
	byActivity := make([]map[string]any, 0, len(actKeys))
	for _, k := range actKeys {
		b := byAct[k]
		meta := byActMeta[k]
		byActivity = append(byActivity, map[string]any{
			"activity":      meta[0],
			"rules_version": meta[1],
			"n":             b.total,
			"counts":        b.counts,
			"percentages":   pctMap(b),
		})
	}
	source := "raw"
	if useAgg {
		source = "aggregate"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":     gameID,
		"source":      source,
		"total":       overall.total,
		"counts":      overall.counts,
		"percentages": pctMap(overall),
		"by_activity": byActivity,
	})
}

var departureBands = []string{"1", "2-3", "4+", "none"}

func (s *Server) handleDepartures(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeModule(w, r, p, gameID, "players", "departures.get"); !ok {
		return
	}
	spec, ok := s.parseRangeOr400(w, r, "30d")
	if !ok {
		return
	}
	q := r.URL.Query()
	serverID := strings.TrimSpace(q.Get("server"))
	reasonFilter := strings.TrimSpace(q.Get("reason"))
	useAgg := rawOrAgg(spec, 90)
	nowMS := s.nowMS()
	ctx := r.Context()

	reasonCounts := map[string]int64{}
	bandCounts := map[string]int64{}
	for _, b := range departureBands {
		bandCounts[b] = 0
	}
	recent := make([]map[string]any, 0)
	var total int64

	if !useAgg {
		query := `SELECT server_id, player_ref, room_id, match_id, round, at, reason, standing, away_ms, release
			FROM departures WHERE game_id = ? AND at >= ? AND at < ?`
		args := []any{gameID, spec.Since, nowMS + 1}
		if serverID != "" {
			query += ` AND server_id = ?`
			args = append(args, serverID)
		}
		if reasonFilter != "" {
			query += ` AND reason = ?`
			args = append(args, reasonFilter)
		}
		query += ` ORDER BY at DESC, id DESC`
		rows, err := s.st.ReadDB().QueryContext(ctx, query, args...)
		if err != nil {
			s.logger.Error("departures query", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		defer rows.Close()
		for rows.Next() {
			var server, playerRef, roomID, matchID, reason, standing, release string
			var round, awayMS sql.NullInt64
			var at int64
			if err := rows.Scan(&server, &playerRef, &roomID, &matchID, &round, &at, &reason, &standing, &awayMS, &release); err != nil {
				s.logger.Error("departures scan", "err", err)
				writeError(w, http.StatusInternalServerError, "internal_error")
				return
			}
			total++
			reasonCounts[reason]++
			band := aggregate.StandingBand(standing)
			bandCounts[band]++
			if len(recent) < 50 {
				var standingVal any = map[string]any{}
				if strings.TrimSpace(standing) != "" {
					var m map[string]any
					if json.Unmarshal([]byte(standing), &m) == nil {
						standingVal = m
					}
				}
				var roundVal any
				if round.Valid {
					roundVal = round.Int64
				}
				var awayVal any
				if awayMS.Valid {
					awayVal = awayMS.Int64
				}
				recent = append(recent, map[string]any{
					"server_id":  server,
					"player_ref": playerRef,
					"room_id":    roomID,
					"match_id":   matchID,
					"round":      roundVal,
					"at":         at,
					"reason":     reason,
					"standing":   standingVal,
					"away_ms":    awayVal,
					"release":    release,
				})
			}
		}
		if err := rows.Err(); err != nil {
			s.logger.Error("departures iterate", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
	} else {
		fromDay := ""
		if !spec.All {
			fromDay = store.DayOf(spec.Since)
		}
		rows, err := aggregate.LoadCounts(ctx, s.st.ReadDB(), aggregate.CountFilter{
			GameID:   gameID,
			ServerID: serverID,
			Family:   "departure",
			K1:       reasonFilter,
			FromDay:  fromDay,
			ToDay:    store.DayOf(nowMS),
		})
		if err != nil {
			s.logger.Error("departures agg", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		for _, row := range rows {
			total += row.N
			reasonCounts[row.K1] += row.N
			bandCounts[row.K2] += row.N
		}
	}

	reasons := make([]map[string]any, 0, len(reasonCounts))
	reasonKeys := make([]string, 0, len(reasonCounts))
	for k := range reasonCounts {
		reasonKeys = append(reasonKeys, k)
	}
	sort.Slice(reasonKeys, func(i, j int) bool {
		if reasonCounts[reasonKeys[i]] != reasonCounts[reasonKeys[j]] {
			return reasonCounts[reasonKeys[i]] > reasonCounts[reasonKeys[j]]
		}
		return reasonKeys[i] < reasonKeys[j]
	})
	for _, k := range reasonKeys {
		reasons = append(reasons, map[string]any{"reason": k, "count": reasonCounts[k]})
	}
	bands := make([]map[string]any, 0, len(departureBands))
	for _, b := range departureBands {
		bands = append(bands, map[string]any{"band": b, "count": bandCounts[b]})
	}
	source := "raw"
	if useAgg {
		source = "aggregate"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":     gameID,
		"source":      source,
		"total":       total,
		"by_reason":   reasons,
		"by_standing": bands,
		"recent":      recent,
	})
}
