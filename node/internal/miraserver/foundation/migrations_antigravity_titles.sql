-- Only opted-in new sessions start at zero. The first user event makes the
-- task runnable. NULL attempts disables automatic writes, including on rollback
-- clients' inserts, existing sessions, forks and explicit renames.
ALTER TABLE mira_agy_sessions
  ADD COLUMN auto_title_attempts smallint,
  ADD COLUMN auto_title_after timestamptz;
CREATE INDEX mira_agy_titles_due ON mira_agy_sessions(auto_title_after)
  WHERE auto_title_after IS NOT NULL;
