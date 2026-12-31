package miraserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

//go:embed collaboration_prompt.txt
var collaborationPrompt string

const collaborationLimit = 32
const collabPrefix = "/v1/collaboration/"

type originalAttachment struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	MIME  string `json:"mime"`
	Image bool   `json:"image,omitempty"`
}
type originalTask struct {
	Text        string               `json:"text"`
	Attachments []originalAttachment `json:"attachments,omitempty"`
}
type collaborationTemplateSpec struct {
	Name    string              `json:"name"`
	Body    string              `json:"body"`
	TopicID string              `json:"topicId,omitempty"`
	Targets []agentPresetTarget `json:"targets,omitempty"`
}
type collaborationInput struct {
	TopicID    string              `json:"topicId,omitempty"`
	RequestID  string              `json:"requestId"`
	Source     string              `json:"sourceId"`
	Target     string              `json:"targetId"`
	Agent      string              `json:"agent"`
	Cwd        string              `json:"cwd"`
	Message    string              `json:"message"`
	Notify     bool                `json:"notify"`
	RequestIDs []string            `json:"requestIds,omitempty"`
	Template   string              `json:"template,omitempty"`
	Preset     string              `json:"preset,omitempty"`
	Team       []string            `json:"team,omitempty"`
	Targets    []agentPresetTarget `json:"targets,omitempty"`
}
type collaborationAgent struct {
	agentPresetTarget
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}
type collaborationPayload struct {
	ExpectedTurn string                     `json:"expectedTurnId,omitempty"`
	Bot          *botSnapshot               `json:"bot,omitempty"`
	Attachments  []originalAttachment       `json:"attachments,omitempty"`
	Agent        agentPresetTarget          `json:"agent"`
	Cwd          string                     `json:"cwd"`
	Text         string                     `json:"text"`
	Template     *collaborationTemplateSpec `json:"template,omitempty"`
}
type conversationEndpoint struct {
	agentPresetTarget
	Cwd  string
	Busy bool
	Turn string
}
type collaborationReceipt struct {
	ID        string `json:"requestId"`
	Root      string `json:"rootId"`
	TopicID   string `json:"topicId,omitempty"`
	Source    string `json:"sourceId,omitempty"`
	Target    string `json:"targetId"`
	Kind      string `json:"kind"`
	Engine    string `json:"engine"`
	Turn      string `json:"turnId,omitempty"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	Remaining *int   `json:"remainingCreates,omitempty"`
}

func collabError(status int, msg string) error {
	return &HTTPError{Status: status, Code: "collaboration", Message: msg}
}
func (s *Server) conversationEndpoint(ctx context.Context, id string) (conversationEndpoint, error) {
	return conversationEndpointFrom(ctx, s.pool, id)
}

func conversationEndpointFrom(ctx context.Context, db foundation.DBTX, id string) (conversationEndpoint, error) {
	var ep conversationEndpoint
	if !claudeUUID(id) {
		return ep, collabError(400, "Invalid conversation UUID")
	}
	err := db.QueryRow(ctx, `SELECT 'claude',node_id::text,coalesce(node_account_id::text,''),cwd,model,effort,active_turn IS NOT NULL,coalesce(active_turn::text,'')
 FROM mira_claude_sessions WHERE session_id=$1::uuid AND NOT archived
 UNION ALL SELECT 'antigravity',node_id::text,account_id::text,cwd,model,effort,active_turn IS NOT NULL,coalesce(active_turn::text,'')
 FROM mira_agy_sessions WHERE id=$1::uuid AND NOT archived
 UNION ALL SELECT 'codex',coalesce(a.node_id::text,n.node_id::text,''),coalesce(r.node_account_id::text,''),coalesce(p.cwd,''),'','',
 coalesce(r.state<>'idle',false),coalesce(r.turn_id,'')
 FROM codex_thread_projections p
 LEFT JOIN mira_codex_execution_routes r ON r.store_id=p.store_id AND r.thread_id=p.thread_id AND r.generation=p.active_generation
 LEFT JOIN mira_node_codex_accounts a ON a.node_account_id=r.node_account_id
 LEFT JOIN mira_codex_thread_runtimes n ON n.store_id=p.store_id AND n.thread_id=p.thread_id
 WHERE p.store_id='personal' AND p.thread_id=$1::uuid::text AND coalesce(p.parent_thread_id,'')=''
 AND coalesce((SELECT action FROM mira_thread_actions WHERE store_id=p.store_id AND thread_id=p.thread_id ORDER BY action_seq DESC LIMIT 1),'restore') NOT IN ('archive','delete')`, id).Scan(&ep.Engine, &ep.NodeID, &ep.NodeAccountID, &ep.Cwd, &ep.Model, &ep.Effort, &ep.Busy, &ep.Turn)
	if errors.Is(err, pgx.ErrNoRows) {
		return ep, collabError(404, "Choose an active Mira main conversation")
	}
	return ep, err
}

// A send temporarily carries its originating run into an existing conversation.
// It never rewrites that conversation's creation edge.
func (s *Server) collaborationRoot(ctx context.Context, id string, ep conversationEndpoint) (string, string, error) {
	if id == "" {
		return "", "", nil
	}
	var root, parent string
	err := s.pool.QueryRow(ctx, `SELECT coalesce(
 (SELECT root_id FROM mira_collaboration_requests WHERE target_id=$1 AND $2 AND kind<>'steer' AND
 status IN ('running','dispatching') AND (turn_id=$3 OR (engine<>'codex' AND id::text=$3)) ORDER BY created_at DESC LIMIT 1),
 (SELECT root_id FROM mira_collaboration_requests WHERE target_id=$1 AND kind='create' AND source_id IS NOT NULL),$1::uuid)::text,
 coalesce((SELECT source_id::text FROM mira_collaboration_requests WHERE target_id=$1 AND kind='create'),'')`, id, ep.Busy, ep.Turn).Scan(&root, &parent)
	return root, parent, err
}

func numberedAgents(selected []agentPresetTarget) []collaborationAgent {
	result := make([]collaborationAgent, len(selected))
	for i, a := range selected {
		result[i] = collaborationAgent{agentPresetTarget: a, ID: fmt.Sprintf("a%d", i+1)}
	}
	return result
}

func (s *Server) collaborationAgents(ctx context.Context, root string) ([]collaborationAgent, error) {
	var selected []agentPresetTarget
	if root != "" {
		err := s.pool.QueryRow(ctx, "SELECT targets FROM mira_collaboration_runs WHERE root_id=$1", root).Scan(&selected)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	if len(selected) > 0 {
		return numberedAgents(selected), nil
	}
	result := []collaborationAgent{}
	rows, err := s.pool.Query(ctx, `SELECT t.* FROM (
 SELECT 'codex' AS engine,b.node_id::text,b.node_account_id::text AS binding,a.name
 FROM mira_node_codex_accounts b JOIN mira_codex_accounts a USING(account_id) WHERE b.enabled AND b.deleted_at IS NULL
 UNION ALL SELECT 'claude',node_id::text,node_account_id::text,name FROM mira_claude_accounts WHERE enabled AND configured AND deleted_at IS NULL
 UNION ALL SELECT 'antigravity',node_id::text,node_account_id::text,name FROM mira_agy_accounts WHERE enabled AND configured AND deleted_at IS NULL
 ) t JOIN codex_nodes n ON n.node_id=t.node_id::uuid WHERE n.approval_status='approved' ORDER BY engine,name,binding`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a collaborationAgent
		if err = rows.Scan(&a.Engine, &a.NodeID, &a.NodeAccountID, &a.Name); err != nil {
			return nil, err
		}
		a.ID = a.NodeAccountID
		result = append(result, a)
	}
	return result, rows.Err()
}

func (s *Server) routeCollaboration(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	op := strings.TrimPrefix(r.URL.Path, collabPrefix)
	scope := "node"
	adminHandler := false
	switch op {
	case "wake", "targets":
		scope = "trusted"
	case "templates":
		adminHandler = true
		if r.Method == http.MethodGet {
			scope = "trusted"
		} else {
			scope = "admin"
		}
	case "configure", "overview", "control", "render", "parents", "activity":
		scope = "admin"
		adminHandler = true
	}
	p, err := s.authorize(ctx, w, r, scope, authOptions{ClientType: "cli", CSRF: true})
	if err != nil || p == nil {
		return err
	}
	if op == "wake" {
		return s.routeWake(ctx, w, r, p.NodeID)
	}
	if op == "targets" {
		return s.updateCollaborationTargets(ctx, w, r, p.NodeID)
	}
	if adminHandler {
		return s.collaborationAdmin(ctx, w, r, op)
	}
	var in collaborationInput
	switch {
	case r.Method == "GET" && (op == "self" || op == "agents"):
		in.Source = r.URL.Query().Get("sourceId")
	case r.Method == "POST" && (op == "create" || op == "send" || op == "steer" || op == "wait" || op == "cancel"):
		if err := foundation.ReadJSON(r, &in, 8<<20); err != nil {
			return err
		}
	default:
		return collabError(404, "Unknown collaboration operation")
	}
	if op == "wait" || op == "cancel" {
		return s.collaborationStatus(ctx, w, p.NodeID, op, in)
	}
	var ep conversationEndpoint
	if in.Source != "" {
		in.Source = strings.ToLower(in.Source)
		ep, err = s.conversationEndpoint(ctx, in.Source)
		if err != nil {
			return err
		}
		if ep.NodeID != p.NodeID {
			return collabError(403, "Conversation is not running on this Node")
		}
	}
	root, parent, err := s.collaborationRoot(ctx, in.Source, ep)
	if err != nil {
		return err
	}
	if op == "self" {
		return writeJSON(w, 200, map[string]any{"threadId": in.Source, "engine": ep.Engine, "parentId": parent, "rootId": root})
	}
	if op == "agents" {
		agents, err := s.collaborationAgents(ctx, root)
		if err != nil {
			return err
		}
		return writeJSON(w, 200, map[string]any{"data": agents})
	}
	if in.TopicID != "" {
		if op != "create" || root == "" || in.Source != root || in.Message != "" || in.RequestID != "" || in.Agent == "" {
			return collabError(400, "Use --original only from the host with a selected slot")
		}
		topicID, err := uuid.Parse(in.TopicID)
		if err != nil || !claudeUUID(in.TopicID) {
			return collabError(400, "Invalid topic UUID")
		}
		in.TopicID = topicID.String()
		// One stable request per template activation and slot, including two slots
		// using the same account. A lost reply cannot start another conversation.
		in.RequestID = uuid.NewSHA1(topicID, []byte(in.Agent)).String()
	}
	if !claudeUUID(in.RequestID) || in.TopicID == "" && strings.TrimSpace(in.Message) == "" || len(in.Message) > 4<<20 || strings.ContainsRune(in.Message, 0) || in.Notify && in.Source == "" {
		return collabError(400, "A request UUID, valid message and notification destination are required")
	}
	in.RequestID = strings.ToLower(in.RequestID)
	if root == "" {
		root = in.RequestID
	}
	raw, _ := json.Marshal(in)
	digest := sha256.Sum256(append([]byte(op), raw...))
	if err := s.queueCollaboration(ctx, op, p.NodeID, root, ep, in, digest[:]); err != nil {
		return err
	}
	// A cold runtime can take longer than the CLI HTTP timeout. The CLI repeats
	// this same operation UUID/body until the create receipt contains the ID.
	deadline := time.Now().Add(4 * time.Second)
	for {
		v, err := s.collaborationReceipt(ctx, in.RequestID, p.NodeID, op == "create")
		if err != nil {
			return err
		}
		if op != "create" || v.Target != "" || !v.pending() || time.Now().After(deadline) {
			return writeJSON(w, 200, v)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (s *Server) queueCollaboration(ctx context.Context, op, caller, root string, source conversationEndpoint, in collaborationInput, digest []byte) error {
	var old []byte
	err := s.pool.QueryRow(ctx, "SELECT digest FROM mira_collaboration_requests WHERE id=$1 AND caller_node=$2", in.RequestID, caller).Scan(&old)
	if err == nil {
		if !bytes.Equal(old, digest) {
			return collabError(409, "Request ID already used with other input")
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	body := collaborationPayload{Text: in.Message, Cwd: in.Cwd}
	if op == "create" {
		if in.Target != "" || in.Agent == "" {
			return collabError(400, "Choose an agent from mira agent list")
		}
		var agents []collaborationAgent
		if in.TopicID != "" {
			// Slot names are local to a single submission. Never resolve a delayed
			// create against the host's latest list or the account catalog.
			var selected []agentPresetTarget
			var cwd string
			err = s.pool.QueryRow(ctx, "SELECT targets,cwd FROM mira_collaboration_topics WHERE root_id=$1 AND topic_id=$2", root, in.TopicID).Scan(&selected, &cwd)
			if errors.Is(err, pgx.ErrNoRows) || err == nil && len(selected) == 0 {
				return collabError(409, "Topic unavailable for this host")
			}
			if err != nil {
				return err
			}
			agents = numberedAgents(selected)
			if cwd != "" {
				source.Cwd = cwd
			}
		} else {
			agents, err = s.collaborationAgents(ctx, root)
			if err != nil {
				return err
			}
		}
		for _, a := range agents {
			if a.ID != in.Agent && (in.TopicID != "" || !strings.EqualFold(a.Name, in.Agent) && a.Engine != in.Agent) {
				continue
			}
			if body.Agent.Engine != "" {
				return collabError(400, "Ambiguous agent, use its exact ID")
			}
			body.Agent = a.agentPresetTarget
		}
		if body.Agent.Engine == "" {
			return collabError(400, "Unknown agent, use mira agent list")
		}
		if body.Cwd == "" && body.Agent.NodeID == source.NodeID {
			body.Cwd = source.Cwd
		}
		n, e := s.nodes.Get(ctx, body.Agent.NodeID, false)
		if e != nil {
			return e
		}
		if n == nil || n.ApprovalStatus != "approved" {
			return collabError(409, "Choose an approved execution Node")
		}
		if !claudeCwd(body.Cwd, n.Platform) {
			return collabError(400, "Choose an absolute --cwd on the execution Node")
		}
		if in.Template != "" || in.Preset != "" || len(in.Team) > 0 || len(in.Targets) > 0 {
			if in.TopicID != "" {
				return collabError(400, "Cannot combine --original with --template or --team")
			}
			tplName, tplBody, e := s.resolveCollaborationTemplate(ctx, in.Template)
			if e != nil {
				return e
			}
			tplTargets, e := s.resolveCollaborationTargets(ctx, in.Targets, in.Team, in.Preset)
			if e != nil {
				return e
			}
			if tplBody == "" && len(tplTargets) > 0 {
				tplName = "动态协作"
				tplBody = "你可以调用以下 Agent 参与调研与协作：{{selected_agents}}"
			}
			if len(tplTargets) == 0 && strings.Contains(tplBody, "{{selected_agents}}") {
				return collabError(400, "请先选择参与协作的 Agent")
			}
			tplTopicID := ""
			if len(tplTargets) > 0 {
				tplTopicID = uuid.NewString()
			}
			if _, e = renderPrompt(promptConfiguration{
				Name:    tplName,
				Prompt:  tplBody,
				Targets: tplTargets,
				Cwd:     body.Cwd,
				TopicID: tplTopicID,
			}); e != nil {
				return e
			}
			body.Template = &collaborationTemplateSpec{
				Name:    tplName,
				Body:    tplBody,
				TopicID: tplTopicID,
				Targets: tplTargets,
			}
		}
	} else {
		if in.Source != "" && strings.EqualFold(in.Target, in.Source) {
			return collabError(400, "Cannot send to the calling conversation")
		}
		if in.Source != "" && len(in.Message)+len("[Mira Agent · ]\n\n")+len(in.Source) > 4<<20 {
			return collabError(400, "Message with sender exceeds 4 MiB")
		}
		target, err := s.conversationEndpoint(ctx, in.Target)
		if err != nil {
			return err
		}
		if op == "steer" {
			if !target.Busy || target.Turn == "" {
				return collabError(409, "No running turn to steer. Use send without --steer to queue a new turn.")
			}
			body.ExpectedTurn = target.Turn
		}
		body.Agent = target.agentPresetTarget
		body.Cwd = target.Cwd
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = enqueueCollaborationTx(ctx, tx, op, caller, root, source, in, body, digest); err != nil {
		return err
	}
	if op == "steer" {
		// Claim in the insertion transaction. Even a concurrent identical
		// request or a rollback to an older worker cannot queue a new turn.
		tag, err := tx.Exec(ctx, "UPDATE mira_collaboration_requests SET status='dispatching' WHERE id=$1 AND status='queued'", in.RequestID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if err = tx.Commit(ctx); err != nil {
			return err
		}
		dispatch, done := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer done()
		return s.processCollaboration(dispatch, in.RequestID, "dispatching", false)
	}
	return tx.Commit(ctx)
}

// The caller resolves the execution target and owns the transaction. Bot
// bindings and future decision replies must commit with their dispatch.
func enqueueCollaborationTx(ctx context.Context, tx pgx.Tx, op, caller, root string, source conversationEndpoint, in collaborationInput, body collaborationPayload, digest []byte) error {
	var err error
	var old []byte
	if _, err = tx.Exec(ctx, "INSERT INTO mira_collaboration_runs(root_id) VALUES($1) ON CONFLICT DO NOTHING", root); err != nil {
		return err
	}
	var state string
	if err = tx.QueryRow(ctx, "SELECT state FROM mira_collaboration_runs WHERE root_id=$1 FOR UPDATE", root).Scan(&state); err != nil {
		return err
	}
	if state != "active" {
		return collabError(409, "Collaboration "+state)
	}
	if in.TopicID != "" {
		var task originalTask
		err = tx.QueryRow(ctx, `SELECT topic FROM mira_collaboration_topics WHERE root_id=$1 AND topic_id=$2 AND topic IS NOT NULL`, root, in.TopicID).Scan(&task)
		if errors.Is(err, pgx.ErrNoRows) {
			// A concurrent identical delivery may already have consumed the final slot.
			if e := tx.QueryRow(ctx, "SELECT digest FROM mira_collaboration_requests WHERE id=$1 AND caller_node=$2", in.RequestID, caller).Scan(&old); e == nil && bytes.Equal(old, digest) {
				return nil
			}
			return collabError(409, "The original task is unavailable or was already dispatched")
		}
		if err != nil {
			return err
		}
		if len(task.Attachments) > 0 && body.Agent.NodeID != source.NodeID {
			return collabError(409, "Original attachments are on the host Node")
		}
		body.Text, body.Attachments = task.Text, task.Attachments
		if strings.TrimSpace(body.Text) == "" {
			body.Text = "请查看附件。"
		}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	var stored []byte
	if err = tx.QueryRow(ctx, `INSERT INTO mira_collaboration_requests(id,root_id,source_id,target_id,caller_node,engine,kind,digest,payload,notify,topic_id)
 VALUES($1,$2,NULLIF($3,'')::uuid,NULLIF($4,'')::uuid,NULLIF($5,'')::uuid,$6,$7,$8,$9,$10,NULLIF($11,'')::uuid)
 ON CONFLICT(id) DO UPDATE SET id=excluded.id WHERE mira_collaboration_requests.caller_node IS NOT DISTINCT FROM excluded.caller_node RETURNING digest`, in.RequestID, root, in.Source, in.Target, caller, body.Agent.Engine, op, digest, payload, in.Notify, in.TopicID).Scan(&stored); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !bytes.Equal(stored, digest) {
		return collabError(409, "Request ID already used with other input")
	}
	if op == "create" && in.Source != "" {
		// Reserve under the shared root lock before any runtime is contacted.
		var used int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM mira_collaboration_requests WHERE root_id=$1 AND kind='create' AND source_id IS NOT NULL AND (target_id IS NOT NULL OR status NOT IN ('failed','cancelled'))`, root).Scan(&used); err != nil {
			return err
		}
		if used > collaborationLimit {
			return &HTTPError{Status: 409, Code: "conversation_limit", Message: "Conversation creation limit reached (remainingCreates=0)"}
		}
	}
	if in.TopicID != "" {
		// Keep the original only until all participants have a durable queue entry.
		if _, err = tx.Exec(ctx, `UPDATE mira_collaboration_topics SET topic=NULL WHERE root_id=$1 AND topic_id=$2
   AND jsonb_array_length(targets)=(SELECT count(*) FROM mira_collaboration_requests WHERE root_id=$1 AND topic_id=$2)`, root, in.TopicID); err != nil {
			return err
		}
	}
	return nil
}

