package miraserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/channel"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

type automationWorker struct {
	*Server
	after  string
	online func(string) bool
	invoke func(context.Context, string, map[string]any) (any, error)
}

func (s *Server) automationWorker() *automationWorker {
	return &automationWorker{Server: s, online: s.channel.IsConnected, invoke: func(ctx context.Context, node string, params map[string]any) (any, error) {
		return s.channel.Capabilities().Invoke(ctx, &foundation.Principal{Kind: "node", NodeID: node}, node, "process", params,
			channel.InvokeContext{Timeout: 10 * time.Second, AuditMetadata: map[string]any{"source": "bot_precheck"}})
	}}
}

func (s *Server) runAutomations(ctx context.Context) {
	worker := s.automationWorker()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := worker.tick(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
			s.config.Logger.Printf("automation scheduler: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Run after collaboration recovery. A single worker owns all precheck starts.
// A missing start acknowledgement is never permission to run the command again.
func (w *automationWorker) tick(ctx context.Context, now time.Time) error {
	const lock = schedulerLock + 1
	conn, err := w.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var locked bool
	if err = conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lock).Scan(&locked); err != nil || !locked {
		return err
	}
	defer func() {
		c, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if _, e := conn.Exec(c, "SELECT pg_advisory_unlock($1)", lock); e != nil {
			_ = conn.Conn().Close(c)
		}
	}()
	// Reconcile receipts before considering a second occurrence of a rule.
	rows, err := conn.Query(ctx, `SELECT r.id::text,r.automation_id::text FROM mira_bot_runs r
 JOIN mira_collaboration_requests q ON q.id=r.collaboration_request_id
 WHERE r.status IN ('queued','running') AND (q.status NOT IN ('queued','dispatching','running')
 OR q.status='running' AND (r.status='queued' OR r.turn_id IS DISTINCT FROM q.turn_id))
 ORDER BY r.updated_at,r.id LIMIT 64`)
	if err != nil {
		return err
	}
	type pair struct{ ID, Owner string }
	pending, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pair])
	if err != nil {
		return err
	}
	var first error
	for _, v := range pending {
		if e := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return w.syncBotRun(ctx, tx, v.ID, v.Owner) }); e != nil && first == nil {
			first = e
		}
	}
	// Rotate through offline rules too, so they cannot starve an online Node.
	rows, err = conn.Query(ctx, `SELECT a.id::text,a.bot_id::text FROM mira_bot_automations a JOIN mira_bots b ON b.id=a.bot_id
 WHERE a.enabled AND a.deleted_at IS NULL AND a.next_run_at<=$1 AND b.status='active'
 ORDER BY (a.id>coalesce(nullif($2,'')::uuid,'00000000-0000-0000-0000-000000000000'::uuid)) DESC,a.id LIMIT 64`, now, w.after)
	if err != nil {
		return err
	}
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pair])
	if err != nil {
		return err
	}
	for _, v := range due {
		w.after = v.ID
		e := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			return w.dueAutomation(ctx, tx, v.ID, v.Owner, now, w.online)
		})
		if e != nil && first == nil {
			first = e
		}
	}
	rows, err = conn.Query(ctx, `SELECT id::text FROM mira_bot_runs WHERE status='prechecking' ORDER BY updated_at,id LIMIT 32`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	results := make(chan error, len(ids))
	for _, id := range ids {
		slots <- struct{}{}
		wg.Add(1)
		go func() { defer wg.Done(); defer func() { <-slots }(); results <- w.observe(ctx, id, now) }()
	}
	wg.Wait()
	close(results)
	for e := range results {
		if e != nil && first == nil {
			first = e
		}
	}
	return first
}

type checkResult struct {
	ID      string `json:"processId"`
	Running *bool  `json:"running"`
	Exit    *int   `json:"exitCode"`
	Output  struct {
		Cursor int64 `json:"cursor"`
		Lost   bool  `json:"lostOutput"`
		Chunks []struct {
			Stream string `json:"stream"`
			Text   string `json:"text"`
		} `json:"chunks"`
	} `json:"output"`
}

