CREATE TABLE mira_agy_subagents (
  thread_id UUID PRIMARY KEY,
  session_id UUID NOT NULL REFERENCES mira_agy_sessions(id) ON DELETE CASCADE,
  native_id UUID NOT NULL,
  parent_thread_id UUID NOT NULL,
  parent_native_id UUID,
  turn_id UUID REFERENCES mira_agy_turns(id) ON DELETE SET NULL,
  role TEXT NOT NULL DEFAULT '',
  type_name TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'running' CHECK (status IN ('running','completed','failed','interrupted')),
  next_seq BIGINT NOT NULL DEFAULT 1 CHECK (next_seq >= 1),
  input_tokens BIGINT NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
  cached_tokens BIGINT NOT NULL DEFAULT 0 CHECK (cached_tokens >= 0),
  output_tokens BIGINT NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
  started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (session_id, native_id)
);
CREATE INDEX mira_agy_subagents_parent_idx ON mira_agy_subagents(parent_thread_id, started_at DESC, thread_id DESC);
CREATE INDEX mira_agy_subagents_session_idx ON mira_agy_subagents(session_id, updated_at DESC);

CREATE TABLE mira_agy_subagent_events (
  thread_id UUID NOT NULL REFERENCES mira_agy_subagents(thread_id) ON DELETE CASCADE,
  session_id UUID NOT NULL REFERENCES mira_agy_sessions(id) ON DELETE CASCADE,
  step_index BIGINT NOT NULL CHECK (step_index >= 0),
  seq BIGINT NOT NULL CHECK (seq > 0),
  status TEXT NOT NULL DEFAULT '',
  payload JSON NOT NULL,
  digest BYTEA NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (thread_id, step_index),
  UNIQUE (thread_id, seq)
);
CREATE INDEX mira_agy_subagent_events_seq_idx ON mira_agy_subagent_events(thread_id, seq);
