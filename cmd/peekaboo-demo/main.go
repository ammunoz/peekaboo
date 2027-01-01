// Command peekaboo-demo seeds a fresh database with synthetic demo history.
//
// It is a development-only tool: it writes directly through internal/store
// (bypassing ingest age limits) into an already registered game and server.
// Activities, events, metrics and feedback forms all come from the manifest
// file, so nothing about any particular game is hardcoded here.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/aggregate"
	"github.com/ammunoz/peekaboo/internal/audit"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/project"
	"github.com/ammunoz/peekaboo/internal/store"
)

const (
	demoActor      = "demo-seeder"
	demoRole       = "demo"
	demoBuild      = "demo"
	demoDays       = 30
	demoFeedbackN  = 200
	defaultSeed    = 1
	eventBatchSize = 200
	dayMS          = int64(24 * 60 * 60 * 1000)
)

const seedTimeout = 2 * time.Minute

type opts struct {
	DBPath       string
	ManifestPath string
	GameID       string
	ServerID     string
	Now          func() time.Time
	RandSeed     int64
}

type releaseInfo struct {
	appVersion string
	buildID    string
	tag        string
}

var demoReleases = []releaseInfo{
	{appVersion: "1.0.0", buildID: demoBuild, tag: "1.0.0+" + demoBuild},
	{appVersion: "1.1.0", buildID: demoBuild, tag: "1.1.0+" + demoBuild},
	{appVersion: "1.2.0", buildID: demoBuild, tag: "1.2.0+" + demoBuild},
}

type bucketPlan struct {
	idx      int
	startMS  int64
	endMS    int64
	runID    string
	runStart int64
	runEnd   int64
	rel      releaseInfo
	crashed  bool
}

type matchAnchor struct {
	runID        string
	runStart     int64
	runEnd       int64
	release      string
	platform     string
	roomID       string
	matchID      string
	lastRound    int
	lastActivity string
	players      []string
	endAt        int64
}

type seeder struct {
	ctx            context.Context
	st             *store.Store
	gameID         string
	serverID       string
	clientServerID string
	manifestHash   string
	m              *manifest.Manifest
	nowMS          int64
	rng            *rand.Rand
	days           map[string]int64
	clientDays     map[string]int64
	events         []store.Event
	anchors        []matchAnchor
	buckets        map[int]bucketPlan
	players        []string
}

func main() {
	dbPath := flag.String("db", "", "path to the Peekaboo SQLite database (required)")
	manifestPath := flag.String("manifest", "", "path to peekaboo.json (required)")
	gameID := flag.String("game", "", "registered game id (required)")
	serverID := flag.String("server", "", "registered server id (required)")
	flag.Parse()

	err := run(opts{
		DBPath:       *dbPath,
		ManifestPath: *manifestPath,
		GameID:       *gameID,
		ServerID:     *serverID,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "peekaboo-demo: %v\n", err)
		os.Exit(1)
	}
}

func run(o opts) error {
	if strings.TrimSpace(o.GameID) == "" {
		return errors.New("--game is required")
	}
	if strings.TrimSpace(o.ServerID) == "" {
		return errors.New("--server is required")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.RandSeed == 0 {
		o.RandSeed = defaultSeed
	}
	if strings.TrimSpace(o.DBPath) == "" {
		return errors.New("--db is required")
	}
	if strings.TrimSpace(o.ManifestPath) == "" {
		return errors.New("--manifest is required")
	}

	raw, err := os.ReadFile(o.ManifestPath)
	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}
	m, err := manifest.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse manifest: %w", err)
	}
	if m.GameID != o.GameID {
		return fmt.Errorf("manifest game_id %q does not match --game %q", m.GameID, o.GameID)
	}
	if len(m.Activities) == 0 {
		return fmt.Errorf("manifest %s declares no activities to seed", o.ManifestPath)
	}
	manifestHash, err := manifest.Hash(raw)
	if err != nil {
		return fmt.Errorf("hash manifest: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), seedTimeout)
	defer cancel()
	st, err := store.Open(o.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	if err := ensureEmpty(ctx, st); err != nil {
		return err
	}

	g, err := st.GetGame(ctx, o.GameID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("game %q is not registered; run `peekaboo game add` first", o.GameID)
		}
		return fmt.Errorf("get game: %w", err)
	}
	if strings.TrimSpace(g.CurrentManifestHash) == "" || g.CurrentManifestHash != manifestHash {
		return fmt.Errorf("manifest %s does not match the current manifest for game %q; run `peekaboo manifest add` first", o.ManifestPath, o.GameID)
	}
	if _, err := st.GetServer(ctx, o.GameID, o.ServerID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("server %q is not registered for game %q; run `peekaboo server add` first", o.ServerID, o.GameID)
		}
		return fmt.Errorf("get server: %w", err)
	}

	for _, f := range m.Feedback {
		_, defHash, err := manifest.FeedbackDefinition(f)
		if err != nil {
			return fmt.Errorf("feedback form %q: %w", f.ID, err)
		}
		row, err := st.GetFeedbackForm(ctx, o.GameID, f.ID, f.Version)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("feedback form %q version %d is not registered for game %q; run `peekaboo manifest add` first", f.ID, f.Version, o.GameID)
			}
			return fmt.Errorf("get feedback form %q: %w", f.ID, err)
		}
		if row.Hash != defHash {
			return fmt.Errorf("feedback form %q version %d is registered with a different definition", f.ID, f.Version)
		}
	}

	s := &seeder{
		ctx:          ctx,
		st:           st,
		gameID:       o.GameID,
		serverID:     o.ServerID,
		manifestHash: manifestHash,
		m:            m,
		nowMS:        o.Now().UnixMilli(),
		rng:          rand.New(rand.NewSource(o.RandSeed)),
		days:         map[string]int64{},
		clientDays:   map[string]int64{},
		buckets:      map[int]bucketPlan{},
		players:      make([]string, 10),
	}
	for i := range s.players {
		s.players[i] = fmt.Sprintf("player-%02d", i+1)
	}

	// Seed optional client runs only when a client-kind server row already
	// exists. The seeder never creates server rows.
	if client, err := st.GetServer(ctx, o.GameID, "client"); err == nil && client.Kind == "client" {
		s.clientServerID = "client"
	}

	if err := s.seedAll(); err != nil {
		return err
	}
	return nil
}

