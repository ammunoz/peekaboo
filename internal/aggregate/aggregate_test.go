package aggregate_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/aggregate"
	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/project"
	"github.com/ammunoz/peekaboo/internal/store"
)

func TestBucketOrderingZeroAndSmallInts(t *testing.T) {
	if got := aggregate.BucketFor(0); got != 0 {
		t.Fatalf("BucketFor(0) = %d, want 0", got)
	}
	vals := []float64{-1000, -100, -10, -5.5, -3, -2, -1.5, -1, -0.5, -0.01, 0, 0.01, 0.5, 1, 1.5, 2, 3, 5.5, 10, 100, 1000}
	for i := 1; i < len(vals); i++ {
		if aggregate.BucketFor(vals[i-1]) >= aggregate.BucketFor(vals[i]) {
			t.Fatalf("bucket order broken at %v (%d) -> %v (%d)", vals[i-1], aggregate.BucketFor(vals[i-1]), vals[i], aggregate.BucketFor(vals[i]))
		}
	}
	// Integers below 32 get their own bucket.
	seen := map[int64]int{}
	for i := 0; i < 32; i++ {
		b := aggregate.BucketFor(float64(i))
		if prev, ok := seen[b]; ok {
			t.Fatalf("integers %d and %d share bucket %d", prev, i, b)
		}
		seen[b] = i
	}
	// Relative width within a bucket is at most 6.25%.
	check := func(lo, hi float64) {
		if aggregate.BucketFor(lo) != aggregate.BucketFor(hi) {
			t.Fatalf("expected %v and %v in one bucket", lo, hi)
		}
		if (hi-lo)/lo > 0.0625+1e-9 {
			t.Fatalf("bucket width %v..%v exceeds 6.25%%", lo, hi)
		}
	}
	check(100, 103)
	check(-103, -100)
	// Formula sanity for 1.0.
	m, e := math.Frexp(1.0)
	sub := int((m - 0.5) * 32)
	want := int64((e+1100)*16 + sub + 1)
	if aggregate.BucketFor(1.0) != want {
		t.Fatalf("BucketFor(1) = %d, want %d", aggregate.BucketFor(1.0), want)
	}
	if aggregate.BucketFor(-1.0) != -want {
		t.Fatalf("BucketFor(-1) = %d, want %d", aggregate.BucketFor(-1.0), -want)
	}
}

func bruteQuantile(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 1 {
		return sorted[0]
	}
	pos := q * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo < 0 {
		lo = 0
	}
	if hi >= n {
		hi = n - 1
	}
	frac := pos - float64(lo)
	return sorted[lo] + (sorted[hi]-sorted[lo])*frac
}

func TestQuantileDiscreteExact(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	hist := map[int64]*aggregate.Bucket{}
	var vals []float64
	for i := 0; i < 500; i++ {
		v := float64(rng.Intn(31)) // 0..30, all own buckets
		vals = append(vals, v)
		aggregate.AddToHist(hist, v)
	}
	sort.Float64s(vals)
	buckets := aggregate.SortedBuckets(hist)
	for _, q := range []float64{0, 0.01, 0.25, 0.5, 0.75, 0.99, 1} {
		got, ok := aggregate.QuantileFromHist(buckets, q)
		if !ok {
			t.Fatal("quantile not ok")
		}
		want := bruteQuantile(vals, q)
		if got != want {
			t.Fatalf("q=%v got %v want exactly %v (small integers)", q, got, want)
		}
	}
}

