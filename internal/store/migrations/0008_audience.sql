CREATE TABLE installs (
  game_id TEXT NOT NULL, install_id TEXT NOT NULL,
  first_seen_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL,
  platform TEXT NOT NULL DEFAULT '', release TEXT NOT NULL DEFAULT '', -- latest seen
  PRIMARY KEY (game_id, install_id)
) STRICT;
CREATE INDEX idx_installs_first ON installs (game_id, first_seen_at);
CREATE INDEX idx_installs_last ON installs (last_seen_at);

CREATE TABLE install_days (
  game_id TEXT NOT NULL, install_id TEXT NOT NULL, day TEXT NOT NULL, -- UTC YYYY-MM-DD
  platform TEXT NOT NULL DEFAULT '', release TEXT NOT NULL DEFAULT '', -- latest that day
  first_at INTEGER NOT NULL, last_at INTEGER NOT NULL,
  PRIMARY KEY (game_id, install_id, day)
) STRICT;
CREATE INDEX idx_install_days_day ON install_days (game_id, day);
CREATE INDEX idx_install_days_onlyday ON install_days (day);

-- Backfill from surviving raw data only. Diagnostics records (client runs,
-- client.* samples linked to client runs, and client errors) count an install.
INSERT INTO install_days (game_id, install_id, day, platform, release, first_at, last_at)
WITH entries AS (
  SELECT game_id, install_id, started_at AS at, platform, app_version AS release
  FROM runs
  WHERE kind = 'client' AND length(install_id) = 32
  UNION ALL
  SELECT r.game_id, r.install_id, s.ts AS at, r.platform, r.app_version AS release
  FROM samples s
  JOIN runs r ON r.game_id = s.game_id AND r.server_id = s.server_id AND r.run_id = s.run_id
  WHERE s.metric LIKE 'client.%' AND r.kind = 'client' AND length(r.install_id) = 32
  UNION ALL
  SELECT e.game_id, e.install_id, e.at, e.platform, e.release
  FROM error_events e
  JOIN error_groups g ON g.group_id = e.group_id
  WHERE e.install_id != '' AND length(e.install_id) = 32 AND g.scope = 'client'
),
days AS (
  SELECT game_id, install_id, strftime('%Y-%m-%d', at / 1000, 'unixepoch') AS day,
    min(at) AS first_at, max(at) AS last_at
  FROM entries
  GROUP BY game_id, install_id, day
),
latest AS (
  SELECT game_id, install_id, strftime('%Y-%m-%d', at / 1000, 'unixepoch') AS day,
    platform, release,
    ROW_NUMBER() OVER (
      PARTITION BY game_id, install_id, strftime('%Y-%m-%d', at / 1000, 'unixepoch')
      ORDER BY at DESC
    ) AS rn
  FROM entries
)
SELECT d.game_id, d.install_id, d.day,
  COALESCE(l.platform, ''), COALESCE(l.release, ''),
  d.first_at, d.last_at
FROM days d
JOIN latest l ON l.game_id = d.game_id AND l.install_id = d.install_id AND l.day = d.day AND l.rn = 1;

INSERT INTO installs (game_id, install_id, first_seen_at, last_seen_at, platform, release)
WITH agg AS (
  SELECT game_id, install_id, min(first_at) AS first_seen_at, max(last_at) AS last_seen_at
  FROM install_days
  GROUP BY game_id, install_id
),
latest AS (
  SELECT game_id, install_id, platform, release,
    ROW_NUMBER() OVER (PARTITION BY game_id, install_id ORDER BY day DESC) AS rn
  FROM install_days
)
SELECT a.game_id, a.install_id, a.first_seen_at, a.last_seen_at,
  COALESCE(l.platform, ''), COALESCE(l.release, '')
FROM agg a
JOIN latest l ON l.game_id = a.game_id AND l.install_id = a.install_id AND l.rn = 1;
