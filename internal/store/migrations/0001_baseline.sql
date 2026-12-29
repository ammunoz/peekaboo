-- Peekaboo baseline schema. All tables are STRICT.
-- Times are INTEGER Unix milliseconds. day is YYYY-MM-DD UTC.
-- '' means not applicable / all / global.

CREATE TABLE games (
  game_id TEXT NOT NULL PRIMARY KEY,
  display_name TEXT NOT NULL,
  current_manifest_hash TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
) STRICT;

CREATE TABLE servers (
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('dedicated', 'client')),
  key_id TEXT NOT NULL DEFAULT '',
  key_secret TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  last_seen_at INTEGER,
  drift INTEGER NOT NULL DEFAULT 0 CHECK (drift IN (0, 1)),
  PRIMARY KEY (game_id, server_id)
) STRICT;

CREATE TABLE manifests (
  game_id TEXT NOT NULL,
  hash TEXT NOT NULL,
  body TEXT NOT NULL,
  registered_at INTEGER NOT NULL,
  registered_by TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (game_id, hash)
) STRICT;

CREATE TABLE activity_rules (
  game_id TEXT NOT NULL,
  activity TEXT NOT NULL,
  rules_version TEXT NOT NULL,
  definition_hash TEXT NOT NULL,
  PRIMARY KEY (game_id, activity, rules_version)
) STRICT;

CREATE TABLE runs (
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  run_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('server', 'client')),
  app_version TEXT NOT NULL DEFAULT '',
  build_id TEXT NOT NULL DEFAULT '',
  platform TEXT NOT NULL DEFAULT '',
  manifest_hash TEXT NOT NULL DEFAULT '',
  install_id TEXT NOT NULL DEFAULT '',
  pid INTEGER,
  pid_start INTEGER,
  started_at INTEGER NOT NULL,
  ended_at INTEGER,
  end_reason TEXT NOT NULL DEFAULT 'unknown' CHECK (end_reason IN ('stopped', 'crashed', 'unknown')),
  clean INTEGER NOT NULL DEFAULT 0 CHECK (clean IN (0, 1)),
  PRIMARY KEY (game_id, server_id, run_id)
) STRICT;

CREATE TABLE events (
  id INTEGER PRIMARY KEY,
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  record_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  occurred_at INTEGER NOT NULL,
  received_at INTEGER NOT NULL,
  name TEXT NOT NULL,
  version INTEGER NOT NULL DEFAULT 1,
  player_ref TEXT NOT NULL DEFAULT '',
  room_id TEXT NOT NULL DEFAULT '',
  match_id TEXT NOT NULL DEFAULT '',
  round INTEGER,
  activity TEXT NOT NULL DEFAULT '',
  release TEXT NOT NULL DEFAULT '',
  platform TEXT NOT NULL DEFAULT '',
  payload TEXT NOT NULL DEFAULT '{}',
  UNIQUE (game_id, record_id)
) STRICT;

CREATE TABLE batches (
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  batch_id TEXT NOT NULL,
  ack TEXT NOT NULL DEFAULT '{}',
  received_at INTEGER NOT NULL,
  PRIMARY KEY (game_id, server_id, batch_id)
) STRICT;

CREATE TABLE samples (
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  metric TEXT NOT NULL,
  ts INTEGER NOT NULL,
  value REAL NOT NULL
) STRICT;

CREATE TABLE matches (
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  match_id TEXT NOT NULL,
  room_id TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  ended_at INTEGER,
  reason TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (game_id, server_id, match_id)
) STRICT;

CREATE TABLE rounds (
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  match_id TEXT NOT NULL,
  round INTEGER NOT NULL CHECK (round >= 0),
  room_id TEXT NOT NULL DEFAULT '',
  activity TEXT NOT NULL DEFAULT '',
  rules_version TEXT NOT NULL DEFAULT '',
  release TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  ended_at INTEGER,
  duration_ms INTEGER,
  end_reason TEXT NOT NULL DEFAULT '',
  flags TEXT NOT NULL DEFAULT '[]',
  PRIMARY KEY (game_id, server_id, match_id, round)
) STRICT;

