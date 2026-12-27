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
	"github.com/ssine/mira/node/internal/miraserver/foundation"
	"github.com/ssine/mira/node/internal/miraserver/nodes"
)

type decisionOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type decisionChoice struct {
	Mode        string           `json:"mode"`
	Options     []decisionOption `json:"options"`
	Recommended []string         `json:"recommended,omitempty"`
}

type decisionDraft struct {
	Label    string `json:"label,omitempty"`
	Text     string `json:"text"`
	Editable bool   `json:"editable"`
}

type decisionFields struct {
	DecisionKey    string           `json:"decisionKey"`
	Title          string           `json:"title"`
	Context        string           `json:"context"`
	Recommendation string           `json:"recommendation"`
	Choice         *decisionChoice  `json:"choice,omitempty"`
	Draft          *decisionDraft   `json:"draft,omitempty"`
	AllowComment   bool             `json:"allowComment"`
	Badges         []string         `json:"badges"`
	References     []map[string]any `json:"references"`
	SubmitLabel    string           `json:"submitLabel"`
	ResolveMode    string           `json:"resolveMode"`
	NotifyLevel    string           `json:"notifyLevel"`
	ReplyID        string           `json:"replyConversationId"`
}

type decisionAnswer struct {
	Selected  []string `json:"selected,omitempty"`
	Draft     *string  `json:"draft,omitempty"`
	Comment   string   `json:"comment,omitempty"`
	CloseItem string   `json:"closeItem,omitempty"`
}

type botDecision struct {
	decisionFields
	ID                  string          `json:"id"`
	BotID               string          `json:"botId"`
	ItemID              string          `json:"itemId"`
	Status              string          `json:"status"`
	Answer              *decisionAnswer `json:"answer,omitempty"`
	AnswerSource        string          `json:"answerSource"`
	AnsweredAt          *time.Time      `json:"answeredAt"`
	RequestID           string          `json:"replyRequestId"`
	DeliveryStatus      string          `json:"deliveryStatus"`
	DeliveryUnavailable bool            `json:"deliveryUnavailable"`
	Revision            int64           `json:"revision"`
	ReadRevision        int64           `json:"readRevision"`
	Unread              bool            `json:"unread"`
	UpdatedSource       string          `json:"updatedSource"`
	CreatedAt           time.Time       `json:"createdAt"`
	UpdatedAt           time.Time       `json:"updatedAt"`
}

type decisionConflict struct{ current any }

func (e *decisionConflict) Error() string { return "Decision already resolved or revision changed" }

// A single projection for detail, list and the Inbox. The collaboration
// receipt is authoritative for execution independently of the answer.
const botDecisionJSON = `jsonb_build_object(
    'id',d.id,'botId',d.bot_id,'itemId',d.item_id,'decisionKey',d.decision_key,
    'title',d.title,'context',d.context,'recommendation',d.recommendation,'choice',d.choice_json,
    'draft',d.draft_json,'allowComment',d.allow_comment,'badges',d.badges_json,'references',d.references_json,
    'submitLabel',d.submit_label,'resolveMode',d.resolve_mode,'notifyLevel',d.notify_level,
    'replyConversationId',d.reply_conversation_id,'status',d.status,'answer',d.answer_json,
    'answerSource',d.answer_source,'answeredAt',d.answered_at,'replyRequestId',d.reply_request_id,
    'deliveryStatus',q.status,'deliveryUnavailable',(d.status='answered' AND d.resolve_mode='reply' AND d.reply_request_id IS NULL),
    'revision',d.revision,'readRevision',d.read_revision,'unread',d.revision>d.read_revision,
    'updatedSource',d.updated_source,'createdAt',d.created_at,'updatedAt',d.updated_at)`
const decisionSelect = `SELECT ` + botDecisionJSON + ` FROM mira_bot_decisions d LEFT JOIN mira_collaboration_requests q ON q.id=d.reply_request_id `

func getBotDecision(ctx context.Context, db foundation.DBTX, id string, lock bool) (botDecision, error) {
	sql := decisionSelect + " WHERE d.id=$1"
	if lock {
		sql += " FOR UPDATE OF d"
	}
	var d botDecision
	err := db.QueryRow(ctx, sql, id).Scan(&d)
	if errors.Is(err, pgx.ErrNoRows) {
		err = botError(404, "Decision not found")
	}
	return d, err
}

