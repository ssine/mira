package miraserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

type itemFields struct {
	Title         string           `json:"title"`
	Summary       string           `json:"summary"`
	DoneMeans     string           `json:"doneMeans"`
	WaitingReason string           `json:"waitingReason"`
	ResultNote    string           `json:"resultNote"`
	State         string           `json:"state"`
	Priority      int32            `json:"priority"`
	OwnerID       string           `json:"ownerConversationId"`
	Tags          []string         `json:"tags"`
	References    []map[string]any `json:"references"`
	SnoozeUntil   string           `json:"snoozeUntil"`
}

type itemOrigin struct {
	BotID    string `json:"botId"`
	SourceID string `json:"sourceConversationId"`
	RunID    string `json:"sourceRunId"`
}

type itemInput struct {
	itemFields
	itemOrigin
	ExternalKey  string `json:"externalKey"`
	SuppressDays int    `json:"suppressDays"`
	Reopen       bool   `json:"reopen"`
}

type botItem struct {
	itemFields
	itemOrigin
	ID                 string          `json:"id"`
	Bot                *botSummary     `json:"bot"`
	ExternalKey        string          `json:"externalKey"`
	Revision           int64           `json:"revision"`
	ReadRevision       int64           `json:"readRevision"`
	UpdatedSource      string          `json:"updatedSource"`
	CreatedAt          time.Time       `json:"createdAt"`
	UpdatedAt          time.Time       `json:"updatedAt"`
	ClosedAt           *time.Time      `json:"closedAt"`
	NeedsYou           bool            `json:"needsYou"`
	Unread             bool            `json:"unread"`
	Bucket             string          `json:"bucket"`
	OpenDecision       json.RawMessage `json:"openDecision"`
	History            []botDecision   `json:"decisionHistory,omitempty"`
	ReplyRequestStatus string          `json:"replyRequestStatus"`
}

func (s *Server) routeBotItems(ctx context.Context, w http.ResponseWriter, r *http.Request, p *foundation.Principal, key, path string) error {
	id, sub, _ := strings.Cut(path, "/")
	if r.Method == "GET" && path == "" {
		return s.listBotItems(ctx, w, r, key, false)
	}
	if r.Method == "POST" && path == "upsert" {
		return s.botWrite(ctx, w, r, p, "bot.item.upsert", func(tx pgx.Tx, op botOperation) (string, any, error) {
			return upsertBotItem(ctx, tx, key, op)
		})
	}
	if !claudeUUID(id) {
		return botError(400, "Provide an Item UUID")
	}
	if r.Method == "GET" && sub == "" {
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		item, err := getBotItem(ctx, tx, id, false)
		if err != nil {
			return err
		}
		item.History, _, err = decisionPage(ctx, tx, "", id, "all", botCursor{}, 20)
		if err != nil {
			return err
		}
		if err = tx.Commit(ctx); err != nil {
			return err
		}
		return writeJSON(w, 200, item)
	}
	if r.Method == "POST" && sub == "decisions" {
		return s.postBotDecision(ctx, w, r, p, id)
	}
	action := "bot.item.update"
	if r.Method == "POST" && sub == "work" {
		action = "bot.item.work"
	} else if r.Method != "PATCH" || sub != "" {
		return botError(405, "Unsupported Item operation")
	}
	return s.botWrite(ctx, w, r, p, action, func(tx pgx.Tx, op botOperation) (string, any, error) {
		item, err := getBotItem(ctx, tx, id, true)
		if err != nil {
			return "", nil, err
		}
		if op.Revision != nil && *op.Revision != item.Revision {
			return "", nil, botError(409, "Item revision changed")
		}
		if sub == "work" {
			receipt, err := s.workBotItem(ctx, tx, item, op)
			return item.BotID, receipt, err
		}
		if len(op.Fields) == 0 {
			return "", nil, botError(400, "Provide Item fields")
		}
		before := item.OwnerID
		if hasBotField(op.Fields, "references") {
			// JSON arrays replace the previous references, including all map keys.
			item.References = nil
		}
		if err = op.decode(&item.itemFields); err != nil {
			return "", nil, err
		}
		saved, err := saveBotItem(ctx, tx, item, before, op.Source)
		return item.BotID, saved, err
	})
}

