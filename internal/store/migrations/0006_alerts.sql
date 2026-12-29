-- Alert evaluator metadata, transition log and one open instance per rule.
ALTER TABLE alerts ADD COLUMN severity TEXT NOT NULL DEFAULT 'warning';
ALTER TABLE alerts ADD COLUMN value REAL NOT NULL DEFAULT 0;
ALTER TABLE alerts ADD COLUMN context TEXT NOT NULL DEFAULT '{}';
ALTER TABLE alerts ADD COLUMN acknowledged_at INTEGER;
ALTER TABLE alerts ADD COLUMN clear_since INTEGER;

CREATE UNIQUE INDEX idx_alerts_open_rule
  ON alerts (game_id, server_id, kind)
  WHERE state != 'resolved';

CREATE INDEX idx_alerts_game_state ON alerts (game_id, state, opened_at);
CREATE INDEX idx_alerts_game_kind ON alerts (game_id, kind);

CREATE TABLE alert_transitions (
  id INTEGER PRIMARY KEY,
  alert_id TEXT NOT NULL,
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  from_state TEXT NOT NULL DEFAULT '',
  to_state TEXT NOT NULL,
  at INTEGER NOT NULL,
  actor TEXT NOT NULL DEFAULT '',
  value REAL NOT NULL DEFAULT 0,
  context TEXT NOT NULL DEFAULT '{}'
) STRICT;

CREATE INDEX idx_alert_transitions_game_at ON alert_transitions (game_id, at);
CREATE INDEX idx_alert_transitions_alert ON alert_transitions (alert_id, id);