CREATE TABLE round_players (
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  match_id TEXT NOT NULL,
  round INTEGER NOT NULL CHECK (round >= 0),
  player_ref TEXT NOT NULL,
  activity TEXT NOT NULL DEFAULT '',
  rules_version TEXT NOT NULL DEFAULT '',
  score REAL,
  placement INTEGER,
  status TEXT NOT NULL DEFAULT '',
  possible_ms INTEGER,
  active_ms INTEGER,
  actions INTEGER,
  stats TEXT NOT NULL DEFAULT '{}',
  recorded_at INTEGER NOT NULL,
  PRIMARY KEY (game_id, server_id, match_id, round, player_ref)
) STRICT;

CREATE TABLE departures (
  id INTEGER PRIMARY KEY,
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  player_ref TEXT NOT NULL,
  room_id TEXT NOT NULL DEFAULT '',
  match_id TEXT NOT NULL DEFAULT '',
  round INTEGER,
  at INTEGER NOT NULL,
  reason TEXT NOT NULL,
  standing TEXT NOT NULL DEFAULT '{}',
  away_ms INTEGER,
  release TEXT NOT NULL DEFAULT ''
) STRICT;

CREATE TABLE players (
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  player_ref TEXT NOT NULL,
  first_seen INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  PRIMARY KEY (game_id, server_id, player_ref)
) STRICT;

CREATE TABLE error_groups (
  group_id TEXT NOT NULL PRIMARY KEY,
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  scope TEXT NOT NULL CHECK (scope IN ('server', 'client')),
  fingerprint TEXT NOT NULL,
  title TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved', 'ignored')),
  first_seen INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  count INTEGER NOT NULL DEFAULT 0,
  sample TEXT NOT NULL DEFAULT '{}',
  UNIQUE (game_id, server_id, scope, fingerprint)
) STRICT;

CREATE TABLE error_events (
  id INTEGER PRIMARY KEY,
  group_id TEXT NOT NULL,
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  at INTEGER NOT NULL,
  received_at INTEGER NOT NULL,
  release TEXT NOT NULL DEFAULT '',
  platform TEXT NOT NULL DEFAULT '',
  player_ref TEXT NOT NULL DEFAULT '',
  install_id TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '{}'
) STRICT;

CREATE TABLE commands (
  command_id TEXT NOT NULL PRIMARY KEY,
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  name TEXT NOT NULL,
  target TEXT NOT NULL DEFAULT '',
  args TEXT NOT NULL DEFAULT '{}',
  requested_by TEXT NOT NULL DEFAULT '',
  requested_at INTEGER NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending',
  result TEXT NOT NULL DEFAULT '{}',
  completed_at INTEGER,
  idempotency_key TEXT NOT NULL DEFAULT ''
) STRICT;

CREATE TABLE ops_jobs (
  job_id TEXT NOT NULL PRIMARY KEY,
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  action TEXT NOT NULL,
  force INTEGER NOT NULL DEFAULT 0 CHECK (force IN (0, 1)),
  reason TEXT NOT NULL DEFAULT '',
  requested_by TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'pending',
  result TEXT NOT NULL DEFAULT '{}',
  requested_at INTEGER NOT NULL,
  completed_at INTEGER
) STRICT;

CREATE TABLE audit_log (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  actor TEXT NOT NULL,
  role TEXT NOT NULL,
  action TEXT NOT NULL,
  game_id TEXT NOT NULL DEFAULT '',
  server_id TEXT NOT NULL DEFAULT '',
  target TEXT NOT NULL DEFAULT '',
  params TEXT NOT NULL DEFAULT '{}',
  result TEXT NOT NULL CHECK (result IN ('ok', 'denied', 'error'))
) STRICT;

CREATE TRIGGER audit_log_no_update
BEFORE UPDATE ON audit_log
BEGIN
  SELECT RAISE(ABORT, 'audit_log is append-only: UPDATE is not allowed');
END;

