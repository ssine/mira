package miraserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// An explicit no-op is only a hint. Wait for terminal proof and check for
// intervening Item/Decision writes before making the conversation quiet.
func botNoop(ctx context.Context) func(pgx.Tx, botOperation) (string, any, error) {
	return func(tx pgx.Tx, op botOperation) (string, any, error) {
		var in struct {
			Source string `json:"sourceConversationId"`
			Run    string `json:"runId"`
			Detail string `json:"detail"`
		}
		if err := op.decode(&in); err != nil {
			return "", nil, err
		}
		if len(in.Detail) > 2048 || in.Run != "" && !claudeUUID(in.Run) {
			return "", nil, botError(400, "Invalid noop detail or runId")
		}
		ep, err := conversationEndpointFrom(ctx, tx, in.Source)
		if err != nil {
			return "", nil, err
		}
		if op.NodeID != "" && ep.NodeID != op.NodeID {
			return "", nil, botError(403, "Source conversation is on another Node")
		}
		var id, bot string
		err = tx.QueryRow(ctx, `UPDATE mira_bot_runs r SET config_snapshot=r.config_snapshot||'{"noop":true}',detail=$2,updated_at=now()
   FROM mira_bot_conversations c,mira_collaboration_requests q,mira_bot_automations a
   WHERE c.conversation_id=$1 AND c.role='automation' AND c.run_id=r.id AND r.conversation_id=c.conversation_id
   AND r.status IN ('queued','running') AND q.id=r.collaboration_request_id AND q.target_id=c.conversation_id
   AND q.status IN ('dispatching','running') AND ($3='' OR q.turn_id IS NULL OR q.turn_id=$3)
   AND ($4='' OR r.id::text=$4) AND a.id=r.automation_id AND ($5::bigint IS NULL OR a.revision=$5)
   RETURNING r.id::text,r.bot_id::text`, in.Source, in.Detail, ep.Turn, in.Run, op.Revision).Scan(&id, &bot)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, botError(409, "No matching active automation turn")
		}
		return bot, map[string]any{"runId": id, "noop": true}, err
	}
}

