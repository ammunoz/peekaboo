package admin

import (
	"context"
	"database/sql"
	"net/http"
	"sort"
	"strings"

	"github.com/ammunoz/peekaboo/internal/aggregate"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/store"
)

// releaseLabel formats a release as app_version + "+" + build_id matching the
// release key stored on projected rounds/departures/scores.
func releaseLabel(app, build string) string {
	app = strings.TrimSpace(app)
	build = strings.TrimSpace(build)
	if build != "" {
		if app == "" {
			return build
		}
		return app + "+" + build
	}
	return app
}

// releaseMatches reports whether a stored release string belongs to the
// requested full release key (events store app_version only).
func releaseMatches(stored, want string) bool {
	stored = strings.TrimSpace(stored)
	want = strings.TrimSpace(want)
	if stored == "" || want == "" {
		return false
	}
	if stored == want {
		return true
	}
	app := want
	if i := strings.IndexByte(want, '+'); i >= 0 {
		app = want[:i]
	}
	return app != "" && stored == app
}

func releaseAppVersion(release string) string {
	if i := strings.IndexByte(release, '+'); i >= 0 {
		return release[:i]
	}
	return release
}

type releaseAcc struct {
	release    string
	appVersion string
	buildID    string

	serverRuns  int64
	clientRuns  int64
	cleanRuns   int64
	uncleanRuns int64
	clientClean int64
	clientUncl  int64

	errorEvents int64
	groups      map[string]bool
	durSum      float64
	durN        int64
	players     map[string]bool
	firstSeen   int64
	lastSeen    int64
	manifest    string
	isManifest  bool
}

func newReleaseAcc(release string) *releaseAcc {
	return &releaseAcc{release: release, groups: map[string]bool{}, players: map[string]bool{}}
}

func (a *releaseAcc) touch(ts int64) {
	if ts <= 0 {
		return
	}
	if a.firstSeen == 0 || ts < a.firstSeen {
		a.firstSeen = ts
	}
	if ts > a.lastSeen {
		a.lastSeen = ts
	}
}

func (a *releaseAcc) view() map[string]any {
	crashRate := 0.0
	clientTotal := a.clientClean + a.clientUncl
	if clientTotal > 0 {
		crashRate = round2(float64(a.clientUncl) * 100 / float64(clientTotal))
	} else {
		all := a.cleanRuns + a.uncleanRuns
		if all > 0 {
			crashRate = round2(float64(a.uncleanRuns) * 100 / float64(all))
		}
	}
	meanSession := 0.0
	if a.durN > 0 {
		meanSession = round2(a.durSum / float64(a.durN))
	}
	item := map[string]any{
		"release":         a.release,
		"app_version":     a.appVersion,
		"build_id":        a.buildID,
		"manifest_hash":   a.manifest,
		"type":            "release",
		"server_runs":     a.serverRuns,
		"client_runs":     a.clientRuns,
		"clean_runs":      a.cleanRuns,
		"unclean_runs":    a.uncleanRuns,
		"crash_rate":      crashRate,
		"error_events":    a.errorEvents,
		"error_groups":    int64(len(a.groups)),
		"mean_session_ms": meanSession,
		"active_players":  int64(len(a.players)),
		"first_seen":      a.firstSeen,
		"last_seen":       a.lastSeen,
	}
	if a.isManifest {
		item["type"] = "manifest"
		item["app_version"] = ""
		item["build_id"] = ""
	}
	return item
}

