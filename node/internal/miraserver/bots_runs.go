package miraserver

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type botRun struct {
	ID           string     `json:"id"`
	BotID        string     `json:"botId"`
	AutomationID string     `json:"automationId"`
	Name         string     `json:"name"`
	Scheduled    time.Time  `json:"scheduledFor"`
	Trigger      string     `json:"triggerKind"`
	Status       string     `json:"status"`
	Process      string     `json:"precheckProcessId,omitempty"`
	Cursor       int64      `json:"precheckCursor"`
	Exit         *int       `json:"precheckExitCode"`
	Output       string     `json:"precheckOutput"`
	Request      string     `json:"collaborationRequestId,omitempty"`
	Conversation string     `json:"conversationId,omitempty"`
	Engine       string     `json:"engine"`
	Generation   *int64     `json:"generation"`
	Turn         string     `json:"turnId,omitempty"`
	Detail       string     `json:"detail"`
	Source       string     `json:"source"`
	Created      time.Time  `json:"createdAt"`
	Finished     *time.Time `json:"finishedAt"`
}

// The execution snapshot lives only until dispatch. Keeping the Node and argv
// immutable lets us poll the correct process across a restart or Bot edit.
type automationSnapshot struct {
	Target   botRecord    `json:"target"`
	Prompt   string       `json:"prompt"`
	Check    *botPrecheck `json:"precheck"`
	Stdout   string       `json:"stdout"`
	Started  time.Time    `json:"startedAt"`
	Stopping *time.Time   `json:"stoppingAt,omitempty"`
}

const botRunCols = `id::text,bot_id::text,coalesce(automation_id::text,''),coalesce(config_snapshot->>'name',''),
 coalesce(scheduled_for,created_at),trigger_kind,status,coalesce(precheck_process_id,''),precheck_cursor,
 precheck_exit_code,precheck_output,coalesce(collaboration_request_id::text,''),coalesce(conversation_id::text,''),
 coalesce(engine,''),generation,coalesce(turn_id,''),detail,source,created_at,finished_at`

func scanBotRun(row pgx.Row) (r botRun, err error) {
	err = row.Scan(&r.ID, &r.BotID, &r.AutomationID, &r.Name, &r.Scheduled, &r.Trigger, &r.Status, &r.Process, &r.Cursor, &r.Exit,
		&r.Output, &r.Request, &r.Conversation, &r.Engine, &r.Generation, &r.Turn, &r.Detail, &r.Source, &r.Created, &r.Finished)
	return
}

func (s *Server) listBotRuns(ctx context.Context, w http.ResponseWriter, r *http.Request, botID, ruleID string) error {
	c, limit, err := botPage(r.URL.Query())
	if err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx, "SELECT "+botRunCols+` FROM mira_bot_runs WHERE ($1='' OR bot_id=nullif($1,'')::uuid)
 AND ($2='' OR automation_id=nullif($2,'')::uuid)
 AND ($3::timestamptz IS NULL OR (created_at,id)<($3,nullif($4,'')::uuid))
 ORDER BY created_at DESC,id DESC LIMIT $5`, botID, ruleID, c.At, c.ID, limit+1)
	if err != nil {
		return err
	}
	data, more, err := collectBotPage(rows, limit, scanBotRun)
	if err != nil {
		return err
	}
	next := ""
	if more {
		last := data[len(data)-1]
		next = encodeBotCursor(last.Created, last.ID)
	}
	return writeJSON(w, 200, map[string]any{"data": data, "nextCursor": next})
}

