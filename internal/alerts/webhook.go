package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ammunoz/peekaboo/internal/hub"
)

const (
	// DefaultWebhookQueueSize is the number of pending alert notifications.
	DefaultWebhookQueueSize = 64
	// DefaultWebhookTimeout is the per-attempt HTTP timeout.
	DefaultWebhookTimeout = 10 * time.Second
	// DefaultWebhookRetries is the number of retries after the first attempt.
	DefaultWebhookRetries = 3
	// DefaultWebhookBackoff is the wait before the first retry; it doubles.
	DefaultWebhookBackoff = time.Second
	webhookMaxBodyBytes   = 4096
)

// WebhookPayload is the JSON body POSTed to the alert webhook. It never
// contains player data, alert messages, values or error text.
type WebhookPayload struct {
	Schema   int    `json:"schema"`
	GameID   string `json:"game_id"`
	ServerID string `json:"server_id"`
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	State    string `json:"state"`
	At       int64  `json:"at"`
}

// WebhookResult reports the final outcome of one queued notification.
type WebhookResult struct {
	Payload  WebhookPayload
	OK       bool
	Status   int
	Attempts int
	Err      error // scrubbed: never contains the webhook URL
}

// WebhookConfig configures a Webhook.
type WebhookConfig struct {
	URL      string
	Hub      *hub.Hub
	Client   *http.Client
	Logger   *slog.Logger
	Now      func() time.Time
	Timeout  time.Duration
	Retries  int
	Backoff  time.Duration
	OnResult func(WebhookResult)
	// AllowHTTP permits http URLs; only set it for development configs.
	AllowHTTP bool
}

// Webhook subscribes to hub alert events, enqueues them without blocking and
// POSTs them from one background goroutine.
type Webhook struct {
	url      string
	scrub    []string
	hub      *hub.Hub
	client   *http.Client
	logger   *slog.Logger
	now      func() time.Time
	timeout  time.Duration
	retries  int
	backoff  time.Duration
	onResult func(WebhookResult)

	queue   chan WebhookPayload
	dropped atomic.Uint64
	sent    atomic.Uint64
	failed  atomic.Uint64

	startOnce sync.Once
	closeOnce sync.Once
	subID     int
	cancel    context.CancelFunc
	done      chan struct{}
}

// ValidateWebhookURL checks that raw is an absolute https URL, or http/https
// when allowHTTP is set.
func ValidateWebhookURL(raw string, allowHTTP bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("alerts webhook: invalid URL")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if allowHTTP {
			return nil
		}
		return errors.New("alerts webhook: URL must use https unless dev = true")
	default:
		return errors.New("alerts webhook: URL must use https unless dev = true")
	}
}

func rejectWebhookRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// NewWebhook creates a Webhook. Call Start to subscribe and run its goroutine.
func NewWebhook(cfg WebhookConfig) (*Webhook, error) {
	raw := strings.TrimSpace(cfg.URL)
	if raw == "" {
		return nil, errors.New("alerts webhook: URL is required")
	}
	if err := ValidateWebhookURL(raw, cfg.AllowHTTP); err != nil {
		return nil, err
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultWebhookTimeout
	}
	if cfg.Retries <= 0 {
		cfg.Retries = DefaultWebhookRetries
	}
	if cfg.Backoff <= 0 {
		cfg.Backoff = DefaultWebhookBackoff
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	client := http.Client{}
	if cfg.Client != nil {
		client = *cfg.Client
	}
	if client.CheckRedirect == nil {
		client.CheckRedirect = rejectWebhookRedirect
	}
	return &Webhook{
		url:      raw,
		scrub:    scrubForms(raw),
		hub:      cfg.Hub,
		client:   &client,
		logger:   cfg.Logger,
		now:      cfg.Now,
		timeout:  cfg.Timeout,
		retries:  cfg.Retries,
		backoff:  cfg.Backoff,
		onResult: cfg.OnResult,
		queue:    make(chan WebhookPayload, DefaultWebhookQueueSize),
	}, nil
}

// Start subscribes to the hub and starts the sender goroutine. It returns
// immediately. Cancel ctx or call Close to stop.
func (w *Webhook) Start(ctx context.Context) {
	w.startOnce.Do(func() {
		var runCtx context.Context
		runCtx, w.cancel = context.WithCancel(ctx)
		w.done = make(chan struct{})
		if w.hub != nil {
			w.subID = w.hub.Subscribe(w.onEvent)
		}
		go w.run(runCtx)
	})
}

// Close unsubscribes, cancels any in-flight request and waits for the sender
// goroutine to stop.
func (w *Webhook) Close() {
	w.closeOnce.Do(func() {
		if w.hub != nil && w.subID != 0 {
			w.hub.Unsubscribe(w.subID)
		}
		if w.cancel != nil {
			w.cancel()
		}
		if w.done != nil {
			<-w.done
		}
	})
}

// Dropped returns how many queued notifications were dropped because the
// queue was full (the oldest pending notification is dropped).
func (w *Webhook) Dropped() uint64 { return w.dropped.Load() }

// Sent returns how many notifications were delivered successfully.
func (w *Webhook) Sent() uint64 { return w.sent.Load() }

// Failed returns how many notifications failed after all retries.
func (w *Webhook) Failed() uint64 { return w.failed.Load() }

func (w *Webhook) onEvent(ev hub.Event) {
	if ev.Type != "alert" {
		return
	}
	p := payloadFromEvent(ev, w.now())
	select {
	case w.queue <- p:
		return
	default:
	}
	// Queue is full: drop the oldest pending item without blocking the hub.
	var n uint64
	select {
	case <-w.queue:
		n = w.dropped.Add(1)
	default:
	}
	select {
	case w.queue <- p:
	default:
		n = w.dropped.Add(1)
	}
	if n == 1 || n%100 == 0 {
		w.logger.Warn("alert webhook queue full", "dropped", n)
	}
}

func (w *Webhook) run(ctx context.Context) {
	defer close(w.done)
	for {
		select {
		case <-ctx.Done():
			return
		case p := <-w.queue:
			if ctx.Err() != nil {
				return
			}
			w.deliver(ctx, p)
		}
	}
}

func (w *Webhook) deliver(ctx context.Context, p WebhookPayload) {
	body, err := json.Marshal(p)
	if err != nil {
		return
	}
	attempts := w.retries + 1
	backoff := w.backoff
	var lastStatus int
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if ctx.Err() != nil {
			return
		}
		status, err := w.postOnce(ctx, body)
		lastStatus = status
		if err == nil {
			w.sent.Add(1)
			w.notify(WebhookResult{Payload: p, OK: true, Status: status, Attempts: attempt})
			return
		}
		lastErr = err
		if ctx.Err() != nil {
			return
		}
		if attempt < attempts {
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff *= 2
		}
	}
	if ctx.Err() != nil {
		return
	}
	w.failed.Add(1)
	scrubbed := w.scrubText(errorText(lastErr))
	w.logger.Error("alert webhook delivery failed", "attempts", attempts, "status", lastStatus, "err", scrubbed)
	w.notify(WebhookResult{
		Payload: p, OK: false, Status: lastStatus, Attempts: attempts,
		Err: errors.New(scrubbed),
	})
}