func decisionPage(ctx context.Context, db nodes.Querier, bot, item, status string, c botCursor, limit int) ([]botDecision, string, error) {
	rows, err := db.Query(ctx, decisionSelect+` WHERE ($1='' OR ($1='unbound' AND d.bot_id IS NULL) OR d.bot_id::text=$1)
        AND ($2='' OR d.item_id=nullif($2,'')::uuid) AND ($3='all' OR d.status=$3)
        AND ($4::timestamptz IS NULL OR (d.created_at,d.id)<($4,nullif($5,'')::uuid))
        ORDER BY d.created_at DESC,d.id DESC LIMIT $6`, bot, item, status, c.At, c.ID, limit+1)
	if err != nil {
		return nil, "", err
	}
	data, more, err := collectBotPage(rows, limit, func(row pgx.Row) (d botDecision, err error) {
		err = row.Scan(&d)
		return
	})
	next := ""
	if more {
		last := data[len(data)-1]
		next = encodeBotCursor(last.CreatedAt, last.ID)
	}
	return data, next, err
}

func (s *Server) routeBotDecisions(ctx context.Context, w http.ResponseWriter, r *http.Request, p *foundation.Principal, path string) error {
	id, action, _ := strings.Cut(path, "/")
	if path == "" && r.Method == "POST" {
		return s.postBotDecision(ctx, w, r, p, "")
	}
	if path == "" && r.Method == "GET" {
		q := r.URL.Query()
		bot, err := s.botFilter(ctx, q.Get("bot"))
		if err != nil {
			return err
		}
		item, status := q.Get("itemId"), q.Get("status")
		if status == "" {
			status = "all"
		}
		if item != "" && !claudeUUID(item) || !slices.Contains([]string{"open", "answered", "withdrawn", "superseded", "all"}, status) {
			return botError(400, "Invalid Decision filter")
		}
		c, limit, err := botPage(q)
		if err != nil {
			return err
		}
		data, next, err := decisionPage(ctx, s.pool, bot, item, status, c, limit)
		if err != nil {
			return err
		}
		return writeJSON(w, 200, map[string]any{"data": data, "nextCursor": next})
	}
	if !claudeUUID(id) {
		return botError(400, "Invalid Decision UUID")
	}
	if r.Method == "GET" && action == "" {
		d, err := getBotDecision(ctx, s.pool, id, false)
		if err != nil {
			return err
		}
		return writeJSON(w, 200, d)
	}
	if r.Method != "POST" || !slices.Contains([]string{"answer", "withdraw", "dispatch"}, action) {
		return botError(405, "Unsupported Decision operation")
	}
	return s.botWrite(ctx, w, r, p, "bot.decision."+action, func(tx pgx.Tx, op botOperation) (string, any, error) {
		// All writers take the Item before any Decision, including quiet
		// close, explicit withdrawal and simultaneous submissions.
		var itemID string
		err := tx.QueryRow(ctx, "SELECT item_id::text FROM mira_bot_decisions WHERE id=$1", id).Scan(&itemID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, botError(404, "Decision not found")
		}
		if err != nil {
			return "", nil, err
		}
		item, err := getBotItem(ctx, tx, itemID, true)
		if err != nil {
			return "", nil, err
		}
		d, err := getBotDecision(ctx, tx, id, true)
		if err != nil {
			return "", nil, err
		}
		if op.Revision != nil && *op.Revision != d.Revision || action != "dispatch" && d.Status != "open" {
			return "", nil, &decisionConflict{d}
		}
		switch action {
		case "withdraw":
			if len(op.Fields) != 0 {
				return "", nil, botError(400, "Unexpected withdrawal fields")
			}
			err = retireOpenDecision(ctx, tx, item.ID, "withdrawn", op.Source)
		case "answer":
			err = answerBotDecision(ctx, tx, op, &d)
		case "dispatch":
			err = s.dispatchBotDecision(ctx, tx, op, &d)
		}
		if err != nil {
			return "", nil, err
		}
		if err = touchDecisionItem(ctx, tx, item.ID, op.Source, action == "answer"); err != nil {
			return "", nil, err
		}
		saved, err := getBotDecision(ctx, tx, id, false)
		return item.BotID, saved, err
	})
}

func touchDecisionItem(ctx context.Context, tx pgx.Tx, id, source string, read bool) error {
	_, err := tx.Exec(ctx, `UPDATE mira_bot_items SET revision=revision+1,updated_source=$2,updated_at=now(),
        read_revision=CASE WHEN $3 THEN revision+1 ELSE read_revision END WHERE id=$1`, id, source, read)
	return err
}

