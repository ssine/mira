package foundation

// Legacy deliveries have no reliable read boundary. An older Server ignores
// both columns and still sees recalled deliveries as finished.
const completionReadsSQL = `
ALTER TABLE mira_node_notification_deliveries
 ADD COLUMN read_item_seq BIGINT CHECK (read_item_seq IS NULL OR (read_item_seq > 0 AND kind='completion')),
 ADD COLUMN dismiss_after TIMESTAMPTZ;
CREATE INDEX mira_node_notifications_dismiss ON mira_node_notification_deliveries(dismiss_after)
 WHERE dismiss_after IS NOT NULL;
`
