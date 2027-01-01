package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/aggregate"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/project"
	"github.com/ammunoz/peekaboo/internal/store"
)

var modSeq int

type mEvOpts struct {
	room, match string
	round       *int
	player      string
	props       map[string]any
	release     string
	platform    string
}

func mEv(name string, at int64, o mEvOpts) store.Event {
	modSeq++
	rel := o.release
	if rel == "" {
		rel = "1.0.0"
	}
	plat := o.platform
	if plat == "" {
		plat = "linux"
	}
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
		RecordID:   fmt.Sprintf("mod-rec-%d", modSeq),
		OccurredAt: at,
		ReceivedAt: at + 1,
		Name:       name,
		Version:    1,
		PlayerRef:  o.player,
		RoomID:     o.room,
		MatchID:    o.match,
		Round:      o.round,
		Activity:   mStr(o.props, "activity"),
		Release:    rel,
		Platform:   plat,
		Payload:    string(raw),
	}
}

func mStr(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func intp(v int) *int { return &v }

func seedEvents(t *testing.T, st *store.Store, gameID, serverID string, events []store.Event) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.InsertEvents(ctx, gameID, serverID, events); err != nil {
		t.Fatalf("InsertEvents: %v", err)
	}
	if err := project.Apply(ctx, st, gameID, serverID, events); err != nil {
		t.Fatalf("project.Apply: %v", err)
	}
}

func runAggregate(t *testing.T, st *store.Store) {
	t.Helper()
	w := &aggregate.Worker{Store: st, RawDays: 90, Now: time.Now}
	if _, _, err := w.Tick(context.Background()); err != nil {
		t.Fatalf("aggregate Tick: %v", err)
	}
}

func getJSON(h *harness, path, login string) (int, map[string]any) {
	h.t.Helper()
	rec := h.request("GET", path, reqOpts{login: login})
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func postJSON(h *harness, path, login, body string) (int, map[string]any) {
	h.t.Helper()
	token := h.csrf(login)
	rec := h.request("POST", path, reqOpts{
		login: login,
		body:  body,
		headers: map[string]string{
			"Origin":          "https://" + tsHost,
			"X-Peekaboo-CSRF": token,
		},
	})
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestModuleNavScreens(t *testing.T) {
	st, h, _ := seed(t)
	hs := newHarness(t, config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "viewer", Game: gameB, Role: config.RoleViewer},
		{Login: "op", Game: gameA, Role: config.RoleOperator},
	}, false, st, h)

	_, nav := getJSON(hs, "/api/v1/nav", "viewer")
	byID := map[string][]string{}
	for _, g := range nav["games"].([]any) {
		gm := g.(map[string]any)
		var screens []string
		for _, s := range gm["screens"].([]any) {
			screens = append(screens, s.(string))
		}
		byID[gm["game_id"].(string)] = screens
	}
	wantMinimal := "[overview crashes explore live matches scores participation players engagement feedback audience alerts releases]"
	if got := fmt.Sprint(byID[gameA]); got != wantMinimal {
		t.Fatalf("minimal viewer screens = %s, want %s", got, wantMinimal)
	}
	if got := fmt.Sprint(byID[gameB]); got != "[overview crashes explore audience alerts releases]" {
		t.Fatalf("plain viewer screens = %s", got)
	}
	_, nav = getJSON(hs, "/api/v1/nav", "op")
	for _, g := range nav["games"].([]any) {
		gm := g.(map[string]any)
		screens := fmt.Sprint(gm["screens"])
		if !strings.HasSuffix(screens, "engagement feedback audience alerts releases audit]") {
			t.Fatalf("operator screens = %s, want audit last", screens)
		}
	}
}