func retireOpenDecision(ctx context.Context, tx pgx.Tx, itemID, status, source string) error {
	var id string
	err := tx.QueryRow(ctx, `UPDATE mira_bot_decisions SET status=$2,revision=revision+1,updated_at=now(),updated_source=$3
        WHERE item_id=$1 AND status='open' RETURNING id::text`, itemID, status, source).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return dismissDecisionAlerts(ctx, tx, id)
}

func (c *decisionChoice) validateIDs(ids []string, answer bool) error {
	if c == nil {
		if len(ids) > 0 {
			return botError(400, "Decision has no choices")
		}
		return nil
	}
	if answer && len(ids) == 0 || c.Mode == "single" && len(ids) > 1 {
		return botError(400, "Invalid number of choices")
	}
	choices := map[string]bool{}
	for _, o := range c.Options {
		choices[o.ID] = true
	}
	for _, id := range ids {
		if !choices[id] {
			return botError(400, "Unknown or duplicate choice")
		}
		delete(choices, id)
	}
	return nil
}

func (d *decisionFields) validate() error {
	if !validBotLabel(d.Title) || len(d.Context) > 65536 || len(d.Recommendation) > 65536 || len(d.SubmitLabel) > 256 || len(d.DecisionKey) > 1024 ||
		len(d.Badges) > 32 || !validBotReferences(d.References) || !slices.Contains([]string{"none", "badge", "push"}, d.NotifyLevel) ||
		!slices.Contains([]string{"record", "reply"}, d.ResolveMode) {
		return botError(400, "Invalid Decision fields")
	}
	if d.Draft != nil && (len(d.Draft.Text) > 256<<10 || len(d.Draft.Label) > 512) {
		return botError(400, "Invalid draft")
	}
	for _, badge := range d.Badges {
		if !validBotLabel(badge) {
			return botError(400, "Invalid badge")
		}
	}
	if c := d.Choice; c != nil {
		if c.Mode != "single" && c.Mode != "multiple" || len(c.Options) < 1 || len(c.Options) > 64 {
			return botError(400, "Choose single or multiple and provide options")
		}
		ids := map[string]bool{}
		for _, o := range c.Options {
			if !validBotLabel(o.ID) || !validBotLabel(o.Label) || len(o.Description) > 4096 || ids[o.ID] {
				return botError(400, "Invalid or duplicate option")
			}
			ids[o.ID] = true
		}
		return c.validateIDs(c.Recommended, false)
	}
	return nil
}

