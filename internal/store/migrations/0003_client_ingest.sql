-- Client telemetry ingest needs per-record dedupe for error_events and for
-- samples (frame_rate emits several samples per record). Existing rows keep
-- record_id = '' and are excluded from the partial unique indexes.
ALTER TABLE error_events ADD COLUMN record_id TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX idx_error_events_record ON error_events (game_id, record_id) WHERE record_id != '';

ALTER TABLE samples ADD COLUMN record_id TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX idx_samples_record ON samples (game_id, record_id, metric) WHERE record_id != '';
