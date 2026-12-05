CREATE TABLE mira_agy_accounts (
  node_account_id uuid PRIMARY KEY, node_id uuid NOT NULL REFERENCES codex_nodes, name text NOT NULL,
  auth_type text NOT NULL CHECK (auth_type IN ('api_key','google')), enabled boolean NOT NULL DEFAULT true,
  egress jsonb NOT NULL DEFAULT '{}', egress_configured boolean NOT NULL DEFAULT false, base_url text NOT NULL DEFAULT '',
  configured boolean NOT NULL DEFAULT false, model text NOT NULL DEFAULT '', revision bigint NOT NULL DEFAULT 0
);
CREATE INDEX mira_agy_accounts_node ON mira_agy_accounts(node_id);
CREATE TABLE mira_agy_sessions (
  id uuid PRIMARY KEY, creation_digest bytea NOT NULL, node_id uuid NOT NULL REFERENCES codex_nodes,
  account_id uuid NOT NULL REFERENCES mira_agy_accounts, cwd text NOT NULL, title text NOT NULL,
  model text NOT NULL DEFAULT '', effort text NOT NULL DEFAULT '', archived boolean NOT NULL DEFAULT false,
  read_seq bigint NOT NULL DEFAULT 0, latest_prose bigint NOT NULL DEFAULT 0,
  active_turn uuid, saved_turn uuid, next_seq bigint NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX mira_agy_roots ON mira_agy_sessions(archived,updated_at DESC,id DESC);
CREATE TABLE mira_agy_turns (
  id uuid PRIMARY KEY, session_id uuid NOT NULL REFERENCES mira_agy_sessions,
  node_id uuid NOT NULL REFERENCES codex_nodes, account_id uuid NOT NULL REFERENCES mira_agy_accounts,
  runtime_id text NOT NULL, request_digest bytea NOT NULL, base_turn uuid REFERENCES mira_agy_turns,
  status text NOT NULL DEFAULT 'running', execution_known boolean NOT NULL DEFAULT false, native_id uuid, runtime_version text,
  chunk_count bigint, byte_count bigint, manifest_hash text, completion_digest bytea,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX mira_agy_active_accounts ON mira_agy_turns(account_id) WHERE status='running';
CREATE TABLE mira_agy_events (
  session_id uuid NOT NULL REFERENCES mira_agy_sessions, seq bigint NOT NULL, turn_id uuid NOT NULL REFERENCES mira_agy_turns,
  event_id uuid NOT NULL UNIQUE, payload json NOT NULL, digest bytea NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(session_id,seq)
);
CREATE INDEX mira_agy_events_turn ON mira_agy_events(turn_id,seq);
CREATE TABLE mira_agy_chunks (
  session_id uuid NOT NULL REFERENCES mira_agy_sessions, hash text NOT NULL, body bytea NOT NULL,
  PRIMARY KEY(session_id,hash)
);
CREATE TABLE mira_agy_parts (
  turn_id uuid NOT NULL REFERENCES mira_agy_turns, ordinal bigint NOT NULL CHECK(ordinal>=0),
  session_id uuid NOT NULL, hash text NOT NULL, size integer NOT NULL CHECK(size>0),
  PRIMARY KEY(turn_id,ordinal), FOREIGN KEY(session_id,hash) REFERENCES mira_agy_chunks
);
ALTER TABLE mira_conversation_messages DROP CONSTRAINT mira_conversation_messages_engine_check;
ALTER TABLE mira_conversation_messages ADD CONSTRAINT mira_conversation_messages_engine_check
  CHECK (engine IN ('codex','claude','antigravity')) NOT VALID;
