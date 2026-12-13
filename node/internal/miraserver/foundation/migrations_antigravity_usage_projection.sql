-- Rebuildable read projections for Antigravity session and subagent usage/cost.
-- Canonical events remain authoritative; dropping or clearing these tables
-- triggers transparent recomputation on read.

CREATE INDEX mira_agy_events_usage_idx
  ON mira_agy_events(session_id, seq)
  WHERE payload::text ~ '"type"[[:space:]]*:[[:space:]]*"(user|steer_ack|result|finished)"'
     OR payload::text ~ '"sessionUpdate"[[:space:]]*:[[:space:]]*"config_option_update"';

CREATE INDEX mira_agy_turns_session_idx
  ON mira_agy_turns(session_id, status, inherited);

CREATE INDEX mira_agy_subagent_events_session_idx
  ON mira_agy_subagent_events(session_id, seq) INCLUDE (updated_at);

CREATE INDEX mira_agy_subagent_events_thread_updated_idx
  ON mira_agy_subagent_events(thread_id, updated_at DESC);

CREATE TABLE mira_agy_session_usage (
  session_id UUID PRIMARY KEY REFERENCES mira_agy_sessions(id) ON DELETE CASCADE,
  event_max_seq BIGINT NOT NULL DEFAULT 0 CHECK (event_max_seq >= 0),
  turn_count BIGINT NOT NULL DEFAULT 0 CHECK (turn_count >= 0),
  finished_turn_count BIGINT NOT NULL DEFAULT 0 CHECK (finished_turn_count >= 0),
  inherited_turn_count BIGINT NOT NULL DEFAULT 0 CHECK (inherited_turn_count >= 0),
  subagent_count BIGINT NOT NULL DEFAULT 0 CHECK (subagent_count >= 0),
  subagent_event_count BIGINT NOT NULL DEFAULT 0 CHECK (subagent_event_count >= 0),
  subagent_updated_at TIMESTAMPTZ,
  fallback_model TEXT NOT NULL DEFAULT '',
  forked BOOLEAN NOT NULL DEFAULT false,
  pricing_revision TEXT NOT NULL DEFAULT '',
  payload JSONB NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE mira_agy_subagent_usage (
  thread_id UUID PRIMARY KEY REFERENCES mira_agy_subagents(thread_id) ON DELETE CASCADE,
  session_id UUID NOT NULL REFERENCES mira_agy_sessions(id) ON DELETE CASCADE,
  event_count BIGINT NOT NULL DEFAULT 0 CHECK (event_count >= 0),
  events_updated_at TIMESTAMPTZ,
  fallback_model TEXT NOT NULL DEFAULT '',
  pricing_revision TEXT NOT NULL DEFAULT '',
  payload JSONB NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX mira_agy_subagent_usage_session_idx
  ON mira_agy_subagent_usage(session_id);