const receiptColumns = `id::text,root_id::text,coalesce(source_id::text,''),coalesce(target_id::text,''),kind,engine,coalesce(turn_id,''),status,reason,remaining,coalesce(topic_id::text,'')`

func scanReceipt(row pgx.Row) (v collaborationReceipt, err error) {
	err = row.Scan(&v.ID, &v.Root, &v.Source, &v.Target, &v.Kind, &v.Engine, &v.Turn, &v.Status, &v.Reason, &v.Remaining, &v.TopicID)
	return
}
func (v collaborationReceipt) pending() bool {
	return v.Status == "queued" || v.Status == "dispatching" || v.Status == "running"
}
func (s *Server) collaborationReceipt(ctx context.Context, id, caller string, create bool) (collaborationReceipt, error) {
	v, err := scanReceipt(s.pool.QueryRow(ctx, "SELECT "+receiptColumns+" FROM mira_collaboration_requests WHERE id=$1 AND caller_node=$2", id, caller))
	if errors.Is(err, pgx.ErrNoRows) {
		err = collabError(404, "Request not found on this Node")
	}
	if !create {
		v.Remaining = nil
	}
	return v, err
}
func (s *Server) collaborationStatus(ctx context.Context, w http.ResponseWriter, caller, op string, in collaborationInput) error {
	if len(in.RequestIDs) == 0 || len(in.RequestIDs) > 100 || op == "cancel" && len(in.RequestIDs) != 1 {
		return collabError(400, "Invalid request IDs")
	}
	var result []collaborationReceipt
	pending := false
	for _, id := range in.RequestIDs {
		if !claudeUUID(id) {
			return collabError(400, "Invalid request ID")
		}
		if op == "cancel" {
			_, err := s.pool.Exec(ctx, `UPDATE mira_collaboration_requests SET cancel_requested=true,updated_at=now(),
 status=CASE WHEN status='queued' THEN 'cancelled' ELSE status END,
 payload=CASE WHEN status='queued' THEN NULL ELSE payload END WHERE id=$1 AND caller_node=$2 AND status IN ('queued','dispatching','running')`, id, caller)
			if err != nil {
				return err
			}
		}
		v, err := s.collaborationReceipt(ctx, id, caller, false)
		if err != nil {
			return err
		}
		result = append(result, v)
		pending = pending || v.pending()
	}
	// Polling (including a partial multi-request wait) must not consume any
	// subscription. Only the original recipient collecting the final result
	// can acknowledge its own pending notifications.
	if op == "wait" && !pending && in.Source != "" {
		if err := s.acknowledgeCollaboration(ctx, caller, in); err != nil {
			return err
		}
	}
	return writeJSON(w, 200, map[string]any{"pending": pending, "data": result})
}

