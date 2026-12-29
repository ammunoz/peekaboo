package admin

import (
	"database/sql"
	"net/http"
	"sort"
	"strings"

	"github.com/ammunoz/peekaboo/internal/aggregate"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

type statAcc struct {
	values  []float64
	buckets []aggregate.Bucket
	isFlag  bool
	flagSum float64
}

type scoreSeriesAcc struct {
	activity      string
	rulesVersion  string
	scores        []float64
	scoreBuckets  []aggregate.Bucket
	stats         map[string]*statAcc
	playerScores  map[string][]float64
	playerBuckets map[string][]aggregate.Bucket
	playerStats   map[string]map[string]*statAcc
	rowCount      int64
}

func newScoreSeriesAcc(activity, rulesVersion string) *scoreSeriesAcc {
	return &scoreSeriesAcc{
		activity:      activity,
		rulesVersion:  rulesVersion,
		stats:         map[string]*statAcc{},
		playerScores:  map[string][]float64{},
		playerBuckets: map[string][]aggregate.Bucket{},
		playerStats:   map[string]map[string]*statAcc{},
	}
}

func (a *scoreSeriesAcc) addStat(metric string, v float64, isFlag bool) {
	st, ok := a.stats[metric]
	if !ok {
		st = &statAcc{isFlag: isFlag}
		a.stats[metric] = st
	}
	st.values = append(st.values, v)
	if isFlag {
		st.isFlag = true
		st.flagSum += v
	}
}

func (a *scoreSeriesAcc) addPlayerStat(ref, metric string, v float64, isFlag bool) {
	m, ok := a.playerStats[ref]
	if !ok {
		m = map[string]*statAcc{}
		a.playerStats[ref] = m
	}
	st, ok := m[metric]
	if !ok {
		st = &statAcc{isFlag: isFlag}
		m[metric] = st
	}
	st.values = append(st.values, v)
	if isFlag {
		st.isFlag = true
		st.flagSum += v
	}
}

func bucketStatAcc(buckets []aggregate.Bucket, isFlag bool) *statAcc {
	st := &statAcc{buckets: buckets, isFlag: isFlag}
	if isFlag {
		_, sum, _, _, ok := aggregate.HistStats(buckets)
		if ok {
			st.flagSum = sum
		}
	}
	return st
}

func (s *Server) handleScores(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	m, ok := s.authorizeModule(w, r, p, gameID, "scores", "scores.get")
	if !ok {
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
	player := strings.TrimSpace(q.Get("player"))
	metric := strings.TrimSpace(q.Get("metric"))
	perPlayerRaw := strings.ToLower(strings.TrimSpace(q.Get("per_player")))
	perPlayer := perPlayerRaw == "1" || perPlayerRaw == "true" || perPlayerRaw == "yes"
	if strings.TrimSpace(q.Get("players")) == "1" {
		perPlayer = true
	}
	wantPlayers := perPlayer || player != ""
	identity := identityOf(m)
	nowMS := s.nowMS()
	useAgg := rawOrAgg(spec, 90)
	if wantPlayers && identity == "seat" && useAgg {
		spec = clampSeatRaw(spec, nowMS, 90)
		useAgg = false
	}

	series := map[string]*scoreSeriesAcc{}
	getSeries := func(act, rv string) *scoreSeriesAcc {
		key := act + "\x00" + rv
		a, ok := series[key]
		if !ok {
			a = newScoreSeriesAcc(act, rv)
			series[key] = a
		}
		return a
	}

	ctx := r.Context()
	if !useAgg {
		until := nowMS + 1
		query := `SELECT rp.activity, rp.rules_version, rp.player_ref, rp.score, rp.stats,
			COALESCE(r.release, COALESCE((
				SELECT e.release FROM events e
				WHERE e.game_id = rp.game_id AND e.server_id = rp.server_id
				  AND e.name = 'scores.recorded' AND e.occurred_at = rp.recorded_at
				  AND e.activity = rp.activity
				LIMIT 1), '')) AS release
			FROM round_players rp
			LEFT JOIN rounds r ON r.game_id = rp.game_id AND r.server_id = rp.server_id
				AND r.match_id = rp.match_id AND r.round = rp.round
			WHERE rp.game_id = ? AND rp.recorded_at >= ? AND rp.recorded_at < ?`
		args := []any{gameID, spec.Since, until}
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
		if player != "" {
			query += ` AND rp.player_ref = ?`
			args = append(args, player)
		}
		rows, err := s.st.ReadDB().QueryContext(ctx, query, args...)
		if err != nil {
			s.logger.Error("scores raw query", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		type rawScoreRow struct {
			activity, rulesVersion, playerRef, stats, release string
			score                                             sql.NullFloat64
		}
		var rawRows []rawScoreRow
		for rows.Next() {
			var rr rawScoreRow
			if err := rows.Scan(&rr.activity, &rr.rulesVersion, &rr.playerRef, &rr.score, &rr.stats, &rr.release); err != nil {
				rows.Close()
				s.logger.Error("scores raw scan", "err", err)
				writeError(w, http.StatusInternalServerError, "internal_error")
				return
			}
			rawRows = append(rawRows, rr)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			s.logger.Error("scores raw iterate", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		rows.Close()
		for _, rr := range rawRows {
			if release != "" && rr.release != release {
				continue
			}
			acc := getSeries(rr.activity, rr.rulesVersion)
			acc.rowCount++
			if rr.score.Valid {
				acc.scores = append(acc.scores, rr.score.Float64)
				if wantPlayers && rr.playerRef != "" {
					acc.playerScores[rr.playerRef] = append(acc.playerScores[rr.playerRef], rr.score.Float64)
				}
			}
			statsMap := parseStatsJSON(rr.stats)
			for k, v := range statsMap {
				metricName := "stat:" + k
				var val float64
				isFlag := false
				switch x := v.(type) {
				case bool:
					isFlag = true
					if x {
						val = 1
					}
				case float64:
					val = x
					if s.statType(m, rr.activity, k) == "flag" {
						isFlag = true
					}
				default:
					continue
				}
				acc.addStat(metricName, val, isFlag)
				if wantPlayers && rr.playerRef != "" {
					acc.addPlayerStat(rr.playerRef, metricName, val, isFlag)
				}
			}
		}
	} else {
		fromDay := ""
		if !spec.All {
			fromDay = store.DayOf(spec.Since)
		}
		f := aggregate.HistFilter{
			GameID:       gameID,
			Activity:     activityFilter,
			RulesVersion: rulesFilter,
			ServerID:     serverID,
			Release:      release,
			PlayerRef:    player,
			FromDay:      fromDay,
			ToDay:        store.DayOf(nowMS),
			PlayerRows:   wantPlayers,
		}
		rows, err := aggregate.LoadHist(ctx, s.st.ReadDB(), f)
		if err != nil {
			s.logger.Error("scores load hist", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		type aggAcc struct {
			scores  map[int64]*aggregate.Bucket
			stats   map[string]map[int64]*aggregate.Bucket
			players map[string]map[string]map[int64]*aggregate.Bucket
			rows    int64
		}
		accs := map[string]*aggAcc{}
		getAcc := func(key string) *aggAcc {
			a, ok := accs[key]
			if !ok {
				a = &aggAcc{
					scores:  map[int64]*aggregate.Bucket{},
					stats:   map[string]map[int64]*aggregate.Bucket{},
					players: map[string]map[string]map[int64]*aggregate.Bucket{},
				}
				accs[key] = a
			}
			return a
		}
		merge := func(dst map[int64]*aggregate.Bucket, row aggregate.HistRow) {
			aggregate.MergeHist(dst, map[int64]*aggregate.Bucket{
				row.Bucket: {Bucket: row.Bucket, N: row.N, Sum: row.Sum, MinV: row.MinV, MaxV: row.MaxV},
			})
		}
		for _, row := range rows {
			key := row.Activity + "\x00" + row.RulesVersion
			ha := getAcc(key)
			isMain := row.PlayerRef == "" || player != ""
			if isMain {
				ha.rows += row.N
				if row.Metric == "score" {
					merge(ha.scores, row)
				} else {
					mh, ok := ha.stats[row.Metric]
					if !ok {
						mh = map[int64]*aggregate.Bucket{}
						ha.stats[row.Metric] = mh
					}
					merge(mh, row)
				}
			}
			if wantPlayers && row.PlayerRef != "" {
				pm, ok := ha.players[row.PlayerRef]
				if !ok {
					pm = map[string]map[int64]*aggregate.Bucket{}
					ha.players[row.PlayerRef] = pm
				}
				mh, ok := pm[row.Metric]
				if !ok {
					mh = map[int64]*aggregate.Bucket{}
					pm[row.Metric] = mh
				}
				merge(mh, row)
			}
		}
		for key, ha := range accs {
			parts := strings.SplitN(key, "\x00", 2)
			sa := getSeries(parts[0], parts[1])
			sa.rowCount = ha.rows
			if len(ha.scores) > 0 {
				sa.scoreBuckets = aggregate.SortedBuckets(ha.scores)
			}
			for metricName, buckets := range ha.stats {
				sb := aggregate.SortedBuckets(buckets)
				sa.stats[metricName] = bucketStatAcc(sb, s.statTypeFromMetric(m, parts[0], metricName) == "flag")
			}
			for ref, metrics := range ha.players {
				for metricName, buckets := range metrics {
					sb := aggregate.SortedBuckets(buckets)
					if metricName == "score" {
						sa.playerBuckets[ref] = sb
					} else {
						if sa.playerStats[ref] == nil {
							sa.playerStats[ref] = map[string]*statAcc{}
						}
						sa.playerStats[ref][metricName] = bucketStatAcc(sb, s.statTypeFromMetric(m, parts[0], metricName) == "flag")
					}
				}
			}
		}
	}

	source := "raw"
	if useAgg {
		source = "aggregate"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":  gameID,
		"source":   source,
		"identity": identity,
		"series":   buildScoreSeries(series, m, metric, wantPlayers),
	})
}

func (s *Server) statTypeFromMetric(m *manifest.Manifest, activity, metric string) string {
	key := strings.TrimPrefix(metric, "stat:")
	return s.statType(m, activity, key)
}

func buildScoreSeries(series map[string]*scoreSeriesAcc, m *manifest.Manifest, metricFilter string, wantPlayers bool) []map[string]any {
	keys := make([]string, 0, len(series))
	for k := range series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		acc := series[key]
		includeScore := metricFilter == "" || metricFilter == "score"
		metricKey := strings.TrimPrefix(metricFilter, "stat:")
		includeStat := func(metric string) bool {
			if metricFilter == "" {
				return true
			}
			if metricFilter == "score" {
				return false
			}
			return metric == metricFilter || strings.TrimPrefix(metric, "stat:") == metricKey
		}
		sortedScores := sortFloatSlice(acc.scores)
		scoreN := len(sortedScores)
		if len(acc.scoreBuckets) > 0 {
			n, _, _, _, _ := aggregate.HistStats(acc.scoreBuckets)
			scoreN = int(n)
		}
		var scoreOut any
		if includeScore && scoreN > 0 {
			if len(acc.scoreBuckets) > 0 {
				scoreOut = summarizeBucketsOrValues(acc.scoreBuckets, nil)
			} else {
				scoreOut = summarizeBucketsOrValues(nil, sortedScores)
			}
		}
		statKeys := make([]string, 0, len(acc.stats))
		for k := range acc.stats {
			if includeStat(k) {
				statKeys = append(statKeys, k)
			}
		}
		sort.Strings(statKeys)
		statsOut := make([]map[string]any, 0, len(statKeys))
		for _, mk := range statKeys {
			st := acc.stats[mk]
			var summ map[string]any
			if len(st.buckets) > 0 {
				summ = summarizeBucketsOrValues(st.buckets, nil)
			} else {
				summ = summarizeBucketsOrValues(nil, sortFloatSlice(st.values))
			}
			statsOut = append(statsOut, decorateStat(summ, mk, st))
		}
		item := map[string]any{
			"activity":        acc.activity,
			"rules_version":   acc.rulesVersion,
			"score_direction": scoreDirection(m, acc.activity),
			"n":               scoreN,
			"low_sample":      scoreN < 100,
			"score":           scoreOut,
			"stats":           statsOut,
		}
		if wantPlayers && (len(acc.playerScores) > 0 || len(acc.playerBuckets) > 0 || len(acc.playerStats) > 0) {
			refs := map[string]bool{}
			for ref := range acc.playerScores {
				refs[ref] = true
			}
			for ref := range acc.playerBuckets {
				refs[ref] = true
			}
			for ref := range acc.playerStats {
				refs[ref] = true
			}
			sortedRefs := make([]string, 0, len(refs))
			for ref := range refs {
				sortedRefs = append(sortedRefs, ref)
			}
			sort.Strings(sortedRefs)
			playersOut := make([]map[string]any, 0, len(sortedRefs))
			for _, ref := range sortedRefs {
				pOut := map[string]any{"player_ref": ref}
				if pb := acc.playerBuckets[ref]; len(pb) > 0 {
					sm := summarizeBucketsOrValues(pb, nil)
					pOut["n"] = sm["n"]
					pOut["score"] = sm
					pOut["p50"] = sm["p50"]
					pOut["p01"] = sm["p01"]
					pOut["p99"] = sm["p99"]
					pOut["min"] = sm["min"]
					pOut["max"] = sm["max"]
				} else {
					pScores := sortFloatSlice(acc.playerScores[ref])
					pOut["n"] = len(pScores)
					if len(pScores) > 0 {
						sm := summarizeBucketsOrValues(nil, pScores)
						pOut["score"] = sm
						pOut["p50"] = sm["p50"]
						pOut["p01"] = sm["p01"]
						pOut["p99"] = sm["p99"]
						pOut["min"] = sm["min"]
						pOut["max"] = sm["max"]
					} else {
						pOut["score"] = nil
					}
				}
				if pm := acc.playerStats[ref]; len(pm) > 0 {
					statList := make([]map[string]any, 0, len(pm))
					for mk, st := range pm {
						if !includeStat(mk) {
							continue
						}
						var summ map[string]any
						if len(st.buckets) > 0 {
							summ = summarizeBucketsOrValues(st.buckets, nil)
						} else {
							summ = summarizeBucketsOrValues(nil, sortFloatSlice(st.values))
						}
						statList = append(statList, decorateStat(summ, mk, st))
					}
					sort.Slice(statList, func(i, j int) bool {
						return statList[i]["metric"].(string) < statList[j]["metric"].(string)
					})
					pOut["stats"] = statList
				}
				playersOut = append(playersOut, pOut)
			}
			item["players"] = playersOut
		}
		out = append(out, item)
	}
	return out
}

func decorateStat(summ map[string]any, metric string, st *statAcc) map[string]any {
	summ["key"] = strings.TrimPrefix(metric, "stat:")
	summ["metric"] = metric
	if st.isFlag {
		summ["type"] = "flag"
		n, ok := summ["n"].(int64)
		if ok && n > 0 {
			summ["rate"] = st.flagSum / float64(n)
			summ["sum"] = st.flagSum
		} else if ni, ok := summ["n"].(int); ok && ni > 0 {
			summ["rate"] = st.flagSum / float64(ni)
			summ["sum"] = st.flagSum
		}
	} else {
		summ["type"] = "number"
	}
	return summ
}

func summarizeBucketsOrValues(buckets []aggregate.Bucket, sorted []float64) map[string]any {
	if len(buckets) > 0 {
		n, sum, minV, maxV, ok := aggregate.HistStats(buckets)
		if !ok || n == 0 {
			return map[string]any{"n": int64(0)}
		}
		out := map[string]any{
			"n":   n,
			"sum": sum,
			"min": minV,
			"max": maxV,
		}
		for _, pair := range []struct {
			k string
			q float64
		}{{"p01", 0.01}, {"p50", 0.5}, {"p99", 0.99}} {
			v, _ := aggregate.QuantileFromHist(buckets, pair.q)
			out[pair.k] = v
		}
		return out
	}
	if len(sorted) == 0 {
		return map[string]any{"n": 0}
	}
	return summarizeSorted(sorted)
}
