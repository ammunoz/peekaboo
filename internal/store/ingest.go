package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

func requireServer(gameID, serverID string) error {
	if err := RequireGame(gameID); err != nil {
		return err
	}
	if strings.TrimSpace(serverID) == "" {
		return errors.New("store: server_id is required")
	}
	return nil
}

// Run is a row of the runs table.
type Run struct {
	GameID       string
	ServerID     string
	RunID        string
	Kind         string
	AppVersion   string
	BuildID      string
	Platform     string
	ManifestHash string
	InstallID    string
	PID          *int
	PIDStart     *int64
	StartedAt    int64
	EndedAt      *int64
	EndReason    string
	Clean        bool
}

// UpsertRun inserts or refreshes a run as it starts.
func (s *Store) UpsertRun(ctx context.Context, r Run) error {
	if err := requireServer(r.GameID, r.ServerID); err != nil {
		return err
	}
	if strings.TrimSpace(r.RunID) == "" {
		return errors.New("store: run_id is required")
	}
	if r.Kind != "server" && r.Kind != "client" {
		return fmt.Errorf("store: run kind %q must be server or client", r.Kind)
	}
	if r.EndReason == "" {
		r.EndReason = "unknown"
	}
	switch r.EndReason {
	case "stopped", "crashed", "unknown":
	default:
		return fmt.Errorf("store: run end_reason %q invalid", r.EndReason)
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO runs (game_id, server_id, run_id, kind, app_version, build_id, platform,
			manifest_hash, install_id, pid, pid_start, started_at, ended_at, end_reason, clean)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, 'unknown', 0)
		ON CONFLICT(game_id, server_id, run_id) DO UPDATE SET
			kind = excluded.kind,
			app_version = excluded.app_version,
			build_id = excluded.build_id,
			platform = excluded.platform,
			manifest_hash = excluded.manifest_hash,
			install_id = excluded.install_id,
			pid = excluded.pid,
			pid_start = excluded.pid_start,
			started_at = excluded.started_at,
			ended_at = NULL,
			end_reason = 'unknown',
			clean = 0`,
		r.GameID, r.ServerID, r.RunID, r.Kind, r.AppVersion, r.BuildID, r.Platform,
		r.ManifestHash, r.InstallID, nullableInt(r.PID), nullableInt64(r.PIDStart),
		r.StartedAt)
	if err != nil {
		return fmt.Errorf("store: upsert run: %w", err)
	}
	_ = s.MarkDirty(ctx, r.GameID, r.ServerID, r.StartedAt)
	return nil
}

func nullableInt(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// EndRun marks a run finished with the given reason and clean flag.
func (s *Store) EndRun(ctx context.Context, gameID, serverID, runID string, endedAt int64, reason string, clean bool) error {
	if err := requireServer(gameID, serverID); err != nil {
		return err
	}
	if strings.TrimSpace(runID) == "" {
		return errors.New("store: run_id is required")
	}
	switch reason {
	case "stopped", "crashed", "unknown":
	default:
		return fmt.Errorf("store: run end_reason %q invalid", reason)
	}
	c := 0
	if clean {
		c = 1
	}
	_, err := s.writer.ExecContext(ctx, `
		UPDATE runs SET ended_at = ?, end_reason = ?, clean = ?
		WHERE game_id = ? AND server_id = ? AND run_id = ?`,
		endedAt, reason, c, gameID, serverID, runID)
	if err != nil {
		return fmt.Errorf("store: end run: %w", err)
	}
	_, _ = s.writer.ExecContext(ctx, `
		INSERT INTO agg_dirty (game_id, server_id, day, marked_at)
		SELECT game_id, server_id, strftime('%Y-%m-%d', started_at / 1000, 'unixepoch'), ?
		FROM runs WHERE game_id = ? AND server_id = ? AND run_id = ?
		ON CONFLICT(game_id, server_id, day) DO NOTHING`,
		time.Now().UnixMilli(), gameID, serverID, runID)
	return nil
}

// GetRun returns one run.
func (s *Store) GetRun(ctx context.Context, gameID, serverID, runID string) (*Run, error) {
	if err := requireServer(gameID, serverID); err != nil {
		return nil, err
	}
	var r Run
	var pid, pidStart, endedAt sql.NullInt64
	var clean int
	err := s.reader.QueryRowContext(ctx, `
		SELECT game_id, server_id, run_id, kind, app_version, build_id, platform,
			manifest_hash, install_id, pid, pid_start, started_at, ended_at, end_reason, clean
		FROM runs WHERE game_id = ? AND server_id = ? AND run_id = ?`,
		gameID, serverID, runID).
		Scan(&r.GameID, &r.ServerID, &r.RunID, &r.Kind, &r.AppVersion, &r.BuildID,
			&r.Platform, &r.ManifestHash, &r.InstallID, &pid, &pidStart, &r.StartedAt,
			&endedAt, &r.EndReason, &clean)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get run: %w", err)
	}
	if pid.Valid {
		v := int(pid.Int64)
		r.PID = &v
	}
	if pidStart.Valid {
		v := pidStart.Int64
		r.PIDStart = &v
	}
	if endedAt.Valid {
		v := endedAt.Int64
		r.EndedAt = &v
	}
	r.Clean = clean != 0
	return &r, nil
}

// SetRunManifestHash records the manifest hash used by a run.
func (s *Store) SetRunManifestHash(ctx context.Context, gameID, serverID, runID, hash string) error {
	if err := requireServer(gameID, serverID); err != nil {
		return err
	}
	if strings.TrimSpace(runID) == "" {
		return errors.New("store: run_id is required")
	}
	_, err := s.writer.ExecContext(ctx, `
		UPDATE runs SET manifest_hash = ?
		WHERE game_id = ? AND server_id = ? AND run_id = ?`,
		hash, gameID, serverID, runID)
	if err != nil {
		return fmt.Errorf("store: set run manifest hash: %w", err)
	}
	return nil
}

// Event is one row inserted into events.
type Event struct {
	RecordID   string
	RunID      string
	OccurredAt int64
	ReceivedAt int64
	Name       string
	Version    int
	PlayerRef  string
	RoomID     string
	MatchID    string
	Round      *int
	Activity   string
	Release    string
	Platform   string
	Payload    string
}

// InsertEvents stores events, deduplicating on (game_id, record_id). It
// returns the number of newly inserted rows.
func (s *Store) InsertEvents(ctx context.Context, gameID, serverID string, events []Event) (int, error) {
	if err := requireServer(gameID, serverID); err != nil {
		return 0, err
	}
	if len(events) == 0 {
		return 0, nil
	}
	inserted := 0
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO events (game_id, server_id, record_id, run_id, occurred_at, received_at,
				name, version, player_ref, room_id, match_id, round, activity, release, platform, payload)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(game_id, record_id) DO NOTHING`)
		if err != nil {
			return fmt.Errorf("store: prepare insert events: %w", err)
		}
		defer stmt.Close()
		for i, e := range events {
			if strings.TrimSpace(e.Name) == "" {
				return fmt.Errorf("store: event %d: name is required", i)
			}
			if strings.TrimSpace(e.RecordID) == "" {
				return fmt.Errorf("store: event %d: record_id is required", i)
			}
			version := e.Version
			if version == 0 {
				version = 1
			}
			payload := e.Payload
			if payload == "" {
				payload = "{}"
			}
			var round any
			if e.Round != nil {
				round = *e.Round
			}
			res, err := stmt.ExecContext(ctx, gameID, serverID, e.RecordID, e.RunID,
				e.OccurredAt, e.ReceivedAt, e.Name, version, e.PlayerRef, e.RoomID,
				e.MatchID, round, e.Activity, e.Release, e.Platform, payload)
			if err != nil {
				return fmt.Errorf("store: insert event %d: %w", i, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("store: insert event %d: %w", i, err)
			}
			inserted += int(n)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return inserted, nil
}

// CountEvents returns the number of stored events for one server.
func (s *Store) CountEvents(ctx context.Context, gameID, serverID string) (int, error) {
	if err := requireServer(gameID, serverID); err != nil {
		return 0, err
	}
	var n int
	if err := s.reader.QueryRowContext(ctx,
		`SELECT count(*) FROM events WHERE game_id = ? AND server_id = ?`,
		gameID, serverID).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count events: %w", err)
	}
	return n, nil
}