func ensureEmpty(ctx context.Context, st *store.Store) error {
	for _, table := range []string{
		"events", "runs", "samples", "feedback_responses",
		"feedback_prompts", "error_groups", "error_events",
		"installs", "install_days",
	} {
		var n int64
		if err := st.ReadDB().QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			return fmt.Errorf("count %s: %w", table, err)
		}
		if n > 0 {
			return fmt.Errorf("refusing to seed: database already contains %d row(s) in %s; use a fresh database", n, table)
		}
	}
	return nil
}

func releaseIndex(bucketIdx int) int {
	switch {
	case bucketIdx >= 20:
		return 0
	case bucketIdx >= 10:
		return 1
	default:
		return 2
	}
}

func (s *seeder) markDay(ts int64) {
	day := store.DayOf(ts)
	if _, ok := s.days[day]; !ok {
		s.days[day] = ts
	}
}

func (s *seeder) markClientDay(ts int64) {
	day := store.DayOf(ts)
	if _, ok := s.clientDays[day]; !ok {
		s.clientDays[day] = ts
	}
}

func (s *seeder) seedAll() error {
	for i := demoDays - 1; i >= 0; i-- {
		if err := s.seedBucket(i); err != nil {
			return err
		}
	}
	if s.clientServerID != "" {
		if err := s.seedClientRuns(); err != nil {
			return err
		}
	}
	if err := s.seedErrors(); err != nil {
		return err
	}
	if err := s.seedFeedback(); err != nil {
		return err
	}
	if err := s.seedAudit(); err != nil {
		return err
	}
	for _, ts := range s.days {
		if err := s.st.MarkDirty(s.ctx, s.gameID, s.serverID, ts); err != nil {
			return err
		}
	}
	if s.clientServerID != "" {
		for _, ts := range s.clientDays {
			if err := s.st.MarkDirty(s.ctx, s.gameID, s.clientServerID, ts); err != nil {
				return err
			}
		}
	}
	if _, err := aggregate.RecomputeDirty(s.ctx, s.st, s.nowMS); err != nil {
		return fmt.Errorf("recompute aggregates: %w", err)
	}
	recent := s.nowMS - 60*1000
	if recent < 0 {
		recent = 0
	}
	if err := s.st.TouchServer(s.ctx, s.gameID, s.serverID, recent); err != nil {
		return fmt.Errorf("touch server: %w", err)
	}
	return nil
}