func TestModuleCapabilityHidingAndRoles(t *testing.T) {
	st, h, _ := seed(t)
	hs := newHarness(t, config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "plain", Game: gameB, Role: config.RoleViewer},
		{Login: "stranger", Game: gameB, Role: config.RoleViewer},
	}, false, st, h)

	paths := []string{
		"/live", "/matches", "/scores", "/participation", "/departures",
		"/players", "/engagement",
	}
	for _, p := range paths {
		if code, body := getJSON(hs, "/api/v1/games/"+gameA+p, "viewer"); code != 200 {
			t.Fatalf("viewer GET %s = %d %v", p, code, body)
		}
		if code, _ := getJSON(hs, "/api/v1/games/"+gameB+p, "plain"); code != 404 {
			t.Fatalf("capability-less GET %s = %d, want 404", p, code)
		}
		if code, _ := getJSON(hs, "/api/v1/games/"+gameA+p, "stranger"); code != 404 {
			t.Fatalf("no-grant GET %s = %d, want 404", p, code)
		}
		if code, _ := getJSON(hs, "/api/v1/games/unknown-game"+p, "viewer"); code != 404 {
			t.Fatalf("unknown game GET %s = %d, want 404", p, code)
		}
	}
	// Explore requires CSRF as a POST.
	rec := hs.request("POST", "/api/v1/games/"+gameA+"/explore", reqOpts{login: "viewer", body: `{"event":"player.joined"}`})
	if rec.Code != 403 {
		t.Fatalf("explore without CSRF = %d, want 403", rec.Code)
	}
	if code, _ := postJSON(hs, "/api/v1/games/"+gameB+"/explore", "plain", `{"event":"player.joined"}`); code != 200 {
		t.Fatalf("explore on plain game = %d, want 200", code)
	}
}

func TestExploreValidationAndResults(t *testing.T) {
	st, h, _ := seed(t)
	hs := newHarness(t, config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "other", Game: gameB, Role: config.RoleViewer},
	}, false, st, h)
	base := time.Now().Add(-2 * time.Hour).UnixMilli()
	events := []store.Event{
		mEv("player.joined", base, mEvOpts{player: "p1", release: "1.0.0"}),
		mEv("player.joined", base+1000, mEvOpts{player: "p2", release: "1.0.0"}),
		mEv("match.started", base+2000, mEvOpts{match: "m1"}),
		mEv("game.powerup", base+3000, mEvOpts{player: "p1", props: map[string]any{"kind": "speed"}}),
		mEv("game.powerup", base+4000, mEvOpts{player: "p2", props: map[string]any{"kind": "shield"}}),
	}
	seedEvents(t, st, gameA, serverA, events)
	// Event belonging to another game must never leak into gameA explore.
	seedEvents(t, st, gameB, "client", []store.Event{
		mEv("player.joined", base+5000, mEvOpts{player: "p9"}),
		mEv("player.joined", base+6000, mEvOpts{player: "p9"}),
	})

	badBodies := []string{
		`{"event":"nope"}`,
		`{"event":"game.nope"}`,
		`{"event":"player.joined","measure":"avg"}`,
		`{"event":"player.joined","split_by":"room"}`,
		`{"event":"player.joined","filters":[{"prop":"nope","op":"eq","value":1}]}`,
		`{"event":"player.joined","filters":[{"prop":"player_ref","op":"like","value":"p1"}]}`,
		`{"event":"player.joined","filters":[{"prop":"player_ref) OR 1=1 --","op":"eq","value":"p1"}]}`,
		`{"event":"player.joined","filters":[{"prop":"player_ref","op":"eq","value":null}]}`,
		`{"event":"player.joined","filters":[{"prop":"player_ref","op":"in","value":[]}]}`,
		`{"event":"game.powerup","filters":[{"prop":"weapon","op":"eq","value":"x"}]}`,
		`{"event":"player.joined","range":"999d"}`,
		`{"event":"player.joined","bucket":"week"}`,
		`{"event":"player.joined","extra":1}`,
		`not json`,
	}
	for _, body := range badBodies {
		code, out := postJSON(hs, "/api/v1/games/"+gameA+"/explore", "viewer", body)
		if code != 400 {
			t.Fatalf("explore %s = %d %v, want 400", body, code, out)
		}
		if body == `{"event":"nope"}` {
			if msg, _ := out["message"].(string); msg == "" {
				t.Fatalf("validation error missing clear message: %v", out)
			}
		}
	}
	// Table still intact after injection attempt.
	var cnt int
	if err := st.ReadDB().QueryRowContext(context.Background(), `SELECT count(*) FROM events`).Scan(&cnt); err != nil || cnt != 7 {
		t.Fatalf("events count after injection attempts = %d, err=%v", cnt, err)
	}

	// Count and unique players, cross-game isolation.
	code, out := postJSON(hs, "/api/v1/games/"+gameA+"/explore", "viewer",
		`{"event":"player.joined","measure":"unique_players","split_by":"release","range":"2d","bucket":"hour"}`)
	if code != 200 {
		t.Fatalf("explore joined = %d %v", code, out)
	}
	if out["source"] != "raw" || out["split_by"] != "release" || out["bucket"] != "hour" {
		t.Fatalf("explore meta = %v", out)
	}
	buckets := out["buckets"].([]any)
	if len(buckets) != 1 {
		t.Fatalf("explore buckets = %v", buckets)
	}
	b0 := buckets[0].(map[string]any)
	if b0["group"] != "1.0.0" || b0["value"].(float64) != 2 {
		t.Fatalf("explore bucket = %v, want group 1.0.0 value 2 (no other game leak)", b0)
	}

	// Declared event prop eq + in.
	_, out = postJSON(hs, "/api/v1/games/"+gameA+"/explore", "viewer",
		`{"event":"game.powerup","measure":"count","split_by":"none","filters":[{"prop":"kind","op":"eq","value":"speed"}],"range":"2d","bucket":"day"}`)
	buckets = out["buckets"].([]any)
	if len(buckets) != 1 || buckets[0].(map[string]any)["value"].(float64) != 1 {
		t.Fatalf("explore eq = %v", out)
	}
	if _, has := buckets[0].(map[string]any)["group"]; has {
		t.Fatalf("split_by none must omit group: %v", buckets[0])
	}
	_, out = postJSON(hs, "/api/v1/games/"+gameA+"/explore", "viewer",
		`{"event":"game.powerup","measure":"count","filters":[{"prop":"kind","op":"in","value":["speed","shield"]}],"range":"2d"}`)
	buckets = out["buckets"].([]any)
	if len(buckets) != 1 || buckets[0].(map[string]any)["value"].(float64) != 2 {
		t.Fatalf("explore in = %v", out)
	}
	// Injection-looking filter value is parameterised and matches nothing.
	_, out = postJSON(hs, "/api/v1/games/"+gameA+"/explore", "viewer",
		`{"event":"player.joined","measure":"count","filters":[{"prop":"player_ref","op":"eq","value":"p1' OR '1'='1"}],"range":"2d"}`)
	if len(out["buckets"].([]any)) != 0 {
		t.Fatalf("injection value matched rows: %v", out)
	}
	// Other game's grant cannot query gameA.
	if code, _ := postJSON(hs, "/api/v1/games/"+gameA+"/explore", "other", `{"event":"player.joined"}`); code != 404 {
		t.Fatalf("explore cross game = %d, want 404", code)
	}
}

