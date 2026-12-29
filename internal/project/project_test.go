package project_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/manifest"
	"github.com/ammunoz/peekaboo/internal/project"
	"github.com/ammunoz/peekaboo/internal/store"
)

const (
	testGame   = "coop-gems"
	testServer = "prod"
	testRun    = "i_run1"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "peekaboo.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func installManifest(t *testing.T, st *store.Store, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest %s: %v", path, err)
	}
	m, err := manifest.Parse(data)
	if err != nil {
		t.Fatalf("manifest.Parse: %v", err)
	}
	canon, err := manifest.Canonical(data)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := manifest.Hash(data)
	if err != nil {
		t.Fatal(err)
	}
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
}

func installRun(t *testing.T, st *store.Store, gameID, serverID, runID, app, build string, at int64) {
	t.Helper()
	ctx := context.Background()
	if err := st.UpsertRun(ctx, store.Run{
		GameID: gameID, ServerID: serverID, RunID: runID, Kind: "server",
		AppVersion: app, BuildID: build, StartedAt: at,
	}); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
}

type evOpts struct {
	room, match string
	round       *int
	player      string
	props       map[string]any
}

func mkEvent(name string, at int64, o evOpts) store.Event {
	payload := map[string]any{
		"name": name, "at_ms": at, "props": o.props,
	}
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
		RecordID:   name + ":" + time.UnixMilli(at).String(),
		RunID:      testRun,
		OccurredAt: at,
		ReceivedAt: at + 1,
		Name:       name,
		Version:    1,
		PlayerRef:  o.player,
		RoomID:     o.room,
		MatchID:    o.match,
		Round:      o.round,
		Activity:   strOf(o.props, "activity"),
		Release:    "1.2.3",
		Platform:   "linux",
		Payload:    string(raw),
	}
}