// CountSamples returns the number of stored samples for one server.
func (s *Store) CountSamples(ctx context.Context, gameID, serverID string) (int, error) {
	if err := requireServer(gameID, serverID); err != nil {
		return 0, err
	}
	var n int
	if err := s.reader.QueryRowContext(ctx,
		`SELECT count(*) FROM samples WHERE game_id = ? AND server_id = ?`,
		gameID, serverID).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count samples: %w", err)
	}
	return n, nil
}

// ListAudit returns audit rows for a game (or global rows when gameID is
// empty), newest first, bounded by limit (default 100).
func (s *Store) ListAudit(ctx context.Context, gameID string, limit int) ([]AuditEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT at, actor, role, action, game_id, server_id, target, params, result
		FROM audit_log WHERE game_id = ? ORDER BY id DESC LIMIT ?`, gameID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list audit: %w", err)
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.At, &e.Actor, &e.Role, &e.Action, &e.GameID,
			&e.ServerID, &e.Target, &e.Params, &e.Result); err != nil {
			return nil, fmt.Errorf("store: list audit: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list audit: %w", err)
	}
	return out, nil
}

// Sample is one gauge sample.
type Sample struct {
	RunID  string
	Metric string
	TS     int64
	Value  float64
}

// InsertSamples stores gauge samples.
func (s *Store) InsertSamples(ctx context.Context, gameID, serverID string, samples []Sample) error {
	if err := requireServer(gameID, serverID); err != nil {
		return err
	}
	if len(samples) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO samples (game_id, server_id, run_id, metric, ts, value)
			VALUES (?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("store: prepare insert samples: %w", err)
		}
		defer stmt.Close()
		for i, smp := range samples {
			if strings.TrimSpace(smp.Metric) == "" {
				return fmt.Errorf("store: sample %d: metric is required", i)
			}
			if math.IsNaN(smp.Value) || math.IsInf(smp.Value, 0) {
				return fmt.Errorf("store: sample %d: value must be finite", i)
			}
			if _, err := stmt.ExecContext(ctx, gameID, serverID, smp.RunID, smp.Metric, smp.TS, smp.Value); err != nil {
				return fmt.Errorf("store: insert sample %d: %w", i, err)
			}
		}
		return nil
	})
}

// LookupBatch returns a previously stored batch ack.
func (s *Store) LookupBatch(ctx context.Context, gameID, serverID, batchID string) (ack string, found bool, err error) {
	if err := requireServer(gameID, serverID); err != nil {
		return "", false, err
	}
	if strings.TrimSpace(batchID) == "" {
		return "", false, errors.New("store: batch_id is required")
	}
	err = s.reader.QueryRowContext(ctx, `
		SELECT ack FROM batches WHERE game_id = ? AND server_id = ? AND batch_id = ?`,
		gameID, serverID, batchID).Scan(&ack)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("store: lookup batch: %w", err)
	}
	return ack, true, nil
}

// SaveBatch records a batch ack. It returns inserted=false when the batch_id
// was already present (the existing ack is left untouched).
func (s *Store) SaveBatch(ctx context.Context, gameID, serverID, batchID, ack string, receivedAt int64) (bool, error) {
	if err := requireServer(gameID, serverID); err != nil {
		return false, err
	}
	if strings.TrimSpace(batchID) == "" {
		return false, errors.New("store: batch_id is required")
	}
	if ack == "" {
		ack = "{}"
	}
	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO batches (game_id, server_id, batch_id, ack, received_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(game_id, server_id, batch_id) DO NOTHING`,
		gameID, serverID, batchID, ack, receivedAt)
	if err != nil {
		return false, fmt.Errorf("store: save batch: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: save batch: %w", err)
	}
	return n > 0, nil
}

