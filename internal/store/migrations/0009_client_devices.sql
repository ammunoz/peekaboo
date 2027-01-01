CREATE TABLE client_devices (
  game_id TEXT NOT NULL, install_id TEXT NOT NULL,
  record_id TEXT NOT NULL, reported_at INTEGER NOT NULL,
  payload TEXT NOT NULL,
  PRIMARY KEY (game_id, install_id)
) STRICT;
