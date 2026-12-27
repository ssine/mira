package miraserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Frozen at creation. The current role and identity links are read separately
// by bot self. Context files stay on the Node and are read on demand.
type botSnapshot struct {
	BotID        string            `json:"botId"`
	Slug         string            `json:"slug"`
	Name         string            `json:"name"`
	Revision     int64             `json:"revision"`
	Agent        agentPresetTarget `json:"agent"`
	Cwd          string            `json:"cwd"`
	Instructions string            `json:"instructions"`
	ContextFiles []string          `json:"contextFiles"`
	TemplateID   string            `json:"templateId,omitempty"`
	PresetID     string            `json:"presetId,omitempty"`
}

func (b botSnapshot) prompt() string {
	if b.BotID == "" {
		return ""
	}
	files, _ := json.Marshal(b.ContextFiles)
	return fmt.Sprintf("MIRA_BOT_CONTEXT_V1_BEGIN\nBot: %s (%s, %s)\nCWD: %s\nContext file index (read as needed): %s\n%s\nUse the supplied Mira CLI path with bot self --json for current ownership, bot get %s and bot conversations %s for details. Use bot item list/upsert/work/done to track work, bot ask to request a decision then end the turn, bot decision get to check the answer and bot inbox list to review pending work. Use bot auto list, bot runs and bot stats for automations. For an uneventful automation use bot auto noop or finish with exactly NO_REPLY. Use bot ask --notify push when a decision is needed.\nMIRA_BOT_CONTEXT_V1_END",
		b.Name, b.Slug, b.BotID, b.Cwd, files, b.Instructions, b.BotID, b.BotID)
}

func (s *Server) botSelf(ctx context.Context, w http.ResponseWriter, id, node string) error {
	ep, err := s.conversationEndpoint(ctx, id)
	if err != nil {
		return err
	}
	if node != "" && ep.NodeID != node {
		return botError(403, "Conversation is not running on this Node")
	}
	var result struct {
		BotID          string `json:"botId"`
		Slug           string `json:"slug"`
		Name           string `json:"name"`
		ConversationID string `json:"conversationId"`
		Role           string `json:"role"`
		Engine         string `json:"engine"`
		RunID          string `json:"runId"`
		AutomationID   string `json:"automationId"`
		ItemID         string `json:"itemId"`
	}
	err = s.pool.QueryRow(ctx, `SELECT c.bot_id::text,b.slug,b.name,c.conversation_id::text,c.role,c.engine,
        coalesce(c.run_id::text,''),coalesce(c.automation_id::text,''),coalesce(c.item_id::text,'')
        FROM mira_bot_conversations c JOIN mira_bots b ON b.id=c.bot_id
        WHERE c.conversation_id=$1 AND c.engine=$2 AND c.deleted_at IS NULL`, id, ep.Engine).
		Scan(&result.BotID, &result.Slug, &result.Name, &result.ConversationID, &result.Role, &result.Engine, &result.RunID, &result.AutomationID, &result.ItemID)
	if errors.Is(err, pgx.ErrNoRows) {
		return botError(404, "This conversation has no Bot")
	}
	if err != nil {
		return err
	}
	return writeJSON(w, 200, result)
}