// collectReleasesRaw builds release summaries from raw runs/errors/players.
func (s *Server) collectReleasesRaw(ctx context.Context, gameID, serverID string, spec rangeSpec, nowMS int64) (map[string]*releaseAcc, error) {
	accs := map[string]*releaseAcc{}
	find := func(release string) *releaseAcc {
		if a, ok := accs[release]; ok {
			return a
		}
		a := newReleaseAcc(release)
		accs[release] = a
		return a
	}
	// Runs.
	q := `SELECT app_version, build_id, kind, clean, started_at, ended_at
		FROM runs WHERE game_id = ? AND started_at >= ? AND started_at < ?`
	args := []any{gameID, spec.Since, nowMS + 1}
	if serverID != "" {
		q += ` AND server_id = ?`
		args = append(args, serverID)
	}
	rows, err := s.st.ReadDB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var app, build, kind string
		var clean int
		var started int64
		var ended sql.NullInt64
		if err := rows.Scan(&app, &build, &kind, &clean, &started, &ended); err != nil {
			rows.Close()
			return nil, err
		}
		rel := releaseLabel(app, build)
		if rel == "" {
			continue
		}
		a := find(rel)
		if a.appVersion == "" {
			a.appVersion = strings.TrimSpace(app)
		}
		if a.buildID == "" {
			a.buildID = strings.TrimSpace(build)
		}
		if kind == "client" {
			a.clientRuns++
			if clean != 0 {
				a.clientClean++
			} else if ended.Valid {
				a.clientUncl++
			}
		} else {
			a.serverRuns++
		}
		if clean != 0 {
			a.cleanRuns++
		} else if ended.Valid {
			a.uncleanRuns++
		}
		if ended.Valid && ended.Int64 >= started {
			a.durSum += float64(ended.Int64 - started)
			a.durN++
		}
		a.touch(started)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// Error events by release.
	eq := `SELECT release, group_id, count(*) FROM error_events
		WHERE game_id = ? AND at >= ? AND at < ?`
	eargs := []any{gameID, spec.Since, nowMS + 1}
	if serverID != "" {
		eq += ` AND server_id = ?`
		eargs = append(eargs, serverID)
	}
	eq += ` GROUP BY release, group_id`
	erows, err := s.st.ReadDB().QueryContext(ctx, eq, eargs...)
	if err != nil {
		return nil, err
	}
	for erows.Next() {
		var rel, gid string
		var n int64
		if err := erows.Scan(&rel, &gid, &n); err != nil {
			erows.Close()
			return nil, err
		}
		if rel == "" {
			continue
		}
		a := accs[rel]
		if a == nil {
			// Match an app_version-only release to a unique full release.
			var match *releaseAcc
			count := 0
			for _, cand := range accs {
				if cand.appVersion == rel {
					match = cand
					count++
				}
			}
			if count == 1 {
				a = match
			} else {
				a = find(rel)
				a.appVersion = rel
			}
		}
		a.errorEvents += n
		a.groups[gid] = true
	}
	if err := erows.Err(); err != nil {
		erows.Close()
		return nil, err
	}
	erows.Close()

	// Active players from round_players joined to rounds.
	pq := `SELECT COALESCE(r.release, ''), rp.player_ref
		FROM round_players rp
		LEFT JOIN rounds r ON r.game_id = rp.game_id AND r.server_id = rp.server_id
			AND r.match_id = rp.match_id AND r.round = rp.round
		WHERE rp.game_id = ? AND rp.recorded_at >= ? AND rp.recorded_at < ? AND rp.player_ref != ''`
	pargs := []any{gameID, spec.Since, nowMS + 1}
	if serverID != "" {
		pq += ` AND rp.server_id = ?`
		pargs = append(pargs, serverID)
	}
	prows, err := s.st.ReadDB().QueryContext(ctx, pq, pargs...)
	if err == nil {
		for prows.Next() {
			var rel, ref string
			if err := prows.Scan(&rel, &ref); err != nil {
				continue
			}
			if a := accs[rel]; a != nil {
				if ref != "" {
					a.players[ref] = true
				}
			} else {
				for _, cand := range accs {
					if cand.appVersion == rel && rel != "" {
						cand.players[ref] = true
						break
					}
				}
			}
		}
		prows.Close()
	}

	// Active players from events (app_version release).
	vq := `SELECT release, player_ref FROM events
		WHERE game_id = ? AND occurred_at >= ? AND occurred_at < ? AND player_ref != ''`
	vargs := []any{gameID, spec.Since, nowMS + 1}
	if serverID != "" {
		vq += ` AND server_id = ?`
		vargs = append(vargs, serverID)
	}
	vrows, err := s.st.ReadDB().QueryContext(ctx, vq, vargs...)
	if err == nil {
		for vrows.Next() {
			var rel, ref string
			if err := vrows.Scan(&rel, &ref); err != nil {
				continue
			}
			if rel == "" || ref == "" {
				continue
			}
			if a := accs[rel]; a != nil {
				a.players[ref] = true
				continue
			}
			for _, cand := range accs {
				if cand.appVersion == rel {
					cand.players[ref] = true
				}
			}
		}
		vrows.Close()
	}
	return accs, nil
}