// Only a verified managed main conversation supplies implicit ownership.
// An ordinary conversation can explicitly assign work to a Bot.
func resolveItemOrigin(ctx context.Context, tx pgx.Tx, op botOperation, key string, o *itemOrigin) error {
	if key != "" && o.BotID != "" && key != o.BotID {
		b, err := getBot(ctx, tx, key, false)
		if err != nil {
			return err
		}
		if o.BotID != b.ID && o.BotID != b.Slug {
			return botError(400, "Conflicting Bot selectors")
		}
	}
	if key == "" {
		key = o.BotID
	}
	if key != "" {
		b, err := getBot(ctx, tx, key, false)
		if err != nil {
			return err
		}
		o.BotID = b.ID
	}
	if o.SourceID != "" {
		ep, err := conversationEndpointFrom(ctx, tx, o.SourceID)
		if err != nil {
			return err
		}
		if op.NodeID != "" && ep.NodeID != op.NodeID {
			return botError(403, "Source conversation is on another Node")
		}
		var owner, run string
		err = tx.QueryRow(ctx, `SELECT c.bot_id::text,coalesce(r.id::text,'') FROM mira_bot_conversations c
 LEFT JOIN mira_bot_runs r ON r.id=c.run_id AND r.status IN ('queued','running')
 WHERE c.conversation_id=$1 AND c.engine=$2 AND c.deleted_at IS NULL`, o.SourceID, ep.Engine).Scan(&owner, &run)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if o.BotID == "" {
			o.BotID = owner
		}
		if o.RunID == "" && o.BotID == owner {
			o.RunID = run
		}
	}
	if o.RunID != "" {
		if !claudeUUID(o.RunID) || o.BotID == "" {
			return botError(400, "Invalid sourceRunId")
		}
		var ok bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM mira_bot_runs WHERE id=$1 AND bot_id=$2)", o.RunID, o.BotID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return botError(400, "Invalid sourceRunId for Bot")
		}
	}
	return nil
}

func newBotItem() botItem {
	return botItem{ID: uuid.NewString(), itemFields: itemFields{State: "planned", Tags: []string{}, References: []map[string]any{}}}
}

// References are opaque metadata for clients. No content is fetched here.
func validBotReferences(refs []map[string]any) bool {
	if len(refs) > 64 {
		return false
	}
	data, err := json.Marshal(refs)
	if err != nil || len(data) > 64<<10 {
		return false
	}
	for _, ref := range refs {
		if len(ref) == 0 {
			return false
		}
		if raw, ok := ref["url"]; ok || ref["type"] == "url" {
			link, _ := raw.(string)
			u, err := url.Parse(link)
			if err != nil || u.Hostname() == "" || u.User != nil || len(link) > 4096 || u.Scheme != "https" && u.Scheme != "http" {
				return false
			}
		}
	}
	return true
}