// Caller holds the rule row lock. All entry points (including reruns) share
// the overlap and daily limits. Count attempted runs, even zero-cost checks.
func (s *Server) queueAutomation(ctx context.Context, tx pgx.Tx, b botRecord, a botAutomation, kind string, scheduled *time.Time, skip bool, source string, now time.Time, online func(string) bool) (botRun, error) {
	r := botRun{ID: uuid.NewString(), BotID: b.ID, AutomationID: a.ID, Name: a.Name, Trigger: kind, Source: source, Created: now, Scheduled: now}
	if scheduled != nil {
		r.Scheduled = *scheduled
	}
	target := a.target(b)
	target.Views = nil
	if a.Sticky != "" {
		ep, err := conversationEndpointFrom(ctx, tx, a.Sticky)
		if err != nil {
			return r, err
		}
		target.DefaultAgent = ep.agentPresetTarget
		target.Cwd = ep.Cwd
	}
	r.Engine = target.DefaultAgent.Engine
	snapshot := automationSnapshot{Target: target, Prompt: a.Prompt, Check: a.Check}
	if skip {
		snapshot.Check = nil
	}
	var busy bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM mira_bot_runs WHERE automation_id=$1 AND "+activeRun+")", a.ID).Scan(&busy); err != nil {
		return r, err
	}
	switch {
	case busy:
		r.Status = "skipped_overlap"
	case !online(target.DefaultAgent.NodeID):
		r.Status = "skipped_offline"
	default:
		if a.MaxDaily > 0 {
			loc := time.UTC
			if a.Zone != "" {
				zone, err := time.LoadLocation(a.Zone)
				if err != nil {
					return r, err
				}
				loc = zone
			}
			date := now.In(loc)
			start := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, loc)
			var count int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM mira_bot_runs WHERE automation_id=$1 AND created_at>=$2 AND created_at<$3
     AND status NOT IN ('skipped_overlap','skipped_offline') AND NOT(status='cancelled' AND detail='daily_limit')`, a.ID, start, start.AddDate(0, 0, 1)).Scan(&count); err != nil {
				return r, err
			}
			if count >= a.MaxDaily {
				if kind == "manual" || source != "system" {
					return r, botError(409, "Daily run limit reached")
				}
				r.Status = "cancelled"
				r.Detail = "daily_limit"
			}
		}
		if r.Status == "" {
			if snapshot.Check != nil {
				r.Status = "prechecking"
			} else {
				r.Status = "queued"
			}
		}
	}
	meta := map[string]any{"name": a.Name}
	if r.Status == "prechecking" {
		meta["execution"] = snapshot
	} else if r.Status != "queued" {
		r.Finished = &now
	}
	if skip {
		meta["skipPrecheck"] = true
	}
	_, err := tx.Exec(ctx, `INSERT INTO mira_bot_runs(id,bot_id,automation_id,scheduled_for,trigger_kind,status,engine,source,config_snapshot,created_at,finished_at,detail)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, r.ID, b.ID, a.ID, r.Scheduled, kind, r.Status, r.Engine, source, meta, now, r.Finished, r.Detail)
	if err != nil {
		return r, err
	}
	if r.Status == "queued" {
		if err = s.dispatchBotRun(ctx, tx, a, r, snapshot); err != nil {
			return r, err
		}
	}
	return scanBotRun(tx.QueryRow(ctx, "SELECT "+botRunCols+" FROM mira_bot_runs WHERE id=$1", r.ID))
}

