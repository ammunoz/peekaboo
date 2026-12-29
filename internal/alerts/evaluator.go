// Package alerts evaluates alert rules against live health, runs, errors and
// samples and maintains the alert state machine.
package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/ammunoz/peekaboo/internal/hub"
	"github.com/ammunoz/peekaboo/internal/store"
)

// Config configures an Evaluator.
type Config struct {
	Store    *store.Store
	Hub      *hub.Hub
	Now      func() time.Time
	Interval time.Duration
	Logger   *slog.Logger
}

// Evaluator ticks the alert state machine.
type Evaluator struct {
	st       *store.Store
	hub      *hub.Hub
	now      func() time.Time
	interval time.Duration
	logger   *slog.Logger
}

// New creates an Evaluator.
func New(cfg Config) *Evaluator {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 10 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(discard{}, nil))
	}
	if cfg.Hub == nil {
		cfg.Hub = hub.New(hub.WithClock(cfg.Now))
	}
	return &Evaluator{
		st:       cfg.Store,
		hub:      cfg.Hub,
		now:      cfg.Now,
		interval: cfg.Interval,
		logger:   cfg.Logger,
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// Run blocks until ctx is done, ticking immediately and then every Interval.
func (e *Evaluator) Run(ctx context.Context) {
	if e.st == nil {
		return
	}
	e.tick(ctx)
	t := time.NewTicker(e.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.tick(ctx)
		}
	}
}

func (e *Evaluator) tick(ctx context.Context) {
	if err := e.Tick(ctx); err != nil {
		e.logger.Error("alerts tick", "err", err.Error())
	}
}

// Tick runs one evaluation pass over every enabled rule.
func (e *Evaluator) Tick(ctx context.Context) error {
	if e.st == nil {
		return errors.New("alerts: store is required")
	}
	nowMS := e.now().UnixMilli()
	servers, err := e.st.ListAllServers(ctx)
	if err != nil {
		return err
	}
	byKey := make(map[string]store.Server, len(servers))
	for _, s := range servers {
		byKey[s.GameID+"\x00"+s.ServerID] = s
	}
	rules, err := e.st.ListAllAlertRules(ctx)
	if err != nil {
		return err
	}
	var firstErr error
	for _, rule := range rules {
		srv, ok := byKey[rule.GameID+"\x00"+rule.ServerID]
		if !ok {
			continue
		}
		if err := e.evalRule(ctx, rule, srv, nowMS); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (e *Evaluator) evalRule(ctx context.Context, rule store.AlertRule, srv store.Server, nowMS int64) error {
	open, err := e.st.OpenAlert(ctx, rule.GameID, rule.ServerID, rule.Kind)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	allowed := store.AlertKindAllowedForServer(rule.Kind, srv.Kind)
	if !rule.Enabled || !allowed {
		if open != nil {
			return e.resolve(ctx, open, nowMS, "rule disabled")
		}
		return nil
	}
	breach, value, message, ctxObj := e.evaluate(ctx, rule, srv, nowMS)
	ctxJSON, _ := json.Marshal(ctxObj)

	if open == nil {
		if !breach {
			return nil
		}
		a := store.Alert{
			GameID: rule.GameID, ServerID: rule.ServerID, Kind: rule.Kind,
			Severity: store.AlertSeverity(rule.Kind), State: store.AlertPending,
			Message: message, Value: value, Context: string(ctxJSON), OpenedAt: nowMS,
		}
		if err := e.st.CreateAlert(ctx, a, "system"); err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				// Another pass created the open instance; next tick sees it.
				return nil
			}
			return err
		}
		created, gerr := e.st.OpenAlert(ctx, rule.GameID, rule.ServerID, rule.Kind)
		if gerr == nil {
			e.publish(created, "", store.AlertPending, "system", nowMS)
		}
		if rule.ForS <= 0 {
			if created == nil {
				created = &a
			}
			created.State = store.AlertFiring
			fired := nowMS
			created.FiredAt = &fired
			if err := e.st.TransitionAlert(ctx, *created, store.AlertPending, nowMS, "system"); err != nil {
				return err
			}
			e.publish(created, store.AlertPending, store.AlertFiring, "system", nowMS)
		}
		return nil
	}

	switch open.State {
	case store.AlertPending:
		if breach {
			open.Value = value
			open.Message = message
			open.Context = string(ctxJSON)
			open.ClearSince = nil
			elapsed := nowMS - open.OpenedAt
			if elapsed >= rule.ForS*1000 {
				old := open.State
				open.State = store.AlertFiring
				fired := nowMS
				open.FiredAt = &fired
				if err := e.st.TransitionAlert(ctx, *open, old, nowMS, "system"); err != nil {
					return err
				}
				e.publish(open, old, open.State, "system", nowMS)
				return nil
			}
			return e.st.UpdateAlert(ctx, *open)
		}
		return e.clearOrHold(ctx, open, rule, nowMS)
	case store.AlertFiring, store.AlertAcknowledged:
		if breach {
			open.Value = value
			open.Message = message
			open.Context = string(ctxJSON)
			open.ClearSince = nil
			return e.st.UpdateAlert(ctx, *open)
		}
		return e.clearOrHold(ctx, open, rule, nowMS)
	default:
		return nil
	}
}

