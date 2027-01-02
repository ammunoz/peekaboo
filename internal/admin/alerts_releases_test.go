package admin_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/store"
)

func putJSON(h *harness, path, login, body string) (int, map[string]any) {
	h.t.Helper()
	token := h.csrf(login)
	rec := h.request("PUT", path, reqOpts{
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

func TestAlertsAPIRolesAuditSSEAndRules(t *testing.T) {
	st, h, _ := seed(t)
	hs := newHarness(t, config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "mod", Game: gameA, Role: config.RoleModerator},
		{Login: "op", Game: gameA, Role: config.RoleOperator},
		{Login: "plain", Game: gameB, Role: config.RoleViewer},
	}, false, st, h)
	ctx := context.Background()

	// Rules were seeded when the servers were created.
	code, out := getJSON(hs, "/api/v1/games/"+gameA+"/alert-rules?server=prod", "viewer")
	if code != 200 {
		t.Fatalf("alert-rules = %d %v", code, out)
	}
	if len(out["rules"].([]any)) != 7 {
		t.Fatalf("dedicated rules = %v", out["rules"])
	}
	code, out = getJSON(hs, "/api/v1/games/"+gameB+"/alert-rules", "plain")
	if code != 200 {
		t.Fatalf("client rules = %d %v", code, out)
	}
	clientRules := out["rules"].([]any)
	if len(clientRules) != 2 {
		t.Fatalf("client rules = %v, want 2", clientRules)
	}
	for _, r := range clientRules {
		kind := r.(map[string]any)["kind"].(string)
		if kind != "crash_loop" && kind != "error_spike" {
			t.Fatalf("client rule kind = %s", kind)
		}
	}
	// Unknown game / no grant scoping.
	if code, _ := getJSON(hs, "/api/v1/games/"+gameA+"/alert-rules", "plain"); code != 404 {
		t.Fatalf("cross-game alert-rules = %d, want 404", code)
	}

	// Create a pending alert.
	now := time.Now().UnixMilli()
	if err := st.CreateAlert(ctx, store.Alert{
		GameID: gameA, ServerID: serverA, Kind: store.AlertCrashLoop, State: store.AlertPending,
		Message: "3 unclean exits", Value: 3, Context: `{"unclean":3}`, OpenedAt: now,
	}, "system"); err != nil {
		t.Fatal(err)
	}
	code, out = getJSON(hs, "/api/v1/games/"+gameA+"/alerts?state=pending&server=prod", "viewer")
	if code != 200 || out["source"] != "raw" {
		t.Fatalf("alerts list = %d %v", code, out)
	}
	list := out["alerts"].([]any)
	if len(list) != 1 {
		t.Fatalf("alerts = %v", list)
	}
	av := list[0].(map[string]any)
	for _, key := range []string{"alert_id", "game_id", "server_id", "kind", "severity", "state", "message",
		"value", "context", "opened_at", "fired_at", "acknowledged_at", "acknowledged_by", "resolved_at"} {
		if _, ok := av[key]; !ok {
			t.Fatalf("alert view missing %s: %v", key, av)
		}
	}
	alertID := av["alert_id"].(string)
	if av["state"] != "pending" || av["acknowledged_by"] != "" {
		t.Fatalf("alert view = %v", av)
	}
	if code, _ := getJSON(hs, "/api/v1/games/"+gameA+"/alerts?state=bogus", "viewer"); code != 400 {
		t.Fatalf("bad state = %d, want 400", code)
	}
	if code, _ := getJSON(hs, "/api/v1/games/"+gameA+"/alerts", "plain"); code != 404 {
		t.Fatalf("cross-game alerts = %d, want 404", code)
	}

	// SSE subscriptions see alert transitions.
	var mu sync.Mutex
	seenAlert := false
	h.Subscribe(func(e hub.Event) {
		if e.Type == "alert" && e.GameID == gameA {
			mu.Lock()
			seenAlert = true
			mu.Unlock()
		}
	})

	// Viewer/moderator cannot ack. Moderator can.
	if code, _ := postJSON(hs, "/api/v1/games/"+gameA+"/alerts/"+alertID+"/ack", "viewer", ""); code != 403 {
		t.Fatalf("viewer ack = %d, want 403", code)
	}
	code, out = postJSON(hs, "/api/v1/games/"+gameA+"/alerts/"+alertID+"/ack", "mod", "")
	if code != 200 || out["ok"] != true {
		t.Fatalf("mod ack = %d %v", code, out)
	}
	a := out["alert"].(map[string]any)
	if a["state"] != "acknowledged" || a["acknowledged_by"] != "mod" || a["acknowledged_at"] == nil {
		t.Fatalf("acked alert = %v", a)
	}
	mu.Lock()
	if !seenAlert {
		t.Fatal("ack did not publish SSE alert event")
	}
	mu.Unlock()
	// Audit entry recorded.
	rows, err := st.ListAuditRows(ctx, store.AuditFilter{GameID: gameA, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	foundAck := false
	for _, r := range rows {
		if r.Action == "alert.ack" && r.Actor == "mod" && r.Target == alertID {
			foundAck = true
		}
	}
	if !foundAck {
		t.Fatalf("no alert.ack audit row: %+v", rows)
	}
	// Resolve requires moderator; second resolve idempotent; ack after resolve 409.
	if code, _ := postJSON(hs, "/api/v1/games/"+gameA+"/alerts/"+alertID+"/resolve", "viewer", ""); code != 403 {
		t.Fatalf("viewer resolve = %d, want 403", code)
	}
	code, out = postJSON(hs, "/api/v1/games/"+gameA+"/alerts/"+alertID+"/resolve", "mod", "")
	if code != 200 || out["alert"].(map[string]any)["state"] != "resolved" {
		t.Fatalf("resolve = %d %v", code, out)
	}
	if code, _ := postJSON(hs, "/api/v1/games/"+gameA+"/alerts/"+alertID+"/resolve", "mod", ""); code != 200 {
		t.Fatalf("idempotent resolve = %d, want 200", code)
	}
	if code, _ := postJSON(hs, "/api/v1/games/"+gameA+"/alerts/"+alertID+"/ack", "mod", ""); code != 409 {
		t.Fatalf("ack resolved = %d, want 409", code)
	}
	if code, _ := postJSON(hs, "/api/v1/games/"+gameA+"/alerts/al_missing/ack", "mod", ""); code != 404 {
		t.Fatalf("unknown alert = %d, want 404", code)
	}

	// Rule editing: operator only, validated, audited.
	path := "/api/v1/games/" + gameA + "/alert-rules/crash_loop?server=prod"
	if code, _ := putJSON(hs, path, "viewer", `{"enabled":false}`); code != 403 {
		t.Fatalf("viewer PUT rule = %d, want 403", code)
	}
	if code, _ := putJSON(hs, path, "mod", `{"enabled":false}`); code != 403 {
		t.Fatalf("mod PUT rule = %d, want 403", code)
	}
	for _, bad := range []string{
		`{"params":{"window_s":-1}}`,
		`{"params":{"min_unclean":2,"unknown":1}}`,
		`{"for_s":-1}`,
		`{"hold_s":99999999}`,
		`{"bogus":1}`,
		`not json`,
	} {
		if code, out := putJSON(hs, path, "op", bad); code != 400 {
			t.Fatalf("PUT rule %s = %d %v, want 400", bad, code, out)
		}
	}
	code, out = putJSON(hs, path, "op", `{"enabled":true,"params":{"window_s":900,"min_unclean":5},"for_s":30,"hold_s":120}`)
	if code != 200 {
		t.Fatalf("op PUT rule = %d %v", code, out)
	}
	rule := out["rule"].(map[string]any)
	if rule["enabled"] != true || rule["for_s"].(float64) != 30 || rule["hold_s"].(float64) != 120 {
		t.Fatalf("updated rule = %v", rule)
	}
	params := rule["params"].(map[string]any)
	if params["window_s"].(float64) != 900 || params["min_unclean"].(float64) != 5 {
		t.Fatalf("updated params = %v", params)
	}
	rows, _ = st.ListAuditRows(ctx, store.AuditFilter{GameID: gameA, Limit: 10})
	foundRule := false
	for _, r := range rows {
		if r.Action == "alert_rule.update" && r.Actor == "op" && r.Target == "crash_loop" {
			foundRule = true
		}
	}
	if !foundRule {
		t.Fatalf("no alert_rule.update audit row: %+v", rows)
	}
	// Unknown rule kind and no-grant scoping.
	if code, _ := putJSON(hs, "/api/v1/games/"+gameA+"/alert-rules/nope?server=prod", "op", `{"enabled":false}`); code != 404 {
		t.Fatalf("unknown rule kind = %d, want 404", code)
	}
	if code, _ := putJSON(hs, "/api/v1/games/"+gameB+"/alert-rules/crash_loop?server=client", "op", `{"enabled":false}`); code != 404 {
		t.Fatalf("no-grant rule edit = %d, want 404", code)
	}
}

func TestReleasesAndCompare(t *testing.T) {
	st, h, _ := seed(t)
	// Add a client server to gameA.
	ctx := context.Background()
	if err := st.CreateServer(ctx, &store.Server{GameID: gameA, ServerID: "client", Kind: "client", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	hs := newHarness(t, config.Grants{
		{Login: "viewer", Game: gameA, Role: config.RoleViewer},
		{Login: "plain", Game: gameB, Role: config.RoleViewer},
	}, false, st, h)
	now := time.Now()
	base := now.Add(-2 * time.Hour).UnixMilli()

	// Runs: b2 has one server crash and two client runs (one crash); b1 has one clean server run.
	runs := []struct {
		id, server, kind, app, build string
		start, end                   int64
		clean                        bool
	}{
		{"s1", serverA, "server", "1.0.0", "b1", base, base + 1000, true},
		{"s2", serverA, "server", "1.0.0", "b2", base + 2000, base + 4000, false},
		{"c1", "client", "client", "1.0.0", "b2", base + 3000, base + 4500, false},
		{"c2", "client", "client", "1.0.0", "b2", base + 5000, base + 5500, true},
	}
	for _, r := range runs {
		if err := st.UpsertRun(ctx, store.Run{
			GameID: gameA, ServerID: r.server, RunID: r.id, Kind: r.kind,
			AppVersion: r.app, BuildID: r.build, StartedAt: r.start,
		}); err != nil {
			t.Fatal(err)
		}
		reason := "stopped"
		if !r.clean {
			reason = "crashed"
		}
		if err := st.EndRun(ctx, gameA, r.server, r.id, r.end, reason, r.clean); err != nil {
			t.Fatal(err)
		}
	}
	// Errors: two events in one group for b2, one event in another group for b1.
	g2, err := st.UpsertErrorGroup(ctx, store.ErrorGroup{
		GameID: gameA, ServerID: serverA, Scope: "server", Fingerprint: "f2", Title: "boom2",
		FirstSeen: base, LastSeen: base, Count: 2, Sample: "{}",
	})
	if err != nil {
		t.Fatal(err)
	}
	g1, err := st.UpsertErrorGroup(ctx, store.ErrorGroup{
		GameID: gameA, ServerID: serverA, Scope: "server", Fingerprint: "f1", Title: "boom1",
		FirstSeen: base, LastSeen: base, Count: 1, Sample: "{}",
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, rel := range []string{"1.0.0+b2", "1.0.0+b2", "1.0.0+b1"} {
		gid := g2
		if rel == "1.0.0+b1" {
			gid = g1
		}
		if err := st.InsertErrorEvent(ctx, store.ErrorEvent{
			GroupID: gid, GameID: gameA, ServerID: serverA, At: base + int64(100+i),
			ReceivedAt: base + int64(100+i), Release: rel, Detail: "{}",
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Scores, participation and funnel events for b2 and b1.
	round1 := intp(1)
	scoreProps := func(players ...string) map[string]any {
		var results []any
		for i, p := range players {
			results = append(results, map[string]any{"player_ref": p, "score": float64((i + 1) * 10)})
		}
		return map[string]any{"activity": "gather", "rules_version": "gather-1", "results": results}
	}
	seedEvents(t, st, gameA, serverA, []store.Event{
		mEv("match.started", base+10, mEvOpts{match: "m2", release: "1.0.0+b2"}),
		mEv("round.started", base+20, mEvOpts{match: "m2", room: "r2", round: round1, release: "1.0.0+b2",
			props: map[string]any{"activity": "gather", "rules_version": "gather-1"}}),
		mEv("scores.recorded", base+30, mEvOpts{match: "m2", room: "r2", round: round1, player: "p1", release: "1.0.0+b2",
			props: scoreProps("p1", "p2")}),
		mEv("player.round", base+35, mEvOpts{match: "m2", room: "r2", round: round1, player: "p1", release: "1.0.0+b2",
			props: map[string]any{"activity": "gather", "status": "active", "active_ms": 500}}),
		mEv("round.finished", base+40, mEvOpts{match: "m2", room: "r2", round: round1, release: "1.0.0+b2",
			props: map[string]any{"activity": "gather", "end_reason": "completed"}}),
		mEv("match.ended", base+50, mEvOpts{match: "m2", release: "1.0.0+b2"}),

		mEv("match.started", base+100, mEvOpts{match: "m1", release: "1.0.0+b1"}),
		mEv("round.started", base+110, mEvOpts{match: "m1", room: "r1", round: round1, release: "1.0.0+b1",
			props: map[string]any{"activity": "gather", "rules_version": "gather-1"}}),
		mEv("scores.recorded", base+120, mEvOpts{match: "m1", room: "r1", round: round1, player: "p9", release: "1.0.0+b1",
			props: map[string]any{"activity": "gather", "rules_version": "gather-1",
				"results": []any{map[string]any{"player_ref": "p9", "score": float64(5)}}}}),
		mEv("round.finished", base+130, mEvOpts{match: "m1", room: "r1", round: round1, release: "1.0.0+b1",
			props: map[string]any{"activity": "gather", "end_reason": "completed"}}),
		mEv("match.ended", base+140, mEvOpts{match: "m1", release: "1.0.0+b1"}),
	})

	code, out := getJSON(hs, "/api/v1/games/"+gameA+"/releases?range=1d", "viewer")
	if code != 200 || out["source"] != "raw" {
		t.Fatalf("releases = %d %v", code, out)
	}
	// range=all uses raw data while every run is inside the retention window.
	code, allOut := getJSON(hs, "/api/v1/games/"+gameA+"/releases?range=all", "viewer")
	if code != 200 || allOut["source"] != "raw" {
		t.Fatalf("releases range=all = %d %v, want raw", code, allOut)
	}
	allFound := false
	for _, r := range allOut["releases"].([]any) {
		rm := r.(map[string]any)
		if rm["release"] == "1.0.0+b2" && rm["server_runs"].(float64) != 0 {
			allFound = true
		}
	}
	if !allFound {
		t.Fatalf("range=all is missing live release runs: %v", allOut["releases"])
	}
	rels := out["releases"].([]any)
	byRel := map[string]map[string]any{}
	for _, r := range rels {
		rm := r.(map[string]any)
		byRel[rm["release"].(string)] = rm
	}
	b2 := byRel["1.0.0+b2"]
	if b2 == nil {
		t.Fatalf("release b2 missing: %v", rels)
	}
	if b2["server_runs"].(float64) != 1 || b2["client_runs"].(float64) != 2 {
		t.Fatalf("b2 runs = %v", b2)
	}
	if b2["clean_runs"].(float64) != 1 || b2["unclean_runs"].(float64) != 2 {
		t.Fatalf("b2 clean/unclean = %v", b2)
	}
	if b2["crash_rate"].(float64) != 50 {
		t.Fatalf("b2 crash_rate = %v, want 50", b2["crash_rate"])
	}
	if b2["error_events"].(float64) != 2 || b2["error_groups"].(float64) != 1 {
		t.Fatalf("b2 errors = %v", b2)
	}
	if b2["active_players"].(float64) < 2 {
		t.Fatalf("b2 active_players = %v", b2["active_players"])
	}
	if b2["mean_session_ms"].(float64) <= 0 {
		t.Fatalf("b2 mean_session_ms = %v", b2)
	}
	// Manifest version listed too.
	foundManifest := false
	for _, r := range rels {
		if r.(map[string]any)["type"] == "manifest" {
			foundManifest = true
		}
	}
	if !foundManifest {
		t.Fatalf("manifest release missing: %v", rels)
	}
	// Game scoping and always-available on capability-less game.
	if code, _ := getJSON(hs, "/api/v1/games/"+gameB+"/releases", "plain"); code != 200 {
		t.Fatalf("plain game releases = %d, want 200", code)
	}
	if code, _ := getJSON(hs, "/api/v1/games/"+gameA+"/releases", "plain"); code != 404 {
		t.Fatalf("cross-game releases = %d, want 404", code)
	}

	// Compare.
	code, out = getJSON(hs, "/api/v1/games/"+gameA+"/releases/compare?release=1.0.0%2Bb2&baseline=1.0.0%2Bb1&range=1d", "viewer")
	if code != 200 || out["source"] != "raw" {
		t.Fatalf("compare = %d %v", code, out)
	}
	relsMap := out["releases"].(map[string]any)
	relDetail := relsMap["1.0.0+b2"].(map[string]any)
	baseDetail := relsMap["1.0.0+b1"].(map[string]any)
	scores := relDetail["scores"].([]any)
	if len(scores) != 1 {
		t.Fatalf("release scores = %v", scores)
	}
	sc := scores[0].(map[string]any)
	if sc["activity"] != "gather" || sc["rules_version"] != "gather-1" || sc["n"].(float64) != 2 || sc["p50"].(float64) != 15 {
		t.Fatalf("b2 score summary = %v", sc)
	}
	if _, ok := baseDetail["participation"]; !ok {
		t.Fatalf("baseline missing participation: %v", baseDetail)
	}
	if _, ok := relDetail["engagement"]; !ok {
		t.Fatalf("release missing engagement: %v", relDetail)
	}
	cmp := out["comparison"].(map[string]any)
	cms := cmp["scores"].([]any)
	if len(cms) != 1 {
		t.Fatalf("comparison scores = %v", cms)
	}
	cs := cms[0].(map[string]any)
	if cs["release"].(map[string]any)["p50"].(float64) != 15 || cs["baseline"].(map[string]any)["p50"].(float64) != 5 {
		t.Fatalf("comparison score side-by-side = %v", cs)
	}
	if _, ok := cmp["participation"]; !ok {
		t.Fatalf("comparison missing participation: %v", cmp)
	}
	if _, ok := cmp["engagement"]; !ok {
		t.Fatalf("comparison missing engagement: %v", cmp)
	}
	if _, ok := cmp["crashes"]; !ok {
		t.Fatalf("comparison missing crashes: %v", cmp)
	}
	// Missing release/baseline -> 400.
	if code, _ := getJSON(hs, "/api/v1/games/"+gameA+"/releases/compare?release=1.0.0+b2", "viewer"); code != 400 {
		t.Fatalf("compare missing baseline = %d, want 400", code)
	}
	// Cross-game scoping.
	if code, _ := getJSON(hs, "/api/v1/games/"+gameA+"/releases/compare?release=a&baseline=b", "plain"); code != 404 {
		t.Fatalf("cross-game compare = %d, want 404", code)
	}
	// Plain game has no capabilities: compare returns core only.
	code, out = getJSON(hs, "/api/v1/games/"+gameB+"/releases/compare?release=1.0.0%2Bb1&baseline=1.0.0%2Bb0", "plain")
	if code != 200 {
		t.Fatalf("plain compare = %d %v", code, out)
	}
	plainRel := out["releases"].(map[string]any)["1.0.0+b1"].(map[string]any)
	for _, k := range []string{"scores", "participation", "engagement"} {
		if _, ok := plainRel[k]; ok {
			t.Fatalf("plain compare included gated key %s: %v", k, plainRel)
		}
	}
	for _, k := range []string{"server_runs", "client_runs", "crash_rate", "error_events"} {
		if _, ok := plainRel[k]; !ok {
			t.Fatalf("plain compare missing core key %s: %v", k, plainRel)
		}
	}
	// Once the earliest run is older than the raw window, range=all uses aggregates.
	oldStart := now.Add(-200 * 24 * time.Hour).UnixMilli()
	if err := st.UpsertRun(ctx, store.Run{
		GameID: gameB, ServerID: "client", RunID: "old", Kind: "client",
		AppVersion: "0.9.0", BuildID: "b0", StartedAt: oldStart,
	}); err != nil {
		t.Fatal(err)
	}
	code, aggOut := getJSON(hs, "/api/v1/games/"+gameB+"/releases?range=all", "plain")
	if code != 200 || aggOut["source"] != "aggregate" {
		t.Fatalf("old range=all = %d %v, want aggregate", code, aggOut)
	}

}