CREATE TRIGGER audit_log_no_delete
BEFORE DELETE ON audit_log
BEGIN
  SELECT RAISE(ABORT, 'audit_log is append-only: DELETE is not allowed');
END;

CREATE TABLE alert_rules (
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
  params TEXT NOT NULL DEFAULT '{}',
  for_s INTEGER NOT NULL DEFAULT 0,
  hold_s INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (game_id, server_id, kind)
) STRICT;

CREATE TABLE alerts (
  alert_id TEXT NOT NULL PRIMARY KEY,
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  kind TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'firing', 'acknowledged', 'resolved')),
  message TEXT NOT NULL DEFAULT '',
  opened_at INTEGER NOT NULL,
  fired_at INTEGER,
  ack_by TEXT NOT NULL DEFAULT '',
  resolved_at INTEGER
) STRICT;

CREATE TABLE agg_hist (
  day TEXT NOT NULL,
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  activity TEXT NOT NULL DEFAULT '',
  rules_version TEXT NOT NULL DEFAULT '',
  release TEXT NOT NULL DEFAULT '',
  player_ref TEXT NOT NULL DEFAULT '',
  metric TEXT NOT NULL,
  bucket INTEGER NOT NULL,
  n INTEGER NOT NULL DEFAULT 0,
  sum REAL NOT NULL DEFAULT 0,
  min_v REAL NOT NULL DEFAULT 0,
  max_v REAL NOT NULL DEFAULT 0,
  PRIMARY KEY (day, game_id, server_id, activity, rules_version, release, player_ref, metric, bucket)
) STRICT;

CREATE TABLE agg_count (
  day TEXT NOT NULL,
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  family TEXT NOT NULL,
  k1 TEXT NOT NULL DEFAULT '',
  k2 TEXT NOT NULL DEFAULT '',
  activity TEXT NOT NULL DEFAULT '',
  rules_version TEXT NOT NULL DEFAULT '',
  release TEXT NOT NULL DEFAULT '',
  player_ref TEXT NOT NULL DEFAULT '',
  n INTEGER NOT NULL DEFAULT 0,
  sum REAL NOT NULL DEFAULT 0,
  PRIMARY KEY (day, game_id, server_id, family, k1, k2, activity, rules_version, release, player_ref)
) STRICT;

CREATE TABLE agg_dirty (
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  day TEXT NOT NULL,
  marked_at INTEGER NOT NULL,
  PRIMARY KEY (game_id, server_id, day)
) STRICT;

-- Raw tables indexed on (game_id, server_id, time).
CREATE INDEX idx_runs_gs_time ON runs (game_id, server_id, started_at);
CREATE INDEX idx_events_gs_time ON events (game_id, server_id, occurred_at);
CREATE INDEX idx_batches_gs_time ON batches (game_id, server_id, received_at);
CREATE INDEX idx_samples_gs_time ON samples (game_id, server_id, ts);
CREATE INDEX idx_matches_gs_time ON matches (game_id, server_id, started_at);
CREATE INDEX idx_rounds_gs_time ON rounds (game_id, server_id, started_at);
CREATE INDEX idx_round_players_gs_time ON round_players (game_id, server_id, recorded_at);
CREATE INDEX idx_departures_gs_time ON departures (game_id, server_id, at);
CREATE INDEX idx_error_events_gs_time ON error_events (game_id, server_id, at);
CREATE INDEX idx_commands_gs_time ON commands (game_id, server_id, requested_at);
CREATE INDEX idx_ops_jobs_gs_time ON ops_jobs (game_id, server_id, requested_at);
CREATE INDEX idx_alerts_gs_time ON alerts (game_id, server_id, opened_at);

-- Additional query indexes.
CREATE INDEX idx_events_game_name_time ON events (game_id, name, occurred_at);
CREATE INDEX idx_round_players_game_player ON round_players (game_id, player_ref);
CREATE INDEX idx_agg_hist_lookup ON agg_hist (game_id, activity, rules_version, metric, day);
CREATE INDEX idx_error_events_group ON error_events (game_id, group_id);