func (e *Evaluator) clearOrHold(ctx context.Context, a *store.Alert, rule store.AlertRule, nowMS int64) error {
	if a.ClearSince == nil {
		now := nowMS
		a.ClearSince = &now
		if rule.HoldS <= 0 {
			return e.resolveAt(ctx, a, nowMS)
		}
		return e.st.UpdateAlert(ctx, *a)
	}
	if nowMS-*a.ClearSince >= rule.HoldS*1000 {
		return e.resolveAt(ctx, a, nowMS)
	}
	return e.st.UpdateAlert(ctx, *a)
}

func (e *Evaluator) resolve(ctx context.Context, a *store.Alert, nowMS int64, msg string) error {
	if msg != "" {
		a.Message = msg
	}
	return e.resolveAt(ctx, a, nowMS)
}

func (e *Evaluator) resolveAt(ctx context.Context, a *store.Alert, nowMS int64) error {
	old := a.State
	a.State = store.AlertResolved
	resolved := nowMS
	a.ResolvedAt = &resolved
	a.ClearSince = nil
	if err := e.st.TransitionAlert(ctx, *a, old, nowMS, "system"); err != nil {
		return err
	}
	e.publish(a, old, store.AlertResolved, "system", nowMS)
	return nil
}

func (e *Evaluator) publish(a *store.Alert, from, to, actor string, at int64) {
	if e.hub == nil {
		return
	}
	e.hub.Publish(hub.Event{
		Type:     "alert",
		GameID:   a.GameID,
		ServerID: a.ServerID,
		At:       at,
		Data: map[string]any{
			"alert": map[string]any{
				"alert_id":        a.AlertID,
				"game_id":         a.GameID,
				"server_id":       a.ServerID,
				"kind":            a.Kind,
				"severity":        a.Severity,
				"state":           a.State,
				"message":         a.Message,
				"value":           a.Value,
				"opened_at":       a.OpenedAt,
				"fired_at":        a.FiredAt,
				"acknowledged_at": a.AcknowledgedAt,
				"acknowledged_by": a.AckBy,
				"resolved_at":     a.ResolvedAt,
			},
			"alert_id":    a.AlertID,
			"kind":        a.Kind,
			"state":       a.State,
			"from_state":  from,
			"to_state":    to,
			"actor":       actor,
			"server_id":   a.ServerID,
			"severity":    a.Severity,
			"opened_at":   a.OpenedAt,
			"fired_at":    a.FiredAt,
			"resolved_at": a.ResolvedAt,
		},
	})
}