func tailCheck(s string, n int) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", "�"), "�")
	if len(s) > n {
		s = s[len(s)-n:]
		for len(s) > 0 && !utf8.RuneStart(s[0]) {
			s = s[1:]
		}
	}
	return s
}

func (w *automationWorker) observe(ctx context.Context, id string, now time.Time) error {
	var snapshot automationSnapshot
	var issued bool
	var r botRun
	r.ID = id
	err := w.pool.QueryRow(ctx, `SELECT bot_id::text,automation_id::text,trigger_kind,source,scheduled_for,engine,created_at,
 config_snapshot->'execution',precheck_process_id IS NOT NULL,coalesce(precheck_process_id,''),precheck_cursor,precheck_output,detail
 FROM mira_bot_runs WHERE id=$1 AND status='prechecking'`, id).Scan(&r.BotID, &r.AutomationID, &r.Trigger, &r.Source, &r.Scheduled, &r.Engine, &r.Created,
		&snapshot, &issued, &r.Process, &r.Cursor, &r.Output, &r.Detail)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	pc := snapshot.Check
	if pc == nil || issued && r.Process == "" {
		return w.saveCheck(ctx, r, snapshot, "unknown", "Precheck start was interrupted. Inspect the Node before resuming.")
	}
	node := snapshot.Target.DefaultAgent.NodeID
	params := map[string]any{"action": "poll", "processId": r.Process, "cursor": r.Cursor}
	if !issued {
		snapshot.Started = now
		if !w.online(node) {
			return w.saveCheck(ctx, r, snapshot, "skipped_offline", "Node disconnected before precheck")
		}
		// An empty, non-NULL ID fences a start in flight. Never hold a transaction
		// across a Node call or infer a successful start from an HTTP timeout.
		tag, e := w.pool.Exec(ctx, `UPDATE mira_bot_runs r SET precheck_process_id='',updated_at=now()
  FROM mira_bots b,mira_bot_automations a WHERE r.id=$1 AND r.status='prechecking' AND r.precheck_process_id IS NULL
  AND b.id=r.bot_id AND a.id=r.automation_id AND b.status<>'archived' AND a.paused_reason<>'conversation_unavailable'
  AND (r.source<>'system' OR b.status='active' AND (a.enabled OR a.paused_reason='once_finished'))`, id)
		if e == nil && tag.RowsAffected() == 0 {
			return w.saveCheck(ctx, r, snapshot, "cancelled", "Automation paused")
		}
		if e != nil {
			return e
		}
		args := make([]any, len(pc.Args))
		for i, arg := range pc.Args {
			args[i] = arg
		}
		cwd := pc.Cwd
		if cwd == "" {
			cwd = snapshot.Target.Cwd
		}
		params = map[string]any{"action": "start", "command": pc.Command, "args": args, "cwd": cwd}
	}
	if snapshot.Started.IsZero() {
		snapshot.Started = r.Created
	}
	start := time.Now()
	result, callErr := w.invoke(ctx, node, params)
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer stop()
	elapsed := now.Sub(snapshot.Started) + time.Since(start)
	timeout := time.Duration(pc.Timeout) * time.Second
	expired := elapsed >= timeout
	if callErr != nil {
		if !issued {
			var ch *channel.Error
			if ctx.Err() != nil || errors.Is(callErr, context.DeadlineExceeded) || errors.Is(callErr, context.Canceled) ||
				errors.As(callErr, &ch) && (ch.Status == 504 || ch.Status == 503) || strings.Contains(callErr.Error(), "disconnected") {
				return w.saveCheck(finish, r, snapshot, "unknown", "Precheck start acknowledgement lost")
			}
			return w.saveCheck(finish, r, snapshot, "precheck_failed", "Precheck failed to start")
		}
		if expired || strings.Contains(callErr.Error(), "managed process not found") || strings.Contains(callErr.Error(), "revoked") {
			return w.saveCheck(finish, r, snapshot, "unknown", "Precheck process no longer observable")
		}
		return w.saveCheck(finish, r, snapshot, "prechecking", "Waiting for Node")
	}
	raw, e := json.Marshal(result)
	var v checkResult
	if e != nil || json.Unmarshal(raw, &v) != nil || v.ID == "" || issued && r.Process != v.ID || v.Running == nil ||
		!*v.Running && v.Exit == nil || v.Output.Cursor < r.Cursor {
		return w.saveCheck(finish, r, snapshot, "unknown", "Invalid process acknowledgement")
	}
	r.Process = v.ID
	r.Cursor = v.Output.Cursor
	r.Exit = v.Exit
	var output, stdout strings.Builder
	output.WriteString(r.Output)
	stdout.WriteString(snapshot.Stdout)
	for _, chunk := range v.Output.Chunks {
		output.WriteString(chunk.Text)
		if chunk.Stream == "stdout" && pc.PassStdout {
			stdout.WriteString(chunk.Text)
		}
	}
	if output.Len() > scheduleOutputLimit || v.Output.Lost {
		r.Detail = "Output truncated"
	}
	r.Output = tailCheck(output.String(), scheduleOutputLimit)
	snapshot.Stdout = tailCheck(stdout.String(), 8<<10)
	if *v.Running {
		if expired || snapshot.Stopping != nil {
			signal := "SIGTERM"
			if snapshot.Stopping != nil {
				if now.Sub(*snapshot.Stopping) < 5*time.Second {
					return w.saveCheck(finish, r, snapshot, "prechecking", r.Detail)
				}
				signal = "SIGKILL"
			}
			if _, e = w.invoke(finish, node, map[string]any{"action": "signal", "processId": r.Process, "signal": signal}); e != nil {
				return w.saveCheck(finish, r, snapshot, "unknown", "Precheck timed out. Stop not confirmed")
			}
			if signal == "SIGTERM" {
				snapshot.Stopping = &now
				return w.saveCheck(finish, r, snapshot, "prechecking", "Precheck timed out. Waiting for termination")
			}
			return w.saveCheck(finish, r, snapshot, "precheck_failed", "Precheck timed out")
		}
		return w.saveCheck(finish, r, snapshot, "prechecking", r.Detail)
	}
	// The process protocol has no finish timestamp. Allow one poll
	// interval for an exit observed just after the deadline, but don't
	// dispatch stale output on recovery after a long outage.
	if snapshot.Stopping != nil || elapsed > timeout+2*time.Second {
		return w.saveCheck(finish, r, snapshot, "precheck_failed", "Precheck timed out")
	}
	switch *v.Exit {
	case 0:
		return w.saveCheck(finish, r, snapshot, "queued", r.Detail)
	case 1:
		return w.saveCheck(finish, r, snapshot, "skipped_precheck", r.Detail)
	default:
		return w.saveCheck(finish, r, snapshot, "precheck_failed", "Precheck exited unsuccessfully")
	}
}