// collectReleasesAgg builds release summaries from aggregate tables for long
// ranges (runs/errors have no release dimension in aggregates).
func (s *Server) collectReleasesAgg(ctx context.Context, gameID, serverID string, spec rangeSpec, nowMS int64) (map[string]*releaseAcc, error) {
	accs := map[string]*releaseAcc{}
	find := func(release string) *releaseAcc {
		if a, ok := accs[release]; ok {
			return a
		}
		a := newReleaseAcc(release)
		a.appVersion = releaseAppVersion(release)
		accs[release] = a
		return a
	}
	fromDay := ""
	if !spec.All {
		fromDay = store.DayOf(spec.Since)
	}
	toDay := store.DayOf(nowMS)
	counts, err := aggregate.LoadCounts(ctx, s.st.ReadDB(), aggregate.CountFilter{
		GameID: gameID, ServerID: serverID, FromDay: fromDay, ToDay: toDay,
	})
	if err != nil {
		return nil, err
	}
	for _, row := range counts {
		if row.Release == "" {
			continue
		}
		// Aggregate rollups cannot attribute runs to a release (the runs
		// family has no release key), so release counts are left at zero
		// rather than misreporting another family's count as runs.
		switch row.Family {
		case "rounds", "active", "participation", "departure":
			find(row.Release)
		}
	}
	hist, err := aggregate.LoadHist(ctx, s.st.ReadDB(), aggregate.HistFilter{
		GameID: gameID, ServerID: serverID, Metric: "score",
		FromDay: fromDay, ToDay: toDay,
	})
	if err != nil {
		return nil, err
	}
	for _, row := range hist {
		if row.Release != "" {
			find(row.Release)
		}
	}
	return accs, nil
}

func (s *Server) addManifestReleases(ctx context.Context, gameID string, spec rangeSpec, game *store.Game, accs map[string]*releaseAcc) {
	// Manifest versions are always listed (they are few and versioning is
	// independent of the run/metric range).
	q := `SELECT hash, registered_at FROM manifests WHERE game_id = ? ORDER BY registered_at DESC`
	rows, err := s.st.ReadDB().QueryContext(ctx, q, gameID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var hash string
		var reg int64
		if err := rows.Scan(&hash, &reg); err != nil {
			continue
		}
		a := newReleaseAcc(hash)
		a.manifest = hash
		a.isManifest = true
		a.firstSeen = reg
		a.lastSeen = reg
		accs["manifest:"+hash] = a
	}
}

func (s *Server) releaseUseAgg(ctx context.Context, gameID string, spec rangeSpec) (bool, error) {
	if !spec.All {
		return rawOrAgg(spec, s.rawDays), nil
	}
	oldest, ok, err := s.st.EarliestRunStart(ctx, gameID)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	return s.nowMS()-oldest > int64(s.rawDays)*24*60*60*1000, nil
}

func (s *Server) releaseList(ctx context.Context, gameID, serverID string, spec rangeSpec, nowMS int64, game *store.Game) ([]*releaseAcc, string, error) {
	useAgg, err := s.releaseUseAgg(ctx, gameID, spec)
	if err != nil {
		return nil, "raw", err
	}
	source := "raw"
	var accs map[string]*releaseAcc
	if useAgg {
		source = "aggregate"
		accs, err = s.collectReleasesAgg(ctx, gameID, serverID, spec, nowMS)
	} else {
		accs, err = s.collectReleasesRaw(ctx, gameID, serverID, spec, nowMS)
	}
	if err != nil {
		return nil, source, err
	}
	if game != nil {
		s.addManifestReleases(ctx, gameID, spec, game, accs)
	}
	list := make([]*releaseAcc, 0, len(accs))
	for _, a := range accs {
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].lastSeen != list[j].lastSeen {
			return list[i].lastSeen > list[j].lastSeen
		}
		return list[i].release < list[j].release
	})
	return list, source, nil
}

