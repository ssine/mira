package miraserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/channel"
	"github.com/ssine/mira/node/internal/miraserver/nodes"
)

// A session is bound before starting its first model turn. In particular, a CLI
// call made by that very first turn can already resolve its parent and shared run.
func (s *Server) bindCreation(ctx context.Context, r *collaborationReceipt, b collaborationPayload, target string) error {
	if !claudeUUID(target) {
		return errors.New("invalid created conversation ID")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	bound := *r
	if err = bindCreationTx(ctx, tx, &bound, b, target); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	*r = bound
	return nil
}

// Recovery uses the same binding transaction after finding a committed native
// session without a persisted creation edge.
func bindCreationTx(ctx context.Context, tx pgx.Tx, r *collaborationReceipt, b collaborationPayload, target string) error {
	var err error
	var state string
	if err = tx.QueryRow(ctx, "SELECT state FROM mira_collaboration_runs WHERE root_id=$1 FOR UPDATE", r.Root).Scan(&state); err != nil {
		return err
	}
	newRoot := r.Root
	if b.Bot != nil {
		if err = bindBotConversation(ctx, tx, r.ID, target); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO mira_collaboration_runs(root_id) VALUES($1) ON CONFLICT DO NOTHING", target); err != nil {
			return err
		}
		newRoot = target
	}
	if b.Template != nil {
		targets := b.Template.Targets
		if targets == nil {
			targets = []agentPresetTarget{}
		}
		cfg := promptConfiguration{
			Name:     b.Template.Name,
			Prompt:   b.Template.Body,
			ThreadID: target,
			Targets:  targets,
			Cwd:      b.Cwd,
			TopicID:  b.Template.TopicID,
		}
		rendered, e := renderPrompt(cfg)
		if e != nil {
			return e
		}
		if _, err = tx.Exec(ctx, "INSERT INTO mira_collaboration_runs(root_id) VALUES($1) ON CONFLICT DO NOTHING", target); err != nil {
			return err
		}
		if b.Template.TopicID != "" && len(targets) > 0 {
			topic := &originalTask{Text: b.Text, Attachments: b.Attachments}
			cfg.Topic = topic
			raw, e := json.Marshal(cfg)
			if e != nil {
				return e
			}
			digest := sha256.Sum256(raw)
			if _, err = tx.Exec(ctx, `INSERT INTO mira_collaboration_topics(topic_id,root_id,digest,targets,cwd,topic)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(topic_id) DO NOTHING`, b.Template.TopicID, target, digest[:], targets, b.Cwd, topic); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE mira_collaboration_runs SET template_name=$2,prompt=$3,targets=$4,
 template_body=$5,active_topic_id=NULLIF($6,'')::uuid,state='active' WHERE root_id=$1`,
			target, b.Template.Name, rendered, targets, b.Template.Body, b.Template.TopicID); err != nil {
			return err
		}
		if r.Source == "" {
			newRoot = target
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE mira_collaboration_requests SET target_id=$2,root_id=$5,updated_at=now(),
 remaining=CASE WHEN source_id IS NOT NULL THEN $3::int-(SELECT count(*)::int FROM mira_collaboration_requests
 WHERE root_id=$4 AND kind='create' AND source_id IS NOT NULL AND (target_id IS NOT NULL OR status NOT IN ('failed','cancelled'))) END
 WHERE id=$1 AND status='dispatching'`, r.ID, target, collaborationLimit, r.Root, newRoot)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errCollaborationCancelled
	}
	r.Target = target
	r.Root = newRoot
	return nil
}