type botConversation struct {
	RequestID      string    `json:"requestId"`
	ConversationID string    `json:"conversationId"`
	Engine         string    `json:"engine"`
	Role           string    `json:"role"`
	Quiet          bool      `json:"quiet"`
	Cwd            string    `json:"cwd"`
	Status         string    `json:"creationStatus"`
	ItemID         string    `json:"itemId,omitempty"`
	AutomationID   string    `json:"automationId,omitempty"`
	RunID          string    `json:"runId,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
}

func (s *Server) listBotConversations(ctx context.Context, w http.ResponseWriter, r *http.Request, botID string) error {
	q := r.URL.Query()
	before := q.Get("before")
	if before != "" && !claudeUUID(before) {
		return botError(400, "Invalid conversation cursor")
	}
	limit := int(boundedQueryInteger(q.Get("limit"), 50, 1, 100))
	rows, err := s.pool.Query(ctx, `SELECT c.request_id::text,coalesce(c.conversation_id::text,''),c.engine,c.role,c.quiet,
        c.config_snapshot->>'cwd',q.status,coalesce(c.item_id::text,''),coalesce(c.automation_id::text,''),coalesce(c.run_id::text,''),c.created_at
        FROM mira_bot_conversations c JOIN mira_collaboration_requests q ON q.id=c.request_id
        WHERE c.bot_id=$1 AND c.archived_at IS NULL AND ($2 OR NOT c.quiet)
        AND ($3='' OR (c.created_at,c.request_id)<(SELECT created_at,request_id FROM mira_bot_conversations WHERE bot_id=$1 AND request_id=nullif($3,'')::uuid))
        ORDER BY c.created_at DESC,c.request_id DESC LIMIT $4`, botID, q.Get("includeQuiet") == "1", before, limit+1)
	if err != nil {
		return err
	}
	data, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c botConversation, err error) {
		err = r.Scan(&c.RequestID, &c.ConversationID, &c.Engine, &c.Role, &c.Quiet, &c.Cwd, &c.Status, &c.ItemID, &c.AutomationID, &c.RunID, &c.CreatedAt)
		return
	})
	if err != nil {
		return err
	}
	next := ""
	if len(data) > limit {
		data = data[:limit]
		next = data[limit-1].RequestID
	}
	return writeJSON(w, 200, map[string]any{"data": data, "nextCursor": next})
}

type botChat struct {
	Role     string `json:"role"`
	NewHome  bool   `json:"newHome"`
	Cwd      string `json:"cwd"`
	Message  string `json:"message"`
	Notify   bool   `json:"notify"`
	SourceID string `json:"sourceId"`
}

func (s *Server) chatBot(ctx context.Context, tx pgx.Tx, b botRecord, op botOperation) (collaborationReceipt, error) {
	var input botChat
	var out collaborationReceipt
	if err := op.decode(&input); err != nil {
		return out, err
	}
	if b.Status == "archived" {
		return out, botError(409, "Unarchive the Bot before chatting")
	}
	if input.Role == "" {
		input.Role = "home"
	}
	if input.Role != "home" && (input.NewHome || input.Role != "side" && input.Role != "task") {
		return out, botError(400, "Choose home, side or task. Only home supports newHome")
	}
	if strings.TrimSpace(input.Message) == "" || len(input.Message) > 4<<20 || strings.ContainsRune(input.Message, 0) {
		return out, botError(400, "Provide a nonempty message of up to 4 MiB")
	}
	if input.Notify {
		source, err := conversationEndpointFrom(ctx, tx, input.SourceID)
		if err != nil {
			return out, err
		}
		if op.NodeID != "" && source.NodeID != op.NodeID {
			return out, botError(403, "Notification destination is on another Node")
		}
	} else if input.SourceID != "" {
		return out, botError(400, "sourceId requires notify")
	}
	in := collaborationInput{RequestID: op.ID, Message: input.Message, Notify: input.Notify}
	if input.Role == "home" {
		// The bot row is locked by the caller. Check for pending rotations as
		// well as initial creation, without hiding the existing Home on failure.
		var pending bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mira_bot_conversations c JOIN mira_collaboration_requests q ON q.id=c.request_id
            WHERE c.bot_id=$1 AND c.role='home' AND c.conversation_id IS NULL AND q.status IN ('queued','dispatching'))`, b.ID).Scan(&pending)
		if err != nil {
			return out, err
		}
		if pending {
			return out, botError(409, "Home creation already pending")
		}
		if !input.NewHome {
			err = tx.QueryRow(ctx, `SELECT conversation_id::text FROM mira_bot_conversations WHERE bot_id=$1 AND role='home'
                AND archived_at IS NULL AND conversation_id IS NOT NULL FOR UPDATE`, b.ID).Scan(&in.Target)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return out, err
			}
		}
	}
	if in.Target != "" {
		ep, err := conversationEndpointFrom(ctx, tx, in.Target)
		if err != nil {
			return out, err
		}
		if input.Cwd != "" && input.Cwd != ep.Cwd {
			return out, botError(409, "Use newHome to change the Home working directory")
		}
		if strings.EqualFold(in.Target, input.SourceID) {
			return out, botError(400, "Cannot send a completion notification to the same conversation")
		}
		in.Source = input.SourceID
		body := collaborationPayload{Text: input.Message, Agent: ep.agentPresetTarget, Cwd: ep.Cwd}
		if err = enqueueCollaborationTx(ctx, tx, "send", op.NodeID, in.Target, conversationEndpoint{}, in, body, op.Digest); err != nil {
			return out, err
		}
	} else {
		if input.Cwd != "" {
			b.Cwd = input.Cwd
		}
		if err := s.createBotConversation(ctx, tx, b, op, in, botBinding{Role: input.Role, NotifyID: input.SourceID}); err != nil {
			return out, err
		}
	}
	return scanReceipt(tx.QueryRow(ctx, "SELECT "+receiptColumns+" FROM mira_collaboration_requests WHERE id=$1", op.ID))
}

// Internal callers can also attach an Item or Automation. Never use the
// initiating conversation as a creation parent or against its creation quota.
type botBinding struct {
	Role, ItemID, AutomationID, RunID, NotifyID string
	Quiet                                       bool
}