func TestQuantileRandomWithinBucketWidth(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	hist := map[int64]*aggregate.Bucket{}
	var vals []float64
	for i := 0; i < 20000; i++ {
		v := rng.NormFloat64()*100 + 50
		vals = append(vals, v)
		aggregate.AddToHist(hist, v)
	}
	sort.Float64s(vals)
	buckets := aggregate.SortedBuckets(hist)
	for _, q := range []float64{0.01, 0.1, 0.5, 0.9, 0.99} {
		got, _ := aggregate.QuantileFromHist(buckets, q)
		want := bruteQuantile(vals, q)
		tol := math.Abs(want)*0.07 + 0.06
		if math.Abs(got-want) > tol {
			t.Fatalf("q=%v got %v want %v (diff %v > tol %v)", q, got, want, math.Abs(got-want), tol)
		}
	}
	// Negative data.
	hist = map[int64]*aggregate.Bucket{}
	vals = nil
	for i := 0; i < 5000; i++ {
		v := -math.Abs(rng.NormFloat64()*50) - 0.1
		vals = append(vals, v)
		aggregate.AddToHist(hist, v)
	}
	sort.Float64s(vals)
	buckets = aggregate.SortedBuckets(hist)
	for _, q := range []float64{0.01, 0.5, 0.99} {
		got, _ := aggregate.QuantileFromHist(buckets, q)
		want := bruteQuantile(vals, q)
		tol := math.Abs(want)*0.07 + 1e-6
		if math.Abs(got-want) > tol {
			t.Fatalf("negative q=%v got %v want %v", q, got, want)
		}
	}
}

func TestMergeAcrossDaysEqualsSinglePass(t *testing.T) {
	rng := rand.New(rand.NewSource(99))
	var vals []float64
	for i := 0; i < 3000; i++ {
		vals = append(vals, math.Round(rng.NormFloat64()*40*100)/100)
	}
	single := map[int64]*aggregate.Bucket{}
	for _, v := range vals {
		aggregate.AddToHist(single, v)
	}
	// Split into 4 "days" and merge.
	merged := map[int64]*aggregate.Bucket{}
	for d := 0; d < 4; d++ {
		day := map[int64]*aggregate.Bucket{}
		for i := d; i < len(vals); i += 4 {
			aggregate.AddToHist(day, vals[i])
		}
		aggregate.MergeHist(merged, day)
	}
	s1 := aggregate.SortedBuckets(single)
	s2 := aggregate.SortedBuckets(merged)
	if len(s1) != len(s2) {
		t.Fatalf("bucket count single=%d merged=%d", len(s1), len(s2))
	}
	for i := range s1 {
		if s1[i].Bucket != s2[i].Bucket || s1[i].N != s2[i].N || s1[i].MinV != s2[i].MinV || s1[i].MaxV != s2[i].MaxV ||
			math.Abs(s1[i].Sum-s2[i].Sum) > 1e-6 {
			t.Fatalf("bucket %d differs: %+v vs %+v", i, s1[i], s2[i])
		}
	}
	for _, q := range []float64{0.01, 0.5, 0.99} {
		a, _ := aggregate.QuantileFromHist(s1, q)
		b, _ := aggregate.QuantileFromHist(s2, q)
		if a != b {
			t.Fatalf("quantile q=%v differs: %v vs %v", q, a, b)
		}
	}
	n, sum, minV, maxV, ok := aggregate.HistStats(s2)
	if !ok || n != int64(len(vals)) {
		t.Fatalf("stats n=%d ok=%v, want %d", n, ok, len(vals))
	}
	var wantSum, wantMin, wantMax float64
	wantMin, wantMax = vals[0], vals[0]
	for _, v := range vals {
		wantSum += v
		if v < wantMin {
			wantMin = v
		}
		if v > wantMax {
			wantMax = v
		}
	}
	if math.Abs(sum-wantSum) > 1e-6 || minV != wantMin || maxV != wantMax {
		t.Fatalf("stats sum=%v min=%v max=%v, want %v %v %v", sum, minV, maxV, wantSum, wantMin, wantMax)
	}
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "peekaboo.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func putManifest(t *testing.T, st *store.Store, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	canon, _ := manifest.Canonical(data)
	hash, _ := manifest.Hash(data)
	ctx := context.Background()
	if _, err := st.PutManifest(ctx, m.GameID, hash, string(canon), 1000, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertGame(ctx, m.GameID, m.DisplayName, 1000); err != nil {
		t.Fatal(err)
	}
	if err := st.SetCurrentManifest(ctx, m.GameID, hash); err != nil {
		t.Fatal(err)
	}
	return m.GameID
}

type evOpts struct {
	room, match string
	round       *int
	player      string
	props       map[string]any
}

var recSeq int

func mkEvent(name string, at int64, o evOpts) store.Event {
	recSeq++
	payload := map[string]any{"name": name, "at_ms": at, "props": o.props}
	if o.room != "" {
		payload["room_id"] = o.room
	}
	if o.match != "" {
		payload["match_id"] = o.match
	}
	if o.round != nil {
		payload["round"] = *o.round
	}
	if o.player != "" {
		payload["player_ref"] = o.player
	}
	raw, _ := json.Marshal(payload)
	return store.Event{
		RecordID:   fmt.Sprintf("rec-%d", recSeq),
		RunID:      "run1",
		OccurredAt: at,
		ReceivedAt: at + 1,
		Name:       name,
		Version:    1,
		PlayerRef:  o.player,
		RoomID:     o.room,
		MatchID:    o.match,
		Round:      o.round,
		Activity:   strOf(o.props, "activity"),
		Release:    "1.0.0",
		Platform:   "linux",
		Payload:    string(raw),
	}
}

func strOf(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func intp(v int) *int { return &v }

func apply(t *testing.T, st *store.Store, gameID string, events []store.Event) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.InsertEvents(ctx, gameID, "prod", events); err != nil {
		t.Fatalf("InsertEvents: %v", err)
	}
	if err := project.Apply(ctx, st, gameID, "prod", events); err != nil {
		t.Fatalf("project.Apply: %v", err)
	}
}

func dumpAgg(t *testing.T, st *store.Store) string {
	t.Helper()
	ctx := context.Background()
	db := st.ReadDB()
	var sb strings.Builder
	rows, err := db.QueryContext(ctx, `SELECT day, activity, rules_version, release, player_ref, metric, bucket, n, sum, min_v, max_v FROM agg_hist ORDER BY day, activity, rules_version, release, player_ref, metric, bucket`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var day, act, rv, rel, pref, metric string
		var bucket, n int64
		var sum, minV, maxV float64
		if err := rows.Scan(&day, &act, &rv, &rel, &pref, &metric, &bucket, &n, &sum, &minV, &maxV); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sb, "H|%s|%s|%s|%s|%s|%s|%d|%d|%g|%g|%g\n", day, act, rv, rel, pref, metric, bucket, n, sum, minV, maxV)
	}
	rows.Close()
	crows, err := db.QueryContext(ctx, `SELECT day, family, k1, k2, activity, rules_version, release, n, sum FROM agg_count ORDER BY day, family, k1, k2, activity, rules_version, release`)
	if err != nil {
		t.Fatal(err)
	}
	for crows.Next() {
		var day, fam, k1, k2, act, rv, rel string
		var n int64
		var sum float64
		if err := crows.Scan(&day, &fam, &k1, &k2, &act, &rv, &rel, &n, &sum); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sb, "C|%s|%s|%s|%s|%s|%s|%s|%d|%g\n", day, fam, k1, k2, act, rv, rel, n, sum)
	}
	crows.Close()
	return sb.String()
}

