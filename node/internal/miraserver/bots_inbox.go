package miraserver

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

type botSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type botCursor struct {
	At *time.Time
	ID string
}

func encodeBotCursor(t time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(t.UTC().Format(time.RFC3339Nano) + "|" + id))
}

// Drafts can be large. Also bound page size by the data read from PostgreSQL,
// leaving space for JSON escaping in the CLI's 64 MiB response limit.
func collectBotPage[T any](rows pgx.Rows, limit int, scan func(pgx.Row) (T, error)) ([]T, bool, error) {
	defer rows.Close()
	data := make([]T, 0, limit)
	size := 0
	for rows.Next() {
		for _, raw := range rows.RawValues() {
			size += len(raw)
		}
		if len(data) == limit || len(data) > 0 && size > 8<<20 {
			rows.Close()
			return data, true, rows.Err()
		}
		v, err := scan(rows)
		if err != nil {
			return nil, false, err
		}
		data = append(data, v)
	}
	return data, false, rows.Err()
}

func botPage(q url.Values) (botCursor, int, error) {
	limit := int(boundedQueryInteger(q.Get("limit"), 50, 1, 100))
	var c botCursor
	if raw := q.Get("cursor"); raw != "" {
		data, err := base64.RawURLEncoding.DecodeString(raw)
		stamp, id, _ := strings.Cut(string(data), "|")
		at, e := time.Parse(time.RFC3339Nano, stamp)
		if err != nil || e != nil || !claudeUUID(id) {
			return c, 0, botError(400, "Invalid cursor")
		}
		c = botCursor{At: &at, ID: id}
	}
	return c, limit, nil
}

func (s *Server) botFilter(ctx context.Context, key string) (string, error) {
	if key == "" || key == "unbound" {
		return key, nil
	}
	b, err := getBot(ctx, s.pool, key, false)
	return b.ID, err
}

// Bucket precedence is shared by the list and counters. A snoozed question
// remains open and resurfaces automatically without mutating read positions.
const itemBucketSQL = `CASE
    WHEN i.closed_at IS NOT NULL THEN 'closed'
    WHEN i.snooze_until>now() THEN 'snoozed'
    WHEN d.id IS NOT NULL THEN 'needs_you'
    WHEN i.state='suggested' THEN 'suggested'
    WHEN i.state='waiting' THEN 'waiting'
    ELSE 'active' END`
const itemUnreadSQL = `(i.revision>i.read_revision OR coalesce(d.revision>d.read_revision,false))`
const botScopeSQL = `($1='' OR ($1='unbound' AND i.bot_id IS NULL) OR i.bot_id::text=$1)`
const itemFromSQL = ` FROM mira_bot_items i LEFT JOIN mira_bot_decisions d ON d.item_id=i.id AND d.status='open'
    LEFT JOIN mira_bots b ON b.id=i.bot_id `

// Item lists only need a summary. Inbox and detail clients can render an
// answer form from the complete card without a second round trip.
func itemSelectSQL(fullCard bool) string {
	card := `jsonb_build_object('id',d.id,'title',d.title,'status',d.status,'revision',d.revision,
        'readRevision',d.read_revision,'unread',d.revision>d.read_revision,'notifyLevel',d.notify_level,
        'resolveMode',d.resolve_mode,'badges',d.badges_json)`
	if fullCard {
		card = botDecisionJSON
	}
	return `SELECT i.id::text,coalesce(i.bot_id::text,''),coalesce(i.external_key,''),i.title,i.summary,i.state,i.priority,
    i.done_means,i.waiting_reason,coalesce(i.owner_conversation_id::text,''),coalesce(i.source_conversation_id::text,''),
    coalesce(i.source_run_id::text,''),i.tags,i.references_json,i.snooze_until,i.result_note,i.revision,i.read_revision,i.updated_source,
    i.created_at,i.updated_at,i.closed_at,` + itemUnreadSQL + `,` + itemBucketSQL + `,
    CASE WHEN b.id IS NOT NULL THEN jsonb_build_object('id',b.id,'name',b.name,'slug',b.slug) END,
    CASE WHEN d.id IS NOT NULL THEN ` + card + ` END,
    coalesce((SELECT coalesce(q.status,'unavailable') FROM mira_bot_decisions answered
        LEFT JOIN mira_collaboration_requests q ON q.id=answered.reply_request_id
        WHERE answered.item_id=i.id AND answered.status='answered' AND answered.resolve_mode='reply'
        ORDER BY answered.answered_at DESC,answered.id DESC LIMIT 1),'')` + itemFromSQL + `
    LEFT JOIN mira_collaboration_requests q ON q.id=d.reply_request_id `
}

