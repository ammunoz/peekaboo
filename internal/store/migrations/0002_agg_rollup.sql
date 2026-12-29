-- Tracks when a (game, server, UTC day) tuple was rolled up and when its raw
-- rows were finally purged, so retention never drops a day before its final
-- aggregate exists.
CREATE TABLE agg_rollup (
  game_id TEXT NOT NULL,
  server_id TEXT NOT NULL,
  day TEXT NOT NULL,
  rolled_up_at INTEGER NOT NULL,
  raw_finalized_at INTEGER,
  PRIMARY KEY (game_id, server_id, day)
) STRICT;
