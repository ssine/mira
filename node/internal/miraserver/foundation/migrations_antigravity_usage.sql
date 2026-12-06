ALTER TABLE mira_agy_accounts
  ADD COLUMN credential_revision BIGINT NOT NULL DEFAULT 1,
  ADD COLUMN login_session TEXT NOT NULL DEFAULT '';
CREATE TABLE mira_agy_account_usage_samples (
  node_account_id UUID NOT NULL REFERENCES mira_agy_accounts(node_account_id) ON DELETE CASCADE,
  credential_revision BIGINT NOT NULL,
  sample_slot BIGINT NOT NULL,
  sampled_at TIMESTAMPTZ NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('ok','error')),
  usage JSONB,
  PRIMARY KEY (node_account_id, credential_revision, sample_slot)
);
CREATE INDEX mira_agy_account_usage_samples_time
  ON mira_agy_account_usage_samples(node_account_id, credential_revision, sampled_at);
