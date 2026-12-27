package miraserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

type promptConfiguration struct {
	ID        string              `json:"id,omitempty"`
	Name      string              `json:"name"`
	Prompt    string              `json:"prompt"`
	Revision  int64               `json:"revision,omitempty"`
	ThreadID  string              `json:"threadId,omitempty"`
	SourceID  string              `json:"sourceId,omitempty"`
	Targets   []agentPresetTarget `json:"targets,omitempty"`
	Team      []string            `json:"team,omitempty"`
	Preset    string              `json:"preset,omitempty"`
	Cwd       string              `json:"cwd,omitempty"`
	Action    string              `json:"action,omitempty"`
	TopicID   string              `json:"topicId,omitempty"`
	Topic     *originalTask       `json:"topic,omitempty"`
	ThreadIDs []string            `json:"threadIds,omitempty"`
}

func renderPrompt(c promptConfiguration) (string, error) {
	if strings.TrimSpace(c.Prompt) == "" || strings.ContainsRune(c.Prompt, 0) || len(c.Prompt) > 32768 || len(c.Name) > 256 || strings.ContainsRune(c.Name, 0) {
		return "", collabError(400, "Invalid prompt or template name")
	}
	var agents []string
	for i, a := range c.Targets {
		if !claudeUUID(a.NodeID) {
			return "", collabError(400, "Choose an execution Node")
		}
		agents = append(agents, fmt.Sprintf("a%d (%s %s %s)", i+1, a.Engine, a.Model, a.Effort))
	}
	id := c.ThreadID
	if id == "" {
		id = "(mira conversation self)"
	}
	selectedLabel := strings.Join(agents, ", ")
	if len(agents) == 0 {
		selectedLabel = "（当前未指定协作 Agent，请单 Agent 直接完成）"
	}
	prompt := strings.NewReplacer("{{selected_agents}}", selectedLabel, "{{cwd}}", c.Cwd, "{{current_conversation_id}}", id).Replace(c.Prompt)
	if len(agents) > 0 {
		if c.TopicID != "" {
			prompt += "\n\nMira CLI · 仅供主持人使用\n" +
				"使用上文提供的 Mira CLI 绝对路径。逐个编号执行 conversation create --agent a1 --original " + c.TopicID + " --notify-on-complete，将 a1 换成对应编号。Mira 按课题 ID 直接投递原文和附件引用，重复执行相同命令返回同一请求。可加 --cwd 指定已准备好的绝对路径，默认使用本次课题的工作目录。后续新任务可用 --stdin 输入正文。\n" +
				"用 conversation send <对话ID> --stdin 继续已有对话。create 和 send 可选 --notify-on-complete，订阅后可结束当前回合，待通知唤醒。也可用 conversation wait <请求ID> ... --timeout 30m 主动等待。用 conversation read <对话ID> 阅读成果，conversation cancel <请求ID> 中断指定任务。保留请求 ID，回执不确定时先查状态，不要重复发起任务。"
		} else {
			prompt += "\n\nMira CLI · 仅供主持人使用\n" +
				"使用上文提供的 Mira CLI 绝对路径。当前可用参与者编号见上文（可用 mira agent list 核对最新分组），按需执行 conversation create --agent a1 --cwd <绝对路径> --stdin --notify-on-complete 创建子对话，将 a1 换成对应编号。\n" +
				"用 conversation send <对话ID> --stdin 继续已有对话，用 conversation team --agents <选择器,...> 可随时动态调整参与者组。create 和 send 可选 --notify-on-complete，订阅后可结束当前回合，待通知唤醒。也可用 conversation wait <请求ID> ... --timeout 30m 主动等待。用 conversation read <对话ID> 阅读成果，conversation cancel <请求ID> 中断指定任务。保留请求 ID，回执不确定时先查状态，不要重复发起任务。"
		}
	}
	return prompt, nil
}

