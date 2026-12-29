// Package project materialises core gameplay events into the module tables
// (players, departures, matches, rounds, round_players) and marks affected
// aggregate buckets dirty. Projectors are idempotent so a retried batch or a
// repeated event produces the same state.
package project

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ammunoz/peekaboo/internal/store"
)

// Event is one stored core event with its decoded props.
type Event struct {
	GameID   string
	ServerID string
	Store    store.Event
	Props    map[string]any
}

// At is the event's occurred_at timestamp in Unix ms.
func (e *Event) At() int64 { return e.Store.OccurredAt }

// Handler projects one event inside the batch transaction. Handlers must be
// idempotent.
type Handler func(ctx context.Context, tx *sql.Tx, ev *Event) error

// registry maps event names to projectors. New event projectors register here
// without editing any other module file.
var registry = map[string]Handler{}

// Register adds a projector for an event name.
func Register(name string, h Handler) { registry[name] = h }

// Registered reports whether an event name has a projector.
func Registered(name string) bool { _, ok := registry[name]; return ok }

// dirtyEvents are the event names whose projection affects aggregate buckets.
var dirtyEvents = map[string]bool{
	"player.departed": true,
	"round.started":   true,
	"round.finished":  true,
	"scores.recorded": true,
	"player.round":    true,
}

// Apply projects a batch of events for one (game, server) in a single
// transaction. It is safe to call with events that were already stored or
// already projected: every projector uses MIN/MAX upserts or existence checks.
func Apply(ctx context.Context, st *store.Store, gameID, serverID string, events []store.Event) error {
	if st == nil || len(events) == 0 {
		return nil
	}
	if err := store.RequireGame(gameID); err != nil {
		return err
	}
	if strings.TrimSpace(serverID) == "" {
		return fmt.Errorf("project: server_id is required")
	}
	return st.WithTx(ctx, func(tx *sql.Tx) error {
		for i := range events {
			se := events[i]
			ev := &Event{
				GameID:   gameID,
				ServerID: serverID,
				Store:    se,
			}
			ev.Props = decodeProps(se.Payload)
			if se.PlayerRef != "" {
				if err := touchPlayer(ctx, tx, ev, se.PlayerRef); err != nil {
					return err
				}
			}
			if h, ok := registry[se.Name]; ok {
				if err := h(ctx, tx, ev); err != nil {
					return fmt.Errorf("project %s: %w", se.Name, err)
				}
			}
			if dirtyEvents[se.Name] {
				if err := markDirty(ctx, tx, gameID, serverID, se.OccurredAt); err != nil {
					return err
				}
				// A round is rolled up on its start day. If it started on an
				// earlier UTC day than this event (cross-midnight), that day
				// must be recomputed too, or its rollup stays frozen with the
				// pre-finish values.
				if (se.Name == "round.started" || se.Name == "round.finished") && se.MatchID != "" && se.Round != nil {
					var startedAt int64
					err := tx.QueryRowContext(ctx,
						`SELECT started_at FROM rounds WHERE game_id=? AND server_id=? AND match_id=? AND round=?`,
						gameID, serverID, se.MatchID, *se.Round).Scan(&startedAt)
					if err != nil && !errors.Is(err, sql.ErrNoRows) {
						return fmt.Errorf("round start day: %w", err)
					}
					if err == nil {
						startDay := store.DayOf(startedAt)
						if startDay != store.DayOf(se.OccurredAt) {
							if err := markDirty(ctx, tx, gameID, serverID, startedAt); err != nil {
								return err
							}
						}
					}
				}
			}
		}
		return nil
	})
}

func decodeProps(payload string) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(payload) == "" {
		return out
	}
	var entry struct {
		Props map[string]any `json:"props"`
	}
	if err := json.Unmarshal([]byte(payload), &entry); err != nil {
		return out
	}
	if entry.Props != nil {
		return entry.Props
	}
	return out
}

func touchPlayer(ctx context.Context, tx *sql.Tx, ev *Event, ref string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO players (game_id, server_id, player_ref, first_seen, last_seen)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(game_id, server_id, player_ref) DO UPDATE SET
			first_seen = MIN(players.first_seen, excluded.first_seen),
			last_seen = MAX(players.last_seen, excluded.last_seen)`,
		ev.GameID, ev.ServerID, ref, ev.At(), ev.At())
	if err != nil {
		return fmt.Errorf("upsert player: %w", err)
	}
	return nil
}

func markDirty(ctx context.Context, tx *sql.Tx, gameID, serverID string, at int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO agg_dirty (game_id, server_id, day, marked_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(game_id, server_id, day) DO NOTHING`,
		gameID, serverID, store.DayOf(at), at)
	if err != nil {
		return fmt.Errorf("mark dirty: %w", err)
	}
	return nil
}
