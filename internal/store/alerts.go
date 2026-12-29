package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Alert kinds.
const (
	AlertServerDown   = "server_down"
	AlertServerHung   = "server_hung"
	AlertCrashLoop    = "crash_loop"
	AlertSlowFrames   = "slow_frames"
	AlertMemory       = "memory"
	AlertErrorSpike   = "error_spike"
	AlertIngestSilent = "ingest_silent"
)

// Alert states.
const (
	AlertPending      = "pending"
	AlertFiring       = "firing"
	AlertAcknowledged = "acknowledged"
	AlertResolved     = "resolved"
)

// AllAlertKinds lists every alert kind in stable order.
var AllAlertKinds = []string{
	AlertServerDown, AlertServerHung, AlertCrashLoop, AlertSlowFrames,
	AlertMemory, AlertErrorSpike, AlertIngestSilent,
}

// AlertRule is one alert_rules row.
type AlertRule struct {
	GameID   string
	ServerID string
	Kind     string
	Enabled  bool
	Params   string
	ForS     int64
	HoldS    int64
}

// Alert is one alerts row.
type Alert struct {
	AlertID        string
	GameID         string
	ServerID       string
	Kind           string
	Severity       string
	State          string
	Message        string
	Value          float64
	Context        string
	OpenedAt       int64
	FiredAt        *int64
	AckBy          string
	AcknowledgedAt *int64
	ResolvedAt     *int64
	ClearSince     *int64
}

// AlertTransition is one alert_transitions row.
type AlertTransition struct {
	ID        int64
	AlertID   string
	GameID    string
	ServerID  string
	Kind      string
	FromState string
	ToState   string
	At        int64
	Actor     string
	Value     float64
	Context   string
}

// AlertKindIsLiveness reports whether kind is a liveness/server-only kind that
// never applies to client servers.
func AlertKindIsLiveness(kind string) bool {
	return kind != AlertErrorSpike && kind != AlertCrashLoop
}

// AlertKindAllowedForServer reports whether kind applies to a server kind.
func AlertKindAllowedForServer(kind, serverKind string) bool {
	if serverKind == "client" {
		return !AlertKindIsLiveness(kind)
	}
	return IsAlertKind(kind)
}

