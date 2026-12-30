-- Player feedback forms, responses, prompts and deletion tombstones.
CREATE TABLE feedback_forms (
  game_id TEXT NOT NULL, form_id TEXT NOT NULL, version INTEGER NOT NULL,
  definition_hash TEXT NOT NULL, definition TEXT NOT NULL, first_seen_at INTEGER NOT NULL,
  PRIMARY KEY (game_id, form_id, version)
) STRICT;

CREATE TABLE feedback_responses (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  game_id TEXT NOT NULL, server_id TEXT NOT NULL, record_id TEXT NOT NULL,
  form_id TEXT NOT NULL, form_version INTEGER NOT NULL,
  source TEXT NOT NULL CHECK (source IN ('client','server')),
  run_id TEXT NOT NULL DEFAULT '', install_id TEXT NOT NULL DEFAULT '', player_ref TEXT NOT NULL DEFAULT '',
  room_id TEXT NOT NULL DEFAULT '', match_id TEXT NOT NULL DEFAULT '', round INTEGER,
  activity TEXT NOT NULL DEFAULT '', release TEXT NOT NULL DEFAULT '', platform TEXT NOT NULL DEFAULT '',
  prompt_id TEXT NOT NULL DEFAULT '', has_comment INTEGER NOT NULL DEFAULT 0,
  occurred_at INTEGER NOT NULL, received_at INTEGER NOT NULL,
  reviewed_at INTEGER, reviewed_by TEXT NOT NULL DEFAULT '',
  UNIQUE (game_id, record_id)
) STRICT;
CREATE INDEX idx_feedback_responses_form ON feedback_responses (game_id, form_id, form_version, occurred_at, id);
CREATE INDEX idx_feedback_responses_review ON feedback_responses (game_id) WHERE has_comment = 1 AND reviewed_at IS NULL;
CREATE INDEX idx_feedback_responses_prompt ON feedback_responses (game_id, prompt_id) WHERE prompt_id != '';
CREATE INDEX idx_feedback_responses_install ON feedback_responses (game_id, install_id) WHERE install_id != '';
CREATE INDEX idx_feedback_responses_time ON feedback_responses (occurred_at);

CREATE TABLE feedback_answers (
  response_id INTEGER NOT NULL REFERENCES feedback_responses (id) ON DELETE CASCADE,
  question_key TEXT NOT NULL, num REAL, text TEXT,
  PRIMARY KEY (response_id, question_key)
) STRICT, WITHOUT ROWID;

CREATE TABLE feedback_prompts (
  id INTEGER PRIMARY KEY, -- reuse is harmless: prompt ids never reach the audit log or the API
  game_id TEXT NOT NULL, server_id TEXT NOT NULL, record_id TEXT NOT NULL,
  form_id TEXT NOT NULL, form_version INTEGER NOT NULL,
  source TEXT NOT NULL CHECK (source IN ('client','server')),
  run_id TEXT NOT NULL DEFAULT '', install_id TEXT NOT NULL DEFAULT '', player_ref TEXT NOT NULL DEFAULT '',
  room_id TEXT NOT NULL DEFAULT '', match_id TEXT NOT NULL DEFAULT '', round INTEGER,
  activity TEXT NOT NULL DEFAULT '', release TEXT NOT NULL DEFAULT '', platform TEXT NOT NULL DEFAULT '',
  prompt_id TEXT NOT NULL CHECK (prompt_id != ''),
  occurred_at INTEGER NOT NULL, received_at INTEGER NOT NULL,
  UNIQUE (game_id, record_id)
) STRICT;
CREATE INDEX idx_feedback_prompts_form ON feedback_prompts (game_id, form_id, form_version, occurred_at);
CREATE INDEX idx_feedback_prompts_prompt ON feedback_prompts (game_id, prompt_id);
CREATE INDEX idx_feedback_prompts_install ON feedback_prompts (game_id, install_id) WHERE install_id != '';
CREATE INDEX idx_feedback_prompts_time ON feedback_prompts (occurred_at);

CREATE TABLE feedback_deleted (
  game_id TEXT NOT NULL, record_id TEXT NOT NULL, deleted_at INTEGER NOT NULL,
  PRIMARY KEY (game_id, record_id)
) STRICT;
