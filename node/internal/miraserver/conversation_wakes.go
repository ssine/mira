package miraserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

type wakeCommand struct {
	Thread  string `json:"threadId"`
	ID      string `json:"id"`
	Action  string `json:"action"`
	After   string `json:"after"`
	At      string `json:"at"`
	Every   string `json:"every"`
	Message string `json:"message"`
}

type conversationWake struct {
	ID        string     `json:"id"`
	Thread    string     `json:"threadId"`
	Message   string     `json:"message"`
	Every     int64      `json:"periodSeconds"`
	Next      *time.Time `json:"nextAt"`
	Paused    bool       `json:"paused"`
	Cancelled bool       `json:"cancelled"`
	Request   string     `json:"requestId,omitempty"`
	Status    string     `json:"lastStatus,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	Last      *time.Time `json:"lastUpdate,omitempty"`
}

func (c wakeCommand) schedule(now time.Time) (time.Time, int64, error) {
	var next time.Time
	var period time.Duration
	var err error
	invalid := collabError(400, "Use --after or --at, optionally with --every. Use whole seconds (1s minimum, 1m minimum for repeats) and a future RFC3339 time.")
	if c.Every != "" {
		period, err = time.ParseDuration(c.Every)
		if err != nil || period < time.Minute || period%time.Second != 0 {
			return next, 0, invalid
		}
	}
	switch {
	case c.At != "" && c.After != "":
		return next, 0, invalid
	case c.At != "":
		next, err = time.Parse(time.RFC3339, c.At)
		if err != nil || !next.After(now) {
			return next, 0, invalid
		}
	case c.After != "":
		d, e := time.ParseDuration(c.After)
		if e != nil || d < time.Second || d%time.Second != 0 {
			return next, 0, invalid
		}
		next = now.Add(d)
	case period > 0:
		next = now.Add(period)
	default:
		return next, 0, invalid
	}
	return next.UTC(), int64(period / time.Second), nil
}

func (s *Server) routeWake(ctx context.Context, w http.ResponseWriter, r *http.Request, node string) error {
	var cmd wakeCommand
	switch r.Method {
	case "GET":
		cmd.Thread = r.URL.Query().Get("threadId")
	case "POST":
		if err := foundation.ReadJSON(r, &cmd, 32<<10); err != nil {
			return err
		}
		if !claudeUUID(cmd.ID) {
			return collabError(400, "A wake UUID is required")
		}
		cmd.ID = strings.ToLower(cmd.ID)
	default:
		return collabError(405, "GET or POST required")
	}
	cmd.Thread = strings.ToLower(cmd.Thread)
	ep, err := s.conversationEndpoint(ctx, cmd.Thread)
	if err != nil {
		return err
	}
	if node != "" && node != ep.NodeID {
		return collabError(403, "Manage wakes on the conversation's execution Node")
	}
	if r.Method == "POST" {
		if cmd.Action == "create" {
			err = s.createWake(ctx, cmd, ep, node)
		} else {
			err = s.controlWake(ctx, cmd)
		}
		if err != nil {
			return err
		}
	}
	// Keep outstanding timers visible ahead of a short tail of completed ones.
	rows, err := s.pool.Query(ctx, `SELECT w.id::text,w.thread_id::text,w.message,w.period_seconds,w.next_at,w.paused,w.cancelled,
  coalesce(q.id::text,''),coalesce(q.status,''),coalesce(q.reason,''),q.updated_at
  FROM mira_conversation_wakes w LEFT JOIN mira_collaboration_requests q ON w.request_id=q.id
  WHERE w.thread_id=$1 AND (w.id=NULLIF($2,'')::uuid OR ($2='' AND NOT w.cancelled))
  ORDER BY (w.next_at IS NULL AND w.period_seconds=0 AND coalesce(q.status,'') NOT IN ('queued','dispatching','running')),w.next_at NULLS LAST,w.created_at DESC
  LIMIT 148`, cmd.Thread, cmd.ID)
	if err != nil {
		return err
	}
	result, err := pgx.CollectRows(rows, pgx.RowToStructByPos[conversationWake])
	if err != nil {
		return err
	}
	if cmd.ID != "" {
		if len(result) == 0 {
			return collabError(404, "Wake not found")
		}
		return writeJSON(w, 200, result[0])
	}
	return writeJSON(w, 200, map[string]any{"data": result})
}

func (s *Server) createWake(ctx context.Context, c wakeCommand, ep conversationEndpoint, node string) error {
	if len(c.Message) > 4096 || strings.ContainsRune(c.Message, 0) {
		return collabError(400, "Wake message exceeds 4096 bytes or contains NUL")
	}
	if strings.TrimSpace(c.Message) == "" {
		c.Message = "请按本对话的计划检查进展，继续未完成的工作。"
	}
	raw, _ := json.Marshal(c)
	hash := sha256.Sum256(raw)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Use a permanent parent binding only. A transient sender's active run must
	// not become the owner of a timer set by the receiving conversation.
	var root string
	err = tx.QueryRow(ctx, `SELECT coalesce((SELECT root_id FROM mira_collaboration_requests WHERE target_id=$1 AND kind='create' AND source_id IS NOT NULL),$1::uuid)::text`, c.Thread).Scan(&root)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO mira_collaboration_runs(root_id) VALUES ($1) ON CONFLICT DO NOTHING`, root); err != nil {
		return err
	}
	var state string
	if err = tx.QueryRow(ctx, `SELECT state FROM mira_collaboration_runs WHERE root_id=$1 FOR UPDATE`, root).Scan(&state); err != nil {
		return err
	}
	if state == "stopped" {
		return collabError(409, "Conversation stopped")
	}
	var old []byte
	err = tx.QueryRow(ctx, `SELECT digest FROM mira_conversation_wakes WHERE id=$1`, c.ID).Scan(&old)
	if err == nil {
		if !bytes.Equal(old, hash[:]) {
			return collabError(409, "Wake ID used with different input")
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	next, period, err := c.schedule(time.Now())
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO mira_conversation_wakes(id,thread_id,root_id,caller_node,engine,digest,message,period_seconds,next_at)
 SELECT $1,$2,$3,NULLIF($4,'')::uuid,$5,$6,$7,$8,$9
 WHERE (SELECT count(*) FROM mira_conversation_wakes w LEFT JOIN mira_collaboration_requests q ON q.id=w.request_id
  WHERE w.thread_id=$2 AND NOT w.cancelled AND (w.next_at IS NOT NULL OR w.period_seconds>0 OR q.status IN ('queued','running','dispatching')))<128
 ON CONFLICT DO NOTHING`, c.ID, c.Thread, root, node, ep.Engine, hash[:], c.Message, period, next)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return collabError(409, "Duplicate ID or too many scheduled wakes")
	}
	return tx.Commit(ctx)
}

func (s *Server) controlWake(ctx context.Context, c wakeCommand) error {
	if c.After != "" || c.At != "" || c.Every != "" || c.Message != "" {
		return collabError(400, "Do not combine controls with a schedule")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var paused, cancelled bool
	var request string
	var next *time.Time
	var period int64
	err = tx.QueryRow(ctx, `SELECT paused,cancelled,coalesce(request_id::text,''),next_at,period_seconds
 FROM mira_conversation_wakes WHERE thread_id=$1 AND id=$2 FOR UPDATE`, c.Thread, c.ID).Scan(&paused, &cancelled, &request, &next, &period)
	if errors.Is(err, pgx.ErrNoRows) {
		return collabError(404, "Wake not found")
	}
	if err != nil {
		return err
	}
	if cancelled && c.Action != "cancel" {
		return collabError(409, "Wake already cancelled")
	}
	now := time.Now().UTC()
	switch c.Action {
	case "pause", "cancel":
		// A queued occurrence hasn't attempted any runtime operation. Withdraw
		// only that state, never interrupt an already dispatched turn.
		if request != "" && next == nil {
			var queued bool
			if err = tx.QueryRow(ctx, `SELECT true FROM mira_collaboration_requests WHERE id=$1 AND status='queued' FOR UPDATE`, request).Scan(&queued); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if queued {
				if _, err = tx.Exec(ctx, `UPDATE mira_conversation_wakes SET request_id=NULL WHERE id=$1`, c.ID); err != nil {
					return err
				}
				if _, err = tx.Exec(ctx, `UPDATE mira_collaboration_requests SET status='cancelled',updated_at=now(),payload=NULL WHERE id=$1`, request); err != nil {
					return err
				}
				next = &now
			}
		}
		paused = true
		if c.Action == "cancel" {
			cancelled = true
			next = nil
		}
	case "resume":
		if paused && next != nil && period > 0 && next.Before(now) {
			t := now.Add(time.Duration(period) * time.Second)
			next = &t
		}
		paused = false
	case "now":
		if paused || next == nil {
			return collabError(409, "Resume the wake first or wait for the previous run")
		}
		next = &now
	default:
		return collabError(400, "Unknown wake action")
	}
	_, err = tx.Exec(ctx, `UPDATE mira_conversation_wakes SET paused=$2,cancelled=$3,next_at=$4,message=CASE WHEN $3 THEN '' ELSE message END WHERE id=$1`, c.ID, paused, cancelled, next)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Claim and enqueue atomically. Busy/offline delivery, engine binding, turn
// receipts and recovery are owned by the normal collaboration dispatcher.
func (s *Server) queueDueWakes(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `WITH due AS MATERIALIZED (
   SELECT w.id FROM mira_conversation_wakes w JOIN mira_collaboration_runs r USING(root_id)
    WHERE NOT w.paused AND NOT w.cancelled AND w.next_at<=now() AND r.state='active'
    ORDER BY w.next_at,w.id LIMIT 32 FOR UPDATE OF w SKIP LOCKED
 ), claimed AS (
   UPDATE mira_conversation_wakes w SET next_at=NULL, request_id=gen_random_uuid()
   FROM due WHERE w.id=due.id
   RETURNING w.request_id,w.thread_id,w.root_id,w.caller_node,w.engine,w.message
 )
 INSERT INTO mira_collaboration_requests(id,root_id,target_id,caller_node,engine,kind,digest,payload)
 SELECT request_id,root_id,thread_id,caller_node,engine,'send',sha256(uuid_send(request_id)),
 json_build_object('text','[Mira 定时唤醒]' || chr(10) || message) FROM claimed`)
	return err
}

// Serialize an offline/busy retry with pause and cancel. An occurrence
// withdrawn while dispatch was in progress must never return to the queue.
func (s *Server) retryCollaboration(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `WITH wake AS MATERIALIZED (
        SELECT id,paused,cancelled FROM mira_conversation_wakes WHERE request_id=$1 FOR UPDATE
    ), withdrawn AS (
        UPDATE mira_conversation_wakes w SET request_id=NULL,
            next_at=CASE WHEN NOT w.cancelled THEN now() END
        FROM wake WHERE w.id=wake.id AND (wake.paused OR wake.cancelled)
        RETURNING w.id
    )
    UPDATE mira_collaboration_requests SET
        status=CASE WHEN EXISTS(SELECT FROM withdrawn) OR (kind='completion' AND payload IS NULL) THEN 'cancelled' ELSE 'queued' END,
        payload=CASE WHEN EXISTS(SELECT FROM withdrawn) THEN NULL ELSE payload END,
        updated_at=now()+interval '750 milliseconds'
    WHERE id=$1 AND status='dispatching'`, id)
	return err
}