func (s *Server) dispatchBotRun(ctx context.Context, tx pgx.Tx, a botAutomation, r botRun, snapshot automationSnapshot) error {
	// Only standard collaboration payloads leave this boundary, after exit 0.
	out := ""
	if snapshot.Check != nil && snapshot.Check.PassStdout {
		out = snapshot.Stdout
	}
	text := fmt.Sprintf("[Mira Automation · %s · scheduled_for=%s · run=%s]\n%s", a.Name, r.Scheduled.UTC().Format(time.RFC3339Nano), r.ID, strings.ReplaceAll(snapshot.Prompt, "{{precheck_output}}", out))
	digest := sha256.Sum256([]byte(text))
	op := botOperation{ID: r.ID, Source: r.Source, Digest: digest[:]}
	err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
		if a.Sticky == "" {
			return s.createBotConversation(ctx, inner, snapshot.Target, op, collaborationInput{RequestID: r.ID, Message: text},
				botBinding{Role: "automation", AutomationID: a.ID, RunID: r.ID})
		}
		ep, e := conversationEndpointFrom(ctx, inner, a.Sticky)
		if e != nil {
			return e
		}
		if ep.Engine != r.Engine || ep.NodeID != snapshot.Target.DefaultAgent.NodeID {
			return botError(409, "Automation target changed")
		}
		// Bind the latest run before the worker can start the continuation.
		tag, e := inner.Exec(ctx, `UPDATE mira_bot_conversations SET run_id=$1,quiet=false WHERE conversation_id=$2 AND automation_id=$3 AND archived_at IS NULL`, r.ID, a.Sticky, a.ID)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return botError(409, "Automation conversation unavailable")
		}
		return sendBotMessage(ctx, inner, op, a.Sticky, text)
	})
	if err != nil {
		var typed *HTTPError
		if !errors.As(err, &typed) {
			return err
		}
		return s.finishBotRun(ctx, tx, a, r, "failed", "Could not queue the automation. Check the execution target and template.")
	}
	_, err = tx.Exec(ctx, `UPDATE mira_bot_runs SET status='queued',collaboration_request_id=id,conversation_id=nullif($2,'')::uuid,
  config_snapshot=config_snapshot-'execution',updated_at=now() WHERE id=$1`, r.ID, a.Sticky)
	return err
}

// Coalesce by retaining exactly one offline occurrence at the head. Its first
// skipped record owns the scheduled key. When connectivity returns we make
// one linked rerun with the original clock time and advance in the same commit.
func (s *Server) dueAutomation(ctx context.Context, tx pgx.Tx, id, botID string, now time.Time, online func(string) bool) error {
	b, err := getBot(ctx, tx, botID, true)
	if err != nil || b.Status != "active" {
		return err
	}
	a, err := getAutomation(ctx, tx, id, true)
	if err != nil {
		return err
	}
	if !a.Enabled || a.Next == nil || a.Next.After(now) {
		return nil
	}
	next, err := a.nextAfter(now)
	if err != nil {
		return err
	}
	enabled := next != nil
	reason := ""
	if !enabled {
		reason = "once_finished"
	}
	if a.Missed != "skip" || now.Sub(*a.Next) <= 30*time.Second {
		var previous string
		err = tx.QueryRow(ctx, `SELECT status FROM mira_bot_runs WHERE automation_id=$1 AND scheduled_for=$2
  AND (trigger_kind='scheduled' OR trigger_kind='rerun' AND source='system') ORDER BY created_at DESC,id DESC LIMIT 1`, id, a.Next).Scan(&previous)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		kind := "scheduled"
		if previous == "skipped_offline" && a.Missed == "coalesce_one" {
			kind = "rerun"
			node := a.target(b).DefaultAgent.NodeID
			if a.Sticky != "" {
				ep, e := conversationEndpointFrom(ctx, tx, a.Sticky)
				if e != nil {
					return e
				}
				node = ep.NodeID
			}
			if !online(node) {
				return nil
			}
		}
		if previous == "" || kind == "rerun" {
			r, e := s.queueAutomation(ctx, tx, b, a, kind, a.Next, false, "system", now, online)
			if e != nil {
				return e
			}
			if r.Status == "skipped_offline" && a.Missed == "coalesce_one" {
				return nil
			}
		}
	} else if !enabled {
		reason = "missed"
	}
	_, err = tx.Exec(ctx, `UPDATE mira_bot_automations SET next_run_at=$2,enabled=$3,paused_reason=$4,updated_at=now(),updated_source='system',
 revision=revision+CASE WHEN $3 THEN 0 ELSE 1 END WHERE id=$1 AND enabled`, a.ID, next, enabled, reason)
	return err
}
