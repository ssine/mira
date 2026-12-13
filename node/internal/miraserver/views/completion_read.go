package views

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// CompletionReadItemSeq ties a notification to the last readable reply in
// this turn. The browser may acknowledge that reply before the lifecycle
// marker is appended, and will not advance just for a lifecycle marker.
// Fall back to the marker itself if the turn had no readable reply.
func CompletionReadItemSeq(ctx context.Context, tx pgx.Tx, storeID, threadID string, generation, completionSeq int64) (int64, error) {
	// Like the activity projection, bound the lookup on unfamiliar history.
	// Fetch a single candidate at a time to avoid reading earlier large bodies.
	before := completionSeq
	for scanned := 0; before > 1 && scanned < 32; scanned++ {
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT item_seq, payload FROM codex_thread_events
 WHERE store_id=$1 AND thread_id=$2 AND generation=$3 AND item_seq<$4 AND (
  (`+threadUpdatePredicate+` AND (`+assistantUpdatePredicate+` OR payload::text ~ '"type"[[:space:]]*:[[:space:]]*"user_message"'))
  OR payload::text ~ '"type"[[:space:]]*:[[:space:]]*"(task_started|turn_started|task_complete|turn_complete|turn_aborted|error)"')
 ORDER BY item_seq DESC LIMIT 1`, storeID, threadID, generation, before).Scan(&before, &raw)
		if err == pgx.ErrNoRows {
			break
		}
		if err != nil {
			return 0, err
		}
		record, err := decodeObject(raw)
		if err != nil {
			// Unknown rollout shapes must not block a canonical append.
			continue
		}
		if VisibleAssistantUpdate(record) {
			return before, nil
		}
		payload := object(record["payload"])
		if record["type"] == "event_msg" {
			switch payload["type"] {
			case "task_started", "turn_started", "task_complete", "turn_complete", "turn_aborted", "user_message":
				return completionSeq, nil
			}
		}
		if record["type"] == "response_item" && payload["type"] == "message" && payload["role"] == "user" {
			break
		}
	}
	return completionSeq, nil
}