func (s *seeder) seedBucket(i int) error {
	bucketEnd := s.nowMS - int64(i)*dayMS
	bucketStart := bucketEnd - dayMS
	rel := demoReleases[releaseIndex(i)]

	runStart := bucketStart + 5*60*1000
	runEnd := bucketEnd - 10*60*1000
	crashed := i == 5 || i == 16
	if crashed {
		runEnd = runStart + 14*60*60*1000
		if runEnd > bucketEnd-10*60*1000 {
			runEnd = bucketEnd - 10*60*1000
		}
	}
	endReason := "stopped"
	clean := true
	if crashed {
		endReason = "crashed"
		clean = false
	} else if i == 24 {
		endReason = "unknown"
		clean = false
	}
	runID := fmt.Sprintf("demo-srun-%02d", i)
	if err := s.st.UpsertRun(s.ctx, store.Run{
		GameID:       s.gameID,
		ServerID:     s.serverID,
		RunID:        runID,
		Kind:         "server",
		AppVersion:   rel.appVersion,
		BuildID:      rel.buildID,
		Platform:     "linux",
		ManifestHash: s.manifestHash,
		StartedAt:    runStart,
	}); err != nil {
		return err
	}
	if err := s.st.EndRun(s.ctx, s.gameID, s.serverID, runID, runEnd, endReason, clean); err != nil {
		return err
	}
	s.markDay(runStart)
	s.markDay(runEnd)
	s.buckets[i] = bucketPlan{
		idx: i, startMS: bucketStart, endMS: bucketEnd,
		runID: runID, runStart: runStart, runEnd: runEnd,
		rel: rel, crashed: crashed,
	}

	if err := s.seedSamples(i, runID, runStart, runEnd); err != nil {
		return err
	}

	freeStart := runStart + 10*60*1000
	freeEnd := runEnd - 20*60*1000
	if freeEnd <= freeStart {
		freeEnd = runEnd - 60*1000
	}
	numMatches := 2 + s.rng.Intn(3)
	span := freeEnd - freeStart
	if span <= 0 {
		numMatches = 0
	}
	slot := int64(0)
	if numMatches > 0 {
		slot = span / int64(numMatches)
	}
	for mIdx := 0; mIdx < numMatches; mIdx++ {
		matchStart := freeStart + slot*int64(mIdx)
		if slot > 10*60*1000 {
			matchStart += s.rng.Int63n(slot / 2)
		}
		bp := s.buckets[i]
		if err := s.seedMatch(bp, mIdx, matchStart); err != nil {
			return err
		}
	}
	return s.flushEvents()
}

// seedClientRuns seeds a synthetic client audience over roughly 60 days:
// a spread of installs per platform and release, client runs, frame-rate
// samples (with a share of slow installs under 30 FPS) and install touches.
func (s *seeder) seedClientRuns() error {
	const (
		days         = 60
		installCount = 24
	)
	platforms := []string{"windows", "linux", "macos"}
	round2 := func(v float64) float64 {
		return float64(int(v*100+0.5)) / 100
	}
	for dayOffset := days - 1; dayOffset >= 0; dayOffset-- {
		bucketEnd := s.nowMS - int64(dayOffset)*dayMS
		bucketStart := bucketEnd - dayMS
		rel := demoReleases[releaseIndex(dayOffset)]
		for n := 1; n <= installCount; n++ {
			firstOffset := ((installCount - n) * (days - 1)) / (installCount - 1)
			if dayOffset > firstOffset {
				continue
			}
			// Every install reports on its first day; later days are sparse so
			// the daily chart has returning installs without a flat line.
			if dayOffset < firstOffset && s.rng.Intn(100) >= 35 {
				continue
			}
			platform := platforms[(n-1)%len(platforms)]
			installID := fmt.Sprintf("demo-install-%019d", n)
			startHour := 4 + s.rng.Intn(12)
			start := bucketStart + int64(startHour)*60*60*1000 + int64(s.rng.Intn(60))*60*1000
			duration := int64((20+s.rng.Intn(61))*60*1000) + int64(s.rng.Intn(1000))*1000
			end := start + duration
			limit := bucketEnd - 10*60*1000
			if end > limit {
				end = limit
			}
			if end <= start {
				continue
			}
			runID := fmt.Sprintf("demo-crun-%02d-%02d", dayOffset, n)
			reason := "stopped"
			clean := true
			if s.rng.Intn(100) < 8 {
				reason = "crashed"
				clean = false
			}
			if err := s.st.UpsertRun(s.ctx, store.Run{
				GameID:       s.gameID,
				ServerID:     s.clientServerID,
				RunID:        runID,
				Kind:         "client",
				AppVersion:   rel.appVersion,
				BuildID:      rel.buildID,
				Platform:     platform,
				ManifestHash: s.manifestHash,
				InstallID:    installID,
				StartedAt:    start,
			}); err != nil {
				return err
			}
			if err := s.st.EndRun(s.ctx, s.gameID, s.clientServerID, runID, end, reason, clean); err != nil {
				return err
			}
			s.markClientDay(start)
			s.markClientDay(end)
			if err := s.st.TouchInstall(s.ctx, store.InstallTouch{
				GameID:    s.gameID,
				InstallID: installID,
				Platform:  platform,
				Release:   rel.appVersion,
				At:        start,
			}); err != nil {
				return err
			}

			// A quarter of installs sit under 30 FPS at the slow end.
			slow := 32 + s.rng.Float64()*12
			median := 55 + s.rng.Float64()*10
			if n%4 == 0 {
				slow = 24 + s.rng.Float64()*5
				median = slow + 8 + s.rng.Float64()*8
			}
			ts := start + (end-start)/2
			recordID := fmt.Sprintf("demo-cfr-%02d-%02d", dayOffset, n)
			samples := []store.Sample{
				{RunID: runID, Metric: "client.frame_rate.p50", TS: ts, Value: round2(median)},
				{RunID: runID, Metric: "client.frame_rate.p95", TS: ts, Value: round2(slow)},
			}
			if err := s.st.InsertClientSamples(s.ctx, s.gameID, s.clientServerID, recordID, samples); err != nil {
				return err
			}
			s.markClientDay(ts)
		}
	}
	return nil
}