func (s *Server) createBotConversation(ctx context.Context, tx pgx.Tx, b botRecord, op botOperation, in collaborationInput, bind botBinding) error {
	if err := s.validateBotAgent(ctx, tx, &b.DefaultAgent, b.Cwd); err != nil {
		return err
	}
	spec, err := botTemplate(ctx, tx, &b)
	if err != nil {
		return err
	}
	snapshot := botSnapshot{BotID: b.ID, Name: b.Name, Slug: b.Slug, Revision: b.Revision, Agent: b.DefaultAgent, Cwd: b.Cwd,
		Instructions: b.Instructions, ContextFiles: b.ContextFiles, TemplateID: b.TemplateID, PresetID: b.PresetID}
	body := collaborationPayload{Text: in.Message, Agent: b.DefaultAgent, Cwd: b.Cwd, Template: spec, Bot: &snapshot}
	in.Source, in.Target = "", ""
	if err = enqueueCollaborationTx(ctx, tx, "create", op.NodeID, in.RequestID, conversationEndpoint{}, in, body, op.Digest); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO mira_bot_conversations(request_id,bot_id,engine,role,config_snapshot,source,notify_conversation_id,quiet,item_id,automation_id,run_id)
        VALUES ($1,$2,$3,$4,$5,$6,nullif($7,'')::uuid,$8,nullif($9,'')::uuid,nullif($10,'')::uuid,nullif($11,'')::uuid)`,
		in.RequestID, b.ID, b.DefaultAgent.Engine, bind.Role, snapshot, op.Source, bind.NotifyID, bind.Quiet, bind.ItemID, bind.AutomationID, bind.RunID)
	return err
}

func bindBotConversation(ctx context.Context, tx pgx.Tx, request, target string) error {
	var bot, role string
	if err := tx.QueryRow(ctx, `SELECT bot_id::text,role FROM mira_bot_conversations WHERE request_id=$1 FOR UPDATE`, request).Scan(&bot, &role); err != nil {
		return err
	}
	if role == "home" {
		if _, err := tx.Exec(ctx, `UPDATE mira_bot_conversations SET role='side' WHERE bot_id=$1 AND role='home'
            AND archived_at IS NULL AND conversation_id IS NOT NULL AND request_id<>$2`, bot, request); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "UPDATE mira_bot_conversations SET conversation_id=$2 WHERE request_id=$1", request, target); err != nil {
		return err
	}
	if role == "automation" {
		// The conversation becomes visible to bot self before the first turn.
		if _, err := tx.Exec(ctx, `UPDATE mira_bot_automations a SET sticky_conversation_id=$2
    FROM mira_bot_conversations c WHERE c.request_id=$1 AND c.automation_id=a.id AND a.mode='reuse'
    AND a.deleted_at IS NULL AND a.sticky_conversation_id IS NULL AND a.paused_reason<>'conversation_unavailable'`, request, target); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE mira_bot_runs r SET conversation_id=$2,engine=c.engine,updated_at=now()
    FROM mira_bot_conversations c WHERE c.request_id=$1 AND c.run_id=r.id`, request, target)
		return err
	}
	if role == "task" {
		_, err := tx.Exec(ctx, `UPDATE mira_bot_items i SET owner_conversation_id=$2,updated_at=now(),revision=revision+1,updated_source=c.source
            FROM mira_bot_conversations c WHERE c.request_id=$1 AND i.id=c.item_id AND i.closed_at IS NULL AND i.owner_conversation_id IS NULL`, request, target)
		return err
	}
	if role == "side" {
		_, err := tx.Exec(ctx, `UPDATE mira_bot_decisions d SET reply_conversation_id=$2,updated_at=now(),updated_source=c.source,
            read_revision=CASE WHEN read_revision=revision THEN revision+1 ELSE read_revision END,revision=revision+1
            FROM mira_bot_conversations c WHERE c.request_id=$1 AND d.reply_request_id=c.request_id`, request, target)
		return err
	}
	return nil
}

// A crash can occur between native creation and binding. Only restore the
// exact creation identified by recoverCollaboration. Never replay its input.
func recoverBotCreations(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT q.id::text,q.root_id::text,q.target_id::text,q.payload
        FROM mira_collaboration_requests q JOIN mira_bot_conversations c ON c.request_id=q.id
        WHERE q.status='dispatching' AND q.target_id IS NOT NULL AND c.conversation_id IS NULL`)
	if err != nil {
		return err
	}
	type pending struct {
		r collaborationReceipt
		b collaborationPayload
	}
	requests, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p pending, err error) {
		err = row.Scan(&p.r.ID, &p.r.Root, &p.r.Target, &p.b)
		return
	})
	if err != nil {
		return err
	}
	for _, p := range requests {
		if err = bindCreationTx(ctx, tx, &p.r, p.b, p.r.Target); err != nil {
			return err
		}
	}
	return nil
}
