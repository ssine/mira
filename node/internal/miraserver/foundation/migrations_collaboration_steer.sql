-- A steer observes an existing turn. Only the request handler dispatches it.
-- Older workers can read its receipt but must never start a new turn for it.
ALTER TABLE mira_collaboration_requests
  DROP CONSTRAINT mira_collaboration_requests_kind_check,
  ADD CONSTRAINT mira_collaboration_requests_kind_check
    CHECK (kind IN ('create','send','completion','steer'));