func scanBotItem(row pgx.Row) (i botItem, err error) {
	var snooze *time.Time
	err = row.Scan(&i.ID, &i.BotID, &i.ExternalKey, &i.Title, &i.Summary, &i.State, &i.Priority, &i.DoneMeans, &i.WaitingReason,
		&i.OwnerID, &i.SourceID, &i.RunID, &i.Tags, &i.References, &snooze, &i.ResultNote, &i.Revision, &i.ReadRevision, &i.UpdatedSource,
		&i.CreatedAt, &i.UpdatedAt, &i.ClosedAt, &i.Unread, &i.Bucket, &i.Bot, &i.OpenDecision, &i.ReplyRequestStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		err = botError(404, "Item not found")
	}
	if snooze != nil {
		i.SnoozeUntil = snooze.Format(time.RFC3339Nano)
	}
	i.NeedsYou = i.OpenDecision != nil
	return
}

func getBotItem(ctx context.Context, db foundation.DBTX, id string, lock bool) (botItem, error) {
	if !claudeUUID(id) {
		return botItem{}, botError(400, "Invalid Item UUID")
	}
	if lock {
		// Take a new statement snapshot after waiting for a competing writer.
		var locked string
		err := db.QueryRow(ctx, "SELECT id::text FROM mira_bot_items WHERE id=$1 FOR UPDATE", id).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return botItem{}, botError(404, "Item not found")
		}
		if err != nil {
			return botItem{}, err
		}
	}
	return scanBotItem(db.QueryRow(ctx, itemSelectSQL(true)+" WHERE i.id=$1", id))
}

func (s *Server) listBotItems(ctx context.Context, w http.ResponseWriter, r *http.Request, key string, inbox bool) error {
	q := r.URL.Query()
	bot, err := s.botFilter(ctx, q.Get("bot"))
	if err != nil {
		return err
	}
	if key != "" {
		// "unbound" is a special query filter only, never a path selector.
		b, err := getBot(ctx, s.pool, key, false)
		if err != nil {
			return err
		}
		if bot != "" && bot != b.ID {
			return botError(400, "Conflicting Bot selectors")
		}
		bot = b.ID
	}
	c, limit, err := botPage(q)
	if err != nil {
		return err
	}
	filter := q.Get("state")
	allowed := []string{"all", "open", "closed", "snoozed", "needs_you", "suggested", "planned", "working", "waiting"}
	if filter == "" {
		filter = "open"
	}
	condition := `($2='all' OR $2='open' AND i.closed_at IS NULL OR $2=i.state OR $2='needs_you' AND d.id IS NOT NULL OR
        $2='closed' AND i.closed_at IS NOT NULL OR $2='snoozed' AND i.closed_at IS NULL AND i.snooze_until>now())`
	if inbox {
		filter = q.Get("bucket")
		if filter == "" {
			filter = "needs_you"
		}
		allowed = []string{"all", "needs_you", "suggested", "active", "waiting", "snoozed", "closed"}
		condition = "($2='all' OR $2=(" + itemBucketSQL + "))"
	}
	if !slices.Contains(allowed, filter) {
		return botError(400, "Invalid Item filter")
	}
	rows, err := s.pool.Query(ctx, itemSelectSQL(inbox)+" WHERE "+botScopeSQL+" AND "+condition+`
        AND ($3::timestamptz IS NULL OR (i.updated_at,i.id)<($3,nullif($4,'')::uuid)) ORDER BY i.updated_at DESC,i.id DESC LIMIT $5`, bot, filter, c.At, c.ID, limit+1)
	if err != nil {
		return err
	}
	data, more, err := collectBotPage(rows, limit, scanBotItem)
	if err != nil {
		return err
	}
	next := ""
	if more {
		last := data[len(data)-1]
		next = encodeBotCursor(last.UpdatedAt, last.ID)
	}
	return writeJSON(w, 200, map[string]any{"data": data, "nextCursor": next})
}

type inboxCounts struct {
	NeedsYou     int64 `json:"needsYou"`
	Suggested    int64 `json:"suggested"`
	Working      int64 `json:"working"`
	Waiting      int64 `json:"waiting"`
	Snoozed      int64 `json:"snoozed"`
	UnreadItems  int64 `json:"unreadItems"`
	ClosedRecent int64 `json:"closedRecent"`
}

type inboxGroup struct {
	BotID string      `json:"botId"`
	Bot   *botSummary `json:"bot"`
	inboxCounts
}