func (s *seeder) seedSamples(i int, runID string, runStart, runEnd int64) error {
	if len(s.m.Metrics) == 0 {
		return nil
	}
	const perDay = 6
	span := runEnd - runStart
	if span <= 0 {
		return nil
	}
	samples := make([]store.Sample, 0, len(s.m.Metrics)*perDay)
	for mi, metric := range s.m.Metrics {
		unit := strings.ToLower(strings.TrimSpace(metric.Unit))
		base := float64(5 + mi*3)
		for j := 0; j < perDay; j++ {
			ts := runStart + span*int64(j)/perDay + span/int64(perDay*2)
			if ts >= runEnd {
				ts = runEnd - 1
			}
			if ts < runStart {
				ts = runStart
			}
			var v float64
			if strings.Contains(unit, "count") {
				v = float64(s.rng.Intn(12) + 1)
			} else {
				v = base + float64(s.rng.Intn(20)) + float64(j%3)*1.5
				v = v * (1 + float64(i%5)*0.02)
			}
			samples = append(samples, store.Sample{RunID: runID, Metric: metric.Key, TS: ts, Value: v})
			s.markDay(ts)
		}
	}
	if err := s.st.InsertSamples(s.ctx, s.gameID, s.serverID, samples); err != nil {
		return err
	}
	return nil
}