func (s *Server) collaborationCodexNode(ctx context.Context, a agentPresetTarget, check func() error) (*nodes.Node, error) {
	for first := true; ; first = false {
		if err := check(); err != nil {
			return nil, err
		}
		n, err := s.nodes.Get(ctx, a.NodeID, false)
		if err != nil {
			return nil, err
		}
		acc, err := nodes.SelectAccount(n, a.NodeAccountID)
		if err != nil {
			return nil, err
		}
		if acc == nil || !s.channel.IsConnected(a.NodeID) {
			return nil, errors.New("Codex account is unavailable")
		}
		n = nodes.AccountNode(n, *acc)
		if n.ApprovalStatus != "approved" || n.Capabilities["appServer"] != true {
			return nil, collabError(409, "Choose an approved Codex Node")
		}
		if n.ReportedAppServer["status"] == "running" {
			return n, nil
		}
		if first {
			if !compatibleCodexRuntime(n.Capabilities, n.CodexInstallations, nil) {
				return nil, errors.New("no compatible Codex runtime")
			}
			res, err := s.setRuntimeDesired(ctx, n, acc, nil, true, "personal")
			if err != nil {
				return nil, err
			}
			if res.Status != 200 {
				return nil, errors.New("cannot start Codex runtime")
			}
		} else if n.ReportedAppServer["status"] == "error" {
			return nil, errors.New("Codex startup failed")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (s *Server) dispatchCollaboration(ctx context.Context, r *collaborationReceipt, b collaborationPayload) (turn string, attempted bool, err error) {
	a := b.Agent
	if r.Target != "" {
		ep, e := s.conversationEndpoint(ctx, r.Target)
		if e != nil {
			return "", false, e
		}
		if r.Kind == "steer" {
			if !ep.Busy || ep.Turn == "" || ep.Turn != b.ExpectedTurn || ep.NodeID != a.NodeID || ep.NodeAccountID != a.NodeAccountID {
				return "", false, collabError(409, "The selected turn has finished or changed.")
			}
		} else if ep.Busy {
			return "", false, channel.ErrConversationBusy
		}
		if ep.Engine != r.Engine {
			return "", false, errors.New("target engine changed")
		}
		a, b.Cwd = ep.agentPresetTarget, ep.Cwd
	}

	before := func() error {
		var cancelled, approved bool
		var state string
		err := s.pool.QueryRow(ctx, `SELECT cancel_requested OR q.status<>'dispatching' OR (q.kind='completion' AND q.payload IS NULL),state,
  (q.caller_node IS NULL OR EXISTS(SELECT 1 FROM codex_nodes WHERE node_id=q.caller_node AND approval_status='approved'))
  AND EXISTS(SELECT 1 FROM codex_nodes WHERE node_id=NULLIF($2,'')::uuid AND approval_status='approved')
  FROM mira_collaboration_requests q JOIN mira_collaboration_runs USING(root_id) WHERE q.id=$1`, r.ID, a.NodeID).Scan(&cancelled, &state, &approved)
		if err != nil {
			return err
		}
		if cancelled || state == "stopped" {
			return errCollaborationCancelled
		}
		if !approved {
			return collabError(403, "A participating Node is no longer approved")
		}
		if !s.channel.IsConnected(a.NodeID) {
			return errCollaborationOffline
		}
		if state == "paused" {
			return channel.ErrConversationBusy
		}
		return nil
	}
	if err = before(); err != nil {
		return
	}
	text := b.Text
	if (r.Kind == "send" || r.Kind == "steer") && r.Source != "" {
		text = fmt.Sprintf("[Mira Agent · %s]\n\n%s", r.Source, text)
	}
	if r.Kind == "steer" {
		return s.steerCollaboration(ctx, r, a, b.ExpectedTurn, text, before)
	}
	if a.Engine == "codex" {
		target, e := s.collaborationCodexNode(ctx, a, before)
		if e != nil {
			return "", false, e
		}
		start := map[string]any{"cwd": b.Cwd}
		inputs := []any{}
		if len(b.Attachments) > 0 {
			text += "\n\n已附加文件（暂存在当前运行节点）："
			for _, f := range b.Attachments {
				text += fmt.Sprintf("\n- `%s`：`%s`", strings.ReplaceAll(f.Name, "`", "'"), f.Path)
				if f.Image {
					inputs = append(inputs, map[string]any{"type": "localImage", "path": f.Path})
				}
			}
		}
		params := map[string]any{"input": append([]any{map[string]any{"type": "text", "text": text, "text_elements": []any{}}}, inputs...)}
		if r.Target == "" {
			start["threadSource"] = "user"
			start["miraRequestId"] = r.ID
			if a.Model != "" {
				start["model"] = a.Model
				params["model"] = a.Model
			}
			if a.Effort != "" {
				start["config"] = map[string]any{"model_reasoning_effort": a.Effort}
				params["effort"] = a.Effort
			}
			if a.Fast {
				start["serviceTier"] = "priority"
				params["serviceTier"] = "priority"
			}
			if b.Template != nil {
				if rendered, e := renderPrompt(promptConfiguration{
					Name:    b.Template.Name,
					Prompt:  b.Template.Body,
					Targets: b.Template.Targets,
					Cwd:     b.Cwd,
					TopicID: b.Template.TopicID,
				}); e == nil && rendered != "" {
					start["developerInstructions"] = rendered
				}
			}
			if b.Bot != nil {
				extra, _ := start["developerInstructions"].(string)
				start["developerInstructions"] = strings.TrimSpace(b.Bot.prompt() + "\n\n" + extra)
			}
		} else {
			var raw []byte
			e = s.pool.QueryRow(ctx, `SELECT e.payload FROM codex_thread_projections p JOIN codex_thread_events e ON
     e.store_id=p.store_id AND e.thread_id=p.thread_id AND e.generation=p.active_generation
     WHERE p.store_id='personal' AND p.thread_id=$1 AND e.payload->>'type'='turn_context' ORDER BY e.item_seq DESC LIMIT 1`, r.Target).Scan(&raw)
			if e == nil {
				start, e = channel.RecoveryResumeSettings(raw)
				if e != nil {
					return "", false, e
				}
			} else if !errors.Is(e, pgx.ErrNoRows) {
				return "", false, e
			}
		}
		if err = before(); err != nil {
			return
		}
		turn, err = s.channel.CollaborationTurn(ctx, target, r.Target, r.ID, start, params, func() { attempted = true }, func(id string) error {
			if e := s.bindCreation(ctx, r, b, id); e != nil {
				return e
			}
			attempted = false
			return nil
		}, func() error {
			if e := before(); e != nil {
				return e
			}
			attempted = true
			return nil
		})
		return
	}
	action := "prepare"
	for {
		if err = before(); err != nil {
			return
		}
		status, e := s.channel.Invoke(ctx, a.NodeID, a.Engine, map[string]any{"action": action}, 30*time.Second)
		if e != nil {
			return "", false, e
		}
		state, _ := status.(map[string]any)
		if state["status"] == "ready" {
			break
		}
		if state["status"] != "preparing" {
			return "", false, errors.New("runtime preparation failed")
		}
		action = "status"
		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if err = before(); err != nil {
		return
	}
	args := map[string]any{"requestId": r.ID, "nodeId": a.NodeID, "nodeAccountId": a.NodeAccountID, "cwd": b.Cwd, "model": a.Model, "effort": a.Effort}
	ignore := func(any) error { return nil }
	if r.Target == "" {
		args["title"] = truncate(strings.TrimSpace(b.Text), 100)
		id := r.ID
		if a.Engine == "claude" {
			session, e := s.createClaudeSession(ctx, args)
			if e != nil {
				return "", false, e
			}
			id = session.ID
		} else if err = s.createAgySession(ctx, args, strings.TrimSpace(b.Text) != "", ignore); err != nil {
			return
		}
		if err = s.bindCreation(ctx, r, b, id); err != nil {
			return "", true, err
		}
		delete(args, "title")
	}
	if err = before(); err != nil {
		return
	}
	args["text"] = text
	if len(b.Attachments) > 0 {
		args["attachments"] = b.Attachments
	}
	if a.Engine == "claude" {
		session, e := scanClaude(s.pool.QueryRow(ctx, "SELECT "+claudeColumns+" FROM mira_claude_sessions WHERE session_id=$1", r.Target))
		if e != nil {
			return "", false, e
		}
		if a.Fast {
			args["fastMode"] = true
		}
		err = s.startClaudeSession(ctx, args, session, ignore)
	} else {
		err = s.startAgySession(ctx, args, r.Target, ignore)
	}
	if err != nil {
		// A timeout after native reservation still owns a durable turn. Reconcile
		// that particular turn instead of replaying input or steering another one.
		var exists bool
		e := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_claude_turns WHERE session_id=$1 AND turn_id=$2 UNION ALL SELECT 1 FROM mira_agy_turns WHERE session_id=$1 AND id=$2)`, r.Target, r.ID).Scan(&exists)
		if e != nil {
			return "", true, e
		}
		if !exists {
			if ep, e := s.conversationEndpoint(ctx, r.Target); e == nil && ep.Busy {
				return "", false, channel.ErrConversationBusy
			}
			return "", false, err
		}
	}
	return r.ID, true, nil
}

func (s *Server) steerCollaboration(ctx context.Context, r *collaborationReceipt, a agentPresetTarget, expected, text string, before func() error) (string, bool, error) {
	n, err := s.nodes.Get(ctx, a.NodeID, false)
	if err != nil {
		return "", false, err
	}
	if n == nil || n.ApprovalStatus != "approved" {
		return "", false, collabError(403, "Execution Node unavailable")
	}
	var result any
	switch a.Engine {
	case "codex":
		// Never start a runtime for a steer. Use the account and instance
		// already owning this exact turn, even if the default has changed.
		var runtime string
		err = s.pool.QueryRow(ctx, `SELECT runtime_id FROM mira_codex_execution_routes
 WHERE store_id='personal' AND thread_id=$1 AND node_account_id=$2 AND state='running' AND turn_id=$3`,
			r.Target, a.NodeAccountID, expected).Scan(&runtime)
		if err != nil {
			return "", false, err
		}
		acc, err := nodes.SelectAccount(n, a.NodeAccountID)
		if err != nil || acc == nil || runtime == "" || acc.Reported["runtimeId"] != runtime || acc.Reported["status"] != "running" || n.Capabilities["appServer"] != true {
			return "", false, collabError(409, "The owning Codex runtime is unavailable.")
		}
		attempted := false
		turn, err := s.channel.CollaborationSteer(ctx, nodes.AccountNode(n, *acc), r.Target, expected, text, func() error {
			if err := before(); err != nil {
				return err
			}
			attempted = true
			return nil
		})
		if errors.Is(err, channel.ErrSteerRejected) {
			return "", false, collabError(409, err.Error())
		}
		return turn, attempted, err
	case "claude":
		if n.Capabilities["claudeSteerV1"] != true {
			return "", false, collabError(409, "Execution Node does not support Claude steering.")
		}
		if err = before(); err != nil {
			return "", false, err
		}
		result, err = s.channel.Invoke(ctx, a.NodeID, "claude", map[string]any{
			"action": "steer", "turnId": expected, "steerId": r.ID, "text": text,
		}, 30*time.Second)
	case agyEngine:
		var runtime string
		err = s.pool.QueryRow(ctx, `SELECT runtime_id FROM mira_agy_turns
 WHERE id=$1 AND session_id=$2 AND node_id=$3 AND status='running'`, expected, r.Target, a.NodeID).Scan(&runtime)
		if err != nil {
			return "", false, err
		}
		if err = before(); err != nil {
			return "", false, err
		}
		result, err = s.agyInvoke(ctx, a.NodeID, map[string]any{
			"action": "steer", "turn": expected, "runtimeId": runtime, "requestId": r.ID, "text": text,
		})
	default:
		return "", false, collabError(409, "This engine does not support steering.")
	}
	if err != nil {
		return "", true, err
	}
	ack, _ := result.(map[string]any)
	if ack["accepted"] == false {
		return "", false, collabError(409, "The worker rejected the additional input.")
	}
	if ack["accepted"] != true || a.Engine == agyEngine && ack["turnId"] != expected {
		return "", true, errors.New("unconfirmed steer acknowledgement")
	}
	return expected, true, nil
}

func (s *Server) interruptCollaboration(ctx context.Context, v collaborationReceipt) error {
	ep, err := s.conversationEndpoint(ctx, v.Target)
	if err != nil {
		return err
	}
	if !ep.Busy || v.Turn == "" || ep.Turn != v.Turn {
		return nil
	}
	switch ep.Engine {
	case "claude":
		_, err = s.channel.Invoke(ctx, ep.NodeID, "claude", map[string]any{"action": "interrupt", "turnId": v.Turn}, 30*time.Second)
	case agyEngine:
		var runtime string
		if err = s.pool.QueryRow(ctx, "SELECT runtime_id FROM mira_agy_turns WHERE id=$1 AND session_id=$2", v.Turn, v.Target).Scan(&runtime); err != nil {
			return err
		}
		_, err = s.agyInvoke(ctx, ep.NodeID, map[string]any{"action": "interrupt", "turn": v.Turn, "runtimeId": runtime})
	case "codex":
		var runtime string
		if err = s.pool.QueryRow(ctx, "SELECT runtime_id FROM mira_codex_execution_routes WHERE store_id='personal' AND thread_id=$1 AND turn_id=$2", v.Target, v.Turn).Scan(&runtime); err != nil {
			return err
		}
		_, err = s.channel.Accounts().RPC(ctx, ep.NodeID, ep.NodeAccountID, runtime, "turn/interrupt", map[string]any{"threadId": v.Target, "turnId": v.Turn})
	}
	return err
}
