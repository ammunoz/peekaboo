-- Commands: idempotency per (game, server, key) and a recent-by-game index.
CREATE UNIQUE INDEX idx_commands_idempotency
  ON commands (game_id, server_id, idempotency_key)
  WHERE idempotency_key != '';

CREATE INDEX idx_commands_game_time ON commands (game_id, requested_at);
