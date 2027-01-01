package alerts

import (
	"context"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/store"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{t: t} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "alerts.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.UpsertGame(context.Background(), "game-a", "Game A", 1000); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestSeedingPerServerKind(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if err := st.CreateServer(ctx, &store.Server{GameID: "game-a", ServerID: "prod", Kind: "dedicated", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateServer(ctx, &store.Server{GameID: "game-a", ServerID: "client", Kind: "client", CreatedAt: 1000}); err != nil {
		t.Fatal(err)
	}
	ded, err := st.ListAlertRules(ctx, "game-a", "prod")
	if err != nil {
		t.Fatal(err)
	}
	var dedKinds []string
	for _, r := range ded {
		dedKinds = append(dedKinds, r.Kind)
		if !r.Enabled {
			t.Fatalf("default rule %s disabled", r.Kind)
		}
	}
	sort.Strings(dedKinds)
	wantDed := []string{"crash_loop", "error_spike", "ingest_silent", "memory", "server_down", "server_hung", "slow_frames"}
	if len(dedKinds) != len(wantDed) {
		t.Fatalf("dedicated kinds = %v, want %v", dedKinds, wantDed)
	}
	for i := range wantDed {
		if dedKinds[i] != wantDed[i] {
			t.Fatalf("dedicated kinds = %v, want %v", dedKinds, wantDed)
		}
	}

	clientRules, err := st.ListAlertRules(ctx, "game-a", "client")
	if err != nil {
		t.Fatal(err)
	}
	var clientKinds []string
	for _, r := range clientRules {
		clientKinds = append(clientKinds, r.Kind)
	}
	sort.Strings(clientKinds)
	if len(clientKinds) != 2 || clientKinds[0] != "crash_loop" || clientKinds[1] != "error_spike" {
		t.Fatalf("client kinds = %v, want [crash_loop error_spike]", clientKinds)
	}
	// Customised rule survives re-seeding.
	rule, _ := st.GetAlertRule(ctx, "game-a", "prod", store.AlertCrashLoop)
	rule.Enabled = false
	if err := st.UpdateAlertRule(ctx, *rule); err != nil {
		t.Fatal(err)
	}
	if err := st.SeedAlertRules(ctx, "game-a", "prod", "dedicated"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetAlertRule(ctx, "game-a", "prod", store.AlertCrashLoop)
	if got.Enabled {
		t.Fatal("re-seeding overwrote customised rule")
	}
}

func TestEvaluatorStateMachineAndHysteresis(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	start := time.Unix(1700000000, 0).UTC()
	clock := newFakeClock(start)
	alive := false
	h := hub.New(hub.WithStore(st), hub.WithClock(clock.Now),
		hub.WithProcessChecker(func(pid int, pidStart int64) (bool, bool) { return alive, true }))
	if err := st.CreateServer(ctx, &store.Server{GameID: "game-a", ServerID: "prod", Kind: "dedicated", CreatedAt: start.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	rules, _ := st.ListAlertRules(ctx, "game-a", "prod")
	for _, r := range rules {
		r.Enabled = r.Kind == store.AlertServerDown
		if r.Kind == store.AlertServerDown {
			r.ForS = 20
			r.HoldS = 10
		}
		if err := st.UpdateAlertRule(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	ev := New(Config{Store: st, Hub: h, Now: clock.Now})

	// Healthy state: no alert.
	h.Connect("game-a", "prod", "run1", "dedicated")
	h.SetInstance("game-a", "prod", "inst1", 4242, 0)
	h.SetDeclared("game-a", "prod", "h", "h", nil)
	h.Heartbeat("game-a", "prod", 1)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListAlerts(ctx, "game-a", "", ""); len(list) != 0 {
		t.Fatalf("alerts while healthy = %+v", list)
	}

	// Subscribe for SSE events on the hub.
	var mu sync.Mutex
	var events []hub.Event
	h.Subscribe(func(e hub.Event) {
		if e.Type == "alert" {
			mu.Lock()
			events = append(events, e)
			mu.Unlock()
		}
	})

	// Go down -> pending.
	alive = false
	h.Disconnect("game-a", "prod", true, "")
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	a, err := st.OpenAlert(ctx, "game-a", "prod", store.AlertServerDown)
	if err != nil {
		t.Fatalf("open alert: %v", err)
	}
	if a.State != store.AlertPending || a.OpenedAt != clock.Now().UnixMilli() || a.FiredAt != nil {
		t.Fatalf("after breach = %+v", a)
	}
	// Before for_s: still pending.
	clock.Advance(19 * time.Second)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	a, _ = st.GetAlert(ctx, "game-a", a.AlertID)
	if a.State != store.AlertPending {
		t.Fatalf("state before for_s = %s", a.State)
	}
	// After for_s: firing.
	clock.Advance(time.Second)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	a, _ = st.GetAlert(ctx, "game-a", a.AlertID)
	if a.State != store.AlertFiring || a.FiredAt == nil {
		t.Fatalf("state after for_s = %+v", a)
	}

	// Recover -> hysteresis hold_s 10s keeps it firing.
	alive = true
	h.Connect("game-a", "prod", "run2", "dedicated")
	h.SetInstance("game-a", "prod", "inst2", 4243, 0)
	h.SetDeclared("game-a", "prod", "h", "h", nil)
	h.Heartbeat("game-a", "prod", 2)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	a, _ = st.GetAlert(ctx, "game-a", a.AlertID)
	if a.State != store.AlertFiring || a.ClearSince == nil {
		t.Fatalf("hysteresis start = %+v", a)
	}
	clock.Advance(9 * time.Second)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	a, _ = st.GetAlert(ctx, "game-a", a.AlertID)
	if a.State != store.AlertFiring {
		t.Fatalf("resolved before hold_s: %s", a.State)
	}
	clock.Advance(time.Second)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	a, _ = st.GetAlert(ctx, "game-a", a.AlertID)
	if a.State != store.AlertResolved || a.ResolvedAt == nil {
		t.Fatalf("state after hold = %+v", a)
	}

	// New breach opens a new instance (partial unique index allows one open).
	alive = false
	h.Disconnect("game-a", "prod", true, "")
	clock.Advance(100 * time.Second)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(20 * time.Second)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	open, err := st.OpenAlert(ctx, "game-a", "prod", store.AlertServerDown)
	if err != nil {
		t.Fatal(err)
	}
	if open.AlertID == a.AlertID || open.State != store.AlertFiring {
		t.Fatalf("second alert = %+v (first %s)", open, a.AlertID)
	}

	// Ack keeps it acknowledged while breach persists, then clears after hold.
	open.State = store.AlertAcknowledged
	open.AckBy = "mod"
	ackAt := clock.Now().UnixMilli()
	open.AcknowledgedAt = &ackAt
	if err := st.TransitionAlert(ctx, *open, store.AlertFiring, ackAt, "mod"); err != nil {
		t.Fatal(err)
	}
	clock.Advance(5 * time.Second)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetAlert(ctx, "game-a", open.AlertID)
	if got.State != store.AlertAcknowledged {
		t.Fatalf("acked alert during breach = %s", got.State)
	}
	alive = true
	h.Connect("game-a", "prod", "run3", "dedicated")
	h.SetInstance("game-a", "prod", "inst3", 4244, 0)
	h.SetDeclared("game-a", "prod", "h", "h", nil)
	h.Heartbeat("game-a", "prod", 3)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	clock.Advance(10 * time.Second)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetAlert(ctx, "game-a", open.AlertID)
	if got.State != store.AlertResolved {
		t.Fatalf("acked alert after hold = %s", got.State)
	}
	// Transitions recorded across the alert life.
	tr, err := st.ListAlertTransitions(ctx, "game-a", open.AlertID)
	if err != nil {
		t.Fatal(err)
	}
	var states []string
	for _, x := range tr {
		states = append(states, x.FromState+">"+x.ToState)
	}
	if len(states) < 2 || states[0] != ">pending" || states[1] != "pending>firing" {
		t.Fatalf("transitions = %v", states)
	}
	// SSE alert events published.
	mu.Lock()
	nEvents := len(events)
	mu.Unlock()
	if nEvents < 3 {
		t.Fatalf("published alert events = %d, want >= 3", nEvents)
	}
}

func TestEvaluatorContainerizedServerDown(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	start := time.Unix(1700000000, 0).UTC()
	clock := newFakeClock(start)
	h := hub.New(hub.WithStore(st), hub.WithClock(clock.Now),
		hub.WithProcessChecker(func(pid int, pidStart int64) (bool, bool) { return true, true }),
		hub.WithContainerizedGames(func(gameID string) bool { return gameID == "game-a" }))
	if err := st.CreateServer(ctx, &store.Server{GameID: "game-a", ServerID: "prod", Kind: "dedicated", CreatedAt: start.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	rules, _ := st.ListAlertRules(ctx, "game-a", "prod")
	for _, r := range rules {
		r.Enabled = r.Kind == store.AlertServerDown
		if r.Kind == store.AlertServerDown {
			r.ForS = 0
			r.HoldS = 0
		}
		if err := st.UpdateAlertRule(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	ev := New(Config{Store: st, Hub: h, Now: clock.Now})

	h.Connect("game-a", "prod", "run1", "dedicated")
	h.SetInstance("game-a", "prod", "inst1", 1, 0)
	h.SetDeclared("game-a", "prod", "h", "h", nil)
	h.Heartbeat("game-a", "prod", 1)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.Disconnect("game-a", "prod", true, ""); err != nil {
		t.Fatal(err)
	}
	clock.Advance(29 * time.Second)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListAlerts(ctx, "game-a", "", ""); len(list) != 0 {
		t.Fatalf("alerts at 29s = %+v, want none", list)
	}
	clock.Advance(2 * time.Second)
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	list, _ := st.ListAlerts(ctx, "game-a", "", "")
	if len(list) != 1 || list[0].Kind != store.AlertServerDown || list[0].State != store.AlertFiring || list[0].FiredAt == nil {
		t.Fatalf("alerts at 31s = %+v, want firing server_down", list)
	}
}

func TestClientNeverGetsLivenessAlertsAndCrashRate(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	start := time.Unix(1700000000, 0).UTC()
	clock := newFakeClock(start)
	h := hub.New(hub.WithStore(st), hub.WithClock(clock.Now),
		hub.WithProcessChecker(func(pid int, pidStart int64) (bool, bool) { return false, true }))
	if err := st.CreateServer(ctx, &store.Server{GameID: "game-a", ServerID: "client", Kind: "client", CreatedAt: start.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	// Even a manually inserted liveness rule never fires for client.
	if _, err := st.ReadDB().ExecContext(ctx, `
		INSERT INTO alert_rules (game_id, server_id, kind, enabled, params, for_s, hold_s)
		VALUES ('game-a','client','server_down',1,'{}',0,0)`); err == nil {
		// ReadDB is a sqlite pool; if it rejects writes that's fine too.
	}
	// Disable error_spike to isolate crash_loop.
	rules, _ := st.ListAlertRules(ctx, "game-a", "client")
	for _, r := range rules {
		if r.Kind == store.AlertErrorSpike {
			r.Enabled = false
			if err := st.UpdateAlertRule(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	// 10 client runs in the window, 3 unclean -> 30% >= 20%.
	base := clock.Now().UnixMilli() - 60_000
	for i := 0; i < 10; i++ {
		runID := "cr" + string(rune('a'+i))
		if err := st.UpsertRun(ctx, store.Run{
			GameID: "game-a", ServerID: "client", RunID: runID, Kind: "client",
			AppVersion: "1.0.0", BuildID: "b1", StartedAt: base + int64(i)*1000,
		}); err != nil {
			t.Fatal(err)
		}
		clean := i >= 3
		reason := "crashed"
		if clean {
			reason = "stopped"
		}
		if err := st.EndRun(ctx, "game-a", "client", runID, base+int64(i)*1000+500, reason, clean); err != nil {
			t.Fatal(err)
		}
	}
	ev := New(Config{Store: st, Hub: h, Now: clock.Now})
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	alerts, _ := st.ListAlerts(ctx, "game-a", "", "")
	foundCrash := false
	for _, a := range alerts {
		if a.Kind == store.AlertCrashLoop && a.State == store.AlertFiring {
			foundCrash = true
		}
		if store.AlertKindIsLiveness(a.Kind) {
			t.Fatalf("client got liveness alert: %+v", a)
		}
	}
	if !foundCrash {
		t.Fatalf("client crash_loop not firing; alerts=%+v", alerts)
	}
	// Server-down typed breach must be rejected for client server kind.
	if store.AlertKindAllowedForServer(store.AlertServerDown, "client") {
		t.Fatal("server_down allowed for client")
	}
}

func TestSlowFramesThreshold(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	start := time.Unix(1700000000, 0).UTC()
	clock := newFakeClock(start)
	servers := []string{"prod-high", "prod-low", "prod-client"}
	for _, id := range servers {
		if err := st.CreateServer(ctx, &store.Server{GameID: "game-a", ServerID: id, Kind: "dedicated", CreatedAt: start.UnixMilli()}); err != nil {
			t.Fatal(err)
		}
		rules, err := st.ListAlertRules(ctx, "game-a", id)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rules {
			r.Enabled = r.Kind == store.AlertSlowFrames
			if err := st.UpdateAlertRule(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	now := clock.Now().UnixMilli()
	cases := []struct {
		server string
		metric string
		value  float64
	}{
		{"prod-high", "frame_ms.p95", 60},
		{"prod-low", "frame_ms.p95", 30},
		{"prod-client", "client.frame_rate.p95", 60},
	}
	for _, tc := range cases {
		if err := st.InsertSamples(ctx, "game-a", tc.server, []store.Sample{{Metric: tc.metric, TS: now, Value: tc.value}}); err != nil {
			t.Fatal(err)
		}
	}
	h := hub.New(hub.WithStore(st), hub.WithClock(clock.Now))
	ev := New(Config{Store: st, Hub: h, Now: clock.Now})
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	alerts, err := st.ListAlerts(ctx, "game-a", "", "")
	if err != nil {
		t.Fatal(err)
	}
	byServer := map[string][]store.Alert{}
	for _, a := range alerts {
		byServer[a.ServerID] = append(byServer[a.ServerID], a)
	}
	if got := byServer["prod-high"]; len(got) != 1 || got[0].Kind != store.AlertSlowFrames || got[0].State != store.AlertFiring {
		t.Fatalf("prod-high alerts = %+v, want firing slow_frames", got)
	}
	if got := byServer["prod-low"]; len(got) != 0 {
		t.Fatalf("prod-low alerts = %+v, want none", got)
	}
	if got := byServer["prod-client"]; len(got) != 0 {
		t.Fatalf("prod-client alerts = %+v, want none", got)
	}
}