func TestScoresRulesSeparationStatsAndSeatPersistent(t *testing.T) {
	st, h, _ := seed(t)
	hs := newHarness(t, config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "viewer", Game: "persistent-world", Role: config.RoleViewer},
	}, false, st, h)
	base := time.Now().Add(-1 * time.Hour).UnixMilli()
	round1 := intp(1)
	round2 := intp(2)
	seedEvents(t, st, gameA, serverA, []store.Event{
		mEv("scores.recorded", base, mEvOpts{match: "m1", round: round1, props: map[string]any{
			"activity": "gather", "rules_version": "gather-1",
			"results": []any{
				map[string]any{"player_ref": "p1", "score": 10.0, "stats": map[string]any{"full_bag": true}},
				map[string]any{"player_ref": "p2", "score": 20.0, "stats": map[string]any{"full_bag": false}},
				map[string]any{"player_ref": "p3", "stats": map[string]any{"full_bag": true}},
			},
		}}),
		mEv("scores.recorded", base+1000, mEvOpts{match: "m1", round: round2, props: map[string]any{
			"activity": "gather", "rules_version": "gather-2",
			"results": []any{
				map[string]any{"player_ref": "p1", "score": 100.0, "stats": map[string]any{"full_bag": false}},
			},
		}}),
	})

	// Persistent game manifest + scores with no rounds.
	pdata, err := os.ReadFile(filepath.Join("..", "..", "testdata", "games", "persistent-world.json"))
	if err != nil {
		t.Fatal(err)
	}
	putManifest(t, st, pdata)
	if err := st.CreateServer(context.Background(), &store.Server{
		GameID: "persistent-world", ServerID: "world", Kind: "dedicated", CreatedAt: 1000,
	}); err != nil {
		t.Fatal(err)
	}
	seedEvents(t, st, "persistent-world", "world", []store.Event{
		mEv("scores.recorded", base, mEvOpts{props: map[string]any{
			"activity": "fishing", "rules_version": "fishing-1",
			"results": []any{
				map[string]any{"player_ref": "persist1", "score": 42.0, "stats": map[string]any{"released": true}},
				map[string]any{"player_ref": "persist2", "score": 7.0, "stats": map[string]any{"released": false}},
			},
		}}),
		mEv("scores.recorded", base+1000, mEvOpts{props: map[string]any{
			"activity": "fishing", "rules_version": "fishing-2",
			"results": []any{
				map[string]any{"player_ref": "persist1", "score": 5.0, "stats": map[string]any{"released": true}},
			},
		}}),
	})
	runAggregate(t, st)

	code, out := getJSON(hs, "/api/v1/games/"+gameA+"/scores?range=2d&activity=gather", "viewer")
	if code != 200 {
		t.Fatalf("scores = %d %v", code, out)
	}
	if out["identity"] != "seat" || out["source"] != "raw" {
		t.Fatalf("scores meta = identity %v source %v", out["identity"], out["source"])
	}
	series := out["series"].([]any)
	if len(series) != 2 {
		t.Fatalf("rules versions merged or missing: %v", series)
	}
	byRules := map[string]map[string]any{}
	for _, s := range series {
		sm := s.(map[string]any)
		byRules[sm["rules_version"].(string)] = sm
	}
	s1 := byRules["gather-1"]
	if s1 == nil || byRules["gather-2"] == nil {
		t.Fatalf("missing separate series: %v", byRules)
	}
	if s1["n"].(float64) != 2 || s1["low_sample"] != true {
		t.Fatalf("gather-1 n/low_sample = %v %v", s1["n"], s1["low_sample"])
	}
	score := s1["score"].(map[string]any)
	if score["p50"].(float64) != 15 || score["min"].(float64) != 10 || score["max"].(float64) != 20 {
		t.Fatalf("gather-1 score summary = %v", score)
	}
	stats := s1["stats"].([]any)
	if len(stats) != 1 {
		t.Fatalf("gather-1 stats = %v", stats)
	}
	st1 := stats[0].(map[string]any)
	if st1["key"] != "full_bag" || st1["type"] != "flag" || st1["n"].(float64) != 3 {
		t.Fatalf("full_bag stat = %v (must count missing-score row)", st1)
	}
	if got := st1["rate"].(float64); got < 0.666 || got > 0.667 {
		t.Fatalf("full_bag rate = %v, want 2/3", got)
	}
	s2 := byRules["gather-2"]
	if s2["n"].(float64) != 1 || s2["score"].(map[string]any)["p50"].(float64) != 100 {
		t.Fatalf("gather-2 = %v", s2)
	}

	// per_player breakdown, seat within raw window.
	_, out = getJSON(hs, "/api/v1/games/"+gameA+"/scores?range=2d&activity=gather&rules_version=gather-1&per_player=1", "viewer")
	s1 = out["series"].([]any)[0].(map[string]any)
	players := s1["players"].([]any)
	if len(players) != 3 {
		t.Fatalf("player breakdown len = %d, want 3 (%v)", len(players), players)
	}
	p1 := players[0].(map[string]any)
	if p1["player_ref"] != "p1" || p1["p50"].(float64) != 10 {
		t.Fatalf("p1 breakdown = %v", p1)
	}

	// metric filter.
	_, out = getJSON(hs, "/api/v1/games/"+gameA+"/scores?range=2d&metric=stat:full_bag", "viewer")
	for _, s := range out["series"].([]any) {
		sm := s.(map[string]any)
		if sm["score"] != nil {
			t.Fatalf("metric=stat filter returned score for %v", sm["rules_version"])
		}
	}
	// rules filter and release filter.
	_, out = getJSON(hs, "/api/v1/games/"+gameA+"/scores?range=2d&rules_version=gather-2", "viewer")
	if len(out["series"].([]any)) != 1 {
		t.Fatalf("rules filter = %v", out["series"])
	}
	_, out = getJSON(hs, "/api/v1/games/"+gameA+"/scores?range=2d&release=9.9.9", "viewer")
	if len(out["series"].([]any)) != 0 {
		t.Fatalf("unknown release returned series: %v", out["series"])
	}
	// Seat per-player over a long range clamps to raw.
	_, out = getJSON(hs, "/api/v1/games/"+gameA+"/scores?range=120d&per_player=1", "viewer")
	if out["source"] != "raw" {
		t.Fatalf("seat long-range per_player source = %v, want raw", out["source"])
	}

	// Persistent game: long range uses aggregates including player-level rows.
	code, out = getJSON(hs, "/api/v1/games/persistent-world/scores?range=120d&per_player=1", "viewer")
	if code != 200 {
		t.Fatalf("persistent scores = %d %v", code, out)
	}
	if out["identity"] != "persistent" || out["source"] != "aggregate" {
		t.Fatalf("persistent meta = %v %v", out["identity"], out["source"])
	}
	byRules = map[string]map[string]any{}
	for _, s := range out["series"].([]any) {
		sm := s.(map[string]any)
		byRules[sm["rules_version"].(string)] = sm
	}
	if len(byRules) != 2 {
		t.Fatalf("persistent rules series = %v", byRules)
	}
	f1 := byRules["fishing-1"]
	if f1["n"].(float64) != 2 {
		t.Fatalf("fishing-1 n = %v, want 2", f1["n"])
	}
	var foundPersist1 bool
	for _, p := range f1["players"].([]any) {
		pm := p.(map[string]any)
		if pm["player_ref"] == "persist1" {
			foundPersist1 = true
			if pm["p50"].(float64) != 42 {
				t.Fatalf("persist1 aggregate p50 = %v, want 42", pm["p50"])
			}
		}
	}
	if !foundPersist1 {
		t.Fatalf("persistent player aggregate rows missing: %v", f1["players"])
	}
	// Persistent raw path still works for short range.
	_, out = getJSON(hs, "/api/v1/games/persistent-world/scores?range=2d&per_player=1", "viewer")
	if out["source"] != "raw" {
		t.Fatalf("persistent short range source = %v", out["source"])
	}
}

