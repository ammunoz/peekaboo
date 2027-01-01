package admin_test

import (
	"context"
	"fmt"
	"math"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/admin"
	"github.com/ammunoz/peekaboo/internal/config"
	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/store"
	"github.com/ammunoz/peekaboo/web"
)

func newAudienceHarness(t *testing.T, now time.Time, grants config.Grants, st *store.Store, h *hub.Hub) *harness {
	t.Helper()
	srv := admin.New(admin.Config{
		Store:         st,
		Hub:           h,
		TailscaleHost: tsHost,
		Grants:        grants,
		UI:            web.FS(),
		Now:           func() time.Time { return now },
	})
	t.Cleanup(srv.Close)
	hs := &harness{t: t, st: st, hub: h, srv: srv, now: now, grants: grants}
	hs.ts = httptest.NewServer(srv)
	t.Cleanup(hs.ts.Close)
	return hs
}

func audMS(y int, m time.Month, d, hour int) int64 {
	return time.Date(y, m, d, hour, 0, 0, 0, time.UTC).UnixMilli()
}

func audKPI(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	k, ok := body["kpis"].(map[string]any)
	if !ok {
		t.Fatalf("missing kpis: %v", body)
	}
	return k
}

func audNum(t *testing.T, v any) float64 {
	t.Helper()
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("expected number, got %T %v", v, v)
	}
	return f
}

func audClose(t *testing.T, v any, want float64) {
	t.Helper()
	got := audNum(t, v)
	if math.Abs(got-want) > 0.005 {
		t.Fatalf("value = %v, want %v", got, want)
	}
}

func audList(t *testing.T, v any) []any {
	t.Helper()
	list, ok := v.([]any)
	if !ok || list == nil {
		t.Fatalf("expected non-null array, got %T %v", v, v)
	}
	return list
}

func audTouch(t *testing.T, st *store.Store, gameID, installID, platform, release string, at int64) {
	t.Helper()
	if err := st.TouchInstall(context.Background(), store.InstallTouch{
		GameID: gameID, InstallID: installID, Platform: platform, Release: release, At: at,
	}); err != nil {
		t.Fatalf("TouchInstall: %v", err)
	}
}

func audStartRun(t *testing.T, st *store.Store, gameID, runID, installID, platform, release string, started int64, crashed bool) {
	t.Helper()
	ctx := context.Background()
	if err := st.UpsertRun(ctx, store.Run{
		GameID: gameID, ServerID: "client", RunID: runID, Kind: "client",
		AppVersion: release, Platform: platform, InstallID: installID, StartedAt: started,
	}); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	reason, clean := "stopped", true
	if crashed {
		reason, clean = "crashed", false
	}
	if err := st.EndRun(ctx, gameID, "client", runID, started+1000, reason, clean); err != nil {
		t.Fatalf("EndRun: %v", err)
	}
}

func audAddFrame(t *testing.T, st *store.Store, gameID, prefix, runID string, ts int64, p50, p95 []float64) {
	t.Helper()
	ctx := context.Background()
	for i, v := range p50 {
		rec := fmt.Sprintf("%s-p50-%d", prefix, i)
		if err := st.InsertClientSamples(ctx, gameID, "client", rec, []store.Sample{{
			RunID: runID, Metric: "client.frame_rate.p50", TS: ts, Value: v,
		}}); err != nil {
			t.Fatalf("InsertClientSamples p50: %v", err)
		}
	}
	for i, v := range p95 {
		rec := fmt.Sprintf("%s-p95-%d", prefix, i)
		if err := st.InsertClientSamples(ctx, gameID, "client", rec, []store.Sample{{
			RunID: runID, Metric: "client.frame_rate.p95", TS: ts, Value: v,
		}}); err != nil {
			t.Fatalf("InsertClientSamples p95: %v", err)
		}
	}
}