func (s *Server) withPrompt(ctx context.Context, id, base string) (string, error) {
	if !claudeUUID(id) {
		return base, nil
	}
	var snapshot *botSnapshot
	var prompt string
	err := s.pool.QueryRow(ctx, `SELECT
        (SELECT config_snapshot FROM mira_bot_conversations WHERE conversation_id=$1 AND deleted_at IS NULL),
        coalesce((SELECT prompt FROM mira_collaboration_runs WHERE root_id=$1 AND state<>'stopped'),'')`, id).Scan(&snapshot, &prompt)
	if err != nil {
		return base, err
	}
	if snapshot != nil && !strings.Contains(base, "MIRA_BOT_CONTEXT_V1_BEGIN") {
		base += "\n\n" + snapshot.prompt()
	}
	if prompt != "" {
		base += "\n\n" + prompt
	}
	return base, nil
}

func (s *Server) collaborationAdmin(ctx context.Context, w http.ResponseWriter, r *http.Request, op string) error {
	if r.Method == "GET" {
		switch op {
		case "activity":
			return s.collaborationActivity(ctx, w)
		case "parents":
			return s.collaborationDirectory(ctx, w, r)
		case "templates":
			data := []promptConfiguration{{ID: "auto", Name: "自动协作", Prompt: collaborationPrompt, Revision: 1}}
			rows, err := s.pool.Query(ctx, "SELECT id::text,name,prompt,revision FROM mira_prompt_templates ORDER BY updated_at DESC")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var t promptConfiguration
				if err = rows.Scan(&t.ID, &t.Name, &t.Prompt, &t.Revision); err != nil {
					return err
				}
				data = append(data, t)
			}
			if err = rows.Err(); err != nil {
				return err
			}
			if id := r.URL.Query().Get("threadId"); claudeUUID(id) {
				snapshot := promptConfiguration{ID: "current"}
				err = s.pool.QueryRow(ctx, `SELECT template_name,template_body,targets FROM mira_collaboration_runs WHERE root_id=$1 AND state<>'stopped' AND template_body<>''`, id).Scan(&snapshot.Name, &snapshot.Prompt, &snapshot.Targets)
				if err == nil {
					data = append([]promptConfiguration{snapshot}, data...)
				} else if !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
			return writeJSON(w, 200, map[string]any{"data": data})
		case "overview":
			return s.collaborationOverview(ctx, w, r.URL.Query().Get("threadId"))
		}
	}
	if r.Method != "POST" {
		return collabError(405, "POST required")
	}
	var c promptConfiguration
	if err := foundation.ReadJSON(r, &c, foundation.DefaultMaxBodyBytes); err != nil {
		return err
	}
	switch op {
	case "parents":
		if len(c.ThreadIDs) > 100 {
			return collabError(400, "Too many IDs")
		}
		for _, id := range c.ThreadIDs {
			if !claudeUUID(id) {
				return collabError(400, "Invalid thread ID")
			}
		}
		rows, err := s.pool.Query(ctx, `SELECT target_id::text,source_id::text FROM mira_collaboration_requests
  WHERE kind='create' AND target_id=ANY($1::uuid[]) AND source_id IS NOT NULL`, c.ThreadIDs)
		if err != nil {
			return err
		}
		defer rows.Close()
		parents := map[string]string{}
		for rows.Next() {
			var target, source string
			if err = rows.Scan(&target, &source); err != nil {
				return err
			}
			parents[target] = source
		}
		if err = rows.Err(); err != nil {
			return err
		}
		return writeJSON(w, 200, map[string]any{"parents": parents})
	case "control":
		return s.controlCollaboration(ctx, w, c)
	case "templates":
		create := c.ID == "" || c.ID == "auto" || c.ID == "current"
		if create {
			if c.Action == "delete" {
				return collabError(400, "Choose a saved template")
			}
			c.ID = uuid.NewString()
		}
		if !claudeUUID(c.ID) {
			return collabError(400, "Invalid template ID")
		}
		if c.Action == "delete" {
			tag, err := s.pool.Exec(ctx, "DELETE FROM mira_prompt_templates WHERE id=$1 AND revision=$2", c.ID, c.Revision)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return collabError(409, "Template changed, reopen it before deleting")
			}
			return writeJSON(w, 200, map[string]bool{"deleted": true})
		}
		if strings.TrimSpace(c.Name) == "" {
			return collabError(400, "Template name required")
		}
		if _, err := renderPrompt(c); err != nil {
			return err
		}
		var err error
		if create {
			err = s.pool.QueryRow(ctx, `INSERT INTO mira_prompt_templates(id,name,prompt) VALUES($1,$2,$3) RETURNING revision`, c.ID, c.Name, c.Prompt).Scan(&c.Revision)
		} else {
			err = s.pool.QueryRow(ctx, `UPDATE mira_prompt_templates SET name=$2,prompt=$3,revision=revision+1,updated_at=now() WHERE id=$1 AND revision=$4 RETURNING revision`, c.ID, c.Name, c.Prompt, c.Revision).Scan(&c.Revision)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return collabError(409, "Template changed, reopen it before saving")
		}
		if err != nil {
			return err
		}
		return writeJSON(w, 200, c)
	case "render", "configure":
		if len(c.Targets) > 0 {
			if !claudeUUID(c.TopicID) {
				return collabError(400, "Topic UUID required for collaboration")
			}
			c.TopicID = strings.ToLower(c.TopicID)
			_, targets, err := validateAgentPreset("collaboration", c.Targets)
			if err != nil {
				return err
			}
			for i := range targets {
				if targets[i].NodeAccountID == "claude-default" {
					targets[i].NodeAccountID = ""
				}
			}
			c.Targets = targets
		} else if c.TopicID != "" || strings.Contains(c.Prompt, "{{selected_agents}}") {
			return collabError(400, "请先选择参与协作的 Agent")
		}
		if len(c.Cwd) > 4096 || strings.ContainsRune(c.Cwd, 0) {
			return collabError(400, "Invalid working directory")
		}
		rendered, err := renderPrompt(c)
		if err != nil {
			return err
		}
		if op == "configure" {
			if !claudeUUID(c.ThreadID) {
				return collabError(400, "Conversation ID required")
			}
			if c.Targets == nil {
				c.Targets = []agentPresetTarget{}
			}
			if (c.TopicID != "") != (c.Topic != nil) {
				return collabError(400, "A topic requires both its ID and original input")
			}
			if c.Topic != nil {
				if len(c.Topic.Text) > 4<<20 || strings.ContainsRune(c.Topic.Text, 0) || strings.TrimSpace(c.Topic.Text) == "" && len(c.Topic.Attachments) == 0 {
					return collabError(400, "Invalid original task")
				}
				for _, a := range c.Topic.Attachments {
					if a.Path == "" || strings.ContainsRune(a.Path, 0) {
						return collabError(400, "Invalid attachment reference")
					}
				}
			}
			if err := s.configureCollaboration(ctx, c, rendered); err != nil {
				return err
			}
		}
		return writeJSON(w, 200, map[string]string{"instructions": rendered})
	}
	return collabError(404, "Unknown collaboration operation")
}