func (w *Webhook) notify(res WebhookResult) {
	if w.onResult != nil {
		w.onResult(res)
	}
}

func (w *Webhook) postOnce(ctx context.Context, body []byte) (int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, w.url, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New(w.scrubText(errorText(err)))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return 0, errors.New(w.scrubText(errorText(err)))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, webhookMaxBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (w *Webhook) scrubText(s string) string {
	return scrubURLText(w.url, s)
}

func scrubURLText(rawURL, s string) string {
	for _, form := range scrubForms(rawURL) {
		s = strings.ReplaceAll(s, form, "[redacted]")
	}
	return s
}

func scrubForms(rawURL string) []string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil
	}
	escapedQuery := url.QueryEscape(rawURL)
	escapedPath := url.PathEscape(rawURL)
	candidates := []string{
		rawURL,
		escapedQuery,
		escapedPath,
		strings.ReplaceAll(escapedQuery, "+", "%20"),
		strings.ToLower(rawURL),
		strings.ToLower(escapedQuery),
		strings.ToLower(escapedPath),
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

func payloadFromEvent(ev hub.Event, now time.Time) WebhookPayload {
	p := WebhookPayload{
		Schema:   1,
		GameID:   ev.GameID,
		ServerID: ev.ServerID,
		At:       ev.At,
	}
	if p.At == 0 {
		p.At = now.UnixMilli()
	}
	data, _ := ev.Data.(map[string]any)
	var alert map[string]any
	if data != nil {
		if nested, ok := data["alert"].(map[string]any); ok {
			alert = nested
		}
	}
	str := func(key string) string {
		if data != nil {
			if v, ok := data[key].(string); ok && v != "" {
				return v
			}
		}
		if alert != nil {
			if v, ok := alert[key].(string); ok {
				return v
			}
		}
		return ""
	}
	if p.GameID == "" {
		p.GameID = str("game_id")
	}
	if p.ServerID == "" {
		p.ServerID = str("server_id")
	}
	p.Kind = str("kind")
	p.Severity = str("severity")
	p.State = str("state")
	if p.State == "" {
		p.State = str("to_state")
	}
	return p
}

// TestWebhookPayload returns the one-off test notification body.
func TestWebhookPayload(now time.Time) WebhookPayload {
	return WebhookPayload{Schema: 1, Kind: "test", State: "test", At: now.UnixMilli()}
}

// SendWebhook sends one notification directly (no queue or retries). Errors
// never include the webhook URL.
func SendWebhook(ctx context.Context, client *http.Client, rawURL string, payload WebhookPayload, timeout time.Duration) (int, error) {
	rawURL = strings.TrimSpace(rawURL)
	cloned := http.Client{}
	if client != nil {
		cloned = *client
	}
	if cloned.CheckRedirect == nil {
		cloned.CheckRedirect = rejectWebhookRedirect
	}
	client = &cloned
	if timeout <= 0 {
		timeout = DefaultWebhookTimeout
	}
	if payload.Schema == 0 {
		payload.Schema = 1
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New(scrubURLText(rawURL, errorText(err)))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, errors.New(scrubURLText(rawURL, errorText(err)))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, webhookMaxBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}