func upsertBotItem(ctx context.Context, tx pgx.Tx, key string, op botOperation) (string, any, error) {
	in := itemInput{SuppressDays: 14}
	if err := op.decode(&in); err != nil {
		return "", nil, err
	}
	if err := resolveItemOrigin(ctx, tx, op, key, &in.itemOrigin); err != nil {
		return "", nil, err
	}
	in.ExternalKey = strings.TrimSpace(in.ExternalKey)
	if len(in.ExternalKey) > 1024 || strings.ContainsRune(in.ExternalKey, 0) || in.SuppressDays < 0 || in.SuppressDays > 36500 {
		return "", nil, botError(400, "Invalid externalKey or suppressDays")
	}
	item := newBotItem()
	item.itemOrigin, item.ExternalKey = in.itemOrigin, in.ExternalKey
	if in.BotID == "" {
		item.OwnerID = in.SourceID
	}
	if in.ExternalKey != "" {
		// Serialize the missing-row case too. Unbound keys are private to the
		// originating conversation, just like the partial unique index.
		scope := "bot:" + in.BotID
		if in.BotID == "" {
			scope = "conversation:" + strings.ToLower(in.SourceID)
		}
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,68))", scope+":"+in.ExternalKey); err != nil {
			return "", nil, err
		}
		var id string
		err := tx.QueryRow(ctx, `SELECT id::text FROM mira_bot_items WHERE external_key=$1 AND
            (bot_id=nullif($2,'')::uuid OR ($2='' AND bot_id IS NULL AND source_conversation_id IS NOT DISTINCT FROM nullif($3,'')::uuid))
            AND (closed_at IS NULL OR $4 OR (state='cancelled' AND closed_at>=now()-$5::int*interval '1 day'))
            ORDER BY closed_at DESC NULLS FIRST,id LIMIT 1 FOR UPDATE`, in.ExternalKey, in.BotID, in.SourceID, in.Reopen, in.SuppressDays).Scan(&id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", nil, err
		}
		if id != "" {
			item, err = getBotItem(ctx, tx, id, false)
			if err != nil {
				return "", nil, err
			}
			if item.ClosedAt != nil && !in.Reopen {
				return item.BotID, map[string]any{"skipped": true, "reason": "recently_cancelled", "item": item}, nil
			}
			if item.ClosedAt != nil {
				item.State = "planned"
				item.ResultNote = ""
			}
		}
	}
	if op.Revision != nil && *op.Revision != item.Revision {
		return "", nil, botError(409, "Item revision changed")
	}
	before := item.OwnerID
	// Re-apply only the provided editable fields over the retained state.
	merged := itemInput{itemFields: item.itemFields}
	if hasBotField(op.Fields, "references") {
		merged.References = nil
	}
	if err := op.decode(&merged); err != nil {
		return "", nil, err
	}
	item.itemFields = merged.itemFields
	saved, err := saveBotItem(ctx, tx, item, before, op.Source)
	return item.BotID, saved, err
}

func saveBotItem(ctx context.Context, tx pgx.Tx, i botItem, previousOwner, source string) (botItem, error) {
	i.Title = strings.TrimSpace(i.Title)
	if !validBotLabel(i.Title) || !slices.Contains([]string{"suggested", "planned", "working", "waiting", "done", "cancelled"}, i.State) ||
		len(i.Summary) > 65536 || len(i.DoneMeans) > 16384 || len(i.WaitingReason) > 16384 || len(i.ResultNote) > 65536 || len(i.Tags) > 64 || !validBotReferences(i.References) {
		return i, botError(400, "Invalid Item fields")
	}
	for _, tag := range i.Tags {
		if !validBotLabel(tag) {
			return i, botError(400, "Invalid Item tag")
		}
	}
	if i.OwnerID != "" && i.OwnerID != previousOwner {
		if _, err := conversationEndpointFrom(ctx, tx, i.OwnerID); err != nil {
			return i, err
		}
	}
	var snooze *time.Time
	closed := i.State == "done" || i.State == "cancelled"
	if i.SnoozeUntil != "" && !closed {
		t, err := time.Parse(time.RFC3339, i.SnoozeUntil)
		if err != nil {
			return i, botError(400, "snoozeUntil must be RFC3339 or empty")
		}
		snooze = &t
	}
	if closed && i.Revision != 0 {
		if err := retireOpenDecision(ctx, tx, i.ID, "withdrawn", source); err != nil {
			return i, err
		}
	}
	args := []any{i.ID, i.Title, i.Summary, i.State, i.Priority, i.DoneMeans, i.WaitingReason, i.OwnerID, i.Tags, i.References, snooze, i.ResultNote, source, closed}
	sql := `UPDATE mira_bot_items SET title=$2,summary=$3,state=$4,priority=$5,done_means=$6,waiting_reason=$7,
        owner_conversation_id=nullif($8,'')::uuid,tags=$9,references_json=$10,snooze_until=$11,result_note=$12,updated_source=$13,
        closed_at=CASE WHEN $14 THEN coalesce(closed_at,now()) END,revision=revision+1,updated_at=now() WHERE id=$1`
	if i.Revision == 0 {
		args = append(args, i.BotID, i.ExternalKey, i.SourceID, i.RunID)
		sql = `INSERT INTO mira_bot_items(id,title,summary,state,priority,done_means,waiting_reason,owner_conversation_id,tags,references_json,
            snooze_until,result_note,updated_source,closed_at,bot_id,external_key,source_conversation_id,source_run_id)
            VALUES($1,$2,$3,$4,$5,$6,$7,nullif($8,'')::uuid,$9,$10,$11,$12,$13,CASE WHEN $14 THEN now() END,
            nullif($15,'')::uuid,nullif($16,''),nullif($17,'')::uuid,nullif($18,'')::uuid)`
	}
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			return i, botError(409, "An active Item already uses this key")
		}
		return i, err
	}
	return getBotItem(ctx, tx, i.ID, false)
}

