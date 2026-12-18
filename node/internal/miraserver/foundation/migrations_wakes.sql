-- One durable timer belongs to exactly one existing conversation. A NULL
-- next_at means an occurrence has been claimed or the one-shot is finished.
CREATE TABLE mira_conversation_wakes (
    id uuid PRIMARY KEY,
    thread_id uuid NOT NULL,
    root_id uuid NOT NULL REFERENCES mira_collaboration_runs,
    caller_node uuid,
    engine text NOT NULL,
    digest bytea NOT NULL,
    message text NOT NULL,
    period_seconds bigint NOT NULL CHECK(period_seconds >= 0),
    next_at timestamptz,
    paused boolean NOT NULL DEFAULT false,
    cancelled boolean NOT NULL DEFAULT false,
    request_id uuid REFERENCES mira_collaboration_requests,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX mira_wakes_conversation ON mira_conversation_wakes(thread_id, created_at DESC);
CREATE INDEX mira_wakes_due ON mira_conversation_wakes(next_at, id)
    WHERE NOT paused AND NOT cancelled AND next_at IS NOT NULL;
CREATE UNIQUE INDEX mira_wakes_receipt ON mira_conversation_wakes(request_id)
    WHERE request_id IS NOT NULL;

-- Arm a recurring timer only after the previous attempt has settled. This
-- also handles recovery of a dispatch interrupted by a Server restart.
CREATE FUNCTION mira_finish_wake() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE mira_conversation_wakes
       SET next_at=CASE WHEN period_seconds>0 THEN NEW.updated_at+period_seconds*interval '1 second' END,
           paused=paused OR NEW.status='unknown'
     WHERE request_id=NEW.id AND NOT cancelled;
    RETURN NULL;
END $$;
CREATE TRIGGER mira_finish_wake AFTER UPDATE OF status ON mira_collaboration_requests
 FOR EACH ROW WHEN (NEW.status IN ('completed','cancelled','failed','unknown') AND OLD.status<>NEW.status)
 EXECUTE FUNCTION mira_finish_wake();

-- Archiving retires the schedule as well. Restoring a conversation must not
-- reactivate old timers. Scrub reminders and withdraw undelivered messages.
CREATE FUNCTION mira_remove_wakes() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE removed uuid;
BEGIN
    IF TG_OP='UPDATE' THEN
        IF NOT NEW.archived OR OLD.archived THEN RETURN NULL; END IF;
    END IF;
    IF TG_TABLE_NAME='mira_thread_actions' THEN
        IF NEW.store_id<>'personal' OR NEW.thread_id !~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' THEN
            RETURN NULL;
        END IF;
        removed:=NEW.thread_id::uuid;
    ELSIF TG_TABLE_NAME='mira_claude_sessions' THEN
        removed:=OLD.session_id;
    ELSE
        removed:=OLD.id;
    END IF;
    WITH gone AS (
        DELETE FROM mira_conversation_wakes WHERE thread_id=removed OR root_id=removed RETURNING request_id
    )
    UPDATE mira_collaboration_requests SET status='cancelled',payload=NULL,updated_at=now()
        WHERE id IN (SELECT request_id FROM gone) AND status='queued';
    RETURN NULL;
END $$;
CREATE INDEX mira_wakes_root ON mira_conversation_wakes(root_id);
CREATE TRIGGER mira_remove_wakes_codex AFTER INSERT ON mira_thread_actions
    FOR EACH ROW WHEN (NEW.action IN ('archive','delete')) EXECUTE FUNCTION mira_remove_wakes();
CREATE TRIGGER mira_remove_wakes_claude AFTER DELETE OR UPDATE OF archived ON mira_claude_sessions
    FOR EACH ROW EXECUTE FUNCTION mira_remove_wakes();
CREATE TRIGGER mira_remove_wakes_agy AFTER DELETE OR UPDATE OF archived ON mira_agy_sessions
    FOR EACH ROW EXECUTE FUNCTION mira_remove_wakes();
