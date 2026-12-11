package foundation

// Keep Claude and Antigravity account IDs and their historical session/turn
// references. Old Servers still honor enabled=false throughout the rollback window.
const nativeAccountDeletionSQL = `ALTER TABLE mira_claude_accounts ADD COLUMN deleted_at TIMESTAMPTZ;
ALTER TABLE mira_agy_accounts ADD COLUMN deleted_at TIMESTAMPTZ;`
