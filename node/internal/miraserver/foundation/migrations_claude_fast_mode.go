package foundation

// Per-conversation Claude Fast Mode choice. NULL follows the account, which
// also decides whether Fast Mode is allowed at all. Rebuild from the latest
// accepted turn request (`mira_claude_turns.request->>'fastMode'`).
// Expand-only: older Servers ignore this column.
const claudeFastModeSQL = `ALTER TABLE mira_claude_sessions ADD COLUMN fast_mode BOOLEAN;`
