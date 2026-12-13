-- Register in the first migration release whose rollback target no longer
-- uses /v1/conversation-batches. Membership is separate from native histories.
DROP TABLE mira_conversation_batches;