func strOf(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func intp(v int) *int { return &v }

func applyEvents(t *testing.T, st *store.Store, gameID, serverID string, events []store.Event) {
	t.Helper()
	ctx := context.Background()
	// Populate events as the agent pipeline would.
	var withIDs []store.Event
	for i, e := range events {
		e.RecordID = "rec" + time.UnixMilli(e.OccurredAt).Format("150405") + "-" + string(rune('a'+i))
		withIDs = append(withIDs, e)
	}
	if _, err := st.InsertEvents(ctx, gameID, serverID, withIDs); err != nil {
		t.Fatalf("InsertEvents: %v", err)
	}
	if err := project.Apply(ctx, st, gameID, serverID, withIDs); err != nil {
		t.Fatalf("project.Apply: %v", err)
	}
}

func TestProjectCoreEventsAndIdempotency(t *testing.T) {
	st := openStore(t)
	installManifest(t, st, filepath.Join("..", "..", "testdata", "games", "coop.json"))
	base := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC).UnixMilli()
	installRun(t, st, testGame, testServer, testRun, "1.2.3", "b7", base-1000)

	events := []store.Event{
		mkEvent("player.joined", base+0, evOpts{player: "p1", room: "r_room", props: map[string]any{}}),
		mkEvent("match.started", base+10, evOpts{match: "m_1", room: "r_room", props: map[string]any{"planned_rounds": 3}}),
		mkEvent("round.started", base+20, evOpts{match: "m_1", room: "r_room", round: intp(1), props: map[string]any{"activity": "gather"}}),
		mkEvent("scores.recorded", base+30, evOpts{match: "m_1", round: intp(1), props: map[string]any{
			"activity": "gather", "rules_version": "gather-1",
			"results": []any{
				map[string]any{"player_ref": "p1", "score": 10.0, "placement": 1.0, "stats": map[string]any{"full_bag": true, "gems_per_second": 5.0}},
				map[string]any{"player_ref": "p2", "stats": map[string]any{"full_bag": false}},
			},
		}}),
		mkEvent("player.round", base+40, evOpts{match: "m_1", room: "r_room", round: intp(1), player: "p1", props: map[string]any{
			"activity": "gather", "status": "active", "possible_ms": 5000.0, "active_ms": 4000.0, "actions": 12.0,
		}}),
		mkEvent("round.finished", base+50, evOpts{match: "m_1", room: "r_room", round: intp(1), props: map[string]any{
			"activity": "gather", "duration_ms": 5000.0, "end_reason": "completed", "flags": []any{"overtime"},
		}}),
		mkEvent("match.ended", base+60, evOpts{match: "m_1", room: "r_room", props: map[string]any{"reason": "completed"}}),
		mkEvent("player.departed", base+70, evOpts{player: "p1", room: "r_room", match: "m_1", round: intp(1), props: map[string]any{
			"reason": "left", "away_ms": 100.0,
			"standing": map[string]any{"round": 1, "score": 10, "placement": 1, "connected": true},
		}}),
		// A custom event with a player_ref only updates players.last_seen.
		mkEvent("game.powerup", base+80, evOpts{player: "p1", props: map[string]any{"kind": "speed"}}),
	}
	applyEvents(t, st, testGame, testServer, events)

	ctx := context.Background()
	db := st.ReadDB()

	// players
	var first, last int64
	if err := db.QueryRowContext(ctx, `SELECT first_seen, last_seen FROM players WHERE game_id=? AND server_id=? AND player_ref='p1'`, testGame, testServer).Scan(&first, &last); err != nil {
		t.Fatalf("p1 players row: %v", err)
	}
	if first != base || last != base+80 {
		t.Fatalf("p1 seen = %d..%d, want %d..%d", first, last, base, base+80)
	}
	if err := db.QueryRowContext(ctx, `SELECT first_seen, last_seen FROM players WHERE game_id=? AND server_id=? AND player_ref='p2'`, testGame, testServer).Scan(&first, &last); err != nil {
		t.Fatalf("p2 players row: %v", err)
	}
	if first != base+30 || last != base+30 {
		t.Fatalf("p2 seen = %d..%d, want %d", first, last, base+30)
	}

	// departures
	var reason, standing, release, room, match string
	var away sql.NullInt64
	var round sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT reason, standing, away_ms, release, room_id, match_id, round FROM departures WHERE game_id=? AND player_ref='p1'`, testGame).Scan(&reason, &standing, &away, &release, &room, &match, &round); err != nil {
		t.Fatalf("departure row: %v", err)
	}
	if reason != "left" || !away.Valid || away.Int64 != 100 || release != "1.2.3+b7" || room != "r_room" || match != "m_1" || !round.Valid || round.Int64 != 1 {
		t.Fatalf("departure = %s %s away=%v release=%s room=%s match=%s round=%v", reason, standing, away, release, room, match, round)
	}
	var stMap map[string]any
	if err := json.Unmarshal([]byte(standing), &stMap); err != nil || stMap["placement"].(float64) != 1 {
		t.Fatalf("departure standing = %s (%v)", standing, err)
	}

	// matches
	var started, ended int64
	var mreason string
	if err := db.QueryRowContext(ctx, `SELECT started_at, ended_at, reason FROM matches WHERE game_id=? AND match_id='m_1'`, testGame).Scan(&started, &ended, &mreason); err != nil {
		t.Fatalf("match row: %v", err)
	}
	if started != base+10 || ended != base+60 || mreason != "completed" {
		t.Fatalf("match = %d..%d %s", started, ended, mreason)
	}

	// rounds
	var activity, rules, rrelease, endReason, flags string
	var rstart, rend, dur int64
	if err := db.QueryRowContext(ctx, `SELECT activity, rules_version, release, started_at, ended_at, duration_ms, end_reason, flags FROM rounds WHERE game_id=? AND match_id='m_1' AND round=1`, testGame).Scan(&activity, &rules, &rrelease, &rstart, &rend, &dur, &endReason, &flags); err != nil {
		t.Fatalf("round row: %v", err)
	}
	if activity != "gather" || rules != "gather-1" || rrelease != "1.2.3+b7" || rstart != base+20 || rend != base+50 || dur != 5000 || endReason != "completed" || flags != `["overtime"]` {
		t.Fatalf("round = %s %s %s %d..%d %d %s %s", activity, rules, rrelease, rstart, rend, dur, endReason, flags)
	}

	// round_players p1: score + participation merged
	var score, placement sql.NullFloat64
	var status string
	var possible, active, actions sql.NullInt64
	var stats string
	if err := db.QueryRowContext(ctx, `SELECT score, placement, status, possible_ms, active_ms, actions, stats FROM round_players WHERE game_id=? AND match_id='m_1' AND round=1 AND player_ref='p1'`, testGame).Scan(&score, &placement, &status, &possible, &active, &actions, &stats); err != nil {
		t.Fatalf("rp p1: %v", err)
	}
	if !score.Valid || score.Float64 != 10 || !placement.Valid || placement.Float64 != 1 || status != "active" ||
		possible.Int64 != 5000 || active.Int64 != 4000 || actions.Int64 != 12 {
		t.Fatalf("rp p1 = score %v place %v status %s poss %v active %v actions %v", score, placement, status, possible, active, actions)
	}
	if stats != `{"full_bag":true,"gems_per_second":5}` {
		t.Fatalf("rp p1 stats = %s", stats)
	}

	// round_players p2: missing score/placement preserved as NULL, stats still stored
	if err := db.QueryRowContext(ctx, `SELECT score, placement, status, stats FROM round_players WHERE game_id=? AND match_id='m_1' AND round=1 AND player_ref='p2'`, testGame).Scan(&score, &placement, &status, &stats); err != nil {
		t.Fatalf("rp p2: %v", err)
	}
	if score.Valid || placement.Valid || status != "" || stats != `{"full_bag":false}` {
		t.Fatalf("rp p2 = score %v place %v status %q stats %s", score, placement, status, stats)
	}

	// Dirty marker for the UTC day.
	var dirty int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM agg_dirty WHERE game_id=? AND server_id=? AND day='2026-01-15'`, testGame, testServer).Scan(&dirty); err != nil || dirty != 1 {
		t.Fatalf("agg_dirty = %d, %v", dirty, err)
	}

	// Re-apply the identical batch: every table must be unchanged.
	applyEvents(t, st, testGame, testServer, events)
	for _, tc := range []struct {
		table string
		want  int
	}{
		{"players", 2}, {"departures", 1}, {"matches", 1}, {"rounds", 1}, {"round_players", 2},
	} {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+tc.table+` WHERE game_id=?`, testGame).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != tc.want {
			t.Fatalf("%s rows after re-apply = %d, want %d", tc.table, n, tc.want)
		}
	}
	// score from after player.round still intact after re-apply
	if err := db.QueryRowContext(ctx, `SELECT score FROM round_players WHERE game_id=? AND player_ref='p1'`, testGame).Scan(&score); err != nil || !score.Valid || score.Float64 != 10 {
		t.Fatalf("p1 score after re-apply = %v, %v", score, err)
	}
}

