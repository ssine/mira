ALTER TABLE mira_agy_sessions
  ADD COLUMN forked_from_session_id uuid,
  ADD COLUMN forked_from_turn_id uuid;
ALTER TABLE mira_agy_turns
  ADD COLUMN inherited boolean NOT NULL DEFAULT false;
ALTER TABLE mira_claude_sessions
  ADD COLUMN forked_from_session_id uuid,
  ADD COLUMN forked_from_turn_id uuid;
ALTER TABLE mira_claude_turns
  ADD COLUMN inherited boolean NOT NULL DEFAULT false;
ALTER TABLE mira_claude_usage
  ADD COLUMN inherited boolean NOT NULL DEFAULT false;

CREATE OR REPLACE FUNCTION mira_claude_usage_owner() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
  INSERT INTO mira_claude_usage(turn_id,session_id,revision,happened_at,node_account_id,account_name,inherited)
  VALUES(NEW.turn_id,NEW.session_id,NEW.revision,NEW.created_at,NEW.node_account_id,NEW.account_name,NEW.inherited);
  RETURN NEW;
END $$;

-- Inherited turns belong to the source session and must not be counted again in
-- forked session totals or account spend. Keep the view column list identical to
-- schema 36 for rollback compatibility.
CREATE OR REPLACE VIEW mira_claude_usage_deltas AS
  WITH previous AS (
    SELECT turn_id,session_id,revision,happened_at,account_name,node_account_id,source_seq,
      amount,input,output,cached,cache_write,self_input,self_output,self_cached,
      row_number() OVER s AS ordinal,
      lag(amount) OVER s AS prev_amount,lag(input) OVER s AS prev_input,
      lag(output) OVER s AS prev_output,lag(cached) OVER s AS prev_cached,
      lag(cache_write) OVER s AS prev_write
    FROM mira_claude_usage
    WHERE NOT inherited
    WINDOW s AS (PARTITION BY session_id ORDER BY revision)
  )
  SELECT *,
    CASE WHEN ordinal=1 THEN amount WHEN prev_amount IS NULL THEN NULL WHEN amount>=prev_amount THEN amount-prev_amount ELSE amount END AS cost_delta,
    CASE WHEN ordinal=1 THEN input WHEN prev_input IS NULL THEN NULL WHEN input>=prev_input THEN input-prev_input ELSE input END AS input_delta,
    CASE WHEN ordinal=1 THEN output WHEN prev_output IS NULL THEN NULL WHEN output>=prev_output THEN output-prev_output ELSE output END AS output_delta,
    CASE WHEN ordinal=1 THEN cached WHEN prev_cached IS NULL THEN NULL WHEN cached>=prev_cached THEN cached-prev_cached ELSE cached END AS cached_delta,
    CASE WHEN ordinal=1 THEN cache_write WHEN prev_write IS NULL THEN NULL WHEN cache_write>=prev_write THEN cache_write-prev_write ELSE cache_write END AS write_delta,
    amount IS NULL OR (ordinal>1 AND (prev_amount IS NULL OR amount<prev_amount)) AS cost_partial,
    input IS NULL OR output IS NULL OR (ordinal>1 AND (prev_input IS NULL OR prev_output IS NULL OR input<prev_input OR output<prev_output)) AS usage_partial
  FROM previous;