func decisionReplyTarget(ctx context.Context, tx pgx.Tx, item botItem, source string, d *decisionFields) error {
	if d.ResolveMode == "record" {
		if d.ReplyID != "" {
			return botError(400, "A record Decision does not take a reply target")
		}
		return nil
	}
	if d.ReplyID != "" {
		_, err := conversationEndpointFrom(ctx, tx, d.ReplyID)
		return err
	}
	for _, id := range []string{item.OwnerID, source} {
		if id == "" {
			continue
		}
		_, err := conversationEndpointFrom(ctx, tx, id)
		if err == nil {
			d.ReplyID = id
			return nil
		}
		if !unavailableConversation(err) {
			return err
		}
	}
	if item.BotID != "" {
		err := tx.QueryRow(ctx, `SELECT conversation_id::text FROM mira_bot_conversations WHERE bot_id=$1 AND role='home' AND archived_at IS NULL AND conversation_id IS NOT NULL`, item.BotID).Scan(&d.ReplyID)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	return botError(400, "Provide an active replyConversationId or choose record mode")
}

func (s *Server) postBotDecision(ctx context.Context, w http.ResponseWriter, r *http.Request, p *foundation.Principal, itemID string) error {
	return s.botWrite(ctx, w, r, p, "bot.decision.create", func(tx pgx.Tx, op botOperation) (string, any, error) {
		var in struct {
			decisionFields
			itemOrigin
			ItemID    string `json:"itemId"`
			Question  string `json:"question"`
			Supersede bool   `json:"supersede"`
		}
		in.ResolveMode, in.NotifyLevel, in.AllowComment = "reply", "badge", true
		in.Badges, in.References = []string{}, []map[string]any{}
		if err := op.decode(&in); err != nil {
			return "", nil, err
		}
		if itemID != "" && in.ItemID != "" && !strings.EqualFold(itemID, in.ItemID) {
			return "", nil, botError(400, "Conflicting Item IDs")
		}
		if itemID == "" {
			itemID = in.ItemID
		}
		explicitBot := in.BotID != ""
		if err := resolveItemOrigin(ctx, tx, op, "", &in.itemOrigin); err != nil {
			return "", nil, err
		}
		if in.Title == "" {
			in.Title = in.Question
		} else if in.Question != "" {
			in.Context = strings.TrimSpace(in.Question + "\n" + in.Context)
		}
		var item botItem
		var err error
		if itemID == "" {
			if op.Revision != nil {
				return "", nil, botError(400, "expectedRevision requires an existing Item")
			}
			item = newBotItem()
			item.Title, item.Summary, item.itemOrigin = in.Title, in.Context, in.itemOrigin
			item.OwnerID = in.SourceID
			item, err = saveBotItem(ctx, tx, item, "", op.Source)
		} else {
			item, err = getBotItem(ctx, tx, itemID, true)
		}
		if err != nil {
			return "", nil, err
		}
		if explicitBot && in.BotID != item.BotID {
			return "", nil, botError(409, "Item belongs to a different Bot")
		}
		if item.ClosedAt != nil || op.Revision != nil && *op.Revision != item.Revision {
			return "", nil, botError(409, "Item closed or revision changed")
		}
		if in.Title == "" {
			in.Title = item.Title
		}
		if err = in.validate(); err != nil {
			return "", nil, err
		}
		if err = decisionReplyTarget(ctx, tx, item, in.SourceID, &in.decisionFields); err != nil {
			return "", nil, err
		}
		if item.OpenDecision != nil {
			if !in.Supersede {
				return "", nil, &decisionConflict{item.OpenDecision}
			}
			if err = retireOpenDecision(ctx, tx, item.ID, "superseded", op.Source); err != nil {
				return "", nil, err
			}
		}
		id := uuid.NewString()
		tag, err := tx.Exec(ctx, `INSERT INTO mira_bot_decisions(id,item_id,bot_id,reply_conversation_id,decision_key,title,context,
            recommendation,choice_json,draft_json,allow_comment,badges_json,references_json,submit_label,resolve_mode,notify_level,updated_source)
            VALUES($1,$2,nullif($3,'')::uuid,nullif($4,'')::uuid,nullif($5,''),$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
            ON CONFLICT DO NOTHING`, id, item.ID, item.BotID, in.ReplyID, in.DecisionKey, in.Title, in.Context, in.Recommendation, in.Choice, in.Draft, in.AllowComment,
			in.Badges, in.References, in.SubmitLabel, in.ResolveMode, in.NotifyLevel, op.Source)
		if err != nil {
			return "", nil, err
		}
		if tag.RowsAffected() != 1 {
			return "", nil, botError(409, "Decision key already exists")
		}
		if in.NotifyLevel == "push" {
			if err = s.pushDecisionAlerts(ctx, tx, id, item.Bot, op.NodeID); err != nil {
				return "", nil, err
			}
		}
		if err = touchDecisionItem(ctx, tx, item.ID, op.Source, false); err != nil {
			return "", nil, err
		}
		d, err := getBotDecision(ctx, tx, id, false)
		return item.BotID, d, err
	})
}

func (d botDecision) replyText() string {
	// Encode user text exactly once, including whitespace in the final draft.
	data, _ := json.Marshal(struct {
		ID             string          `json:"decisionId"`
		Item           string          `json:"itemId"`
		Title          string          `json:"title"`
		Context        string          `json:"context,omitempty"`
		Recommendation string          `json:"recommendation,omitempty"`
		Choice         *decisionChoice `json:"choice,omitempty"`
		Answer         *decisionAnswer `json:"answer"`
	}{d.ID, d.ItemID, d.Title, d.Context, d.Recommendation, d.Choice, d.Answer})
	return "[Mira 用户决策]\n" + string(data)
}

func answerBotDecision(ctx context.Context, tx pgx.Tx, op botOperation, d *botDecision) error {
	var in struct {
		decisionAnswer
		ReplyID   string   `json:"replyConversationId"`
		OptionIDs []string `json:"optionIds"`
	}
	if err := op.decode(&in); err != nil {
		return err
	}
	if len(in.OptionIDs) > 0 {
		if len(in.Selected) > 0 {
			return botError(400, "Specify selected only once")
		}
		in.Selected = in.OptionIDs
	}
	if err := d.Choice.validateIDs(in.Selected, true); err != nil {
		return err
	}
	if len(in.Comment) > 65536 || in.Comment != "" && !d.AllowComment {
		return botError(400, "Invalid comment")
	}
	if in.Draft != nil && (d.Draft == nil || !d.Draft.Editable && *in.Draft != d.Draft.Text || len(*in.Draft) > 256<<10) {
		return botError(400, "Invalid draft change")
	}
	if in.Draft == nil && d.Draft != nil {
		in.Draft = &d.Draft.Text
	}
	d.Answer = &in.decisionAnswer
	if d.ResolveMode == "record" {
		if in.ReplyID != "" || in.CloseItem != "" && in.CloseItem != "done" && in.CloseItem != "cancelled" {
			return botError(400, "Invalid record answer")
		}
		if in.CloseItem != "" {
			if _, err := tx.Exec(ctx, `UPDATE mira_bot_items SET state=$2,closed_at=now(),snooze_until=NULL WHERE id=$1`, d.ItemID, in.CloseItem); err != nil {
				return err
			}
		}
	} else {
		if in.CloseItem != "" {
			return botError(400, "Only record answers can close an Item")
		}
		if in.ReplyID != "" {
			d.ReplyID = in.ReplyID
		}
		err := sendBotMessage(ctx, tx, op, d.ReplyID, d.replyText())
		if err == nil {
			d.RequestID = op.ID
		} else if !unavailableConversation(err) {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE mira_bot_decisions SET status='answered',answer_json=$2,answer_source=$3,answered_at=now(),
        updated_source=$3,updated_at=now(),revision=revision+1,read_revision=revision+1,
        reply_conversation_id=nullif($4,'')::uuid,reply_request_id=nullif($5,'')::uuid WHERE id=$1`,
		d.ID, d.Answer, op.Source, d.ReplyID, d.RequestID)
	if err != nil {
		return err
	}
	return dismissDecisionAlerts(ctx, tx, d.ID)
}

func (s *Server) dispatchBotDecision(ctx context.Context, tx pgx.Tx, op botOperation, d *botDecision) error {
	if d.Status != "answered" || d.ResolveMode != "reply" || d.RequestID != "" && d.DeliveryStatus != "failed" && d.DeliveryStatus != "cancelled" {
		return &decisionConflict{*d}
	}
	var in struct {
		ReplyID string `json:"replyConversationId"`
		NewSide bool   `json:"newSide"`
	}
	if err := op.decode(&in); err != nil {
		return err
	}
	if in.NewSide {
		if in.ReplyID != "" || d.BotID == "" {
			return botError(400, "Choose a reply conversation or a new Bot Side")
		}
		b, err := getBot(ctx, tx, d.BotID, false)
		if err != nil {
			return err
		}
		if b.Status == "archived" {
			return botError(409, "Unarchive the Bot first")
		}
		if err = s.createBotConversation(ctx, tx, b, op, collaborationInput{RequestID: op.ID, Message: d.replyText()}, botBinding{Role: "side", ItemID: d.ItemID}); err != nil {
			return err
		}
	} else {
		if in.ReplyID != "" {
			d.ReplyID = in.ReplyID
		}
		if err := sendBotMessage(ctx, tx, op, d.ReplyID, d.replyText()); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE mira_bot_decisions SET reply_request_id=$2,reply_conversation_id=$3,revision=revision+1,read_revision=revision+1,updated_source=$4,updated_at=now() WHERE id=$1`, d.ID, op.ID, d.ReplyID, op.Source)
	return err
}

// Build only from the configured console origin. Neither Host nor a request
// body can supply a notification destination, title or snippet.
func (s *Server) pushDecisionAlerts(ctx context.Context, tx pgx.Tx, id string, bot *botSummary, node string) error {
	body := nodeAlertRequest{Title: "Mira · 待我拍板", Body: "有一项新决定待你处理。", Level: "warning"}
	if bot != nil {
		body.Body = bot.Name + " 有一项新决定待你处理。"
	}
	config := s.config.Foundation
	for _, origin := range append(slices.Clone(config.WebRouting.Origins), config.CodexStoreEndpoint) {
		u, err := url.Parse(origin)
		if err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil {
			body.URL = "https://" + u.Host + "/?view=inbox&decision=" + id
			if body.validate() == nil {
				break
			}
			body.URL = ""
		}
	}
	var source any
	if node != "" {
		source = node
	}
	_, err := enqueueNodeAlerts(ctx, tx, body, source, id)
	return err
}

func dismissDecisionAlerts(ctx context.Context, tx pgx.Tx, id string) error {
	rows, err := tx.Query(ctx, `UPDATE mira_bot_notification_links SET dismissed=true,dismissed_at=now()
        WHERE decision_id=$1 AND NOT dismissed RETURNING delivery_id::text`, id)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return err
	}
	_, _, err = dismissNodeAlertsTx(ctx, tx, ids)
	return err
}