func (s *seeder) seedMatch(bp bucketPlan, mIdx int, matchStart int64) error {
	roundsCount := 2 + s.rng.Intn(3)
	roomID := fmt.Sprintf("demo-room-%02d-%02d", bp.idx, mIdx)
	matchID := fmt.Sprintf("demo-match-%02d-%02d", bp.idx, mIdx)

	playerCount := 4 + s.rng.Intn(3)
	if playerCount > len(s.players) {
		playerCount = len(s.players)
	}
	perm := s.rng.Perm(len(s.players))[:playerCount]
	players := make([]string, playerCount)
	for i, pi := range perm {
		players[i] = s.players[pi]
	}
	prefix := fmt.Sprintf("demo:ev:%02d:%02d:", bp.idx, mIdx)

	for _, p := range players {
		at := matchStart - 60*1000 - s.rng.Int63n(60*1000)
		ev := s.newEvent("player.joined", at, map[string]any{}, p, roomID, matchID, nil, "", bp.rel.tag, "linux", bp.runID, prefix+"join:"+p, 1)
		s.addEvent(ev)
	}
	s.addEvent(s.newEvent("match.started", matchStart,
		map[string]any{"planned_rounds": roundsCount}, "", roomID, matchID, nil, "",
		bp.rel.tag, "linux", bp.runID, prefix+"match.started", 1))

	lastPlacements := map[string]int{}
	t := matchStart + 20*1000
	lastRound := 0
	lastActivity := ""
	for r := 0; r < roundsCount; r++ {
		act := s.m.Activities[s.rng.Intn(len(s.m.Activities))]
		lastActivity = act.ID
		lastRound = r
		planned := int64((60 + s.rng.Intn(121)) * 1000)
		duration := planned + int64(s.rng.Intn(21)-10)*1000
		if duration < 20*1000 {
			duration = 20 * 1000
		}
		endReason := "completed"
		if s.rng.Intn(10) == 0 {
			endReason = "early"
			duration = planned * int64(30+s.rng.Intn(50)) / 100
			if duration < 10*1000 {
				duration = 10 * 1000
			}
		}
		flags := make([]string, 0, 1)
		if len(s.m.RoundFlags) > 0 && s.rng.Intn(7) == 0 {
			flags = append(flags, s.m.RoundFlags[s.rng.Intn(len(s.m.RoundFlags))].Key)
		}
		round := r
		roundStart := t
		roundEnd := roundStart + duration
		suffixRound := fmt.Sprintf("r:%d:", r)

		s.addEvent(s.newEvent("round.started", roundStart,
			map[string]any{"activity": act.ID, "planned_duration_ms": planned},
			"", roomID, matchID, &round, act.ID, bp.rel.tag, "linux", bp.runID,
			prefix+suffixRound+"round.started", 1))

		for di, decl := range s.m.Events {
			if s.rng.Intn(3) != 0 {
				continue
			}
			props := generateProps(s.rng, decl.Props)
			at := roundStart + duration/2
			if duration > 4*1000 {
				at += s.rng.Int63n(duration/2 - 1000)
			}
			p := players[s.rng.Intn(len(players))]
			version := decl.Version
			if version == 0 {
				version = 1
			}
			s.addEvent(s.newEvent(decl.Name, at, props, p, roomID, matchID, &round, act.ID,
				bp.rel.tag, "linux", bp.runID, fmt.Sprintf("%s%scustom:%d", prefix, suffixRound, di), version))
		}

		// Scores and per-player round summaries land just before round.finished.
		results := make([]map[string]any, 0, len(players))
		type playerScore struct {
			ref   string
			score float64
		}
		scores := make([]playerScore, 0, len(players))
		for _, p := range players {
			sc := float64(10 + s.rng.Intn(90))
			scores = append(scores, playerScore{ref: p, score: sc})
		}
		sort.SliceStable(scores, func(a, b int) bool {
			if act.ScoreDirection == "lower" {
				return scores[a].score < scores[b].score
			}
			return scores[a].score > scores[b].score
		})
		placementByPlayer := map[string]int{}
		for idx, ps := range scores {
			placementByPlayer[ps.ref] = idx + 1
			lastPlacements[ps.ref] = idx + 1
			stats := map[string]any{}
			for _, st := range act.Stats {
				stats[st.Key] = sampleStatValue(s.rng, st)
			}
			results = append(results, map[string]any{
				"player_ref": ps.ref,
				"score":      ps.score,
				"placement":  idx + 1,
				"stats":      stats,
			})
		}
		s.addEvent(s.newEvent("scores.recorded", roundEnd-2*1000,
			map[string]any{"activity": act.ID, "rules_version": act.RulesVersion, "results": results},
			"", roomID, matchID, &round, act.ID, bp.rel.tag, "linux", bp.runID,
			prefix+suffixRound+"scores.recorded", 1))

		for _, p := range players {
			status := sampleStatus(s.rng)
			possible := planned
			active := possible
			actions := int64(5 + s.rng.Intn(35))
			switch status {
			case "partly_active":
				active = possible * int64(40+s.rng.Intn(50)) / 100
				actions = int64(1 + s.rng.Intn(20))
			case "idle":
				active = int64(s.rng.Intn(3000))
				actions = int64(s.rng.Intn(4))
			case "no_chance":
				active = 0
				actions = 0
			case "disconnected":
				active = possible * int64(10+s.rng.Intn(20)) / 100
				actions = int64(s.rng.Intn(6))
			}
			if active < 0 {
				active = 0
			}
			if active > possible {
				active = possible
			}
			s.addEvent(s.newEvent("player.round", roundEnd-1000,
				map[string]any{
					"status": status, "activity": act.ID,
					"possible_ms": possible, "active_ms": active, "actions": actions,
				},
				p, roomID, matchID, &round, act.ID, bp.rel.tag, "linux", bp.runID,
				prefix+suffixRound+"player.round:"+p, 1))
		}

		s.addEvent(s.newEvent("round.finished", roundEnd,
			map[string]any{
				"activity": act.ID, "duration_ms": duration,
				"end_reason": endReason, "flags": flags,
			},
			"", roomID, matchID, &round, act.ID, bp.rel.tag, "linux", bp.runID,
			prefix+suffixRound+"round.finished", 1))

		t = roundEnd + 5*1000 + s.rng.Int63n(10*1000)
	}

	matchEnd := t + s.rng.Int63n(5*1000)
	matchReason := "completed"
	if s.rng.Intn(12) == 0 {
		matchReason = "abandoned"
	}
	s.addEvent(s.newEvent("match.ended", matchEnd,
		map[string]any{"reason": matchReason}, "", roomID, matchID, nil, "",
		bp.rel.tag, "linux", bp.runID, prefix+"match.ended", 1))

	for _, p := range players {
		if s.rng.Intn(2) != 0 {
			continue
		}
		at := matchEnd + 5*1000 + s.rng.Int63n(30*1000)
		reason := "left"
		switch s.rng.Intn(10) {
		case 0:
			reason = "removed"
		case 1:
			reason = "dropped_lost"
		}
		props := map[string]any{"reason": reason}
		if s.rng.Intn(2) == 0 {
			if placement, ok := lastPlacements[p]; ok {
				props["standing"] = map[string]any{"placement": placement}
			}
		}
		if reason == "dropped_lost" && s.rng.Intn(2) == 0 {
			props["away_ms"] = int64(5000 + s.rng.Intn(55000))
		}
		s.addEvent(s.newEvent("player.departed", at, props, p, roomID, matchID, nil, "",
			bp.rel.tag, "linux", bp.runID, prefix+"departed:"+p, 1))
	}

	s.anchors = append(s.anchors, matchAnchor{
		runID: bp.runID, runStart: bp.runStart, runEnd: bp.runEnd,
		release: bp.rel.tag, platform: "linux",
		roomID: roomID, matchID: matchID,
		lastRound: lastRound, lastActivity: lastActivity,
		players: players, endAt: matchEnd,
	})
	return nil
}

func sampleStatus(rng *rand.Rand) string {
	switch n := rng.Intn(20); {
	case n < 11:
		return "active"
	case n < 14:
		return "partly_active"
	case n < 16:
		return "idle"
	case n < 18:
		return "no_chance"
	default:
		return "disconnected"
	}
}