// ErrorGroup is a row of error_groups.
type ErrorGroup struct {
	GroupID     string
	GameID      string
	ServerID    string
	Scope       string
	Fingerprint string
	Title       string
	Status      string
	FirstSeen   int64
	LastSeen    int64
	Count       int64
	Sample      string
}

// UpsertErrorGroup inserts or updates the group unique to
// (game_id, server_id, scope, fingerprint), increments its count, and returns
// its group_id. If g.Count <= 0 one occurrence is counted.
func (s *Store) UpsertErrorGroup(ctx context.Context, g ErrorGroup) (string, error) {
	if err := requireServer(g.GameID, g.ServerID); err != nil {
		return "", err
	}
	if g.Scope != "server" && g.Scope != "client" {
		return "", fmt.Errorf("store: error group scope %q must be server or client", g.Scope)
	}
	if strings.TrimSpace(g.Fingerprint) == "" {
		return "", errors.New("store: error group fingerprint is required")
	}
	if g.Status == "" {
		g.Status = "open"
	}
	switch g.Status {
	case "open", "resolved", "ignored":
	default:
		return "", fmt.Errorf("store: error group status %q invalid", g.Status)
	}
	if strings.TrimSpace(g.Title) == "" {
		g.Title = "error"
	}
	if g.Sample == "" {
		g.Sample = "{}"
	}
	if g.FirstSeen == 0 {
		g.FirstSeen = g.LastSeen
	}
	if g.LastSeen == 0 {
		g.LastSeen = g.FirstSeen
	}
	add := g.Count
	if add <= 0 {
		add = 1
	}
	groupID := g.GroupID
	if groupID == "" {
		sum := sha256.Sum256([]byte(g.GameID + "\x00" + g.ServerID + "\x00" + g.Scope + "\x00" + g.Fingerprint))
		groupID = "eg_" + hex.EncodeToString(sum[:8])
	}
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO error_groups (group_id, game_id, server_id, scope, fingerprint,
				title, status, first_seen, last_seen, count, sample)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(game_id, server_id, scope, fingerprint) DO UPDATE SET
				title = excluded.title,
				last_seen = MAX(last_seen, excluded.last_seen),
				first_seen = MIN(first_seen, excluded.first_seen),
				count = count + ?,
				sample = excluded.sample`,
			groupID, g.GameID, g.ServerID, g.Scope, g.Fingerprint, g.Title, g.Status,
			g.FirstSeen, g.LastSeen, add, g.Sample, add)
		if err != nil {
			return fmt.Errorf("store: upsert error group: %w", err)
		}
		err = tx.QueryRowContext(ctx, `
			SELECT group_id FROM error_groups
			WHERE game_id = ? AND server_id = ? AND scope = ? AND fingerprint = ?`,
			g.GameID, g.ServerID, g.Scope, g.Fingerprint).Scan(&groupID)
		if err != nil {
			return fmt.Errorf("store: select error group: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return groupID, nil
}

// ErrorEvent is a row of error_events.
type ErrorEvent struct {
	GroupID    string
	GameID     string
	ServerID   string
	RunID      string
	At         int64
	ReceivedAt int64
	Release    string
	Platform   string
	PlayerRef  string
	InstallID  string
	Detail     string
}

// InsertErrorEvent stores one occurrence in error_events.
func (s *Store) InsertErrorEvent(ctx context.Context, e ErrorEvent) error {
	if err := requireServer(e.GameID, e.ServerID); err != nil {
		return err
	}
	if strings.TrimSpace(e.GroupID) == "" {
		return errors.New("store: error event group_id is required")
	}
	if e.Detail == "" {
		e.Detail = "{}"
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO error_events (group_id, game_id, server_id, run_id, at, received_at,
			release, platform, player_ref, install_id, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.GroupID, e.GameID, e.ServerID, e.RunID, e.At, e.ReceivedAt,
		e.Release, e.Platform, e.PlayerRef, e.InstallID, e.Detail)
	if err != nil {
		return fmt.Errorf("store: insert error event: %w", err)
	}
	_ = s.MarkDirty(ctx, e.GameID, e.ServerID, e.At)
	return nil
}

// ListErrorGroups returns the error groups for one server, optionally
// filtered by scope ("" means all scopes).
func (s *Store) ListErrorGroups(ctx context.Context, gameID, serverID, scope string) ([]ErrorGroup, error) {
	if err := requireServer(gameID, serverID); err != nil {
		return nil, err
	}
	query := `SELECT group_id, game_id, server_id, scope, fingerprint, title, status,
		first_seen, last_seen, count, sample
		FROM error_groups WHERE game_id = ? AND server_id = ?`
	args := []any{gameID, serverID}
	if scope != "" {
		query += ` AND scope = ?`
		args = append(args, scope)
	}
	query += ` ORDER BY last_seen DESC, group_id`
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list error groups: %w", err)
	}
	defer rows.Close()
	var out []ErrorGroup
	for rows.Next() {
		var g ErrorGroup
		if err := rows.Scan(&g.GroupID, &g.GameID, &g.ServerID, &g.Scope, &g.Fingerprint,
			&g.Title, &g.Status, &g.FirstSeen, &g.LastSeen, &g.Count, &g.Sample); err != nil {
			return nil, fmt.Errorf("store: list error groups: %w", err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list error groups: %w", err)
	}
	return out, nil
}

// TouchServer updates a server's last_seen_at.
func (s *Store) TouchServer(ctx context.Context, gameID, serverID string, atMS int64) error {
	if err := requireServer(gameID, serverID); err != nil {
		return err
	}
	res, err := s.writer.ExecContext(ctx, `
		UPDATE servers SET last_seen_at = ? WHERE game_id = ? AND server_id = ?`,
		atMS, gameID, serverID)
	if err != nil {
		return fmt.Errorf("store: touch server: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: touch server: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetServerForKey returns the server matching (game_id, server_id, key_id).
func (s *Store) GetServerForKey(ctx context.Context, gameID, serverID, keyID string) (*Server, error) {
	if err := requireServer(gameID, serverID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(keyID) == "" {
		return nil, errors.New("store: key_id is required")
	}
	return s.getServer(ctx, "game_id = ? AND server_id = ? AND key_id = ?", gameID, serverID, keyID)
}

// ListServers returns all servers of a game ordered by server_id.
func (s *Store) ListServers(ctx context.Context, gameID string) ([]Server, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT game_id, server_id, kind, key_id, key_secret, created_at, last_seen_at, drift
		FROM servers WHERE game_id = ? ORDER BY server_id`, gameID)
	if err != nil {
		return nil, fmt.Errorf("store: list servers: %w", err)
	}
	defer rows.Close()
	var out []Server
	for rows.Next() {
		var srv Server
		if err := rows.Scan(&srv.GameID, &srv.ServerID, &srv.Kind, &srv.KeyID,
			&srv.KeySecret, &srv.CreatedAt, &srv.LastSeenAt, &srv.Drift); err != nil {
			return nil, fmt.Errorf("store: list servers: %w", err)
		}
		out = append(out, srv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list servers: %w", err)
	}
	return out, nil
}