func (s *Server) acknowledgeCollaboration(ctx context.Context, caller string, in collaborationInput) error {
	ep, err := s.conversationEndpoint(ctx, in.Source)
	if err != nil {
		var typed *HTTPError
		if errors.As(err, &typed) && typed.Status == 404 {
			return nil // Archived callers can still read their receipts.
		}
		return err
	}
	if ep.NodeID != caller {
		return collabError(403, "Conversation is not running on this Node")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Contend on the same subscription as notifyCollaboration. If it won,
	// the next statement's fresh snapshot also sees its committed callback.
	_, err = tx.Exec(ctx, `UPDATE mira_collaboration_requests q SET notify=false
 WHERE id=ANY($1::uuid[]) AND caller_node=$2 AND notify
 AND coalesce(source_id,(SELECT notify_conversation_id FROM mira_bot_conversations WHERE request_id=q.id))=$3`,
		in.RequestIDs, caller, in.Source)
	if err != nil {
		return err
	}
	// Withdraw the body even while the worker is checking for a busy host.
	// Never interrupt a turn that has already crossed the dispatch boundary.
	_, err = tx.Exec(ctx, `UPDATE mira_collaboration_requests SET payload=NULL,updated_at=now(),
 status=CASE WHEN status='queued' THEN 'cancelled' ELSE status END
 WHERE kind='completion' AND origin_request=ANY($1::uuid[]) AND target_id=$2
 AND status IN ('queued','dispatching') AND turn_id IS NULL`, in.RequestIDs, in.Source)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