func (s *Server) handleReleases(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "releases.list"); !ok {
		return
	}
	spec, ok := s.parseRangeOr400(w, r, "30d")
	if !ok {
		return
	}
	ctx := r.Context()
	game, err := s.st.GetGame(ctx, gameID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	serverID := strings.TrimSpace(r.URL.Query().Get("server"))
	list, source, err := s.releaseList(ctx, gameID, serverID, spec, s.nowMS(), game)
	if err != nil {
		s.logger.Error("list releases", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		out = append(out, a.view())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":  gameID,
		"source":   source,
		"range":    spec.Raw,
		"server":   serverID,
		"releases": out,
	})
}

func (s *Server) handleReleaseCompare(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	gameID := r.PathValue("g")
	if _, ok := s.authorizeGame(w, r, p, gameID, config.RoleViewer, "releases.compare"); !ok {
		return
	}
	spec, ok := s.parseRangeOr400(w, r, "30d")
	if !ok {
		return
	}
	q := r.URL.Query()
	release := strings.TrimSpace(q.Get("release"))
	baseline := strings.TrimSpace(q.Get("baseline"))
	if release == "" || baseline == "" {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	serverID := strings.TrimSpace(q.Get("server"))
	ctx := r.Context()
	game, err := s.st.GetGame(ctx, gameID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	m := s.moduleManifest(ctx, *game)
	nowMS := s.nowMS()
	list, source, err := s.releaseList(ctx, gameID, serverID, spec, nowMS, game)
	if err != nil {
		s.logger.Error("release compare", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	accByRelease := map[string]*releaseAcc{}
	for _, a := range list {
		accByRelease[a.release] = a
	}
	getAcc := func(rel string) *releaseAcc {
		if a := accByRelease[rel]; a != nil {
			return a
		}
		a := newReleaseAcc(rel)
		a.appVersion = releaseAppVersion(rel)
		return a
	}
	useAgg := source == "aggregate"
	relAcc, baseAcc := getAcc(release), getAcc(baseline)

	detail := func(rel string) map[string]any {
		a := getAcc(rel)
		d := a.view()
		if m != nil && m.HasCapability("scores") {
			scores, err := s.releaseScores(ctx, gameID, serverID, spec, rel, m, useAgg, nowMS)
			if err == nil {
				d["scores"] = scores
			} else {
				d["scores"] = []map[string]any{}
			}
		}
		if m != nil && m.HasCapability("participation") {
			part, err := s.releaseParticipation(ctx, gameID, serverID, spec, rel, useAgg, nowMS)
			if err == nil {
				d["participation"] = part
			} else {
				d["participation"] = map[string]any{}
			}
		}
		if m != nil && m.HasCapability("players") {
			funnel, err := s.releaseFunnel(ctx, gameID, serverID, spec, rel, m, nowMS)
			if err == nil {
				d["engagement"] = funnel
			} else {
				d["engagement"] = []map[string]any{}
			}
		}
		return d
	}
	relDetail := detail(release)
	baseDetail := detail(baseline)

	comparison := map[string]any{
		"core": map[string]any{
			"release":  relAcc.view(),
			"baseline": baseAcc.view(),
		},
		"crashes": map[string]any{
			"release": map[string]any{
				"server_runs":  relAcc.serverRuns,
				"client_runs":  relAcc.clientRuns,
				"clean_runs":   relAcc.cleanRuns,
				"unclean_runs": relAcc.uncleanRuns,
				"crash_rate":   relAcc.view()["crash_rate"],
			},
			"baseline": map[string]any{
				"server_runs":  baseAcc.serverRuns,
				"client_runs":  baseAcc.clientRuns,
				"clean_runs":   baseAcc.cleanRuns,
				"unclean_runs": baseAcc.uncleanRuns,
				"crash_rate":   baseAcc.view()["crash_rate"],
			},
		},
		"errors": map[string]any{
			"release": map[string]any{
				"error_events": relAcc.errorEvents,
				"error_groups": int64(len(relAcc.groups)),
			},
			"baseline": map[string]any{
				"error_events": baseAcc.errorEvents,
				"error_groups": int64(len(baseAcc.groups)),
			},
		},
	}
	if m != nil && m.HasCapability("scores") {
		relScores, _ := relDetail["scores"].([]map[string]any)
		baseScores, _ := baseDetail["scores"].([]map[string]any)
		comparison["scores"] = compareScores(relScores, baseScores)
	}
	if m != nil && m.HasCapability("participation") {
		comparison["participation"] = map[string]any{
			"release":  relDetail["participation"],
			"baseline": baseDetail["participation"],
		}
	}
	if m != nil && m.HasCapability("players") {
		relF, _ := relDetail["engagement"].([]map[string]any)
		baseF, _ := baseDetail["engagement"].([]map[string]any)
		comparison["engagement"] = compareFunnel(relF, baseF)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"game_id":  gameID,
		"source":   source,
		"range":    spec.Raw,
		"server":   serverID,
		"release":  release,
		"baseline": baseline,
		"releases": map[string]any{
			release:  relDetail,
			baseline: baseDetail,
		},
		"comparison": comparison,
	})
}

func compareScores(rel, base []map[string]any) []map[string]any {
	out := []map[string]any{}
	idx := map[string]map[string]any{}
	for _, r := range rel {
		key := r["activity"].(string) + "\x00" + r["rules_version"].(string)
		idx[key] = r
	}
	seen := map[string]bool{}
	add := func(key, activity, rv string) {
		if seen[key] {
			return
		}
		seen[key] = true
		r := idx[key]
		var b map[string]any
		for _, x := range base {
			if x["activity"].(string)+"\x00"+x["rules_version"].(string) == key {
				b = x
				break
			}
		}
		pick := func(m map[string]any) map[string]any {
			if m == nil {
				return map[string]any{"n": 0, "p01": nil, "p50": nil, "p99": nil}
			}
			return map[string]any{
				"n": m["n"], "p01": m["p01"], "p50": m["p50"], "p99": m["p99"],
				"score_direction": m["score_direction"],
			}
		}
		out = append(out, map[string]any{
			"activity":      activity,
			"rules_version": rv,
			"release":       pick(r),
			"baseline":      pick(b),
		})
	}
	for _, r := range rel {
		add(r["activity"].(string)+"\x00"+r["rules_version"].(string), r["activity"].(string), r["rules_version"].(string))
	}
	for _, b := range base {
		add(b["activity"].(string)+"\x00"+b["rules_version"].(string), b["activity"].(string), b["rules_version"].(string))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["activity"].(string) < out[j]["activity"].(string)
	})
	return out
}

func compareFunnel(rel, base []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(rel))
	baseByStep := map[string]map[string]any{}
	for _, b := range base {
		baseByStep[b["step"].(string)] = b
	}
	for _, r := range rel {
		step := r["step"].(string)
		out = append(out, map[string]any{
			"step":     step,
			"release":  map[string]any{"count": r["count"], "conversion": r["conversion"]},
			"baseline": map[string]any{"count": envCount(baseByStep[step]), "conversion": envConversion(baseByStep[step])},
		})
	}
	return out
}

func envCount(m map[string]any) any {
	if m == nil {
		return int64(0)
	}
	return m["count"]
}

func envConversion(m map[string]any) any {
	if m == nil {
		return 0.0
	}
	return m["conversion"]
}

// releaseScores returns [activity, rules_version] score summaries for release.
func (s *Server) releaseScores(ctx context.Context, gameID, serverID string, spec rangeSpec, release string, m *manifest.Manifest, useAgg bool, nowMS int64) ([]map[string]any, error) {
	type sacc struct {
		activity, rv string
		values       []float64
		buckets      map[int64]*aggregate.Bucket
	}
	accs := map[string]*sacc{}
	get := func(act, rv string) *sacc {
		key := act + "\x00" + rv
		a, ok := accs[key]
		if !ok {
			a = &sacc{activity: act, rv: rv}
			accs[key] = a
		}
		return a
	}
	if !useAgg {
		q := `SELECT rp.activity, rp.rules_version, rp.score,
			COALESCE(r.release, COALESCE((
				SELECT e.release FROM events e
				WHERE e.game_id = rp.game_id AND e.server_id = rp.server_id
				  AND e.name = 'scores.recorded' AND e.occurred_at = rp.recorded_at
				  AND e.activity = rp.activity
				LIMIT 1), '')) AS release
			FROM round_players rp
			LEFT JOIN rounds r ON r.game_id = rp.game_id AND r.server_id = rp.server_id
				AND r.match_id = rp.match_id AND r.round = rp.round
			WHERE rp.game_id = ? AND rp.recorded_at >= ? AND rp.recorded_at < ? AND rp.score IS NOT NULL`
		args := []any{gameID, spec.Since, nowMS + 1}
		if serverID != "" {
			q += ` AND rp.server_id = ?`
			args = append(args, serverID)
		}
		rows, err := s.st.ReadDB().QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var act, rv, rel string
			var score float64
			if err := rows.Scan(&act, &rv, &score, &rel); err != nil {
				return nil, err
			}
			if !releaseMatches(rel, release) {
				continue
			}
			a := get(act, rv)
			a.values = append(a.values, score)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	} else {
		fromDay := ""
		if !spec.All {
			fromDay = store.DayOf(spec.Since)
		}
		rows, err := aggregate.LoadHist(ctx, s.st.ReadDB(), aggregate.HistFilter{
			GameID: gameID, ServerID: serverID, Metric: "score",
			FromDay: fromDay, ToDay: store.DayOf(nowMS),
		})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if !releaseMatches(row.Release, release) {
				continue
			}
			a := get(row.Activity, row.RulesVersion)
			if a.buckets == nil {
				a.buckets = map[int64]*aggregate.Bucket{}
			}
			aggregate.MergeHist(a.buckets, map[int64]*aggregate.Bucket{
				row.Bucket: {Bucket: row.Bucket, N: row.N, Sum: row.Sum, MinV: row.MinV, MaxV: row.MaxV},
			})
		}
	}
	keys := make([]string, 0, len(accs))
	for k := range accs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		a := accs[k]
		item := map[string]any{
			"activity":        a.activity,
			"rules_version":   a.rv,
			"score_direction": scoreDirection(m, a.activity),
		}
		if len(a.buckets) > 0 {
			vals := aggregate.SortedBuckets(a.buckets)
			sm := summarizeBucketsOrValues(vals, nil)
			for _, f := range []string{"n", "p01", "p50", "p99", "min", "max"} {
				item[f] = sm[f]
			}
			if n, ok := sm["n"].(int64); ok {
				item["low_sample"] = n < 100
			} else {
				item["low_sample"] = true
			}
		} else {
			sorted := sortFloatSlice(a.values)
			sm := summarizeSorted(sorted)
			for _, f := range []string{"n", "p01", "p50", "p99", "min", "max"} {
				item[f] = sm[f]
			}
			item["low_sample"] = len(sorted) < 100
		}
		out = append(out, item)
	}
	return out, nil
}