func TestWorkerRecomputeIdempotentAndPurge(t *testing.T) {
	st := openStore(t)
	game := putManifest(t, st, filepath.Join("..", "..", "testdata", "games", "coop.json"))
	ctx := context.Background()

	today := time.Now().UTC().Truncate(24 * time.Hour)
	day1 := today.Add(-48 * time.Hour)
	day2 := today.Add(-24 * time.Hour)
	d1 := day1.UnixMilli()
	d2 := day2.UnixMilli()

	if err := st.UpsertRun(ctx, store.Run{
		GameID: game, ServerID: "prod", RunID: "run1", Kind: "server",
		AppVersion: "1.0.0", BuildID: "b1", StartedAt: d1 + 30*60*1000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.EndRun(ctx, game, "prod", "run1", d1+2*60*60*1000, "stopped", true); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertErrorEvent(ctx, store.ErrorEvent{
		GroupID: "eg_1", GameID: game, ServerID: "prod", RunID: "run1",
		At: d1 + 40*60*1000, ReceivedAt: d1 + 40*60*1000, Detail: "{}",
	}); err != nil {
		t.Fatal(err)
	}

	day1Events := []store.Event{
		mkEvent("round.started", d1+60*60*1000, evOpts{match: "m1", round: intp(1), props: map[string]any{"activity": "gather"}}),
		mkEvent("scores.recorded", d1+70*60*1000, evOpts{match: "m1", round: intp(1), props: map[string]any{
			"activity": "gather", "rules_version": "gather-1",
			"results": []any{
				map[string]any{"player_ref": "p1", "score": 10.0, "stats": map[string]any{"full_bag": true}},
				map[string]any{"player_ref": "p2", "score": 20.0, "stats": map[string]any{"full_bag": false}},
			},
		}}),
		mkEvent("player.round", d1+80*60*1000, evOpts{match: "m1", round: intp(1), player: "p1", props: map[string]any{
			"activity": "gather", "status": "active", "possible_ms": 5000.0, "active_ms": 4000.0, "actions": 5.0,
		}}),
		mkEvent("round.finished", d1+90*60*1000, evOpts{match: "m1", round: intp(1), props: map[string]any{
			"activity": "gather", "duration_ms": 5000.0, "end_reason": "completed", "flags": []any{"overtime"},
		}}),
		mkEvent("player.departed", d1+100*60*1000, evOpts{player: "p1", match: "m1", round: intp(1), props: map[string]any{
			"reason": "left", "standing": map[string]any{"placement": 1},
		}}),
	}
	day2Events := []store.Event{
		mkEvent("round.started", d2+60*60*1000, evOpts{match: "m2", round: intp(1), props: map[string]any{"activity": "gather"}}),
		mkEvent("scores.recorded", d2+70*60*1000, evOpts{match: "m2", round: intp(1), props: map[string]any{
			"activity": "gather", "rules_version": "gather-1",
			"results": []any{
				map[string]any{"player_ref": "p1", "score": 30.0, "stats": map[string]any{"full_bag": false}},
			},
		}}),
		mkEvent("round.finished", d2+90*60*1000, evOpts{match: "m2", round: intp(1), props: map[string]any{
			"activity": "gather", "duration_ms": 2000.0, "end_reason": "early",
		}}),
	}
	apply(t, st, game, day1Events)
	apply(t, st, game, day2Events)

	worker := &aggregate.Worker{Store: st, RawDays: 90, Now: time.Now}
	recomputed, purged, err := worker.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if recomputed != 2 || purged != 0 {
		t.Fatalf("Tick = recomputed %d purged %d, want 2, 0", recomputed, purged)
	}

	db := st.ReadDB()
	var totalN int64
	var totalSum float64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(n),0), COALESCE(sum(sum),0) FROM agg_hist WHERE game_id=? AND activity='gather' AND rules_version='gather-1' AND release='1.0.0+b1' AND player_ref='' AND metric='score'`, game).Scan(&totalN, &totalSum); err != nil {
		t.Fatal(err)
	}
	if totalN != 3 || math.Abs(totalSum-60) > 1e-9 {
		t.Fatalf("score agg n=%d sum=%v, want 3, 60", totalN, totalSum)
	}
	var statN int64
	var statSum float64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(n),0), COALESCE(sum(sum),0) FROM agg_hist WHERE game_id=? AND metric='stat:full_bag' AND player_ref=''`, game).Scan(&statN, &statSum); err != nil {
		t.Fatal(err)
	}
	if statN != 3 || statSum != 1 {
		t.Fatalf("stat:full_bag n=%d sum=%v, want 3, 1", statN, statSum)
	}
	wantCounts := map[string]struct {
		k1, k2 string
		n      int64
		sum    float64
	}{
		"rounds:completed":     {"completed", "", 1, 5000},
		"rounds:early":         {"early", "", 1, 2000},
		"round_flag:overtime":  {"overtime", "", 1, 0},
		"participation:active": {"active", "", 1, 0},
		"active:":              {"", "", 1, 4000},
		"departure:left":       {"left", "1", 1, 0},
		"runs:clean":           {"clean", "", 1, 0},
		"errors:eg_1":          {"eg_1", "", 1, 0},
	}
	for name, want := range wantCounts {
		family := strings.SplitN(name, ":", 2)[0]
		var n int64
		var sum float64
		q := `SELECT COALESCE(sum(n),0), COALESCE(sum(sum),0) FROM agg_count WHERE game_id=? AND family=? AND k1=?`
		args := []any{game, family, want.k1}
		if want.k2 != "" {
			q += ` AND k2=?`
			args = append(args, want.k2)
		}
		if err := db.QueryRowContext(ctx, q, args...).Scan(&n, &sum); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n != want.n || sum != want.sum {
			t.Fatalf("%s = n %d sum %v, want n %d sum %v", name, n, sum, want.n, want.sum)
		}
	}

	// Idempotent recompute: re-apply same events (re-marks dirty), tick, compare.
	before := dumpAgg(t, st)
	apply(t, st, game, day1Events)
	apply(t, st, game, day2Events)
	if recomputed, _, err = worker.Tick(ctx); err != nil || recomputed != 2 {
		t.Fatalf("second Tick recomputed=%d err=%v", recomputed, err)
	}
	after := dumpAgg(t, st)
	if before != after {
		t.Fatalf("recompute not idempotent:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	// Purge after retention: raw rows go, aggregates stay.
	future := &aggregate.Worker{Store: st, RawDays: 90, Now: func() time.Time { return today.Add(100 * 24 * time.Hour) }}
	recomputed, purged, err = future.Tick(ctx)
	if err != nil || recomputed != 0 || purged != 2 {
		t.Fatalf("future Tick recomputed=%d purged=%d err=%v", recomputed, purged, err)
	}
	for _, tbl := range []string{"events", "rounds", "round_players", "departures", "runs", "error_events"} {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+tbl).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s rows after purge = %d, want 0", tbl, n)
		}
	}
	if afterPurge := dumpAgg(t, st); afterPurge != before {
		t.Fatalf("purge changed aggregates:\nbefore:\n%s\nafter:\n%s", before, afterPurge)
	}
	var finalized int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM agg_rollup WHERE raw_finalized_at IS NOT NULL`).Scan(&finalized); err != nil || finalized != 2 {
		t.Fatalf("finalized rollups = %d, %v; want 2", finalized, err)
	}
}

func TestWorkerFeedbackRetention(t *testing.T) {
	st := openStore(t)
	game := putManifest(t, st, filepath.Join("..", "..", "testdata", "games", "coop.json"))
	ctx := context.Background()

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	const day = int64(24 * 60 * 60 * 1000)

	// A raw event older than raw_days so the raw purge actually runs.
	oldStart := time.UnixMilli(nowMS - 100*day).UTC().Truncate(24 * time.Hour).UnixMilli()
	apply(t, st, game, []store.Event{
		mkEvent("round.started", oldStart+3600*1000, evOpts{match: "m1", round: intp(1), props: map[string]any{"activity": "gather"}}),
	})

	// Feedback older than 90 days (but within 365) must survive the raw purge;
	// feedback older than feedback_days must be removed.
	surviving := store.FeedbackResponse{FeedbackContext: store.FeedbackContext{
		GameID: game, ServerID: "prod", RecordID: "fb-100d", FormID: "post_match", FormVersion: 1,
		Source: "client", OccurredAt: oldStart + 3600*1000, ReceivedAt: nowMS,
	}}
	expired := store.FeedbackResponse{FeedbackContext: store.FeedbackContext{
		GameID: game, ServerID: "prod", RecordID: "fb-400d", FormID: "post_match", FormVersion: 1,
		Source: "client", OccurredAt: nowMS - 400*day, ReceivedAt: nowMS,
	}}
	if n, err := st.InsertFeedbackResponses(ctx, []store.FeedbackResponse{surviving, expired}); err != nil || n != 2 {
		t.Fatalf("InsertFeedbackResponses = %d, %v; want 2", n, err)
	}

	worker := &aggregate.Worker{
		Store:        st,
		RawDays:      90,
		FeedbackDays: 365,
		Now:          func() time.Time { return now },
	}
	recomputed, purged, err := worker.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if recomputed != 1 || purged != 1 {
		t.Fatalf("Tick recomputed=%d purged=%d, want 1, 1", recomputed, purged)
	}
	var events int
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM events`).Scan(&events); err != nil || events != 0 {
		t.Fatalf("events after raw purge = %d, %v; want 0", events, err)
	}
	var kept int
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM feedback_responses WHERE record_id = 'fb-100d'`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("100-day feedback count = %d, %v; want 1", kept, err)
	}
	var gone int
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM feedback_responses WHERE record_id = 'fb-400d'`).Scan(&gone); err != nil || gone != 0 {
		t.Fatalf("400-day feedback count = %d, %v; want 0", gone, err)
	}
}