// The current host instructions can change independently of outstanding
// dispatches. Serialize activation, dispatch and stop on the same root row.
func (s *Server) configureCollaboration(ctx context.Context, c promptConfiguration, rendered string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "INSERT INTO mira_collaboration_runs(root_id) VALUES($1) ON CONFLICT DO NOTHING", c.ThreadID); err != nil {
		return err
	}
	var active string
	if err = tx.QueryRow(ctx, "SELECT coalesce(active_topic_id::text,'') FROM mira_collaboration_runs WHERE root_id=$1 FOR UPDATE", c.ThreadID).Scan(&active); err != nil {
		return err
	}
	if c.Topic != nil {
		raw, err := json.Marshal(c)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(raw)
		tag, err := tx.Exec(ctx, `INSERT INTO mira_collaboration_topics(topic_id,root_id,digest,targets,cwd,topic)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(topic_id) DO NOTHING`, c.TopicID, c.ThreadID, digest[:], c.Targets, c.Cwd, c.Topic)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var same bool
			if err = tx.QueryRow(ctx, `SELECT root_id=$2 AND digest=$3 FROM mira_collaboration_topics WHERE topic_id=$1`, c.TopicID, c.ThreadID, digest[:]).Scan(&same); err != nil {
				return err
			}
			if !same || active != c.TopicID {
				return collabError(409, "Topic ID already used. Apply the template again for a new task.")
			}
			// A lost reply must not restore consumed content or resume a pause.
			return nil
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE mira_collaboration_runs SET template_name=$2,prompt=$3,targets=$4,
 template_body=$5,active_topic_id=NULLIF($6,'')::uuid,state='active' WHERE root_id=$1`,
		c.ThreadID, c.Name, rendered, c.Targets, c.Prompt, c.TopicID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Read the pending queue independently of the sidebar's loaded pages. A
// completion reverses the endpoints, so its recipient is the waiting party.
// Follow creation edges only within this run: a send may borrow a conversation
// from another tree without delegating work on behalf of that tree.
func (s *Server) collaborationActivity(ctx context.Context, w http.ResponseWriter) error {
	rows, err := s.pool.Query(ctx, `WITH RECURSIVE waiting(root_id,thread_id) AS (
 SELECT q.root_id,CASE WHEN q.kind='completion' THEN q.target_id ELSE q.source_id END
 FROM mira_collaboration_requests q JOIN mira_collaboration_runs r USING(root_id)
 WHERE r.state<>'stopped' AND (q.status IN ('queued','dispatching','running') OR q.notify)
 UNION
 SELECT w.root_id,c.source_id FROM waiting w JOIN mira_collaboration_requests c
 ON c.root_id=w.root_id AND c.target_id=w.thread_id AND c.kind='create'
 WHERE w.thread_id<>w.root_id AND c.source_id IS NOT NULL
)
SELECT thread_id::text FROM waiting WHERE thread_id IS NOT NULL
UNION SELECT root_id::text FROM waiting WHERE thread_id IS NOT NULL`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"waiting": ids})
}

func (s *Server) collaborationOverview(ctx context.Context, w http.ResponseWriter, id string) error {
	if !claudeUUID(id) {
		return collabError(400, "Conversation ID required")
	}
	// Keep membership independent of the native thread graph and its pagination.
	var root string
	err := s.pool.QueryRow(ctx, `SELECT coalesce((SELECT root_id FROM mira_collaboration_requests WHERE target_id=$1 AND kind='create' AND source_id IS NOT NULL),$1::uuid)::text`, id).Scan(&root)
	if err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+receiptColumns+` FROM (
   (SELECT * FROM mira_collaboration_requests WHERE root_id=$2 AND kind='create')
   UNION ALL
   (SELECT * FROM mira_collaboration_requests WHERE (root_id=$2 OR target_id=$1) AND kind<>'create' ORDER BY created_at DESC LIMIT 500)
 ) requests ORDER BY created_at DESC`, id, root)
	if err != nil {
		return err
	}
	data := []collaborationReceipt{}
	for rows.Next() {
		v, e := scanReceipt(rows)
		if e != nil {
			rows.Close()
			return e
		}
		v.Remaining = nil
		data = append(data, v)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	var name, state string
	var targets []agentPresetTarget
	err = s.pool.QueryRow(ctx, "SELECT template_name,state,targets FROM mira_collaboration_runs WHERE root_id=$1", root).Scan(&name, &state, &targets)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if targets == nil {
		targets = []agentPresetTarget{}
	}
	return writeJSON(w, 200, map[string]any{"rootId": root, "name": name, "state": state, "targets": targets, "collaborative": len(targets) > 0 || len(data) > 0, "data": data})
}

func (s *Server) resolveCollaborationTemplate(ctx context.Context, selector string) (name, body string, err error) {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return "", "", nil
	}
	if strings.EqualFold(selector, "auto") || selector == "自动协作" {
		return "自动协作", collaborationPrompt, nil
	}
	if claudeUUID(selector) {
		err = s.pool.QueryRow(ctx, "SELECT name,prompt FROM mira_prompt_templates WHERE id=$1::uuid", selector).Scan(&name, &body)
	} else {
		err = s.pool.QueryRow(ctx, "SELECT name,prompt FROM mira_prompt_templates WHERE lower(name)=lower($1) ORDER BY updated_at DESC LIMIT 1", selector).Scan(&name, &body)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", collabError(404, "Template not found: "+selector)
	}
	return name, body, err
}

func (s *Server) lookupPresetTargets(ctx context.Context, selector string) ([]agentPresetTarget, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return nil, nil
	}
	var raw []byte
	var err error
	if claudeUUID(selector) {
		err = s.pool.QueryRow(ctx, "SELECT targets FROM mira_agent_presets WHERE preset_id=$1::uuid", selector).Scan(&raw)
	} else {
		err = s.pool.QueryRow(ctx, "SELECT targets FROM mira_agent_presets WHERE lower(name)=lower($1) ORDER BY updated_at DESC LIMIT 1", selector).Scan(&raw)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, collabError(404, "Agent preset not found: "+selector)
	}
	if err != nil {
		return nil, err
	}
	var targets []agentPresetTarget
	if err = json.Unmarshal(raw, &targets); err != nil {
		return nil, err
	}
	return targets, nil
}

func (s *Server) resolveCollaborationTargets(ctx context.Context, explicit []agentPresetTarget, team []string, preset string) ([]agentPresetTarget, error) {
	var raw []agentPresetTarget
	switch {
	case len(explicit) > 0:
		raw = explicit
	case strings.TrimSpace(preset) != "":
		var err error
		raw, err = s.lookupPresetTargets(ctx, preset)
		if err != nil {
			return nil, err
		}
	case len(team) > 0:
		catalog, err := s.collaborationAgents(ctx, "")
		if err != nil {
			return nil, err
		}
		for _, sel := range team {
			sel = strings.TrimSpace(sel)
			if sel == "" {
				continue
			}
			if strings.HasPrefix(strings.ToLower(sel), "preset:") {
				presetTargets, e := s.lookupPresetTargets(ctx, strings.TrimSpace(sel[len("preset:"):]))
				if e != nil {
					return nil, e
				}
				raw = append(raw, presetTargets...)
				continue
			}
			var matched agentPresetTarget
			for _, a := range catalog {
				if a.ID != sel && !strings.EqualFold(a.Name, sel) && !strings.EqualFold(a.Engine, sel) {
					continue
				}
				if matched.Engine != "" {
					return nil, collabError(400, "Ambiguous team agent "+sel+", use its exact ID")
				}
				matched = a.agentPresetTarget
			}
			if matched.Engine == "" {
				return nil, collabError(400, "Unknown team agent: "+sel)
			}
			raw = append(raw, matched)
		}
	default:
		return []agentPresetTarget{}, nil
	}
	cleaned, err := validateTargets(raw, 0)
	if err != nil {
		return nil, err
	}
	for i := range cleaned {
		if !claudeUUID(cleaned[i].NodeID) {
			return nil, collabError(400, "Choose an execution Node for each team agent")
		}
		if cleaned[i].NodeAccountID == "claude-default" {
			cleaned[i].NodeAccountID = ""
		}
	}
	return cleaned, nil
}

// Dynamically adjust the active participant group on a conversation without
// discarding its template or resetting its thread history.
func (s *Server) updateCollaborationTargets(ctx context.Context, w http.ResponseWriter, r *http.Request, callerNode string) error {
	if r.Method != http.MethodPost {
		return collabError(405, "POST required")
	}
	var c promptConfiguration
	if err := foundation.ReadJSON(r, &c, foundation.DefaultMaxBodyBytes); err != nil {
		return err
	}
	threadID := strings.ToLower(strings.TrimSpace(c.ThreadID))
	sourceID := strings.ToLower(strings.TrimSpace(c.SourceID))
	if threadID == "" {
		threadID = sourceID
	}
	if !claudeUUID(threadID) {
		return collabError(400, "Conversation ID required")
	}
	ep, err := s.conversationEndpoint(ctx, threadID)
	if err != nil {
		return err
	}
	if callerNode != "" && sourceID != "" && sourceID == threadID && ep.NodeID != callerNode {
		return collabError(403, "Conversation is not running on this Node")
	}
	root, _, err := s.collaborationRoot(ctx, threadID, ep)
	if err != nil {
		return err
	}
	if root == "" {
		root = threadID
	}
	targets, err := s.resolveCollaborationTargets(ctx, c.Targets, c.Team, c.Preset)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "INSERT INTO mira_collaboration_runs(root_id) VALUES($1) ON CONFLICT DO NOTHING", root); err != nil {
		return err
	}
	var name, body, activeTopic, state string
	if err = tx.QueryRow(ctx, `SELECT template_name,template_body,coalesce(active_topic_id::text,''),state FROM mira_collaboration_runs WHERE root_id=$1 FOR UPDATE`, root).Scan(&name, &body, &activeTopic, &state); err != nil {
		return err
	}
	if state == "stopped" {
		return collabError(409, "Collaboration stopped")
	}
	if strings.TrimSpace(body) == "" {
		if len(targets) > 0 {
			if name == "" {
				name = "动态协作"
			}
			body = "你可以调用以下 Agent 参与调研与协作：{{selected_agents}}"
		}
	}
	rendered := ""
	if strings.TrimSpace(body) != "" {
		rendered, err = renderPrompt(promptConfiguration{
			Name:     name,
			Prompt:   body,
			ThreadID: root,
			Targets:  targets,
			Cwd:      ep.Cwd,
			TopicID:  activeTopic,
		})
		if err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE mira_collaboration_runs SET template_name=$2,prompt=$3,targets=$4,template_body=$5 WHERE root_id=$1`,
		root, name, rendered, targets, body); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{
		"rootId":       root,
		"name":         name,
		"targets":      targets,
		"agents":       numberedAgents(targets),
		"instructions": rendered,
	})
}

