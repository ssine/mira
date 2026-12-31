package miraserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/channel"
)

var (
	errCollaborationCancelled = errors.New("collaboration request cancelled")
	errCollaborationOffline   = errors.New("collaboration execution Node offline")
)

// A single Server owns the durable outbox. A dispatch without a provable
// native receipt cannot be replayed: a tool may already have run.
func (s *Server) recoverCollaboration(ctx context.Context) error {
	// Recover sessions committed before the parent edge, then reconcile only
	// exact native request IDs or Codex turn acknowledgements.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `UPDATE mira_collaboration_requests q SET target_id=CASE engine
 WHEN 'claude' THEN (SELECT session_id FROM mira_claude_sessions WHERE request_id=q.id)
 WHEN 'antigravity' THEN (SELECT id FROM mira_agy_sessions WHERE id=q.id)
 WHEN 'codex' THEN (SELECT thread_id::uuid FROM mira_appserver_thread_start_requests WHERE store_id='personal'
 AND actor_key='internal:mira-collaboration' AND client_request_id=q.id AND status='completed') END
 WHERE kind='create' AND status='dispatching' AND target_id IS NULL`)
	if err != nil {
		return err
	}
	if err = recoverBotCreations(ctx, tx); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE mira_collaboration_requests q SET turn_id=id::text
 WHERE status='dispatching' AND turn_id IS NULL AND kind<>'steer' AND
 ((engine='claude' AND EXISTS(SELECT 1 FROM mira_claude_turns WHERE session_id=q.target_id AND turn_id=q.id))
 OR (engine='antigravity' AND EXISTS(SELECT 1 FROM mira_agy_turns WHERE session_id=q.target_id AND id=q.id)))`)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE mira_collaboration_requests q SET
 status=CASE WHEN turn_id IS NOT NULL THEN 'running' ELSE 'unknown' END,
 reason=CASE WHEN turn_id IS NULL THEN 'Server restarted before acknowledgement. Check history before continuing.' ELSE '' END,
 payload=NULL, updated_at=now() WHERE status='dispatching'`)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Server) startCollaboration(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			if err := s.recoverCollaboration(ctx); err == nil {
				break
			} else if ctx.Err() == nil {
				s.config.Logger.Printf("collaboration startup: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
		wg.Add(1)
		go func() { defer wg.Done(); s.runAutomations(ctx) }()
		for {
			if err := s.queueDueWakes(ctx); err != nil && ctx.Err() == nil {
				s.config.Logger.Printf("conversation wakes: %v", err)
			}
			if err := s.collaborationTick(ctx, &wg); err != nil && ctx.Err() == nil {
				s.config.Logger.Printf("collaboration worker: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() { cancel(); wg.Wait() }
}

func (s *Server) collaborationTick(ctx context.Context, wg *sync.WaitGroup) error {
	rows, err := s.pool.Query(ctx, `SELECT id::text,status,cancel_requested FROM mira_collaboration_requests q WHERE
 (status='queued' AND updated_at<=now() AND (cancel_requested OR EXISTS(SELECT 1 FROM mira_collaboration_runs r WHERE r.root_id=q.root_id AND r.state='active'))
 AND q.kind<>'steer' AND NOT EXISTS(SELECT 1 FROM mira_collaboration_requests earlier
 WHERE earlier.target_id=q.target_id AND earlier.kind<>'steer' AND earlier.status IN ('queued','dispatching','running')
 AND (earlier.created_at,earlier.id)<(q.created_at,q.id)))
 OR status='running' OR (notify AND status IN ('completed','failed','cancelled','unknown'))
 ORDER BY updated_at`)
	if err != nil {
		return err
	}
	type pending struct {
		ID, Status string
		Cancel     bool
	}
	jobs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pending])
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if job.Status == "queued" {
			err = s.pool.QueryRow(ctx, `UPDATE mira_collaboration_requests SET updated_at=now(),
    status=CASE WHEN cancel_requested THEN 'cancelled' ELSE 'dispatching' END,
    payload=CASE WHEN cancel_requested THEN NULL ELSE payload END
    WHERE id=$1 AND status='queued' RETURNING status,cancel_requested`, job.ID).Scan(&job.Status, &job.Cancel)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
		}
		process := func() {
			if err := s.processCollaboration(ctx, job.ID, job.Status, job.Cancel); err != nil && ctx.Err() == nil {
				s.config.Logger.Printf("collaboration %s: %v", job.ID, err)
			}
		}
		if job.Status == "dispatching" || job.Status == "running" && job.Cancel {
			wg.Add(1)
			go func() { defer wg.Done(); process() }()
		} else {
			process()
		}
	}
	return nil
}

func (s *Server) processCollaboration(ctx context.Context, id, status string, cancel bool) error {
	v, err := scanReceipt(s.pool.QueryRow(ctx, "SELECT "+receiptColumns+" FROM mira_collaboration_requests WHERE id=$1", id))
	if err != nil {
		return err
	}
	if status != v.Status {
		return nil
	}
	if status == "dispatching" {
		var payload collaborationPayload
		if err = s.pool.QueryRow(ctx, "SELECT coalesce(payload,'{}'::json) FROM mira_collaboration_requests WHERE id=$1", id).Scan(&payload); err != nil {
			return err
		}
		timeout, stop := context.WithTimeout(ctx, 22*time.Minute)
		defer stop()
		turn, attempted, e := s.dispatchCollaboration(timeout, &v, payload)
		if v.Kind != "steer" && (errors.Is(e, channel.ErrConversationBusy) || errors.Is(e, errCollaborationOffline)) {
			return s.retryCollaboration(ctx, id)
		}
		state, reason := "running", ""
		if e != nil {
			switch {
			case errors.Is(e, errCollaborationCancelled):
				state = "cancelled"
			case attempted:
				state = "unknown"
				reason = "Dispatch unconfirmed. Inspect the conversation before continuing."
			default:
				state = "failed"
				reason = "Could not start the selected runtime or conversation."
				if v.Kind == "steer" {
					reason = "Could not steer the selected turn. No new turn was queued."
				}
				var typed *HTTPError
				if errors.As(e, &typed) {
					reason = typed.Message
				}
			}
		}
		// Preserve the receipt even if shutdown interrupts the dispatch.
		finish, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer done()
		_, err = s.pool.Exec(finish, `UPDATE mira_collaboration_requests SET
 status=CASE WHEN $2='unknown' AND turn_id IS NOT NULL THEN 'running' ELSE $2 END,
 reason=CASE WHEN turn_id IS NOT NULL THEN '' ELSE $3 END,turn_id=coalesce(turn_id,NULLIF($4,'')),payload=NULL,updated_at=now()
    WHERE id=$1 AND status='dispatching'`, id, state, reason, turn)
		return err
	}
	if status == "running" {
		// A steer observes an existing turn. It never owns its interruption.
		if cancel && v.Kind == "steer" {
			_, err = s.pool.Exec(ctx, "UPDATE mira_collaboration_requests SET status='cancelled',notify=false,updated_at=now() WHERE id=$1 AND status='running'", id)
			return err
		}
		final, err := s.collaborationTerminal(ctx, v)
		if err != nil {
			return err
		}
		if final == "" {
			if cancel {
				// Slow or disconnected Nodes must not receive duplicate interrupts each tick.
				tag, e := s.pool.Exec(ctx, `UPDATE mira_collaboration_requests SET updated_at=now()+interval '35 seconds'
 WHERE id=$1 AND cancel_requested AND status='running' AND updated_at<=now()`, id)
				if e != nil || tag.RowsAffected() == 0 {
					return e
				}
				if err := s.interruptCollaboration(ctx, v); err != nil {
					return err
				}
				_, err = s.pool.Exec(ctx, "UPDATE mira_collaboration_requests SET cancel_requested=false WHERE id=$1", id)
			}
			return err
		}
		v.Status = final
		if _, err = s.pool.Exec(ctx, "UPDATE mira_collaboration_requests SET status=$2,updated_at=now() WHERE id=$1 AND status='running'", id, final); err != nil {
			return err
		}
	}
	if v.Kind == "completion" {
		return nil
	}
	return s.notifyCollaboration(ctx, v)
}

func (s *Server) collaborationTerminal(ctx context.Context, v collaborationReceipt) (string, error) {
	var status string
	var err error
	switch v.Engine {
	case "claude":
		err = s.pool.QueryRow(ctx, "SELECT status FROM mira_claude_turns WHERE session_id=$1 AND turn_id=$2", v.Target, v.Turn).Scan(&status)
	case agyEngine:
		err = s.pool.QueryRow(ctx, "SELECT status FROM mira_agy_turns WHERE session_id=$1 AND id=$2", v.Target, v.Turn).Scan(&status)
	case "codex":
		// Recovery after a lost proxy connection uses the canonical per-turn
		// completion receipt. A later idle state alone is never completion proof.
		err = s.pool.QueryRow(ctx, `SELECT coalesce((SELECT CASE
    WHEN e.payload->'payload'->>'type'='turn_aborted' THEN 'interrupted'
    WHEN e.payload->'payload'->>'error' IS NOT NULL THEN 'failed' ELSE 'completed' END
    FROM codex_thread_events e WHERE e.store_id=x.store_id AND e.thread_id=x.thread_id AND e.generation=x.generation
    AND e.payload->'payload'->>'type' IN ('turn_aborted','turn_complete','task_complete')
    AND e.payload->'payload'->>'turn_id'=x.turn_id ORDER BY item_seq DESC LIMIT 1),'completed')
    FROM mira_codex_execution_events x WHERE x.store_id='personal' AND x.thread_id=$1 AND x.turn_id=$2 AND x.kind='turn/completed' LIMIT 1`, v.Target, v.Turn).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "unknown", nil
	}
	if err != nil {
		return "", err
	}
	switch status {
	case "completed", "failed":
		return status, nil
	case "interrupted", "cancelled":
		return "cancelled", nil
	case "starting", "running":
		return "", nil
	}
	return "unknown", nil
}

func (s *Server) notifyCollaboration(ctx context.Context, v collaborationReceipt) error {
	var notify bool
	if err := s.pool.QueryRow(ctx, `SELECT q.notify,coalesce(q.source_id::text,c.notify_conversation_id::text,'')
        FROM mira_collaboration_requests q LEFT JOIN mira_bot_conversations c ON c.request_id=q.id
        WHERE q.id=$1`, v.ID).Scan(&notify, &v.Source); err != nil || !notify || v.Source == "" {
		return err
	}
	ep, err := s.conversationEndpoint(ctx, v.Source)
	if err != nil {
		var typed *HTTPError
		if !errors.As(err, &typed) || typed.Status != 404 {
			return err
		}
		_, err = s.pool.Exec(ctx, "UPDATE mira_collaboration_requests SET notify=false WHERE id=$1", v.ID)
		return err
	}
	text := fmt.Sprintf("[Mira · 任务通知]\n请求 %s 已结束，状态 %s。目标对话 %s，回合 %s。%s", v.ID, v.Status, v.Target, v.Turn, v.Reason)
	if v.TopicID != "" {
		text += "\n课题 ID " + v.TopicID
	}
	if v.Target != "" {
		text += "\n可用 conversation read " + v.Target + " 阅读成果。"
	}
	payload, _ := json.Marshal(collaborationPayload{Agent: ep.agentPresetTarget, Cwd: ep.Cwd, Text: text})
	// Marking a subscription consumed and queuing its single return message
	// are one commit. A completion can never subscribe to another completion.
	_, err = s.pool.Exec(ctx, `WITH consumed AS (
 UPDATE mira_collaboration_requests SET notify=false WHERE id=$1 AND notify RETURNING *)
 INSERT INTO mira_collaboration_requests(id,root_id,source_id,target_id,engine,kind,digest,payload,origin_request)
 SELECT $2,c.root_id,c.target_id,$5::uuid,$3,'completion',c.digest,$4,c.id FROM consumed c
 JOIN mira_collaboration_runs r ON r.root_id=c.root_id WHERE r.state<>'stopped'
 ON CONFLICT(origin_request) DO NOTHING`, v.ID, uuid.NewString(), ep.Engine, payload, v.Source)
	return err
}