func TestWorkerFeedbackTombstoneRetention(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	game := "fb-game"

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	const day = int64(24 * 60 * 60 * 1000)

	if n, err := st.InsertFeedbackResponses(ctx, []store.FeedbackResponse{
		{FeedbackContext: store.FeedbackContext{GameID: game, ServerID: "prod", RecordID: "del-2d", FormID: "post_match", FormVersion: 1, Source: "client", OccurredAt: nowMS, ReceivedAt: nowMS}},
		{FeedbackContext: store.FeedbackContext{GameID: game, ServerID: "prod", RecordID: "del-9d", FormID: "post_match", FormVersion: 1, Source: "client", OccurredAt: nowMS, ReceivedAt: nowMS}},
	}); err != nil || n != 2 {
		t.Fatalf("InsertFeedbackResponses = %d, %v; want 2", n, err)
	}
	audit := func(at int64) store.AuditEntry {
		return store.AuditEntry{At: at, Actor: "mod", Role: "moderator", Action: "feedback.delete", GameID: game, Target: "1"}
	}
	if err := st.DeleteFeedbackResponse(ctx, game, 1, nowMS-2*day, audit(nowMS-2*day)); err != nil {
		t.Fatalf("delete 2-day-old response: %v", err)
	}
	if err := st.DeleteFeedbackResponse(ctx, game, 2, nowMS-9*day, audit(nowMS-9*day)); err != nil {
		t.Fatalf("delete 9-day-old response: %v", err)
	}

	worker := &aggregate.Worker{
		Store:        st,
		RawDays:      90,
		FeedbackDays: 1,
		Now:          func() time.Time { return now },
	}
	if _, _, err := worker.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	var kept, gone int
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM feedback_deleted WHERE record_id = 'del-2d'`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("2-day-old tombstone count = %d, %v; want 1", kept, err)
	}
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM feedback_deleted WHERE record_id = 'del-9d'`).Scan(&gone); err != nil || gone != 0 {
		t.Fatalf("9-day-old tombstone count = %d, %v; want 0", gone, err)
	}
}