func (w *automationWorker) saveCheck(ctx context.Context, r botRun, snapshot automationSnapshot, status, detail string) error {
	return pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		b, err := getBot(ctx, tx, r.BotID, true)
		if err != nil {
			return err
		}
		a, err := getAutomation(ctx, tx, r.AutomationID, true)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE mira_bot_runs SET precheck_process_id=nullif($2,''),precheck_cursor=$3,precheck_output=$4,
   precheck_exit_code=$5,config_snapshot=jsonb_set(config_snapshot,'{execution}',$6),detail=$7,updated_at=now()
   WHERE id=$1 AND status='prechecking'`, r.ID, r.Process, r.Cursor, r.Output, r.Exit, snapshot, detail)
		if err != nil || tag.RowsAffected() != 1 {
			return err
		}
		if status == "prechecking" {
			return nil
		}
		if status == "queued" {
			if b.Status == "archived" || a.Paused == "conversation_unavailable" || r.Source == "system" && (b.Status != "active" || a.Paused == "manual") {
				return w.finishBotRun(ctx, tx, a, r, "cancelled", "Automation paused")
			}
			if !w.online(snapshot.Target.DefaultAgent.NodeID) {
				return w.finishBotRun(ctx, tx, a, r, "skipped_offline", "Node disconnected after precheck")
			}
			return w.dispatchBotRun(ctx, tx, a, r, snapshot)
		}
		return w.finishBotRun(ctx, tx, a, r, status, detail)
	})
}