func TestParticipationDeparturesPlayersMatchesEngagementLive(t *testing.T) {
	st, h, _ := seed(t)
	hs := newHarness(t, config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
	}, false, st, h)
	base := time.Now().Add(-2 * time.Hour).UnixMilli()
	round := intp(1)
	events := []store.Event{
		mEv("player.joined", base, mEvOpts{player: "p1", room: "r_room"}),
		mEv("player.joined", base+1000, mEvOpts{player: "p2", room: "r_room"}),
		mEv("match.started", base+2000, mEvOpts{match: "m1", room: "r_room"}),
		mEv("round.started", base+3000, mEvOpts{match: "m1", room: "r_room", round: round, props: map[string]any{"activity": "gather"}}),
		mEv("scores.recorded", base+4000, mEvOpts{match: "m1", round: round, props: map[string]any{
			"activity": "gather", "rules_version": "gather-1",
			"results": []any{
				map[string]any{"player_ref": "p1", "score": 10.0, "placement": 1.0, "stats": map[string]any{"full_bag": true}},
				map[string]any{"player_ref": "p2", "score": 20.0, "stats": map[string]any{"full_bag": false}},
				map[string]any{"player_ref": "p3", "score": 5.0, "stats": map[string]any{"full_bag": false}},
			},
		}}),
		mEv("player.round", base+5000, mEvOpts{match: "m1", round: round, player: "p1", props: map[string]any{
			"activity": "gather", "status": "active", "possible_ms": 5000.0, "active_ms": 4000.0, "actions": 10.0,
		}}),
		mEv("player.round", base+6000, mEvOpts{match: "m1", round: round, player: "p2", props: map[string]any{
			"activity": "gather", "status": "idle", "possible_ms": 5000.0, "active_ms": 0.0, "actions": 0.0,
		}}),
		mEv("round.finished", base+8000, mEvOpts{match: "m1", room: "r_room", round: round, props: map[string]any{
			"activity": "gather", "duration_ms": 5000.0, "end_reason": "completed", "flags": []any{"overtime"},
		}}),
		mEv("match.ended", base+9000, mEvOpts{match: "m1", room: "r_room", props: map[string]any{"reason": "completed"}}),
		mEv("player.departed", base+10000, mEvOpts{player: "p1", room: "r_room", match: "m1", round: round, props: map[string]any{
			"reason": "left", "standing": map[string]any{"placement": 1},
		}}),
		mEv("player.departed", base+11000, mEvOpts{player: "p2", room: "r_room", match: "m1", props: map[string]any{
			"reason": "left", "standing": map[string]any{"placement": 2},
		}}),
		mEv("player.departed", base+12000, mEvOpts{player: "p3", room: "r_room", match: "m1", props: map[string]any{
			"reason": "dropped_lost",
		}}),
	}
	seedEvents(t, st, gameA, serverA, events)
	runAggregate(t, st)

	// Participation raw.
	code, out := getJSON(hs, "/api/v1/games/"+gameA+"/participation?range=2d&activity=gather", "viewer")
	if code != 200 {
		t.Fatalf("participation = %d %v", code, out)
	}
	counts := out["counts"].(map[string]any)
	if counts["active"].(float64) != 1 || counts["idle"].(float64) != 1 || counts["not_reported"].(float64) != 1 || out["total"].(float64) != 3 {
		t.Fatalf("participation counts = %v total %v", counts, out["total"])
	}
	pcts := out["percentages"].(map[string]any)
	if p := pcts["active"].(float64); p < 33.33 || p > 33.34 {
		t.Fatalf("active pct = %v", p)
	}
	byAct := out["by_activity"].([]any)
	if len(byAct) != 1 {
		t.Fatalf("by_activity = %v", byAct)
	}
	ba := byAct[0].(map[string]any)
	if ba["activity"] != "gather" || ba["rules_version"] != "gather-1" || ba["n"].(float64) != 3 {
		t.Fatalf("by_activity item = %v", ba)
	}
	// Participation aggregate path.
	_, out = getJSON(hs, "/api/v1/games/"+gameA+"/participation?range=120d", "viewer")
	if out["source"] != "aggregate" {
		t.Fatalf("participation long-range source = %v", out["source"])
	}
	counts = out["counts"].(map[string]any)
	if counts["active"].(float64) != 1 || counts["idle"].(float64) != 1 {
		t.Fatalf("participation agg counts = %v", counts)
	}

	// Departures raw.
	code, out = getJSON(hs, "/api/v1/games/"+gameA+"/departures?range=2d", "viewer")
	if code != 200 {
		t.Fatalf("departures = %d %v", code, out)
	}
	if out["total"].(float64) != 3 {
		t.Fatalf("departures total = %v", out["total"])
	}
	byReason := map[string]float64{}
	for _, r := range out["by_reason"].([]any) {
		rm := r.(map[string]any)
		byReason[rm["reason"].(string)] = rm["count"].(float64)
	}
	if byReason["left"] != 2 || byReason["dropped_lost"] != 1 {
		t.Fatalf("departures by_reason = %v", byReason)
	}
	byBand := map[string]float64{}
	for _, b := range out["by_standing"].([]any) {
		bm := b.(map[string]any)
		byBand[bm["band"].(string)] = bm["count"].(float64)
	}
	if byBand["1"] != 1 || byBand["2-3"] != 1 || byBand["4+"] != 0 || byBand["none"] != 1 {
		t.Fatalf("departures by_standing = %v", byBand)
	}
	if len(out["recent"].([]any)) != 3 {
		t.Fatalf("departures recent = %v", out["recent"])
	}
	// Departures aggregate path.
	_, out = getJSON(hs, "/api/v1/games/"+gameA+"/departures?range=120d", "viewer")
	if out["source"] != "aggregate" || out["total"].(float64) != 3 {
		t.Fatalf("departures agg = %v", out)
	}

	// Players list.
	code, out = getJSON(hs, "/api/v1/games/"+gameA+"/players?range=2d", "viewer")
	if code != 200 {
		t.Fatalf("players = %d %v", code, out)
	}
	if out["identity"] != "seat" {
		t.Fatalf("players identity = %v", out["identity"])
	}
	players := out["players"].([]any)
	if len(players) != 3 {
		t.Fatalf("players len = %d, want 3", len(players))
	}
	byRef := map[string]map[string]any{}
	for _, p := range players {
		pm := p.(map[string]any)
		byRef[pm["player_ref"].(string)] = pm
	}
	p1 := byRef["p1"]
	if p1["rounds"].(float64) != 1 || p1["active_ms"].(float64) != 4000 || p1["score_summary"].(map[string]any)["p50"].(float64) != 10 {
		t.Fatalf("p1 players row = %v", p1)
	}
	if byRef["p3"]["score_summary"].(map[string]any)["p50"].(float64) != 5 {
		t.Fatalf("p3 players row = %v", byRef["p3"])
	}
	// Server filter scoping.
	_, out = getJSON(hs, "/api/v1/games/"+gameA+"/players?range=2d&server=nope", "viewer")
	if len(out["players"].([]any)) != 0 {
		t.Fatalf("players wrong server = %v", out["players"])
	}

	// Player detail.
	code, out = getJSON(hs, "/api/v1/games/"+gameA+"/players/p1?range=2d", "viewer")
	if code != 200 {
		t.Fatalf("player detail = %d %v", code, out)
	}
	if len(out["rounds"].([]any)) != 1 || len(out["scores"].([]any)) != 1 || len(out["departures"].([]any)) != 1 {
		t.Fatalf("player detail parts = rounds %v scores %v departures %v", out["rounds"], out["scores"], out["departures"])
	}
	if len(out["participation"].([]any)) != 1 || out["participation"].([]any)[0].(map[string]any)["status"] != "active" {
		t.Fatalf("player detail participation = %v", out["participation"])
	}
	if code, _ := getJSON(hs, "/api/v1/games/"+gameA+"/players/nope", "viewer"); code != 404 {
		t.Fatalf("unknown player = %d, want 404", code)
	}

	// Matches.
	code, out = getJSON(hs, "/api/v1/games/"+gameA+"/matches?range=2d", "viewer")
	if code != 200 || len(out["matches"].([]any)) != 1 {
		t.Fatalf("matches = %d %v", code, out)
	}
	m := out["matches"].([]any)[0].(map[string]any)
	if m["match_id"] != "m1" || m["rounds"].(float64) != 1 || m["players"].(float64) != 3 || m["reason"] != "completed" || m["ended_at"] == nil {
		t.Fatalf("match item = %v", m)
	}

	// Engagement.
	code, out = getJSON(hs, "/api/v1/games/"+gameA+"/engagement?range=2d", "viewer")
	if code != 200 {
		t.Fatalf("engagement = %d %v", code, out)
	}
	funnel := map[string]float64{}
	for _, f := range out["funnel"].([]any) {
		fm := f.(map[string]any)
		funnel[fm["step"].(string)] = fm["count"].(float64)
	}
	if funnel["match.started"] != 1 || funnel["player.joined"] != 2 || funnel["round.started"] != 1 || funnel["round.finished"] != 1 || funnel["match.ended"] != 1 {
		t.Fatalf("funnel = %v", funnel)
	}
	if len(out["departures"].([]any)) == 0 {
		t.Fatalf("engagement departures over time empty: %v", out)
	}
	var activeMS float64
	for _, a := range out["activity"].([]any) {
		activeMS += a.(map[string]any)["active_ms"].(float64)
	}
	if activeMS != 4000 {
		t.Fatalf("engagement activity active_ms = %v, want 4000", activeMS)
	}

	// Live rooms from hub.
	h.ApplyRooms(gameA, serverA, []hub.RoomChange{{RoomID: "r_room", State: map[string]any{"phase": "waiting"}}})
	code, out = getJSON(hs, "/api/v1/games/"+gameA+"/live", "viewer")
	if code != 200 {
		t.Fatalf("live = %d %v", code, out)
	}
	servers := out["servers"].([]any)
	if len(servers) == 0 {
		t.Fatalf("live servers empty")
	}
	srv := servers[0].(map[string]any)
	rooms := srv["rooms"].([]any)
	if len(rooms) != 1 || rooms[0].(map[string]any)["room_id"] != "r_room" {
		t.Fatalf("live rooms = %v", rooms)
	}
	if rooms[0].(map[string]any)["state"].(map[string]any)["phase"] != "waiting" {
		t.Fatalf("live room state = %v", rooms[0])
	}
	h.ApplyRooms(gameA, serverA, []hub.RoomChange{{RoomID: "r_room", Remove: true}})
	_, out = getJSON(hs, "/api/v1/games/"+gameA+"/live", "viewer")
	if len(out["servers"].([]any)[0].(map[string]any)["rooms"].([]any)) != 0 {
		t.Fatalf("live room not removed: %v", out)
	}
}