var releaseParticipationStatuses = []string{"active", "partly_active", "idle", "no_chance", "disconnected", "not_reported"}

func (s *Server) releaseParticipation(ctx context.Context, gameID, serverID string, spec rangeSpec, release string, useAgg bool, nowMS int64) (map[string]any, error) {
	counts := map[string]int64{}
	var total int64
	byAct := map[string]map[string]int64{}
	byActMeta := map[string][2]string{}
	add := func(activity, rv, status string) {
		if status == "" {
			status = "not_reported"
		}
		counts[status]++
		total++
		key := activity + "\x00" + rv
		if byAct[key] == nil {
			byAct[key] = map[string]int64{}
			byActMeta[key] = [2]string{activity, rv}
		}
		byAct[key][status]++
	}
	if !useAgg {
		q := `SELECT rp.status, rp.activity, rp.rules_version, COALESCE(r.release, '') AS release
			FROM round_players rp
			LEFT JOIN rounds r ON r.game_id = rp.game_id AND r.server_id = rp.server_id
				AND r.match_id = rp.match_id AND r.round = rp.round
			WHERE rp.game_id = ? AND rp.recorded_at >= ? AND rp.recorded_at < ?`
		args := []any{gameID, spec.Since, nowMS + 1}
		if serverID != "" {
			q += ` AND rp.server_id = ?`
			args = append(args, serverID)
		}
		rows, err := s.st.ReadDB().QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var status, act, rv, rel string
			if err := rows.Scan(&status, &act, &rv, &rel); err != nil {
				return nil, err
			}
			if !releaseMatches(rel, release) {
				continue
			}
			add(act, rv, status)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	} else {
		fromDay := ""
		if !spec.All {
			fromDay = store.DayOf(spec.Since)
		}
		rows, err := aggregate.LoadCounts(ctx, s.st.ReadDB(), aggregate.CountFilter{
			GameID: gameID, ServerID: serverID, Family: "participation",
			FromDay: fromDay, ToDay: store.DayOf(nowMS),
		})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if !releaseMatches(row.Release, release) {
				continue
			}
			for i := int64(0); i < row.N; i++ {
				add(row.Activity, row.RulesVersion, row.K1)
			}
		}
	}
	pctMap := func(c map[string]int64, tot int64) map[string]float64 {
		out := map[string]float64{}
		for _, st := range releaseParticipationStatuses {
			out[st] = pct(c[st], tot)
		}
		return out
	}
	keys := make([]string, 0, len(byAct))
	for k := range byAct {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	acts := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		c := map[string]int64{}
		var tot int64
		for _, st := range releaseParticipationStatuses {
			c[st] = byAct[k][st]
			tot += byAct[k][st]
		}
		for st, n := range byAct[k] {
			if c[st] == 0 && n > 0 {
				c[st] = n
			}
		}
		meta := byActMeta[k]
		acts = append(acts, map[string]any{
			"activity": meta[0], "rules_version": meta[1], "n": tot,
			"counts": c, "percentages": pctMap(c, tot),
		})
	}
	fullCounts := map[string]int64{}
	for _, st := range releaseParticipationStatuses {
		fullCounts[st] = counts[st]
	}
	return map[string]any{
		"total":       total,
		"counts":      fullCounts,
		"percentages": pctMap(counts, total),
		"by_activity": acts,
	}, nil
}

