-- Cross-engine collaboration never changes a native parent or execution binding.
CREATE TABLE mira_prompt_templates (
  id uuid PRIMARY KEY, name text NOT NULL, prompt text NOT NULL,
  revision bigint NOT NULL DEFAULT 1, updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE mira_collaboration_runs (
  root_id uuid PRIMARY KEY, state text NOT NULL DEFAULT 'active'
    CHECK(state IN ('active','paused','stopped')),
  template_name text NOT NULL DEFAULT '', template_body text NOT NULL DEFAULT '', prompt text NOT NULL DEFAULT '',
  active_topic_id uuid,
  targets jsonb NOT NULL DEFAULT '[]', created_at timestamptz NOT NULL DEFAULT now()
);
-- Each activation owns its exact input and participant numbering. The host
-- may already be working on another topic when a create is retried.
CREATE TABLE mira_collaboration_topics (
  topic_id uuid PRIMARY KEY, root_id uuid NOT NULL REFERENCES mira_collaboration_runs,
  digest bytea NOT NULL, targets jsonb NOT NULL, cwd text NOT NULL, topic json,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX mira_collaboration_topics_root ON mira_collaboration_topics(root_id);
-- Bodies are temporary outbox data. Retain a hash for idempotency after delivery.
CREATE TABLE mira_collaboration_requests (
  id uuid PRIMARY KEY, root_id uuid NOT NULL REFERENCES mira_collaboration_runs,
  topic_id uuid REFERENCES mira_collaboration_topics, source_id uuid, target_id uuid, caller_node uuid, engine text NOT NULL,
  kind text NOT NULL CHECK(kind IN ('create','send','completion')),
  digest bytea NOT NULL, payload json, turn_id text, notify boolean NOT NULL DEFAULT false,
  origin_request uuid UNIQUE REFERENCES mira_collaboration_requests,
  status text NOT NULL DEFAULT 'queued'
    CHECK(status IN ('queued','dispatching','running','completed','cancelled','failed','unknown')),
  cancel_requested boolean NOT NULL DEFAULT false,
  reason text NOT NULL DEFAULT '', remaining integer, created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX mira_collaboration_parent ON mira_collaboration_requests(target_id)
  WHERE kind='create' AND target_id IS NOT NULL;
CREATE INDEX mira_collaboration_root ON mira_collaboration_requests(root_id,created_at);
CREATE INDEX mira_collaboration_topic_requests ON mira_collaboration_requests(topic_id)
  WHERE topic_id IS NOT NULL;
CREATE INDEX mira_collaboration_destination ON mira_collaboration_requests(target_id,created_at DESC);
CREATE INDEX mira_collaboration_pending ON mira_collaboration_requests(status,updated_at)
  WHERE status IN ('queued','dispatching','running') OR notify;

-- A deleted conversation cannot receive a delayed message. Remove queued
-- content and its template snapshot while retaining ID-only creation edges.
CREATE FUNCTION mira_remove_collaboration_content() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE removed uuid;
BEGIN
  IF TG_TABLE_NAME='mira_thread_actions' THEN
    IF NEW.store_id<>'personal' OR NEW.action<>'delete' OR NEW.thread_id !~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' THEN
      RETURN NEW;
    END IF;
    removed:=NEW.thread_id::uuid;
  ELSIF TG_TABLE_NAME='mira_claude_sessions' THEN
    removed:=OLD.session_id;
  ELSE
    removed:=OLD.id;
  END IF;
  UPDATE mira_collaboration_runs SET state='stopped',active_topic_id=NULL,template_name='',template_body='',prompt='',targets='[]'
    WHERE root_id=removed;
  UPDATE mira_collaboration_topics SET topic=NULL,targets='[]',cwd='' WHERE root_id=removed;
  UPDATE mira_collaboration_requests SET notify=false,cancel_requested=true,payload=NULL,
    status=CASE WHEN status='queued' OR target_id=removed THEN 'cancelled' ELSE status END
    WHERE (root_id=removed OR target_id=removed OR source_id=removed)
      AND (status IN ('queued','dispatching','running') OR notify);
  RETURN NULL;
END $$;
CREATE TRIGGER mira_collaboration_delete_codex AFTER INSERT ON mira_thread_actions
  FOR EACH ROW WHEN (NEW.action='delete') EXECUTE FUNCTION mira_remove_collaboration_content();
CREATE TRIGGER mira_collaboration_delete_claude AFTER DELETE ON mira_claude_sessions
  FOR EACH ROW EXECUTE FUNCTION mira_remove_collaboration_content();
CREATE TRIGGER mira_collaboration_delete_agy AFTER DELETE ON mira_agy_sessions
  FOR EACH ROW EXECUTE FUNCTION mira_remove_collaboration_content();