func TestWorkerPersistentPlayerRows(t *testing.T) {
	st := openStore(t)
	game := putManifest(t, st, filepath.Join("..", "..", "testdata", "games", "persistent-world.json"))
	ctx := context.Background()
	base := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour).UnixMilli()
	apply(t, st, game, []store.Event{
		mkEvent("scores.recorded", base+3600*1000, evOpts{props: map[string]any{
			"activity": "fishing", "rules_version": "fishing-1",
			"results": []any{
				map[string]any{"player_ref": "persist1", "score": 42.0, "stats": map[string]any{"released": true}},
				map[string]any{"player_ref": "persist2", "score": 7.0, "stats": map[string]any{"released": false}},
			},
		}}),
	})
	worker := &aggregate.Worker{Store: st, RawDays: 90, Now: time.Now}
	if _, _, err := worker.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	db := st.ReadDB()
	var n int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(n),0) FROM agg_hist WHERE game_id=? AND activity='fishing' AND rules_version='fishing-1' AND player_ref='' AND metric='score'`, game).Scan(&n); err != nil || n != 2 {
		t.Fatalf("seat-level score n=%d err=%v, want 2", n, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(n),0) FROM agg_hist WHERE game_id=? AND activity='fishing' AND player_ref='persist1' AND metric='score'`, game).Scan(&n); err != nil || n != 1 {
		t.Fatalf("player-level score n=%d err=%v, want 1", n, err)
	}
	var bucket int64
	if err := db.QueryRowContext(ctx, `SELECT bucket FROM agg_hist WHERE game_id=? AND player_ref='persist1' AND metric='score'`, game).Scan(&bucket); err != nil || bucket != aggregate.BucketFor(42) {
		t.Fatalf("player bucket=%d err=%v, want %d", bucket, err, aggregate.BucketFor(42))
	}
	// Stat flag player rows too.
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(sum(n),0), COALESCE(sum(sum),0) FROM agg_hist WHERE game_id=? AND player_ref='persist1' AND metric='stat:released'`, game).Scan(&n, new(float64)); err != nil || n != 1 {
		t.Fatalf("player stat n=%d err=%v", n, err)
	}
}