// SetServerDrift sets servers.drift for one server.
func (s *Store) SetServerDrift(ctx context.Context, gameID, serverID string, drift int) error {
	if err := requireServer(gameID, serverID); err != nil {
		return err
	}
	if drift != 0 && drift != 1 {
		return errors.New("store: drift must be 0 or 1")
	}
	res, err := s.writer.ExecContext(ctx, `
		UPDATE servers SET drift = ? WHERE game_id = ? AND server_id = ?`,
		drift, gameID, serverID)
	if err != nil {
		return fmt.Errorf("store: set server drift: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set server drift: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetActivityRules returns the game's registered (activity@rules_version ->
// definition hash) map.
func (s *Store) GetActivityRules(ctx context.Context, gameID string) (map[string]string, error) {
	if err := RequireGame(gameID); err != nil {
		return nil, err
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT activity, rules_version, definition_hash
		FROM activity_rules WHERE game_id = ?`, gameID)
	if err != nil {
		return nil, fmt.Errorf("store: get activity rules: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var activity, rulesVersion, defHash string
		if err := rows.Scan(&activity, &rulesVersion, &defHash); err != nil {
			return nil, fmt.Errorf("store: get activity rules: %w", err)
		}
		out[activity+"@"+rulesVersion] = defHash
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: get activity rules: %w", err)
	}
	return out, nil
}

// PutActivityRule registers one (game_id, activity, rules_version) definition
// hash if absent. It returns inserted=false when the pair already exists.
func (s *Store) PutActivityRule(ctx context.Context, gameID, activity, rulesVersion, definitionHash string) (bool, error) {
	if err := RequireGame(gameID); err != nil {
		return false, err
	}
	if strings.TrimSpace(activity) == "" || strings.TrimSpace(rulesVersion) == "" || strings.TrimSpace(definitionHash) == "" {
		return false, errors.New("store: activity, rules_version and definition_hash are required")
	}
	res, err := s.writer.ExecContext(ctx, `
		INSERT INTO activity_rules (game_id, activity, rules_version, definition_hash)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(game_id, activity, rules_version) DO NOTHING`,
		gameID, activity, rulesVersion, definitionHash)
	if err != nil {
		return false, fmt.Errorf("store: put activity rule: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: put activity rule: %w", err)
	}
	return n > 0, nil
}