// An upsert can modify an existing item without changing its original
// source_run_id. Record the writer as part of the same transaction.
func touchAutomation(ctx context.Context, tx pgx.Tx, op botOperation, actor string, result any) error {
	if obj, ok := result.(map[string]any); ok && obj["skipped"] == true {
		return nil
	}
	var run string
	if actor == "" {
		_ = json.Unmarshal(op.Fields["sourceConversationId"], &actor)
	}
	_ = json.Unmarshal(op.Fields["sourceRunId"], &run)
	if actor == "" && run == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE mira_bot_runs r SET config_snapshot=r.config_snapshot||'{"touched":true}' WHERE
 r.status IN ('queued','running') AND (r.id=nullif($2,'')::uuid OR r.id=(SELECT run_id FROM mira_bot_conversations WHERE conversation_id=nullif($1,'')::uuid))
 AND NOT r.config_snapshot?'touched'`, actor, run)
	return err
}

func (s *Server) syncBotRun(ctx context.Context, tx pgx.Tx, id, automationID string) error {
	a, err := getAutomation(ctx, tx, automationID, true)
	if err != nil {
		return err
	}
	var r botRun
	r.ID = id
	var status, reason string
	var noop, touched bool
	err = tx.QueryRow(ctx, `SELECT q.status,q.reason,q.engine,coalesce(q.target_id::text,''),coalesce(q.turn_id,''),r.detail,
 r.config_snapshot?'noop',r.config_snapshot?'touched' OR EXISTS(SELECT FROM mira_bot_items WHERE source_run_id=r.id)
 FROM mira_bot_runs r JOIN mira_collaboration_requests q ON q.id=r.collaboration_request_id
 WHERE r.id=$1 AND r.status IN ('queued','running') FOR UPDATE OF r`, id).Scan(&status, &reason, &r.Engine, &r.Conversation, &r.Turn, &r.Detail, &noop, &touched)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status == "queued" || status == "dispatching" {
		return nil
	}
	if r.Turn != "" && r.Conversation != "" {
		generation := int64(1)
		r.Generation = &generation
		if r.Engine == "codex" {
			err = tx.QueryRow(ctx, `SELECT coalesce((SELECT generation FROM mira_codex_execution_events WHERE store_id='personal' AND thread_id=$1
   AND turn_id=$2 ORDER BY generation DESC LIMIT 1),(SELECT active_generation FROM codex_thread_projections WHERE store_id='personal' AND thread_id=$1))`, r.Conversation, r.Turn).Scan(&r.Generation)
			if err != nil {
				return err
			}
		}
	}
	_, err = tx.Exec(ctx, `UPDATE mira_bot_runs SET engine=$2,conversation_id=coalesce(nullif($3,'')::uuid,conversation_id),
 turn_id=nullif($4,''),generation=$5,updated_at=now(),status=CASE WHEN $6='running' THEN 'running' ELSE status END WHERE id=$1`, id, r.Engine, r.Conversation, r.Turn, r.Generation, status)
	if err != nil || status == "running" {
		return err
	}
	if status == "completed" && !touched {
		if !noop {
			noop, err = automationNoReply(ctx, tx, r)
			if err != nil {
				return err
			}
		}
		if noop {
			status = "quiet"
			if a.Mode == "fresh" {
				if _, err = tx.Exec(ctx, `UPDATE mira_bot_conversations SET quiet=true WHERE conversation_id=$1 AND run_id=$2`, r.Conversation, id); err != nil {
					return err
				}
			}
		}
	}
	if reason != "" {
		r.Detail = tailCheck(reason, 2048)
	}
	return s.finishBotRun(ctx, tx, a, r, status, r.Detail)
}

// Match only the final assistant message in this exact native turn. A missing
// event, a tool result or a previous turn is never evidence of NO_REPLY.
func automationNoReply(ctx context.Context, tx pgx.Tx, r botRun) (bool, error) {
	if r.Turn == "" || r.Conversation == "" || r.Generation == nil {
		return false, nil
	}
	var text string
	var err error
	switch r.Engine {
	case "codex":
		err = tx.QueryRow(ctx, `SELECT coalesce(payload->'payload'->>'last_agent_message',payload->'payload'->>'message','')
   FROM codex_thread_events WHERE store_id='personal' AND thread_id=$1 AND generation=$3
   AND payload->>'type'='event_msg' AND payload->'payload'->>'turn_id'=$2
   AND (payload->'payload'->>'type' IN ('turn_complete','task_complete') AND payload->'payload'->>'last_agent_message' IS NOT NULL
   OR payload->'payload'->>'type'='agent_message') ORDER BY item_seq DESC LIMIT 1`, r.Conversation, r.Turn, r.Generation).Scan(&text)
	case "claude":
		var raw []byte
		err = tx.QueryRow(ctx, `SELECT payload FROM mira_claude_events WHERE session_id=$1 AND turn_id=$2 AND payload->>'parent_tool_use_id' IS NULL
   AND (event_type='assistant' OR event_type='result' AND payload->>'result' IS NOT NULL) ORDER BY seq DESC LIMIT 1`, r.Conversation, r.Turn).Scan(&raw)
		var msg struct {
			Result  *string
			Message struct{ Content []struct{ Type, Text string } }
		}
		if err == nil && json.Unmarshal(raw, &msg) == nil {
			if msg.Result != nil {
				text = *msg.Result
			} else {
				for _, block := range msg.Message.Content {
					if block.Type != "text" {
						return false, nil
					}
					text += block.Text
				}
			}
		}
	case agyEngine:
		err = tx.QueryRow(ctx, `SELECT m.body FROM mira_conversation_messages m JOIN mira_agy_events e ON e.session_id=$1::text::uuid AND e.seq=m.item_seq
   WHERE m.engine='antigravity' AND m.store_id='' AND m.thread_id=$1 AND m.generation=1 AND m.role='assistant' AND e.turn_id=$2
   ORDER BY m.item_seq DESC LIMIT 1`, r.Conversation, r.Turn).Scan(&text)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return strings.TrimSpace(text) == "NO_REPLY", err
}

func (s *Server) finishBotRun(ctx context.Context, tx pgx.Tx, a botAutomation, r botRun, status, detail string) error {
	tag, err := tx.Exec(ctx, `UPDATE mira_bot_runs SET status=$2,detail=$3,config_snapshot=config_snapshot-'execution',updated_at=now(),finished_at=now()
 WHERE id=$1 AND `+activeRun, r.ID, status, detail)
	if err != nil || tag.RowsAffected() != 1 {
		return err
	}
	failures := a.Failures
	reason := ""
	switch status {
	case "quiet", "completed", "skipped_precheck":
		failures = 0
	case "precheck_failed", "failed":
		failures++
		if failures >= a.MaxFailures {
			reason = "consecutive_failures"
		}
	case "unknown":
		reason = "uncertain_run"
	default:
		return nil
	}
	if reason == "" && failures == a.Failures {
		return nil
	}
	_, err = tx.Exec(ctx, `UPDATE mira_bot_automations SET consecutive_failures=$2,enabled=enabled AND $3='',
 next_run_at=CASE WHEN $3='' THEN next_run_at END,paused_reason=CASE WHEN $3='' THEN paused_reason ELSE $3 END,
 updated_source='system',updated_at=now(),revision=revision+CASE WHEN $3='' THEN 0 ELSE 1 END WHERE id=$1`, a.ID, failures, reason)
	if err != nil || reason == "" || a.Paused == reason {
		return err
	}
	item := newBotItem()
	item.BotID = a.BotID
	item.RunID = r.ID
	item.Title = "自动化已暂停"
	item.Summary = a.Name + " 连续失败，请检查运行记录后手动恢复。"
	if reason == "uncertain_run" {
		item.Summary = a.Name + " 的执行结果不确定。请核实执行情况，再决定是否恢复或重跑。"
	}
	item, err = saveBotItem(ctx, tx, item, "", "system")
	if err != nil {
		return err
	}
	id := uuid.NewString()
	_, err = tx.Exec(ctx, `INSERT INTO mira_bot_decisions(id,item_id,bot_id,title,context,resolve_mode,notify_level,submit_label)
 VALUES($1,$2,$3,$4,$5,'record','push','已知悉并结案')`, id, item.ID, a.BotID, item.Title, item.Summary)
	if err != nil {
		return err
	}
	return s.pushDecisionAlerts(ctx, tx, id, item.Bot, "")
}
