-- Operations jobs: idempotency per (game, server, key) and a recent-by-game index.
ALTER TABLE ops_jobs ADD COLUMN idempotency_key TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX idx_ops_jobs_idempotency
  ON ops_jobs (game_id, server_id, idempotency_key)
  WHERE idempotency_key != '';

CREATE INDEX idx_ops_jobs_game_time ON ops_jobs (game_id, requested_at);
