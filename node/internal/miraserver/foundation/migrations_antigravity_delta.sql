ALTER TABLE mira_agy_turns
  ADD COLUMN checkpoint_format text NOT NULL DEFAULT 'raw-v1',
  ADD COLUMN delta_base_turn uuid REFERENCES mira_agy_turns,
  ADD COLUMN content_sha256 text;