func TestAudienceAuthAndValidation(t *testing.T) {
	st, h, _ := seed(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	hs := newAudienceHarness(t, now, config.Grants{
		{Login: "viewer", Game: gameB, Role: config.RoleViewer},
		{Login: "viewerA", Game: gameA, Role: config.RoleViewer},
		{Login: "stranger", Game: gameA, Role: config.RoleViewer},
	}, st, h)

	// Capability-less game gets 200 for a viewer.
	for _, p := range []string{"/audience/installs", "/audience/performance"} {
		if code, body := getJSON(hs, "/api/v1/games/"+gameB+p, "viewer"); code != 200 {
			t.Fatalf("capability-less viewer GET %s = %d %v", p, code, body)
		}
		if code, _ := getJSON(hs, "/api/v1/games/"+gameB+p, "stranger"); code != 404 {
			t.Fatalf("no-grant GET %s = %d, want 404", p, code)
		}
		if code, _ := getJSON(hs, "/api/v1/games/unknown-game"+p, "viewer"); code != 404 {
			t.Fatalf("unknown game GET %s = %d, want 404", p, code)
		}
	}
	// Viewer is allowed on a game with capabilities too.
	for _, p := range []string{"/audience/installs", "/audience/performance"} {
		if code, _ := getJSON(hs, "/api/v1/games/"+gameA+p, "viewerA"); code != 200 {
			t.Fatalf("viewer GET %s = %d, want 200", p, code)
		}
	}

	// Ranges and group_by.
	bad := []struct {
		path string
		code string
	}{
		{"/api/v1/games/" + gameB + "/audience/installs?range=14d", "invalid_range"},
		{"/api/v1/games/" + gameB + "/audience/installs?range=all", "invalid_range"},
		{"/api/v1/games/" + gameB + "/audience/performance?range=90d", "invalid_range"},
		{"/api/v1/games/" + gameB + "/audience/performance?group_by=cpu", "unsupported_group_by"},
	}
	for _, tc := range bad {
		code, body := getJSON(hs, tc.path, "viewer")
		if code != 400 {
			t.Fatalf("GET %s = %d %v, want 400", tc.path, code, body)
		}
		if body["error"] != tc.code {
			t.Fatalf("GET %s error = %v, want %s", tc.path, body["error"], tc.code)
		}
	}
}

func TestAudienceInstallsMathAndFilters(t *testing.T) {
	st, h, _ := seed(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	hs := newAudienceHarness(t, now, config.Grants{
		{Login: "viewer", Game: gameB, Role: config.RoleViewer},
		{Login: "viewerA", Game: gameA, Role: config.RoleViewer},
	}, st, h)

	// Window for 30d: 2026-12-02 .. 2026-12-31; prior: 2026-11-02 .. 2026-12-01.
	audTouch(t, st, gameB, "old", "windows", "1.0.0", audMS(2026, 11, 20, 10))
	audTouch(t, st, gameB, "old", "windows", "1.0.0", audMS(2026, 12, 5, 10))
	audTouch(t, st, gameB, "prior", "linux", "1.0.0", audMS(2026, 11, 15, 10))
	audTouch(t, st, gameB, "early", "linux", "1.0.0", audMS(2026, 12, 3, 10))
	audTouch(t, st, gameB, "ancient", "linux", "0.9.0", audMS(2026, 10, 1, 10))
	audTouch(t, st, gameB, "new1", "windows", "1.1.0", audMS(2026, 12, 10, 10))
	audTouch(t, st, gameB, "new1", "windows", "1.1.0", audMS(2026, 12, 31, 8))
	audTouch(t, st, gameB, "today", "windows", "1.1.0", audMS(2026, 12, 31, 9))

	code, body := getJSON(hs, "/api/v1/games/"+gameB+"/audience/installs", "viewer")
	if code != 200 {
		t.Fatalf("installs = %d %v", code, body)
	}
	if body["range"] != "30d" {
		t.Fatalf("range = %v", body["range"])
	}
	if got := int64(audNum(t, body["since_ms"])); got != audMS(2026, 10, 1, 10) {
		t.Fatalf("since_ms = %d", got)
	}
	k := audKPI(t, body)
	if got := audNum(t, k["total_installs"]); got != 6 {
		t.Fatalf("total_installs = %v, want 6", got)
	}
	if got := audNum(t, k["new"]); got != 3 {
		t.Fatalf("new = %v, want 3", got)
	}
	if got := audNum(t, k["new_prior"]); got != 2 {
		t.Fatalf("new_prior = %v, want 2", got)
	}
	if got := audNum(t, k["active_today"]); got != 2 {
		t.Fatalf("active_today = %v, want 2", got)
	}
	if got := audNum(t, k["new_today"]); got != 1 {
		t.Fatalf("new_today = %v, want 1", got)
	}
	if got := audNum(t, k["active_30d"]); got != 4 {
		t.Fatalf("active_30d = %v, want 4", got)
	}
	audClose(t, k["returning_30d_pct"], 25)

	daily := audList(t, body["daily"])
	if len(daily) != 30 {
		t.Fatalf("daily len = %d, want 30", len(daily))
	}
	firstDay := daily[0].(map[string]any)
	if firstDay["day"] != "2026-12-02" || audNum(t, firstDay["new"]) != 0 || audNum(t, firstDay["returning"]) != 0 {
		t.Fatalf("first daily = %v", firstDay)
	}
	lastDay := daily[29].(map[string]any)
	if lastDay["day"] != "2026-12-31" || audNum(t, lastDay["new"]) != 1 || audNum(t, lastDay["returning"]) != 1 {
		t.Fatalf("last daily = %v", lastDay)
	}
	// Dec 5: one returning install; Dec 3: one new install.
	byDay := map[string]map[string]any{}
	for _, d := range daily {
		dm := d.(map[string]any)
		byDay[dm["day"].(string)] = dm
	}
	if d := byDay["2026-12-05"]; audNum(t, d["new"]) != 0 || audNum(t, d["returning"]) != 1 {
		t.Fatalf("Dec 5 daily = %v", d)
	}
	if d := byDay["2026-12-03"]; audNum(t, d["new"]) != 1 || audNum(t, d["returning"]) != 0 {
		t.Fatalf("Dec 3 daily = %v", d)
	}

	byPlatform := map[string]float64{}
	for _, item := range audList(t, body["by_platform"]) {
		m := item.(map[string]any)
		byPlatform[m["key"].(string)] = audNum(t, m["installs"])
	}
	if byPlatform["windows"] != 3 || byPlatform["linux"] != 1 || len(byPlatform) != 2 {
		t.Fatalf("by_platform = %v", byPlatform)
	}
	byRelease := map[string]float64{}
	for _, item := range audList(t, body["by_release"]) {
		m := item.(map[string]any)
		byRelease[m["key"].(string)] = audNum(t, m["installs"])
	}
	if byRelease["1.1.0"] != 2 || byRelease["1.0.0"] != 2 || len(byRelease) != 2 {
		t.Fatalf("by_release = %v", byRelease)
	}

	// Filters apply to total/new_prior on latest installs and to activity on days;
	// dropdown lists ignore filters.
	code, body = getJSON(hs, "/api/v1/games/"+gameB+"/audience/installs?platform=windows&release=1.1.0", "viewer")
	if code != 200 {
		t.Fatalf("filtered installs = %d %v", code, body)
	}
	k = audKPI(t, body)
	if audNum(t, k["total_installs"]) != 2 || audNum(t, k["new"]) != 2 ||
		audNum(t, k["active_today"]) != 2 || audNum(t, k["new_today"]) != 1 ||
		audNum(t, k["active_30d"]) != 2 {
		t.Fatalf("filtered kpis = %v", k)
	}
	if k["new_prior"] != nil {
		t.Fatalf("filtered new_prior = %v, want null (since_ms after prior start)", k["new_prior"])
	}
	if got := int64(audNum(t, body["since_ms"])); got != audMS(2026, 12, 10, 10) {
		t.Fatalf("filtered since_ms = %d", got)
	}
	plats := audList(t, body["platforms"])
	if len(plats) != 2 || plats[0] != "linux" || plats[1] != "windows" {
		t.Fatalf("filtered platforms = %v", body["platforms"])
	}
	rels := audList(t, body["releases"])
	if len(rels) != 2 || rels[0] != "1.0.0" || rels[1] != "1.1.0" {
		t.Fatalf("filtered releases = %v", body["releases"])
	}
}

func TestAudienceEmptyGame(t *testing.T) {
	st, h, _ := seed(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	hs := newAudienceHarness(t, now, config.Grants{
		{Login: "viewerA", Game: gameA, Role: config.RoleViewer},
	}, st, h)

	code, body := getJSON(hs, "/api/v1/games/"+gameA+"/audience/installs?range=7d", "viewerA")
	if code != 200 {
		t.Fatalf("empty installs = %d %v", code, body)
	}
	k := audKPI(t, body)
	if body["since_ms"] != nil || k["new_prior"] != nil || k["returning_30d_pct"] != nil {
		t.Fatalf("empty installs nulls = since %v new_prior %v pct %v", body["since_ms"], k["new_prior"], k["returning_30d_pct"])
	}
	if audNum(t, k["total_installs"]) != 0 || audNum(t, k["active_30d"]) != 0 {
		t.Fatalf("empty installs kpis = %v", k)
	}
	if len(audList(t, body["daily"])) != 7 {
		t.Fatalf("empty 7d daily len = %d", len(audList(t, body["daily"])))
	}
	for _, key := range []string{"by_platform", "by_release", "platforms", "releases"} {
		if len(audList(t, body[key])) != 0 {
			t.Fatalf("empty %s = %v", key, body[key])
		}
	}

	code, body = getJSON(hs, "/api/v1/games/"+gameA+"/audience/performance", "viewerA")
	if code != 200 {
		t.Fatalf("empty performance = %d %v", code, body)
	}
	k = audKPI(t, body)
	for _, key := range []string{"median_fps", "slow_end_fps", "pct_under_30"} {
		if k[key] != nil {
			t.Fatalf("empty performance %s = %v, want null", key, k[key])
		}
	}
	if audNum(t, k["installs_reporting"]) != 0 {
		t.Fatalf("empty performance kpis = %v", k)
	}
	for _, key := range []string{"groups", "platforms", "releases"} {
		if len(audList(t, body[key])) != 0 {
			t.Fatalf("empty performance %s = %v", key, body[key])
		}
	}
}

func TestAudiencePerformanceMediansAndCrashes(t *testing.T) {
	st, h, _ := seed(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	hs := newAudienceHarness(t, now, config.Grants{
		{Login: "viewer", Game: gameB, Role: config.RoleViewer},
	}, st, h)

	ts := audMS(2026, 12, 10, 10)
	// A: windows 1.0.0, 3 samples (odd medians), crashed run.
	audStartRun(t, st, gameB, "rA", "instA", "windows", "1.0.0", audMS(2026, 12, 10, 9), true)
	audAddFrame(t, st, gameB, "A", "rA", ts, []float64{120, 130, 140}, []float64{40, 50, 60})
	// B: linux 1.1.0, 4 samples (even medians), crashed run, slow end under 30.
	audStartRun(t, st, gameB, "rB", "instB", "linux", "1.1.0", audMS(2026, 12, 11, 9), true)
	audAddFrame(t, st, gameB, "B", "rB", ts+1000, []float64{24, 26, 28, 30}, []float64{20, 24, 26, 28})
	// C: windows 1.0.0, many samples count as one install, clean run.
	audStartRun(t, st, gameB, "rC", "instC", "windows", "1.0.0", audMS(2026, 12, 12, 9), false)
	p50Many := make([]float64, 50)
	p95Many := make([]float64, 50)
	for i := range p50Many {
		p50Many[i] = 70
		p95Many[i] = 80
	}
	audAddFrame(t, st, gameB, "C", "rC", ts+2000, p50Many, p95Many)

	code, body := getJSON(hs, "/api/v1/games/"+gameB+"/audience/performance?group_by=platform", "viewer")
	if code != 200 {
		t.Fatalf("performance = %d %v", code, body)
	}
	if body["group_by"] != "platform" {
		t.Fatalf("group_by = %v", body["group_by"])
	}
	k := audKPI(t, body)
	if audNum(t, k["installs_reporting"]) != 3 {
		t.Fatalf("installs_reporting = %v, want 3", k["installs_reporting"])
	}
	audClose(t, k["median_fps"], 70)
	audClose(t, k["slow_end_fps"], 50)
	audClose(t, k["pct_under_30"], 33.33)

	groups := audList(t, body["groups"])
	if len(groups) != 2 {
		t.Fatalf("groups = %v", groups)
	}
	win := groups[0].(map[string]any)
	if win["key"] != "windows" || audNum(t, win["installs"]) != 2 ||
		audNum(t, win["runs"]) != 2 || audNum(t, win["crashes"]) != 1 {
		t.Fatalf("windows group = %v", win)
	}
	audClose(t, win["median_fps"], 100)
	audClose(t, win["slow_end_fps"], 65)
	audClose(t, win["crash_rate_pct"], 50)
	lin := groups[1].(map[string]any)
	if lin["key"] != "linux" || audNum(t, lin["installs"]) != 1 ||
		audNum(t, lin["runs"]) != 1 || audNum(t, lin["crashes"]) != 1 {
		t.Fatalf("linux group = %v", lin)
	}
	audClose(t, lin["median_fps"], 27)
	audClose(t, lin["slow_end_fps"], 25)
	audClose(t, lin["crash_rate_pct"], 100)
	plats := audList(t, body["platforms"])
	if len(plats) != 2 || plats[0] != "linux" || plats[1] != "windows" {
		t.Fatalf("platforms = %v", body["platforms"])
	}
	rels := audList(t, body["releases"])
	if len(rels) != 2 || rels[0] != "1.0.0" || rels[1] != "1.1.0" {
		t.Fatalf("releases = %v", body["releases"])
	}

	// Group by release.
	code, body = getJSON(hs, "/api/v1/games/"+gameB+"/audience/performance?group_by=release", "viewer")
	if code != 200 {
		t.Fatalf("performance by release = %d %v", code, body)
	}
	groups = audList(t, body["groups"])
	if len(groups) != 2 {
		t.Fatalf("release groups = %v", groups)
	}
	g0 := groups[0].(map[string]any)
	g1 := groups[1].(map[string]any)
	// windows/release 1.0.0 has 2 installs (A, C); linux/1.1.0 has 1 (B).
	if g0["key"] != "1.0.0" || audNum(t, g0["installs"]) != 2 || audNum(t, g0["runs"]) != 2 ||
		audNum(t, g0["crashes"]) != 1 {
		t.Fatalf("release 1.0.0 group = %v", g0)
	}
	audClose(t, g0["median_fps"], 100)
	audClose(t, g0["crash_rate_pct"], 50)
	if g1["key"] != "1.1.0" || audNum(t, g1["installs"]) != 1 || audNum(t, g1["crashes"]) != 1 {
		t.Fatalf("release 1.1.0 group = %v", g1)
	}

	// Platform filter applies to KPIs, groups and run stats; dropdowns ignore it.
	code, body = getJSON(hs, "/api/v1/games/"+gameB+"/audience/performance?platform=windows", "viewer")
	if code != 200 {
		t.Fatalf("filtered performance = %d %v", code, body)
	}
	k = audKPI(t, body)
	if audNum(t, k["installs_reporting"]) != 2 {
		t.Fatalf("filtered installs_reporting = %v", k["installs_reporting"])
	}
	audClose(t, k["median_fps"], 100)
	audClose(t, k["slow_end_fps"], 65)
	audClose(t, k["pct_under_30"], 0)
	groups = audList(t, body["groups"])
	if len(groups) != 1 || groups[0].(map[string]any)["key"] != "windows" {
		t.Fatalf("filtered groups = %v", groups)
	}
	if len(audList(t, body["platforms"])) != 2 {
		t.Fatalf("filtered platforms = %v", body["platforms"])
	}
}

func TestAudiencePerformanceGroupByGPUAndOSVersion(t *testing.T) {
	st, h, _ := seed(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	hs := newAudienceHarness(t, now, config.Grants{
		{Login: "viewer", Game: gameB, Role: config.RoleViewer},
	}, st, h)
	ctx := context.Background()
	ts := audMS(2026, 12, 10, 10)

	device := func(install, gpu, osVersion string) {
		t.Helper()
		if err := st.UpsertClientDevice(ctx, store.ClientDevice{
			GameID: gameB, InstallID: install, RecordID: "rec-" + install,
			ReportedAt: audMS(2026, 12, 9, 10),
			Payload:    fmt.Sprintf(`{"gpu_name":%q,"os_version":%q}`, gpu, osVersion),
		}); err != nil {
			t.Fatalf("UpsertClientDevice: %v", err)
		}
	}

	// A: GPU A / OS A, crashed; B: GPU B / OS B, clean; C: no snapshot, crashed.
	audStartRun(t, st, gameB, "rA", "instA", "windows", "1.0.0", audMS(2026, 12, 10, 9), true)
	audAddFrame(t, st, gameB, "A", "rA", ts, []float64{100}, []float64{90})
	device("instA", "GPU A", "OS A")
	audStartRun(t, st, gameB, "rB", "instB", "linux", "1.1.0", audMS(2026, 12, 11, 9), false)
	audAddFrame(t, st, gameB, "B", "rB", ts+1000, []float64{60}, []float64{50})
	device("instB", "GPU B", "OS B")
	audStartRun(t, st, gameB, "rC", "instC", "windows", "1.1.0", audMS(2026, 12, 12, 9), true)
	audAddFrame(t, st, gameB, "C", "rC", ts+2000, []float64{50}, []float64{40})

	groupMap := func(body map[string]any) map[string]map[string]any {
		t.Helper()
		out := map[string]map[string]any{}
		for _, item := range audList(t, body["groups"]) {
			m := item.(map[string]any)
			out[m["key"].(string)] = m
		}
		return out
	}

	code, body := getJSON(hs, "/api/v1/games/"+gameB+"/audience/performance?group_by=gpu", "viewer")
	if code != 200 {
		t.Fatalf("performance by gpu = %d %v", code, body)
	}
	if body["group_by"] != "gpu" {
		t.Fatalf("group_by = %v", body["group_by"])
	}
	groups := groupMap(body)
	if len(groups) != 3 {
		t.Fatalf("gpu groups = %v", body["groups"])
	}
	if g := groups["GPU A"]; g == nil || audNum(t, g["installs"]) != 1 || audNum(t, g["crashes"]) != 1 {
		t.Fatalf("GPU A group = %v", g)
	}
	audClose(t, groups["GPU A"]["crash_rate_pct"], 100)
	if g := groups["GPU B"]; g == nil || audNum(t, g["installs"]) != 1 || audNum(t, g["crashes"]) != 0 {
		t.Fatalf("GPU B group = %v", g)
	}
	audClose(t, groups["GPU B"]["crash_rate_pct"], 0)
	if g := groups["unknown"]; g == nil || audNum(t, g["installs"]) != 1 || audNum(t, g["crashes"]) != 1 {
		t.Fatalf("gpu unknown group = %v", g)
	}

	code, body = getJSON(hs, "/api/v1/games/"+gameB+"/audience/performance?group_by=os_version", "viewer")
	if code != 200 {
		t.Fatalf("performance by os_version = %d %v", code, body)
	}
	if body["group_by"] != "os_version" {
		t.Fatalf("group_by = %v", body["group_by"])
	}
	groups = groupMap(body)
	if len(groups) != 3 {
		t.Fatalf("os_version groups = %v", body["groups"])
	}
	if g := groups["OS A"]; g == nil || audNum(t, g["installs"]) != 1 || audNum(t, g["crashes"]) != 1 {
		t.Fatalf("OS A group = %v", g)
	}
	if g := groups["OS B"]; g == nil || audNum(t, g["installs"]) != 1 || audNum(t, g["crashes"]) != 0 {
		t.Fatalf("OS B group = %v", g)
	}
	if g := groups["unknown"]; g == nil || audNum(t, g["installs"]) != 1 || audNum(t, g["crashes"]) != 1 {
		t.Fatalf("os_version unknown group = %v", g)
	}
}
