package foundation

// Lightweight multi-agent batch membership and reusable agent preset storage.
// Expand-only: leaves Codex, Claude and Antigravity tables unchanged so older
// Servers can roll back cleanly.
const conversationBatchesSQL = `
CREATE TABLE mira_conversation_batches (
  batch_id UUID NOT NULL,
  engine TEXT NOT NULL CHECK (engine IN ('codex','claude','antigravity')),
  thread_id TEXT NOT NULL CHECK (length(thread_id) BETWEEN 1 AND 256),
  slot_index INTEGER NOT NULL DEFAULT 0 CHECK (slot_index BETWEEN 0 AND 63),
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  PRIMARY KEY (batch_id, engine, thread_id),
  UNIQUE (engine, thread_id)
);
CREATE INDEX mira_conversation_batches_thread ON mira_conversation_batches (thread_id);
CREATE INDEX mira_conversation_batches_recent ON mira_conversation_batches (created_at DESC, batch_id);
CREATE TABLE mira_agent_presets (
  preset_id UUID PRIMARY KEY,
  name TEXT NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
  targets JSONB NOT NULL DEFAULT '[]',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX mira_agent_presets_created ON mira_agent_presets (created_at ASC, preset_id ASC);
`