func TestProjectScoresWithoutMatchOrRound(t *testing.T) {
	st := openStore(t)
	installManifest(t, st, filepath.Join("..", "..", "testdata", "games", "persistent-world.json"))
	game := "persistent-world"
	base := time.Date(2026, 1, 15, 11, 0, 0, 0, time.UTC).UnixMilli()
	installRun(t, st, game, testServer, testRun, "2.0.0", "b9", base-1000)
	e1 := mkEvent("scores.recorded", base, evOpts{props: map[string]any{
		"activity": "fishing", "rules_version": "fishing-1",
		"results": []any{
			map[string]any{"player_ref": "persist1", "score": 42.0, "stats": map[string]any{"released": true}},
		},
	}})
	e1.RecordID = "roundless-1"
	e2 := mkEvent("scores.recorded", base+1000, evOpts{props: map[string]any{
		"activity": "fishing", "rules_version": "fishing-1",
		"results": []any{
			map[string]any{"player_ref": "persist1", "score": 7.0},
		},
	}})
	e2.RecordID = "roundless-2"
	// Apply the two events without overwriting their explicit record ids.
	ctx := context.Background()
	if _, err := st.InsertEvents(ctx, game, testServer, []store.Event{e1, e2}); err != nil {
		t.Fatal(err)
	}
	if err := project.Apply(ctx, st, game, testServer, []store.Event{e1, e2}); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ReadDB().QueryContext(ctx, `SELECT match_id, round, activity, rules_version, score FROM round_players WHERE game_id=? AND player_ref='persist1' ORDER BY score`, game)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	var match1, match2 string
	for rows.Next() {
		var matchID, activity, rules string
		var round int
		var score sql.NullFloat64
		if err := rows.Scan(&matchID, &round, &activity, &rules, &score); err != nil {
			t.Fatal(err)
		}
		if round != 0 || activity != "fishing" || rules != "fishing-1" || !score.Valid {
			t.Fatalf("synthetic row = match %q round %d %s %s score %v", matchID, round, activity, rules, score)
		}
		if !strings.HasPrefix(matchID, "s_") {
			t.Fatalf("synthetic match_id = %q, want s_ prefix", matchID)
		}
		if count == 0 {
			match1 = matchID
		} else {
			match2 = matchID
		}
		count++
	}
	rows.Close()
	if count != 2 || match1 == match2 {
		t.Fatalf("roundless score rows = %d (match ids %q %q), want 2 distinct synthetic rows", count, match1, match2)
	}
	// No rounds row was created.
	var rounds int
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM rounds WHERE game_id=?`, game).Scan(&rounds); err != nil || rounds != 0 {
		t.Fatalf("rounds rows = %d, %v; want 0", rounds, err)
	}
	// players row exists for the result ref, last_seen updated.
	var seen int64
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT last_seen FROM players WHERE game_id=? AND player_ref='persist1'`, game).Scan(&seen); err != nil || seen != base+1000 {
		t.Fatalf("player last_seen = %d, %v", seen, err)
	}
	// Re-applying the same events is idempotent (same synthetic keys).
	if err := project.Apply(ctx, st, game, testServer, []store.Event{e1, e2}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT count(*) FROM round_players WHERE game_id=? AND player_ref='persist1'`, game).Scan(&n); err != nil || n != 2 {
		t.Fatalf("rows after re-apply = %d, err=%v; want 2", n, err)
	}
}
