package hub

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if err := st.UpsertGame(ctx, "g1", "Game", 1); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateServer(ctx, &store.Server{
		GameID: "g1", ServerID: "s", Kind: "dedicated", KeyID: "k1", KeySecret: "x", CreatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestHealthStatesWithClock(t *testing.T) {
	var mu sync.Mutex
	now := time.UnixMilli(100000)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(ms int64) {
		mu.Lock()
		now = now.Add(time.Duration(ms) * time.Millisecond)
		mu.Unlock()
	}
	alive := true
	known := true
	h := New(WithClock(clock), WithProcessChecker(func(pid int, pidStart int64) (bool, bool) {
		return alive, known
	}))

	if got := h.Health("g1", "s"); got != HealthUnknown {
		t.Fatalf("never connected health = %q, want unknown", got)
	}
	h.Connect("g1", "s", "i_1", "dedicated")
	if got := h.Health("g1", "s"); got != HealthStarting {
		t.Fatalf("before declarations health = %q, want starting", got)
	}
	h.SetDeclared("g1", "s", "sha256:x", "sha256:x", []string{"drain"})
	if got := h.Health("g1", "s"); got != HealthOK {
		t.Fatalf("fresh declarations health = %q, want ok", got)
	}
	h.Heartbeat("g1", "s", 1)
	if got := h.Health("g1", "s"); got != HealthOK {
		t.Fatalf("heartbeat health = %q, want ok", got)
	}
	advance(3000)
	if got := h.Health("g1", "s"); got != HealthOK {
		t.Fatalf("at 3s health = %q, want ok", got)
	}
	advance(1)
	if got := h.Health("g1", "s"); got != HealthDegraded {
		t.Fatalf("at 3.001s health = %q, want degraded", got)
	}
	advance(4000)
	if got := h.Health("g1", "s"); got != HealthUnresponsive {
		t.Fatalf("at 7.001s health = %q, want unresponsive", got)
	}

	// Disconnect while process alive -> link_down; process gone -> down.
	h.SetInstance("g1", "s", "i_1", 12345, 1)
	advance(1000)
	if err := h.Disconnect("g1", "s", true, "shutdown"); err != nil {
		t.Fatalf("Disconnect clean: %v", err)
	}
	if got := h.Health("g1", "s"); got != HealthLinkDown {
		t.Fatalf("after close, process alive health = %q, want link_down", got)
	}
	alive = false
	if got := h.Health("g1", "s"); got != HealthDown {
		t.Fatalf("after close, process gone health = %q, want down", got)
	}
	known = false
	if got := h.Health("g1", "s"); got != HealthUnknown {
		t.Fatalf("unknown liveness health = %q, want unknown", got)
	}
}

func TestDisconnectCrashVsGoodbye(t *testing.T) {
	st := openStore(t)
	var mu sync.Mutex
	now := time.UnixMilli(5000)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	h := New(WithClock(clock), WithStore(st))
	ctx := context.Background()

	// Crash: no goodbye.
	h.Connect("g1", "s", "i_crash", "dedicated")
	h.SetInstance("g1", "s", "i_crash", 100, 4000)
	if err := st.UpsertRun(ctx, store.Run{
		GameID: "g1", ServerID: "s", RunID: "i_crash", Kind: "server", StartedAt: 4000,
	}); err != nil {
		t.Fatal(err)
	}
	events := 0
	sub := h.Subscribe(func(Event) { events++ })
	defer h.Unsubscribe(sub)
	if err := h.Disconnect("g1", "s", false, "eof"); err != nil {
		t.Fatalf("Disconnect crash: %v", err)
	}
	if events == 0 {
		t.Fatal("expected subscriber event on disconnect")
	}
	run, err := st.GetRun(ctx, "g1", "s", "i_crash")
	if err != nil {
		t.Fatal(err)
	}
	if run.EndReason != "crashed" || run.Clean || run.EndedAt == nil || *run.EndedAt != 5000 {
		t.Fatalf("crashed run = %+v", run)
	}
	groups, err := st.ListErrorGroups(ctx, "g1", "s", "server")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Title != "server exited without goodbye" {
		t.Fatalf("crash error groups = %+v, want 1 server exit group", groups)
	}

	// Clean goodbye.
	h.Connect("g1", "s", "i_clean", "dedicated")
	h.SetInstance("g1", "s", "i_clean", 101, 4100)
	if err := st.UpsertRun(ctx, store.Run{
		GameID: "g1", ServerID: "s", RunID: "i_clean", Kind: "server", StartedAt: 4100,
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.Disconnect("g1", "s", true, "shutdown"); err != nil {
		t.Fatalf("Disconnect clean: %v", err)
	}
	run, err = st.GetRun(ctx, "g1", "s", "i_clean")
	if err != nil {
		t.Fatal(err)
	}
	if run.EndReason != "stopped" || !run.Clean {
		t.Fatalf("clean run = %+v", run)
	}
	groups2, err := st.ListErrorGroups(ctx, "g1", "s", "server")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups2) != 1 {
		t.Fatalf("error groups after clean goodbye = %d, want 1", len(groups2))
	}
}

func TestConcurrentAccess(t *testing.T) {
	h := New()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				h.Connect("g1", "s", "i_1", "dedicated")
				h.SetGauges("g1", "s", map[string]float64{"m": float64(j)})
				h.ApplyRooms("g1", "s", []RoomChange{{RoomID: "r_1", State: map[string]any{"phase": "playing"}}})
				_, _ = h.Snapshot("g1", "s")
				_ = h.Health("g1", "s")
				_ = h.List()
			}
		}(i)
	}
	wg.Wait()
}

func TestDefaultProcessCheckerSelf(t *testing.T) {
	alive, known := DefaultProcessChecker(1, 0)
	if !known || !alive {
		t.Skipf("cannot inspect /proc/1: alive=%v known=%v", alive, known)
	}
	if _, err := ProcessStartTicks(1); err != nil {
		t.Fatalf("ProcessStartTicks(1): %v", err)
	}
	if alive, known := DefaultProcessChecker(1, 999999999); known && alive {
		t.Fatal("start ticks mismatch must report not alive")
	}
}