// IsAlertKind reports whether kind is a known alert kind.
func IsAlertKind(kind string) bool {
	for _, k := range AllAlertKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// AlertSeverity returns the default severity for kind.
func AlertSeverity(kind string) string {
	switch kind {
	case AlertServerDown, AlertCrashLoop:
		return "critical"
	default:
		return "warning"
	}
}

// AlertRuleTemplate is a default rule definition.
type AlertRuleTemplate struct {
	Kind    string
	Enabled bool
	Params  string
	ForS    int64
	HoldS   int64
}

// DefaultAlertRulesFor returns the default rules seeded for a server kind.
// Client servers only get error_spike and crash_loop (crash-rate based);
// liveness kinds never apply to clients.
func DefaultAlertRulesFor(serverKind string) []AlertRuleTemplate {
	if serverKind == "client" {
		return []AlertRuleTemplate{
			{Kind: AlertErrorSpike, Enabled: true, Params: `{"window_s":300,"threshold":10}`, ForS: 0, HoldS: 300},
			{Kind: AlertCrashLoop, Enabled: true, Params: `{"window_s":3600,"min_runs":10,"crash_rate":0.2}`, ForS: 0, HoldS: 300},
		}
	}
	return []AlertRuleTemplate{
		{Kind: AlertServerDown, Enabled: true, Params: `{}`, ForS: 0, HoldS: 30},
		{Kind: AlertServerHung, Enabled: true, Params: `{}`, ForS: 15, HoldS: 30},
		{Kind: AlertCrashLoop, Enabled: true, Params: `{"window_s":600,"min_unclean":3}`, ForS: 0, HoldS: 300},
		{Kind: AlertSlowFrames, Enabled: true, Params: `{"p95_frame_ms":50,"window_s":60}`, ForS: 0, HoldS: 60},
		{Kind: AlertMemory, Enabled: true, Params: `{"percent":90}`, ForS: 0, HoldS: 60},
		{Kind: AlertErrorSpike, Enabled: true, Params: `{"window_s":300,"threshold":10}`, ForS: 0, HoldS: 300},
		{Kind: AlertIngestSilent, Enabled: true, Params: `{"silence_s":300}`, ForS: 0, HoldS: 60},
	}
}

// SeedAlertRules inserts any missing default alert rules for one server.
// Existing rules (including operator edits) are never overwritten.
func (s *Store) SeedAlertRules(ctx context.Context, gameID, serverID, serverKind string) error {
	if err := requireServer(gameID, serverID); err != nil {
		return err
	}
	for _, tpl := range DefaultAlertRulesFor(serverKind) {
		enabled := 0
		if tpl.Enabled {
			enabled = 1
		}
		if _, err := s.writer.ExecContext(ctx, `
			INSERT INTO alert_rules (game_id, server_id, kind, enabled, params, for_s, hold_s)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(game_id, server_id, kind) DO NOTHING`,
			gameID, serverID, tpl.Kind, enabled, tpl.Params, tpl.ForS, tpl.HoldS); err != nil {
			return fmt.Errorf("store: seed alert rules: %w", err)
		}
	}
	return nil
}

// BackfillAlertRules seeds default rules for every existing server.
func (s *Store) BackfillAlertRules(ctx context.Context) error {
	games, err := s.ListGames(ctx)
	if err != nil {
		return err
	}
	for _, g := range games {
		servers, err := s.ListServers(ctx, g.GameID)
		if err != nil {
			return err
		}
		for _, srv := range servers {
			if err := s.SeedAlertRules(ctx, srv.GameID, srv.ServerID, srv.Kind); err != nil {
				return err
			}
		}
	}
	return nil
}

const alertRuleColumns = `game_id, server_id, kind, enabled, params, for_s, hold_s`

func scanAlertRule(row interface{ Scan(...any) error }) (*AlertRule, error) {
	var r AlertRule
	var enabled int
	if err := row.Scan(&r.GameID, &r.ServerID, &r.Kind, &enabled, &r.Params, &r.ForS, &r.HoldS); err != nil {
		return nil, err
	}
	r.Enabled = enabled != 0
	return &r, nil
}

// ListAlertRules returns rules for a game, optionally one server, ordered by
// server_id, kind.
func (s *Store) ListAlertRules(ctx context.Context, gameID, serverID string) ([]AlertRule, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	q := `SELECT ` + alertRuleColumns + ` FROM alert_rules WHERE game_id = ?`
	args := []any{gameID}
	if serverID != "" {
		q += ` AND server_id = ?`
		args = append(args, serverID)
	}
	q += ` ORDER BY server_id, kind`
	rows, err := s.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list alert rules: %w", err)
	}
	defer rows.Close()
	out := make([]AlertRule, 0)
	for rows.Next() {
		r, err := scanAlertRule(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan alert rule: %w", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate alert rules: %w", err)
	}
	return out, nil
}

// ListAllAlertRules returns every rule for the evaluator.
func (s *Store) ListAllAlertRules(ctx context.Context) ([]AlertRule, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+alertRuleColumns+` FROM alert_rules ORDER BY game_id, server_id, kind`)
	if err != nil {
		return nil, fmt.Errorf("store: list all alert rules: %w", err)
	}
	defer rows.Close()
	out := make([]AlertRule, 0)
	for rows.Next() {
		r, err := scanAlertRule(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan alert rule: %w", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate alert rules: %w", err)
	}
	return out, nil
}

// GetAlertRule returns one rule.
func (s *Store) GetAlertRule(ctx context.Context, gameID, serverID, kind string) (*AlertRule, error) {
	if err := requireServer(gameID, serverID); err != nil {
		return nil, err
	}
	row := s.reader.QueryRowContext(ctx, `SELECT `+alertRuleColumns+`
		FROM alert_rules WHERE game_id = ? AND server_id = ? AND kind = ?`, gameID, serverID, kind)
	r, err := scanAlertRule(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get alert rule: %w", err)
	}
	return r, nil
}