// EvaluateBreach is exported for tests: it evaluates a single rule and returns
// breach, value, message and context.
func (e *Evaluator) EvaluateBreach(ctx context.Context, rule store.AlertRule, srv store.Server, nowMS int64) (bool, float64, string, map[string]any) {
	return e.evaluate(ctx, rule, srv, nowMS)
}

func (e *Evaluator) evaluate(ctx context.Context, rule store.AlertRule, srv store.Server, nowMS int64) (bool, float64, string, map[string]any) {
	ctxObj := map[string]any{"server_kind": srv.Kind}
	switch rule.Kind {
	case store.AlertServerDown:
		health := e.health(srv)
		ctxObj["health"] = health
		if health == hub.HealthDown {
			return true, 1, "server is down", ctxObj
		}
		return false, 0, "", ctxObj
	case store.AlertServerHung:
		health := e.health(srv)
		ctxObj["health"] = health
		if health == hub.HealthUnresponsive {
			return true, 1, "server is unresponsive", ctxObj
		}
		return false, 0, "", ctxObj
	case store.AlertCrashLoop:
		if srv.Kind == "client" {
			windowS := store.ParamsFloat(rule.Params, "window_s", 3600)
			minRuns := int(store.ParamsFloat(rule.Params, "min_runs", 10))
			rateThresh := store.ParamsFloat(rule.Params, "crash_rate", 0.2)
			since := nowMS - int64(windowS*1000)
			var total, crashed int64
			err := e.st.ReadDB().QueryRowContext(ctx, `
				SELECT count(*), COALESCE(sum(CASE WHEN clean = 0 AND ended_at IS NOT NULL THEN 1 ELSE 0 END), 0)
				FROM runs WHERE game_id = ? AND server_id = ? AND kind = 'client' AND started_at >= ?`,
				srv.GameID, srv.ServerID, since).Scan(&total, &crashed)
			if err != nil {
				return false, 0, "", ctxObj
			}
			rate := 0.0
			if total > 0 {
				rate = float64(crashed) / float64(total)
			}
			ctxObj["window_s"] = windowS
			ctxObj["runs"] = total
			ctxObj["crashed"] = crashed
			ctxObj["crash_rate"] = rate
			if total >= int64(minRuns) && rate >= rateThresh {
				return true, rate, fmt.Sprintf("client crash rate %.1f%% over %d runs", rate*100, total), ctxObj
			}
			return false, rate, "", ctxObj
		}
		windowS := store.ParamsFloat(rule.Params, "window_s", 600)
		minUnclean := int(store.ParamsFloat(rule.Params, "min_unclean", 3))
		since := nowMS - int64(windowS*1000)
		var unclean int64
		if err := e.st.ReadDB().QueryRowContext(ctx, `
			SELECT count(*) FROM runs
			WHERE game_id = ? AND server_id = ? AND kind = 'server'
			  AND clean = 0 AND ended_at IS NOT NULL AND ended_at >= ?`,
			srv.GameID, srv.ServerID, since).Scan(&unclean); err != nil {
			return false, 0, "", ctxObj
		}
		ctxObj["window_s"] = windowS
		ctxObj["unclean"] = unclean
		if unclean >= int64(minUnclean) {
			return true, float64(unclean), fmt.Sprintf("%d unclean exits in %ds", unclean, int(windowS)), ctxObj
		}
		return false, float64(unclean), "", ctxObj
	case store.AlertSlowFrames:
		threshold := store.ParamsFloat(rule.Params, "p95_frame_ms", 50)
		windowS := store.ParamsFloat(rule.Params, "window_s", 60)
		since := nowMS - int64(windowS*1000)
		var p95 float64
		var n int64
		if err := e.st.ReadDB().QueryRowContext(ctx, `
			SELECT count(*), COALESCE(max(value), 0) FROM samples
			WHERE game_id = ? AND server_id = ? AND ts >= ?
			  AND metric IN ('p95_frame_ms', 'frame_ms.p95', 'client.frame_rate.p95', 'fps_p95_frame_ms')`,
			srv.GameID, srv.ServerID, since).Scan(&n, &p95); err != nil {
			return false, 0, "", ctxObj
		}
		ctxObj["window_s"] = windowS
		ctxObj["threshold_ms"] = threshold
		ctxObj["samples"] = n
		ctxObj["p95_frame_ms"] = p95
		if n > 0 && p95 > threshold {
			return true, p95, fmt.Sprintf("p95 frame time %.1fms > %.1fms", p95, threshold), ctxObj
		}
		return false, p95, "", ctxObj
	case store.AlertMemory:
		threshold := store.ParamsFloat(rule.Params, "percent", 90)
		metric := store.ParamsString(rule.Params, "metric", "")
		candidates := []string{"mem.used_pct", "memory.used_pct", "memory.percent", "mem_percent"}
		if metric != "" {
			candidates = []string{metric}
		}
		pct := 0.0
		found := false
		if snap, ok := e.hub.Snapshot(srv.GameID, srv.ServerID); ok {
			for _, k := range candidates {
				if v, ok := snap.Gauges[k]; ok {
					pct = v
					found = true
					break
				}
			}
		}
		ctxObj["threshold_percent"] = threshold
		ctxObj["used_percent"] = pct
		if found && pct > threshold {
			return true, pct, fmt.Sprintf("memory %.1f%% > %.1f%%", pct, threshold), ctxObj
		}
		return false, pct, "", ctxObj
	case store.AlertErrorSpike:
		windowS := store.ParamsFloat(rule.Params, "window_s", 300)
		threshold := store.ParamsFloat(rule.Params, "threshold", 10)
		since := nowMS - int64(windowS*1000)
		var n int64
		if err := e.st.ReadDB().QueryRowContext(ctx, `
			SELECT count(*) FROM error_events
			WHERE game_id = ? AND server_id = ? AND at >= ?`,
			srv.GameID, srv.ServerID, since).Scan(&n); err != nil {
			return false, 0, "", ctxObj
		}
		ctxObj["window_s"] = windowS
		ctxObj["threshold"] = threshold
		ctxObj["errors"] = n
		if float64(n) > threshold {
			return true, float64(n), fmt.Sprintf("%d errors in %ds > %d", n, int(windowS), int(threshold)), ctxObj
		}
		return false, float64(n), "", ctxObj
	case store.AlertIngestSilent:
		if srv.Kind == "client" || store.AlertKindIsLiveness(rule.Kind) && srv.Kind == "client" {
			return false, 0, "", ctxObj
		}
		health := e.health(srv)
		silenceS := store.ParamsFloat(rule.Params, "silence_s", 300)
		last, err := e.st.LastIngestAt(ctx, srv.GameID, srv.ServerID)
		if err != nil {
			return false, 0, "", ctxObj
		}
		if last == 0 {
			last = srv.CreatedAt
		}
		if snap, ok := e.hub.Snapshot(srv.GameID, srv.ServerID); ok && snap.ConnectedAt > last {
			last = snap.ConnectedAt
		}
		age := (nowMS - last) / 1000
		ctxObj["health"] = health
		ctxObj["silence_s"] = silenceS
		ctxObj["last_ingest_at"] = last
		if health == hub.HealthOK && nowMS-last > int64(silenceS*1000) {
			return true, float64(nowMS - last), fmt.Sprintf("no ingest for %ds", age), ctxObj
		}
		return false, float64(nowMS - last), "", ctxObj
	}
	return false, 0, "", ctxObj
}

func (e *Evaluator) health(srv store.Server) string {
	snap, ok := e.hub.Snapshot(srv.GameID, srv.ServerID)
	if !ok {
		return hub.HealthUnknown
	}
	if snap.Kind == "" {
		snap.Kind = srv.Kind
	}
	return e.hub.HealthOf(snap)
}