func (s *seeder) newEvent(name string, at int64, props map[string]any, playerRef, roomID, matchID string, round *int, activity, release, platform, runID, recordID string, version int) store.Event {
	if version == 0 {
		version = 1
	}
	if props == nil {
		props = map[string]any{}
	}
	received := at + int64(s.rng.Intn(4000))
	if received > s.nowMS {
		received = s.nowMS
	}
	if received < at {
		received = at
	}
	return store.Event{
		RecordID:   recordID,
		RunID:      runID,
		OccurredAt: at,
		ReceivedAt: received,
		Name:       name,
		Version:    version,
		PlayerRef:  playerRef,
		RoomID:     roomID,
		MatchID:    matchID,
		Round:      round,
		Activity:   activity,
		Release:    release,
		Platform:   platform,
		Payload:    makePayload(name, at, props, roomID, matchID, round, activity, release, platform),
	}
}

func makePayload(name string, at int64, props map[string]any, roomID, matchID string, round *int, activity, release, platform string) string {
	if props == nil {
		props = map[string]any{}
	}
	obj := map[string]any{
		"name":         name,
		"at_ms":        at,
		"props":        props,
		"room_id":      roomID,
		"match_id":     matchID,
		"game_version": release,
		"platform":     platform,
	}
	if round != nil {
		obj["round"] = *round
	}
	if activity != "" {
		obj["activity"] = activity
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func (s *seeder) addEvent(ev store.Event) {
	s.events = append(s.events, ev)
	s.markDay(ev.OccurredAt)
	s.markDay(ev.ReceivedAt)
}

func (s *seeder) flushEvents() error {
	for start := 0; start < len(s.events); start += eventBatchSize {
		end := start + eventBatchSize
		if end > len(s.events) {
			end = len(s.events)
		}
		chunk := s.events[start:end]
		if _, err := s.st.InsertEvents(s.ctx, s.gameID, s.serverID, chunk); err != nil {
			return err
		}
		if err := project.Apply(s.ctx, s.st, s.gameID, s.serverID, chunk); err != nil {
			return err
		}
	}
	s.events = nil
	return nil
}

func generateProps(rng *rand.Rand, fields map[string]manifest.Field) map[string]any {
	out := map[string]any{}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f := fields[k]
		if f.Optional && rng.Intn(3) == 0 {
			continue
		}
		out[k] = sampleFieldValue(rng, f)
	}
	return out
}

func sampleFieldValue(rng *rand.Rand, f manifest.Field) any {
	switch f.Type {
	case manifest.TypeBool, "flag":
		return rng.Intn(2) == 1
	case manifest.TypeInt:
		return int64(1 + rng.Intn(10))
	case manifest.TypeFloat, "number":
		return float64(rng.Intn(1000)) / 10
	case manifest.TypeString:
		v := fmt.Sprintf("synthetic-%d", rng.Intn(100))
		if f.MaxLen != nil && len(v) > *f.MaxLen {
			v = v[:*f.MaxLen]
		}
		return v
	case manifest.TypeEnum:
		if len(f.Values) == 0 {
			return "synthetic"
		}
		return f.Values[rng.Intn(len(f.Values))]
	default:
		return "synthetic"
	}
}

func sampleStatValue(rng *rand.Rand, st manifest.Stat) any {
	switch st.Type {
	case "flag", manifest.TypeBool:
		return rng.Intn(2) == 1
	case manifest.TypeInt:
		return int64(1 + rng.Intn(20))
	case manifest.TypeFloat, "number":
		return float64(rng.Intn(1000)) / 100
	case manifest.TypeString:
		v := fmt.Sprintf("synthetic-%d", rng.Intn(100))
		if st.MaxLen != nil && len(v) > *st.MaxLen {
			v = v[:*st.MaxLen]
		}
		return v
	case manifest.TypeEnum:
		if len(st.Values) == 0 {
			return "synthetic"
		}
		return st.Values[rng.Intn(len(st.Values))]
	default:
		return 0
	}
}

func (s *seeder) seedErrors() error {
	type groupSpec struct {
		bucket int
		status string
		title  string
		fp     string
		count  int
	}
	specs := []groupSpec{
		{bucket: 5, status: "open", title: "Synthetic simulation panic in tick loop", fp: "demo-fp-panic-tick", count: 4},
		{bucket: 16, status: "resolved", title: "Synthetic save timeout while flushing world state", fp: "demo-fp-save-timeout", count: 3},
		{bucket: 2, status: "ignored", title: "Synthetic contention in match scheduler", fp: "demo-fp-scheduler-contention", count: 5},
		{bucket: 11, status: "open", title: "Synthetic burst of dropped connections", fp: "demo-fp-disconnect-burst", count: 3},
		{bucket: 22, status: "resolved", title: "Synthetic payload retry storm", fp: "demo-fp-payload-retry", count: 4},
	}
	for _, spec := range specs {
		bp, ok := s.buckets[spec.bucket]
		if !ok {
			continue
		}
		spacing := int64(5 * 60 * 1000)
		span := int64(spec.count-1) * spacing
		center := bp.runStart + (bp.runEnd-bp.runStart)*2/3
		if bp.crashed {
			center = bp.runEnd - 5*60*1000
		}
		base := center - span/2
		if base < bp.runStart+60*1000 {
			base = bp.runStart + 60*1000
		}
		if base+span > bp.runEnd-60*1000 {
			base = bp.runEnd - 60*1000 - span
		}
		ats := make([]int64, spec.count)
		for j := range ats {
			at := base + int64(j)*spacing + s.rng.Int63n(60*1000)
			if at > bp.runEnd-60*1000 {
				at = bp.runEnd - 60*1000
			}
			if at < bp.runStart {
				at = bp.runStart
			}
			ats[j] = at
		}
		sort.Slice(ats, func(a, b int) bool { return ats[a] < ats[b] })
		sampleRaw, _ := json.Marshal(map[string]any{
			"kind":        "synthetic_error",
			"message":     spec.title,
			"fingerprint": spec.fp,
			"stack":       []string{"demo.tick", "demo.seed"},
		})
		groupID, err := s.st.UpsertErrorGroup(s.ctx, store.ErrorGroup{
			GameID:      s.gameID,
			ServerID:    s.serverID,
			Scope:       "server",
			Fingerprint: spec.fp,
			Title:       spec.title,
			Status:      spec.status,
			FirstSeen:   ats[0],
			LastSeen:    ats[len(ats)-1],
			Count:       int64(len(ats)),
			Sample:      string(sampleRaw),
		})
		if err != nil {
			return err
		}
		for j, at := range ats {
			received := at + int64(500+s.rng.Intn(2000))
			if received > s.nowMS {
				received = s.nowMS
			}
			if received < at {
				received = at
			}
			detailRaw, _ := json.Marshal(map[string]any{
				"message":     spec.title,
				"fingerprint": spec.fp,
				"seq":         j,
				"synthetic":   true,
			})
			if err := s.st.InsertErrorEvent(s.ctx, store.ErrorEvent{
				GroupID:    groupID,
				GameID:     s.gameID,
				ServerID:   s.serverID,
				RunID:      bp.runID,
				At:         at,
				ReceivedAt: received,
				Release:    bp.rel.tag,
				Platform:   "linux",
				Detail:     string(detailRaw),
			}); err != nil {
				return err
			}
			s.markDay(at)
			s.markDay(received)
		}
	}
	return nil
}

var demoComments = []string{
	"Fun, would play again",
	"Too long between rounds",
	"Liked the pacing tonight",
	"Confusing the first time",
	"Would like more variety",
	"Great with friends",
	"Needs a short tutorial",
	"Played a quick match and enjoyed it",
}

func (s *seeder) seedFeedback() error {
	if len(s.m.Feedback) == 0 || len(s.anchors) == 0 {
		return nil
	}
	prompts := make([]store.FeedbackPrompt, 0, demoFeedbackN)
	responses := make([]store.FeedbackResponse, 0, demoFeedbackN)
	for k := 0; k < demoFeedbackN; k++ {
		anchor := s.anchors[k%len(s.anchors)]
		player := anchor.players[s.rng.Intn(len(anchor.players))]
		form := s.m.Feedback[k%len(s.m.Feedback)]
		promptID := fmt.Sprintf("%032x", k+1)
		recPrefix := fmt.Sprintf("demo:fb:%03d", k)
		round := anchor.lastRound
		roundPtr := &round

		promptAt := anchor.endAt + 5*1000
		responseAt := promptAt + int64(10+s.rng.Intn(90))*1000
		if anchor.runEnd > 0 && responseAt > anchor.runEnd-1000 {
			responseAt = anchor.runEnd - 1000
		}
		if promptAt > responseAt-1000 {
			promptAt = responseAt - 1000
		}
		if promptAt < anchor.runStart {
			promptAt = anchor.runStart
		}
		received := responseAt
		if received > s.nowMS {
			received = s.nowMS
		}
		if received < responseAt {
			received = responseAt
		}

		baseCtx := store.FeedbackContext{
			GameID:      s.gameID,
			ServerID:    s.serverID,
			FormID:      form.ID,
			FormVersion: form.Version,
			Source:      "server",
			RunID:       anchor.runID,
			InstallID:   "demo-feedback-install",
			PlayerRef:   player,
			RoomID:      anchor.roomID,
			MatchID:     anchor.matchID,
			Round:       roundPtr,
			Activity:    anchor.lastActivity,
			Release:     anchor.release,
			Platform:    anchor.platform,
			PromptID:    promptID,
		}
		promptCtx := baseCtx
		promptCtx.RecordID = recPrefix + ":prompt"
		promptCtx.OccurredAt = promptAt
		promptCtx.ReceivedAt = promptAt
		prompts = append(prompts, store.FeedbackPrompt{FeedbackContext: promptCtx})

		answers, hasComment := s.answerForm(form)
		respCtx := baseCtx
		respCtx.RecordID = recPrefix + ":response"
		respCtx.OccurredAt = responseAt
		respCtx.ReceivedAt = received
		responses = append(responses, store.FeedbackResponse{
			FeedbackContext: respCtx,
			HasComment:      hasComment,
			Answers:         answers,
		})
		s.markDay(promptAt)
		s.markDay(responseAt)
	}
	if _, err := s.st.InsertFeedbackPrompts(s.ctx, prompts); err != nil {
		return err
	}
	if _, err := s.st.InsertFeedbackResponses(s.ctx, responses); err != nil {
		return err
	}
	return nil
}

func (s *seeder) answerForm(form manifest.FeedbackForm) ([]store.FeedbackAnswer, bool) {
	answers := make([]store.FeedbackAnswer, 0, len(form.Questions))
	hasComment := false
	for _, q := range form.Questions {
		skipChance := 15
		if q.Type == manifest.TypeString {
			skipChance = 65
		}
		if len(form.Questions) > 1 && s.rng.Intn(100) < skipChance {
			continue
		}
		ans, ok, comment := s.answerQuestion(q)
		if !ok {
			continue
		}
		answers = append(answers, ans)
		if comment {
			hasComment = true
		}
	}
	if len(answers) == 0 {
		for _, q := range form.Questions {
			ans, ok, comment := s.answerQuestion(q)
			if ok {
				answers = append(answers, ans)
				if comment {
					hasComment = true
				}
				break
			}
		}
	}
	return answers, hasComment
}

func (s *seeder) answerQuestion(q manifest.FeedbackQuestion) (store.FeedbackAnswer, bool, bool) {
	switch q.Type {
	case manifest.TypeInt:
		min := int64(0)
		max := min + 4
		if q.Min != nil {
			min = *q.Min
		}
		if q.Max != nil {
			max = *q.Max
		}
		if max <= min {
			max = min + 1
		}
		v := float64(min + int64(s.rng.Intn(int(max-min+1))))
		return store.FeedbackAnswer{Key: q.Key, Num: &v}, true, false
	case manifest.TypeFloat:
		min := 0.0
		max := 5.0
		if q.Min != nil {
			min = float64(*q.Min)
		}
		if q.Max != nil {
			max = float64(*q.Max)
		}
		if max <= min {
			max = min + 1
		}
		v := min + s.rng.Float64()*(max-min)
		v = float64(int(v*100+0.5)) / 100
		return store.FeedbackAnswer{Key: q.Key, Num: &v}, true, false
	case manifest.TypeBool:
		v := 0.0
		if s.rng.Intn(2) == 1 {
			v = 1
		}
		return store.FeedbackAnswer{Key: q.Key, Num: &v}, true, false
	case manifest.TypeEnum:
		if len(q.Values) == 0 {
			return store.FeedbackAnswer{}, false, false
		}
		v := q.Values[s.rng.Intn(len(q.Values))]
		return store.FeedbackAnswer{Key: q.Key, Text: &v}, true, false
	case manifest.TypeString:
		c := demoComments[s.rng.Intn(len(demoComments))]
		if q.MaxLen != nil && len(c) > *q.MaxLen {
			c = c[:*q.MaxLen]
		}
		if c == "" {
			return store.FeedbackAnswer{}, false, false
		}
		return store.FeedbackAnswer{Key: q.Key, Text: &c}, true, true
	default:
		return store.FeedbackAnswer{}, false, false
	}
}

func (s *seeder) seedAudit() error {
	w := audit.New(s.st)
	events, err := s.countRows("events")
	if err != nil {
		return err
	}
	runs, err := s.countRows("runs")
	if err != nil {
		return err
	}
	counts := map[string]any{
		"days":     demoDays,
		"releases": []string{demoReleases[0].tag, demoReleases[1].tag, demoReleases[2].tag},
		"events":   events,
		"runs":     runs,
	}
	if err := w.Write(s.ctx, audit.Entry{
		At:       s.nowMS - 5000,
		Actor:    demoActor,
		Role:     demoRole,
		Action:   "demo.seed",
		GameID:   s.gameID,
		ServerID: s.serverID,
		Target:   "seed",
		Params:   counts,
		Result:   "ok",
	}); err != nil {
		return err
	}
	return w.Write(s.ctx, audit.Entry{
		At:       s.nowMS - 4000,
		Actor:    demoActor,
		Role:     demoRole,
		Action:   "demo.seed",
		GameID:   s.gameID,
		ServerID: s.serverID,
		Target:   "feedback",
		Params: map[string]any{
			"responses": demoFeedbackN,
			"prompts":   demoFeedbackN,
			"reviewed":  0,
		},
		Result: "ok",
	})
}

func (s *seeder) countRows(table string) (int64, error) {
	var n int64
	if err := s.st.ReadDB().QueryRowContext(s.ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		return 0, fmt.Errorf("count %s: %w", table, err)
	}
	return n, nil
}
