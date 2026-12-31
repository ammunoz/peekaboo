package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/store"
)

func startTestWebhook(t *testing.T, h *hub.Hub, targetURL string, tweak func(*WebhookConfig)) *Webhook {
	t.Helper()
	cfg := WebhookConfig{URL: targetURL, Hub: h, Backoff: time.Millisecond, AllowHTTP: true}
	if tweak != nil {
		tweak(&cfg)
	}
	w, err := NewWebhook(cfg)
	if err != nil {
		t.Fatalf("NewWebhook: %v", err)
	}
	w.Start(context.Background())
	t.Cleanup(w.Close)
	return w
}

func TestWebhookFiresAndResolvesInOrder(t *testing.T) {
	h := hub.New()
	bodies := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", ct)
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		raw, _ := io.ReadAll(r.Body)
		bodies <- string(raw)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	startTestWebhook(t, h, srv.URL, nil)

	h.Publish(hub.Event{Type: "heartbeat", GameID: "game-a", ServerID: "prod", At: 1})
	h.Publish(hub.Event{
		Type: "alert", GameID: "game-a", ServerID: "prod", At: 1700000000000,
		Data: map[string]any{
			"kind":     "server_down",
			"severity": "critical",
			"state":    "firing",
			"message":  "secret message text",
			"value":    99.5,
			"error":    "secret error text",
			"alert": map[string]any{
				"kind": "server_down", "severity": "critical", "state": "firing",
				"message": "secret message text", "value": 99.5,
			},
		},
	})
	h.Publish(hub.Event{
		Type: "alert", GameID: "game-a", ServerID: "prod", At: 1700000060000,
		Data: map[string]any{
			"kind":     "server_down",
			"severity": "critical",
			"state":    "resolved",
			"message":  "secret message text",
		},
	})

	want := []string{
		`{"schema":1,"game_id":"game-a","server_id":"prod","kind":"server_down","severity":"critical","state":"firing","at":1700000000000}`,
		`{"schema":1,"game_id":"game-a","server_id":"prod","kind":"server_down","severity":"critical","state":"resolved","at":1700000060000}`,
	}
	for i, w := range want {
		select {
		case got := <-bodies:
			if got != w {
				t.Fatalf("body %d = %s, want %s", i, got, w)
			}
			for _, leak := range []string{"secret", "99.5", srv.URL} {
				if strings.Contains(got, leak) {
					t.Fatalf("body %d leaked %q: %s", i, leak, got)
				}
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for webhook %d", i)
		}
	}
	select {
	case extra := <-bodies:
		t.Fatalf("unexpected extra webhook body: %s", extra)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestWebhookPayloadEnrichesFromEventData(t *testing.T) {
	ev := hub.Event{
		Type: "alert", GameID: "game-a", ServerID: "prod", At: 123,
		Data: map[string]any{
			"alert": map[string]any{
				"game_id": "game-a", "server_id": "prod", "kind": "crash_loop",
				"severity": "warning", "state": "acknowledged",
			},
		},
	}
	p := payloadFromEvent(ev, time.Unix(1, 0))
	if p.Schema != 1 || p.GameID != "game-a" || p.ServerID != "prod" || p.Kind != "crash_loop" ||
		p.Severity != "warning" || p.State != "acknowledged" || p.At != 123 {
		t.Fatalf("payload = %+v", p)
	}
}

func TestWebhookSlowServerDoesNotBlockPublish(t *testing.T) {
	h := hub.New()
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseClose := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseClose()
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	w := startTestWebhook(t, h, srv.URL, nil)
	start := time.Now()
	h.Publish(hub.Event{Type: "alert", GameID: "game-a", ServerID: "prod", At: 100, Data: map[string]any{"kind": "server_down", "state": "firing"}})
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("hub.Publish took %v with a slow webhook", elapsed)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("webhook request never started")
	}
	// A second publish while the first request is blocked must also return at once.
	start = time.Now()
	for i := 0; i < 10; i++ {
		h.Publish(hub.Event{Type: "alert", GameID: "game-a", ServerID: "prod", At: int64(200 + i)})
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("publishing while slow request in flight took %v", elapsed)
	}
	releaseClose()
	w.Close()
}

func TestEvaluatorTickDoesNotWaitForWebhook(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	start := time.Unix(1700000000, 0).UTC()
	clock := newFakeClock(start)
	h := hub.New(hub.WithStore(st), hub.WithClock(clock.Now),
		hub.WithProcessChecker(func(pid int, pidStart int64) (bool, bool) { return false, true }))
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
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(block)
	startTestWebhook(t, h, srv.URL, nil)

	ev := New(Config{Store: st, Hub: h, Now: clock.Now})
	startTime := time.Now()
	if err := ev.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(startTime); elapsed > 200*time.Millisecond {
		t.Fatalf("evaluator Tick took %v with a slow webhook", elapsed)
	}
}

func TestWebhookRetriesThenKeepsWorking(t *testing.T) {
	h := hub.New()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		if n <= 4 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	results := make(chan WebhookResult, 8)
	startTestWebhook(t, h, srv.URL, func(c *WebhookConfig) {
		c.Backoff = time.Millisecond
		c.OnResult = func(r WebhookResult) { results <- r }
	})

	h.Publish(hub.Event{Type: "alert", GameID: "game-a", ServerID: "prod", At: 1, Data: map[string]any{"kind": "server_down", "state": "firing"}})
	select {
	case res := <-results:
		if res.OK || res.Attempts != 4 || res.Status != http.StatusInternalServerError {
			t.Fatalf("first result = %+v, want failure after 1+3 attempts", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for failed webhook result")
	}
	if got := requests.Load(); got != 4 {
		t.Fatalf("requests after first event = %d, want 4", got)
	}

	// The sender goroutine is still alive and delivers the next event.
	h.Publish(hub.Event{Type: "alert", GameID: "game-a", ServerID: "prod", At: 2, Data: map[string]any{"kind": "server_down", "state": "resolved"}})
	select {
	case res := <-results:
		if !res.OK || res.Attempts != 1 || res.Status != http.StatusOK {
			t.Fatalf("second result = %+v, want success on first attempt", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for second webhook result")
	}
}

func TestWebhookQueueFullDropsOldest(t *testing.T) {
	h := hub.New()
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseClose := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseClose()
	var mu sync.Mutex
	var received []int64
	var firstOnce sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p WebhookPayload
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Errorf("decode webhook body: %v", err)
		}
		if p.At == 1 {
			firstOnce.Do(func() { close(started) })
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		mu.Lock()
		received = append(received, p.At)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	results := make(chan WebhookResult, 100)
	w := startTestWebhook(t, h, srv.URL, func(c *WebhookConfig) {
		c.OnResult = func(r WebhookResult) { results <- r }
	})
	h.Publish(hub.Event{Type: "alert", GameID: "game-a", ServerID: "prod", At: 1})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first request never started")
	}

	start := time.Now()
	for at := int64(2); at <= 66; at++ {
		h.Publish(hub.Event{Type: "alert", GameID: "game-a", ServerID: "prod", At: at})
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("filling the queue blocked for %v", elapsed)
	}
	if got := w.Dropped(); got != 1 {
		t.Fatalf("dropped = %d, want 1", got)
	}
	releaseClose()

	deadline := time.After(5 * time.Second)
	for count := 0; count < 65; count++ {
		select {
		case <-results:
		case <-deadline:
			t.Fatalf("timed out waiting for %d results (got %d)", 65, count)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(received) != 65 {
		t.Fatalf("received %d bodies, want 65: %v", len(received), received)
	}
	if received[0] != 1 || received[1] != 3 || received[len(received)-1] != 66 {
		t.Fatalf("received order = %v, want 1 then 3..66 (oldest queued 2 dropped)", received)
	}
	for _, at := range received[1:] {
		if at == 2 {
			t.Fatalf("oldest queued event 2 should have been dropped: %v", received)
		}
	}
}

func TestWebhookURLNeverInLogsOrErrors(t *testing.T) {
	h := hub.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	secretURL := srv.URL + "/hook/SECRET_PATH?token=QUERY_SECRET"
	srv.Close() // connection refused error includes the request URL

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	results := make(chan WebhookResult, 4)
	w := startTestWebhook(t, h, secretURL, func(c *WebhookConfig) {
		c.Logger = logger
		c.Backoff = time.Millisecond
		c.OnResult = func(r WebhookResult) { results <- r }
	})
	defer w.Close()
	// NewWebhook/Start must not log the URL either.
	if strings.Contains(logBuf.String(), "SECRET") {
		t.Fatalf("startup log leaked URL: %s", logBuf.String())
	}

	h.Publish(hub.Event{Type: "alert", GameID: "game-a", ServerID: "prod", At: 1})
	var res WebhookResult
	select {
	case res = <-results:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for webhook result")
	}
	if res.OK || res.Attempts != 4 {
		t.Fatalf("result = %+v, want failure after 4 attempts", res)
	}
	if res.Err == nil {
		t.Fatal("failed result has no error")
	}
	escapedQuery := url.QueryEscape(secretURL)
	escapedPath := url.PathEscape(secretURL)
	forbidden := []string{secretURL, escapedQuery, escapedPath, "SECRET_PATH", "QUERY_SECRET"}
	checkClean := func(where, text string) {
		t.Helper()
		for _, leak := range forbidden {
			if strings.Contains(text, leak) {
				t.Fatalf("%s leaked %q: %s", where, leak, text)
			}
		}
	}
	checkClean("result error", res.Err.Error())
	checkClean("logs", logBuf.String())
	if !strings.Contains(logBuf.String(), "alert webhook delivery failed") {
		t.Fatalf("expected failure log, got: %s", logBuf.String())
	}
}

func TestWebhookCloseAbortsSlowRequest(t *testing.T) {
	h := hub.New()
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseClose := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseClose()
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer releaseClose()
	w := startTestWebhook(t, h, srv.URL, nil)
	h.Publish(hub.Event{Type: "alert", GameID: "game-a", ServerID: "prod", At: 1})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("request never started")
	}
	done := make(chan struct{})
	go func() {
		w.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not abort the slow request promptly")
	}
}
