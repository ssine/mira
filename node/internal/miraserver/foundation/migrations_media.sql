-- Expansion only. NULL indicators retain the old wire and SQL representation.
-- A media1: tag binds the exact canonical bytes to a reversible JSON template.
ALTER TABLE mira_history_upload_items ADD COLUMN cold_sha256 text;
ALTER TABLE mira_agy_events ADD COLUMN cold_sha256 text;
ALTER TABLE mira_agy_chunks ADD COLUMN cold_sha256 text;

CREATE TABLE mira_media_objects (
  sha256 text PRIMARY KEY CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  byte_count bigint NOT NULL CHECK (byte_count > 0),
  body bytea,
  uploaded_at timestamptz,
  retry_at timestamptz NOT NULL DEFAULT now(),
  orphaned_at timestamptz,
  deleting boolean NOT NULL DEFAULT false,
  CHECK ((body IS NOT NULL AND octet_length(body)=byte_count) OR uploaded_at IS NOT NULL)
);
CREATE INDEX mira_media_pending ON mira_media_objects(retry_at,sha256) WHERE body IS NOT NULL AND NOT deleting;
CREATE INDEX mira_media_orphans ON mira_media_objects(orphaned_at) WHERE orphaned_at IS NOT NULL;
CREATE TABLE mira_media_manifests (
  tag text PRIMARY KEY,
  hashes text[] NOT NULL,
  uses bigint NOT NULL DEFAULT 0 CHECK (uses >= 0)
);
CREATE INDEX mira_media_unused ON mira_media_manifests(tag) WHERE uses=0;
CREATE INDEX mira_media_hashes ON mira_media_manifests USING gin(hashes);
CREATE TABLE mira_media_scans (
  source text PRIMARY KEY,
  position_key jsonb NOT NULL
);

-- Count actual row transitions including cascades, staged uploads, forks and
-- failed AGY turns. ON CONFLICT DO NOTHING never increments a reference.
CREATE FUNCTION mira_media_use() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  prior text;
  following text;
BEGIN
  IF TG_OP <> 'INSERT' THEN prior := OLD.cold_sha256; END IF;
  IF TG_OP <> 'DELETE' THEN following := NEW.cold_sha256; END IF;
  IF prior IS NOT DISTINCT FROM following THEN RETURN NULL; END IF;
  IF prior LIKE 'media1:%' THEN
    UPDATE mira_media_manifests SET uses=uses-1 WHERE tag=prior;
    IF NOT FOUND THEN RAISE EXCEPTION 'Missing previous media manifest'; END IF;
  END IF;
  IF following LIKE 'media1:%' THEN
    UPDATE mira_media_manifests SET uses=uses+1 WHERE tag=following;
    IF NOT FOUND THEN RAISE EXCEPTION 'Missing media manifest'; END IF;
  END IF;
  RETURN NULL;
END $$;
DO $$
DECLARE
  tab text;
BEGIN
  FOREACH tab IN ARRAY ARRAY['codex_thread_events','mira_history_upload_items','mira_claude_events','mira_claude_entries','mira_agy_events','mira_agy_chunks'] LOOP
    EXECUTE format('CREATE TRIGGER media_insert AFTER INSERT ON %I FOR EACH ROW WHEN (NEW.cold_sha256 IS NOT NULL) EXECUTE FUNCTION mira_media_use()',tab);
    EXECUTE format('CREATE TRIGGER media_update AFTER UPDATE OF cold_sha256 ON %I FOR EACH ROW WHEN (OLD.cold_sha256 IS DISTINCT FROM NEW.cold_sha256) EXECUTE FUNCTION mira_media_use()',tab);
    EXECUTE format('CREATE TRIGGER media_delete AFTER DELETE ON %I FOR EACH ROW WHEN (OLD.cold_sha256 IS NOT NULL) EXECUTE FUNCTION mira_media_use()',tab);
  END LOOP;
END $$;