func (s *Server) controlCollaboration(ctx context.Context, w http.ResponseWriter, c promptConfiguration) error {
	if !claudeUUID(c.ThreadID) || (c.Action != "active" && c.Action != "paused" && c.Action != "stopped") {
		return collabError(400, "Invalid collaboration control")
	}
	var hostTurn string
	if c.Action == "stopped" {
		if ep, e := s.conversationEndpoint(ctx, c.ThreadID); e == nil && ep.Busy {
			hostTurn = ep.Turn
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var interruptHost bool
	err = tx.QueryRow(ctx, "UPDATE mira_collaboration_runs SET state=$2,active_topic_id=CASE WHEN $2='stopped' THEN NULL ELSE active_topic_id END WHERE root_id=$1 RETURNING jsonb_array_length(targets)>0", c.ThreadID, c.Action).Scan(&interruptHost)
	if errors.Is(err, pgx.ErrNoRows) {
		return collabError(404, "Collaboration not found")
	}
	if err != nil {
		return err
	}
	if c.Action == "stopped" {
		if _, err = tx.Exec(ctx, `UPDATE mira_collaboration_topics SET topic=NULL,targets='[]',cwd='' WHERE root_id=$1`, c.ThreadID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE mira_collaboration_requests SET cancel_requested=true,notify=false,
   status=CASE WHEN status='queued' THEN 'cancelled' ELSE status END,
   payload=CASE WHEN status='queued' THEN NULL ELSE payload END
   WHERE root_id=$1 AND (status IN ('queued','running','dispatching') OR notify)`, c.ThreadID); err != nil {
			return err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	if c.Action == "stopped" && interruptHost && hostTurn != "" {
		if e := s.interruptCollaboration(ctx, collaborationReceipt{Target: c.ThreadID, Turn: hostTurn}); e != nil {
			return e
		}
	}
	return writeJSON(w, 200, map[string]string{"state": c.Action})
}

// The project catalogs cover every root, even when neither end of a creation
// edge is on the first page. Read only navigation metadata for those edges.
// A missing or separately archived parent leaves its child independently visible.
func (s *Server) collaborationDirectory(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	cursor := q.Get("cursor")
	if cursor != "" && !claudeUUID(cursor) {
		return collabError(400, "Invalid directory cursor")
	}
	const limit = 500
	rows, err := s.pool.Query(ctx, `WITH edges AS (
 SELECT target_id,source_id FROM mira_collaboration_requests
 WHERE kind='create' AND source_id IS NOT NULL AND target_id IS NOT NULL
 AND target_id>coalesce(nullif($1,'')::uuid,'00000000-0000-0000-0000-000000000000'::uuid)
 ORDER BY target_id LIMIT $2
), ids AS (
 SELECT target_id AS id FROM edges UNION SELECT source_id FROM edges
), visible AS (
 SELECT i.id,'claude' AS engine,c.node_id::text AS node_id,c.cwd FROM ids i
 JOIN mira_claude_sessions c ON c.session_id=i.id WHERE c.archived=$3
 UNION ALL SELECT i.id,'antigravity',a.node_id::text,a.cwd FROM ids i
 JOIN mira_agy_sessions a ON a.id=i.id WHERE a.archived=$3
 UNION ALL SELECT i.id,'codex',coalesce(r.node_id::text,''),coalesce(p.cwd,'') FROM ids i
 JOIN codex_thread_projections p ON p.store_id='personal' AND p.thread_id=i.id::text
 LEFT JOIN mira_codex_thread_runtimes r ON r.store_id=p.store_id AND r.thread_id=p.thread_id
 LEFT JOIN LATERAL (SELECT action FROM mira_thread_actions WHERE store_id=p.store_id AND thread_id=p.thread_id ORDER BY action_seq DESC LIMIT 1) t ON true
 WHERE coalesce(p.parent_thread_id,'')='' AND coalesce(t.action,'')<>'delete' AND coalesce(t.action='archive',false)=$3
)
SELECT e.target_id::text,e.source_id::text,coalesce(c.engine,''),coalesce(p.engine,''),coalesce(c.node_id,''),coalesce(c.cwd,'')
FROM edges e LEFT JOIN visible c ON c.id=e.target_id LEFT JOIN visible p ON p.id=e.source_id ORDER BY e.target_id`, cursor, limit, q.Get("archived") == "1")
	if err != nil {
		return err
	}
	defer rows.Close()
	type edge struct {
		ThreadID      string `json:"threadId"`
		ParentID      string `json:"parentId"`
		Engine        string `json:"engine"`
		ParentEngine  string `json:"parentEngine"`
		RuntimeNodeID string `json:"runtimeNodeId"`
		Cwd           string `json:"cwd"`
	}
	data := []edge{}
	var next string
	for n := 1; rows.Next(); n++ {
		var e edge
		if err := rows.Scan(&e.ThreadID, &e.ParentID, &e.Engine, &e.ParentEngine, &e.RuntimeNodeID, &e.Cwd); err != nil {
			return err
		}
		if n == limit {
			next = e.ThreadID
		}
		if e.Engine != "" && e.ParentEngine != "" {
			data = append(data, e)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"data": data, "nextCursor": next})
}