func (s *Server) releaseFunnel(ctx context.Context, gameID, serverID string, spec rangeSpec, release string, m *manifest.Manifest, nowMS int64) ([]map[string]any, error) {
	var steps []string
	if m != nil && m.Client != nil && len(m.Client.Funnel) > 0 {
		steps = m.Client.Funnel
	} else {
		steps = []string{"match.started", "player.joined", "round.started", "round.finished", "match.ended"}
	}
	counts := map[string]int64{}
	if m != nil && m.Client != nil && len(m.Client.Funnel) > 0 {
		q := `SELECT release, payload FROM events
			WHERE game_id = ? AND name IN ('client.funnel_step', 'funnel_step')
			  AND occurred_at >= ? AND occurred_at < ?`
		args := []any{gameID, spec.Since, nowMS + 1}
		if serverID != "" {
			q += ` AND server_id = ?`
			args = append(args, serverID)
		}
		rows, err := s.st.ReadDB().QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var rel, payload string
			if err := rows.Scan(&rel, &payload); err != nil {
				continue
			}
			if !releaseMatches(rel, release) {
				continue
			}
			if step := extractStep(payload); step != "" {
				counts[step]++
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	} else {
		q := `SELECT name, release, count(*) FROM events
			WHERE game_id = ? AND occurred_at >= ? AND occurred_at < ?
			  AND name IN ('match.started','player.joined','round.started','round.finished','match.ended')`
		args := []any{gameID, spec.Since, nowMS + 1}
		if serverID != "" {
			q += ` AND server_id = ?`
			args = append(args, serverID)
		}
		q += ` GROUP BY name, release`
		rows, err := s.st.ReadDB().QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var name, rel string
			var n int64
			if err := rows.Scan(&name, &rel, &n); err != nil {
				continue
			}
			if !releaseMatches(rel, release) {
				continue
			}
			counts[name] += n
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	var first int64
	out := make([]map[string]any, 0, len(steps))
	for i, step := range steps {
		c := counts[step]
		if i == 0 {
			first = c
		}
		conv := 0.0
		if first > 0 {
			conv = round2(float64(c) * 100 / float64(first))
		}
		out = append(out, map[string]any{"step": step, "count": c, "conversion": conv})
	}
	return out, nil
}