func (s *Server) inboxSummary(ctx context.Context, w http.ResponseWriter, key string) error {
	bot, err := s.botFilter(ctx, key)
	if err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx, `WITH buckets AS (SELECT i.bot_id,i.closed_at,`+itemBucketSQL+` AS bucket,`+itemUnreadSQL+` AS unread
        FROM mira_bot_items i LEFT JOIN mira_bot_decisions d ON d.item_id=i.id AND d.status='open' WHERE `+botScopeSQL+`)
        SELECT grouping(k.bot_id),coalesce(k.bot_id::text,''),CASE WHEN grouping(k.bot_id)=0 AND k.bot_id IS NOT NULL
        THEN jsonb_build_object('id',k.bot_id,'name',max(b.name),'slug',max(b.slug)) END,
        count(*) FILTER (WHERE bucket='needs_you'),count(*) FILTER (WHERE bucket='suggested'),
        count(*) FILTER (WHERE bucket='active'),count(*) FILTER (WHERE bucket='waiting'),
        count(*) FILTER (WHERE bucket='snoozed'),count(*) FILTER (WHERE unread),
        count(*) FILTER (WHERE closed_at>=now()-interval '7 days')
        FROM buckets k LEFT JOIN mira_bots b ON b.id=k.bot_id GROUP BY GROUPING SETS ((k.bot_id),()) ORDER BY k.bot_id`, bot)
	if err != nil {
		return err
	}
	defer rows.Close()
	var total inboxCounts
	groups := []inboxGroup{}
	for rows.Next() {
		var overall int
		var g inboxGroup
		if err = rows.Scan(&overall, &g.BotID, &g.Bot, &g.NeedsYou, &g.Suggested, &g.Working, &g.Waiting, &g.Snoozed, &g.UnreadItems, &g.ClosedRecent); err != nil {
			return err
		}
		if overall == 1 {
			total = g.inboxCounts
		} else {
			groups = append(groups, g)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"global": total, "byBot": groups})
}

func (s *Server) routeBotInbox(ctx context.Context, w http.ResponseWriter, r *http.Request, p *foundation.Principal) error {
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/inbox":
		return s.listBotItems(ctx, w, r, "", true)
	case "GET /v1/inbox/summary":
		return s.inboxSummary(ctx, w, r.URL.Query().Get("bot"))
	case "POST /v1/inbox/read":
		return s.botWrite(ctx, w, r, p, "bot.inbox.read", func(tx pgx.Tx, op botOperation) (string, any, error) { return readBotInbox(ctx, tx, op) })
	default:
		return botError(404, "Unknown Inbox route")
	}
}

func readBotInbox(ctx context.Context, tx pgx.Tx, op botOperation) (string, any, error) {
	var in struct {
		ItemID           string `json:"itemId"`
		DecisionID       string `json:"decisionId"`
		ItemRevision     int64  `json:"itemRevision"`
		DecisionRevision int64  `json:"decisionRevision"`
		Revision         int64  `json:"revision"`
	}
	if err := op.decode(&in); err != nil {
		return "", nil, err
	}
	if in.ItemID == "" && in.DecisionID == "" {
		return "", nil, botError(400, "Provide an itemId or decisionId")
	}
	if op.Revision != nil {
		in.Revision = *op.Revision
	}
	if in.ItemID != "" && in.ItemRevision == 0 {
		in.ItemRevision = in.Revision
	}
	if in.DecisionID != "" && in.DecisionRevision == 0 {
		in.DecisionRevision = in.Revision
	}
	var bot, item string
	var itemRead, decisionRead int64
	if in.ItemID != "" {
		if !claudeUUID(in.ItemID) || in.ItemRevision < 1 {
			return "", nil, botError(400, "Provide itemId and itemRevision")
		}
		err := tx.QueryRow(ctx, `UPDATE mira_bot_items SET read_revision=greatest(read_revision,$2) WHERE id=$1 AND revision>=$2
            RETURNING coalesce(bot_id::text,''),id::text,read_revision`, in.ItemID, in.ItemRevision).Scan(&bot, &item, &itemRead)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, botError(409, "Unknown Item or future revision")
		}
		if err != nil {
			return "", nil, err
		}
	}
	if in.DecisionID != "" {
		if !claudeUUID(in.DecisionID) || in.DecisionRevision < 1 {
			return "", nil, botError(400, "Provide decisionId and decisionRevision")
		}
		err := tx.QueryRow(ctx, `UPDATE mira_bot_decisions SET read_revision=greatest(read_revision,$2)
            WHERE id=$1 AND revision>=$2 AND ($3='' OR item_id=nullif($3,'')::uuid)
            RETURNING coalesce(bot_id::text,''),item_id::text,read_revision`, in.DecisionID, in.DecisionRevision, item).Scan(&bot, &item, &decisionRead)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, botError(409, "Unknown Decision or future revision")
		}
		if err != nil {
			return "", nil, err
		}
	}
	return bot, map[string]any{"itemId": item, "itemReadRevision": itemRead, "decisionId": in.DecisionID, "decisionReadRevision": decisionRead}, nil
}