// UpdateAlertRule replaces a rule's configuration.
func (s *Store) UpdateAlertRule(ctx context.Context, r AlertRule) error {
	if err := requireServer(r.GameID, r.ServerID); err != nil {
		return err
	}
	enabled := 0
	if r.Enabled {
		enabled = 1
	}
	res, err := s.writer.ExecContext(ctx, `
		UPDATE alert_rules SET enabled = ?, params = ?, for_s = ?, hold_s = ?
		WHERE game_id = ? AND server_id = ? AND kind = ?`,
		enabled, r.Params, r.ForS, r.HoldS, r.GameID, r.ServerID, r.Kind)
	if err != nil {
		return fmt.Errorf("store: update alert rule: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update alert rule rows: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ValidateAlertParams validates a JSON params object for kind and serverKind,
// filling defaults for missing keys. It returns the canonical JSON to store.
func ValidateAlertParams(kind, serverKind, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "{}"
	}
	var in map[string]any
	if err := json.Unmarshal([]byte(raw), &in); err != nil || in == nil {
		return "", errors.New("params must be a JSON object")
	}
	out := map[string]any{}
	// Start from stored defaults so callers may send a partial params object.
	for _, tpl := range DefaultAlertRulesFor(serverKind) {
		if tpl.Kind == kind {
			_ = json.Unmarshal([]byte(tpl.Params), &out)
			break
		}
	}
	num := func(key string, min, max float64) error {
		v, ok := in[key]
		if !ok {
			return nil
		}
		f, ok := v.(float64)
		if !ok || f < min || (max > 0 && f > max) {
			return fmt.Errorf("invalid %s", key)
		}
		if f == float64(int64(f)) {
			out[key] = int64(f)
		} else {
			out[key] = f
		}
		return nil
	}
	allowed := map[string]bool{}
	var err error
	switch kind {
	case AlertServerDown, AlertServerHung:
	case AlertCrashLoop:
		if serverKind == "client" {
			allowed = map[string]bool{"window_s": true, "min_runs": true, "crash_rate": true}
			for _, k := range []string{"window_s", "min_runs"} {
				if e := num(k, 1, 0); e != nil {
					err = e
				}
			}
			if v, ok := in["crash_rate"]; ok {
				f, ok := v.(float64)
				if !ok || f <= 0 || f > 1 {
					err = errors.New("invalid crash_rate")
				} else {
					out["crash_rate"] = f
				}
			}
		} else {
			allowed = map[string]bool{"window_s": true, "min_unclean": true}
			for _, k := range []string{"window_s", "min_unclean"} {
				if e := num(k, 1, 0); e != nil {
					err = e
				}
			}
		}
	case AlertSlowFrames:
		allowed = map[string]bool{"p95_frame_ms": true, "window_s": true}
		for _, k := range []string{"p95_frame_ms", "window_s"} {
			if e := num(k, 1, 0); e != nil {
				err = e
			}
		}
	case AlertMemory:
		allowed = map[string]bool{"percent": true, "metric": true}
		if e := num("percent", 1, 100); e != nil {
			err = e
		}
		if v, ok := in["metric"]; ok {
			s, ok := v.(string)
			if !ok || strings.TrimSpace(s) == "" || len(s) > 64 {
				err = errors.New("invalid metric")
			} else {
				out["metric"] = s
			}
		}
	case AlertErrorSpike:
		allowed = map[string]bool{"window_s": true, "threshold": true}
		for _, k := range []string{"window_s", "threshold"} {
			if e := num(k, 1, 0); e != nil {
				err = e
			}
		}
	case AlertIngestSilent:
		allowed = map[string]bool{"silence_s": true}
		if e := num("silence_s", 1, 0); e != nil {
			err = e
		}
	default:
		return "", errors.New("unknown alert kind")
	}
	if err != nil {
		return "", err
	}
	for k := range in {
		if !allowed[k] {
			return "", fmt.Errorf("unknown param %q", k)
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ParamsFloat reads a numeric parameter from params JSON, falling back to def.
func ParamsFloat(params, key string, def float64) float64 {
	var m map[string]any
	if json.Unmarshal([]byte(params), &m) != nil {
		return def
	}
	switch v := m[key].(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case int:
		return float64(v)
	}
	return def
}

// ParamsString reads a string parameter from params JSON, falling back to def.
func ParamsString(params, key, def string) string {
	var m map[string]any
	if json.Unmarshal([]byte(params), &m) != nil {
		return def
	}
	if v, ok := m[key].(string); ok && v != "" {
		return v
	}
	return def
}

const alertColumns = `alert_id, game_id, server_id, kind, severity, state, message, value,
	context, opened_at, fired_at, ack_by, acknowledged_at, resolved_at, clear_since`

func scanAlert(row interface{ Scan(...any) error }) (*Alert, error) {
	var a Alert
	if err := row.Scan(&a.AlertID, &a.GameID, &a.ServerID, &a.Kind, &a.Severity,
		&a.State, &a.Message, &a.Value, &a.Context, &a.OpenedAt, &a.FiredAt,
		&a.AckBy, &a.AcknowledgedAt, &a.ResolvedAt, &a.ClearSince); err != nil {
		return nil, err
	}
	return &a, nil
}

func newAlertID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "al_0"
	}
	return "al_" + hex.EncodeToString(b)
}

// CreateAlert inserts a pending alert and its opening transition atomically.
func (s *Store) CreateAlert(ctx context.Context, a Alert, actor string) error {
	if err := requireServer(a.GameID, a.ServerID); err != nil {
		return err
	}
	if !IsAlertKind(a.Kind) {
		return fmt.Errorf("store: invalid alert kind %q", a.Kind)
	}
	if a.AlertID == "" {
		a.AlertID = newAlertID()
	}
	if a.Severity == "" {
		a.Severity = AlertSeverity(a.Kind)
	}
	if a.State == "" {
		a.State = AlertPending
	}
	if a.Context == "" {
		a.Context = "{}"
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO alerts (alert_id, game_id, server_id, kind, severity, state, message,
				value, context, opened_at, fired_at, ack_by, acknowledged_at, resolved_at, clear_since)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', NULL, NULL, NULL)`,
			a.AlertID, a.GameID, a.ServerID, a.Kind, a.Severity, a.State, a.Message,
			a.Value, a.Context, a.OpenedAt, a.FiredAt)
		if err != nil {
			return fmt.Errorf("store: create alert: %w", err)
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO alert_transitions (alert_id, game_id, server_id, kind, from_state, to_state, at, actor, value, context)
			VALUES (?, ?, ?, ?, '', ?, ?, ?, ?, ?)`,
			a.AlertID, a.GameID, a.ServerID, a.Kind, a.State, a.OpenedAt, actor, a.Value, a.Context)
		if err != nil {
			return fmt.Errorf("store: alert transition: %w", err)
		}
		return nil
	})
}

// UpdateAlert persists mutable fields of an alert.
func (s *Store) UpdateAlert(ctx context.Context, a Alert) error {
	if err := RequireGame(a.GameID); err != nil {
		return err
	}
	_, err := s.writer.ExecContext(ctx, `
		UPDATE alerts SET state = ?, message = ?, value = ?, context = ?,
			fired_at = ?, ack_by = ?, acknowledged_at = ?, resolved_at = ?, clear_since = ?
		WHERE game_id = ? AND alert_id = ?`,
		a.State, a.Message, a.Value, a.Context, a.FiredAt, a.AckBy, a.AcknowledgedAt,
		a.ResolvedAt, a.ClearSince, a.GameID, a.AlertID)
	if err != nil {
		return fmt.Errorf("store: update alert: %w", err)
	}
	return nil
}

// TransitionAlert updates alert fields and appends a transition row.
func (s *Store) TransitionAlert(ctx context.Context, a Alert, fromState string, at int64, actor string) error {
	if err := RequireGame(a.GameID); err != nil {
		return err
	}
	if a.Context == "" {
		a.Context = "{}"
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE alerts SET state = ?, message = ?, value = ?, context = ?,
				fired_at = ?, ack_by = ?, acknowledged_at = ?, resolved_at = ?, clear_since = ?
			WHERE game_id = ? AND alert_id = ?`,
			a.State, a.Message, a.Value, a.Context, a.FiredAt, a.AckBy, a.AcknowledgedAt,
			a.ResolvedAt, a.ClearSince, a.GameID, a.AlertID)
		if err != nil {
			return fmt.Errorf("store: transition alert update: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO alert_transitions (alert_id, game_id, server_id, kind, from_state, to_state, at, actor, value, context)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.AlertID, a.GameID, a.ServerID, a.Kind, fromState, a.State, at, actor, a.Value, a.Context)
		if err != nil {
			return fmt.Errorf("store: alert transition: %w", err)
		}
		return nil
	})
}

// GetAlert returns one alert scoped to a game.
func (s *Store) GetAlert(ctx context.Context, gameID, alertID string) (*Alert, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	row := s.reader.QueryRowContext(ctx, `SELECT `+alertColumns+`
		FROM alerts WHERE game_id = ? AND alert_id = ?`, gameID, alertID)
	a, err := scanAlert(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get alert: %w", err)
	}
	return a, nil
}

// OpenAlert returns the non-resolved alert for a rule, if any.
func (s *Store) OpenAlert(ctx context.Context, gameID, serverID, kind string) (*Alert, error) {
	if err := requireServer(gameID, serverID); err != nil {
		return nil, err
	}
	row := s.reader.QueryRowContext(ctx, `SELECT `+alertColumns+`
		FROM alerts WHERE game_id = ? AND server_id = ? AND kind = ? AND state != 'resolved'
		ORDER BY opened_at DESC LIMIT 1`, gameID, serverID, kind)
	a, err := scanAlert(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: open alert: %w", err)
	}
	return a, nil
}

// ListAlerts returns alerts for a game, optionally filtered by state/server,
// newest first.
func (s *Store) ListAlerts(ctx context.Context, gameID, state, serverID string) ([]Alert, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	q := `SELECT ` + alertColumns + ` FROM alerts WHERE game_id = ?`
	args := []any{gameID}
	if state != "" {
		q += ` AND state = ?`
		args = append(args, state)
	}
	if serverID != "" {
		q += ` AND server_id = ?`
		args = append(args, serverID)
	}
	q += ` ORDER BY opened_at DESC, alert_id DESC`
	rows, err := s.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list alerts: %w", err)
	}
	defer rows.Close()
	out := make([]Alert, 0)
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan alert: %w", err)
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate alerts: %w", err)
	}
	return out, nil
}

// ListAlertTransitions returns the transitions for one alert in order.
func (s *Store) ListAlertTransitions(ctx context.Context, gameID, alertID string) ([]AlertTransition, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, alert_id, game_id, server_id, kind, from_state, to_state, at, actor, value, context
		FROM alert_transitions WHERE game_id = ? AND alert_id = ? ORDER BY id`, gameID, alertID)
	if err != nil {
		return nil, fmt.Errorf("store: list alert transitions: %w", err)
	}
	defer rows.Close()
	out := make([]AlertTransition, 0)
	for rows.Next() {
		var t AlertTransition
		if err := rows.Scan(&t.ID, &t.AlertID, &t.GameID, &t.ServerID, &t.Kind,
			&t.FromState, &t.ToState, &t.At, &t.Actor, &t.Value, &t.Context); err != nil {
			return nil, fmt.Errorf("store: scan alert transition: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate alert transitions: %w", err)
	}
	return out, nil
}

// AlertByState counts alerts per state for a game (used by overview/tests).
func (s *Store) AlertStateCounts(ctx context.Context, gameID string) (map[string]int64, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT state, count(*) FROM alerts WHERE game_id = ? GROUP BY state`, gameID)
	if err != nil {
		return nil, fmt.Errorf("store: alert counts: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var st string
		var n int64
		if err := rows.Scan(&st, &n); err != nil {
			return nil, fmt.Errorf("store: scan alert count: %w", err)
		}
		out[st] = n
	}
	return out, rows.Err()
}

// ListAllServers returns every server row ordered by game_id, server_id.
func (s *Store) ListAllServers(ctx context.Context) ([]Server, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT game_id, server_id, kind, key_id, key_secret, created_at, last_seen_at, drift
		FROM servers ORDER BY game_id, server_id`)
	if err != nil {
		return nil, fmt.Errorf("store: list all servers: %w", err)
	}
	defer rows.Close()
	out := make([]Server, 0)
	for rows.Next() {
		var srv Server
		if err := rows.Scan(&srv.GameID, &srv.ServerID, &srv.Kind, &srv.KeyID,
			&srv.KeySecret, &srv.CreatedAt, &srv.LastSeenAt, &srv.Drift); err != nil {
			return nil, fmt.Errorf("store: scan server: %w", err)
		}
		out = append(out, srv)
	}
	return out, rows.Err()
}

// LastIngestAt returns the newest ingest timestamp for a server across raw
// events, batches, error events and samples (0 when none).
func (s *Store) LastIngestAt(ctx context.Context, gameID, serverID string) (int64, error) {
	if err := requireServer(gameID, serverID); err != nil {
		return 0, err
	}
	var last int64
	for _, q := range []string{
		`SELECT COALESCE(max(received_at), 0) FROM events WHERE game_id = ? AND server_id = ?`,
		`SELECT COALESCE(max(received_at), 0) FROM batches WHERE game_id = ? AND server_id = ?`,
		`SELECT COALESCE(max(received_at), 0) FROM error_events WHERE game_id = ? AND server_id = ?`,
		`SELECT COALESCE(max(ts), 0) FROM samples WHERE game_id = ? AND server_id = ?`,
	} {
		var v int64
		if err := s.reader.QueryRowContext(ctx, q, gameID, serverID).Scan(&v); err != nil {
			return 0, fmt.Errorf("store: last ingest: %w", err)
		}
		if v > last {
			last = v
		}
	}
	return last, nil
}

// SortedAlertKinds returns AllAlertKinds copy sorted.
func SortedAlertKinds() []string {
	out := append([]string(nil), AllAlertKinds...)
	sort.Strings(out)
	return out
}