func unavailableConversation(err error) bool {
	var e *HTTPError
	return errors.As(err, &e) && e.Status == 404
}

func sendBotMessage(ctx context.Context, tx pgx.Tx, op botOperation, target, text string) error {
	ep, err := conversationEndpointFrom(ctx, tx, target)
	if err != nil {
		return err
	}
	in := collaborationInput{RequestID: op.ID, Target: target, Message: text}
	body := collaborationPayload{Agent: ep.agentPresetTarget, Cwd: ep.Cwd, Text: text}
	return enqueueCollaborationTx(ctx, tx, "send", op.NodeID, target, conversationEndpoint{}, in, body, op.Digest)
}

func (s *Server) workBotItem(ctx context.Context, tx pgx.Tx, i botItem, op botOperation) (collaborationReceipt, error) {
	var in struct {
		Message string `json:"message"`
	}
	var out collaborationReceipt
	if err := op.decode(&in); err != nil {
		return out, err
	}
	if i.ClosedAt != nil {
		return out, botError(409, "Reopen the Item before starting work")
	}
	text := "[Mira Item " + i.ID + "]\n" + i.Title + "\n" + i.Summary + "\n" + in.Message
	if len(text) > 4<<20 || strings.ContainsRune(text, 0) {
		return out, botError(400, "Invalid work message")
	}
	create := i.OwnerID == ""
	if !create {
		err := sendBotMessage(ctx, tx, op, i.OwnerID, text)
		if err != nil && !unavailableConversation(err) {
			return out, err
		}
		create = err != nil
	}
	if create {
		if i.BotID == "" {
			return out, botError(409, "Choose an active owner conversation for this unbound Item")
		}
		var pending bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mira_bot_conversations c JOIN mira_collaboration_requests q ON q.id=c.request_id
            WHERE c.item_id=$1 AND c.role='task' AND c.conversation_id IS NULL AND q.status IN ('queued','dispatching','unknown'))`, i.ID).Scan(&pending)
		if err != nil {
			return out, err
		}
		if pending {
			return out, botError(409, "Task creation pending or uncertain")
		}
		b, err := getBot(ctx, tx, i.BotID, false)
		if err != nil {
			return out, err
		}
		if b.Status == "archived" {
			return out, botError(409, "Unarchive the Bot first")
		}
		if err = s.createBotConversation(ctx, tx, b, op, collaborationInput{RequestID: op.ID, Message: text}, botBinding{Role: "task", ItemID: i.ID}); err != nil {
			return out, err
		}
	}
	// Clear an unavailable owner while creation is pending. Binding only fills
	// an empty owner so an intervening manual reassignment wins.
	if _, err := tx.Exec(ctx, `UPDATE mira_bot_items SET state='working',waiting_reason='',snooze_until=NULL,updated_source=$2,
        owner_conversation_id=CASE WHEN NOT $3 THEN owner_conversation_id END,updated_at=now(),revision=revision+1 WHERE id=$1`, i.ID, op.Source, create); err != nil {
		return out, err
	}
	return scanReceipt(tx.QueryRow(ctx, "SELECT "+receiptColumns+" FROM mira_collaboration_requests WHERE id=$1", op.ID))
}
