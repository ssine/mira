package miraserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

var botSlug = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,63}$")

type botConfig struct {
	Slug         string            `json:"slug"`
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	DefaultAgent agentPresetTarget `json:"defaultAgent"`
	Cwd          string            `json:"cwd"`
	TemplateID   string            `json:"templateId"`
	PresetID     string            `json:"presetId"`
	Instructions string            `json:"instructions"`
	ContextFiles []string          `json:"contextFiles"`
	Views        []botView         `json:"views"`
	Status       string            `json:"status"`
	Pinned       bool              `json:"pinned"`
	SortOrder    int32             `json:"sortOrder"`
}
type botRecord struct {
	botConfig
	ID            string     `json:"id"`
	Revision      int64      `json:"revision"`
	UpdatedSource string     `json:"updatedSource"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
	ArchivedAt    *time.Time `json:"archivedAt"`
}

const botColumns = `id::text,slug,name,description,default_agent,cwd,coalesce(template_id,''),coalesce(preset_id::text,''),
    instructions,context_files,views,status,pinned,sort_order,revision,updated_source,created_at,updated_at,archived_at`

func scanBot(row pgx.Row) (b botRecord, err error) {
	err = row.Scan(&b.ID, &b.Slug, &b.Name, &b.Description, &b.DefaultAgent, &b.Cwd, &b.TemplateID, &b.PresetID,
		&b.Instructions, &b.ContextFiles, &b.Views, &b.Status, &b.Pinned, &b.SortOrder, &b.Revision, &b.UpdatedSource, &b.CreatedAt, &b.UpdatedAt, &b.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = botError(404, "Bot not found")
	}
	return
}

func botError(status int, msg string) error {
	return &HTTPError{Status: status, Code: "bot_error", Message: msg}
}

func getBot(ctx context.Context, db foundation.DBTX, key string, lock bool) (botRecord, error) {
	query := "SELECT " + botColumns + " FROM mira_bots WHERE "
	if claudeUUID(key) {
		query += "id=$1"
	} else {
		query += "slug=$1"
	}
	if lock {
		query += " FOR UPDATE"
	}
	return scanBot(db.QueryRow(ctx, query, key))
}

func (s *Server) routeBots(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	p, err := s.authorize(ctx, w, r, "trusted", authOptions{ClientType: "cli", CSRF: true})
	if err != nil || p == nil {
		return err
	}
	if strings.HasPrefix(r.URL.Path, "/v1/inbox") {
		return s.routeBotInbox(ctx, w, r, p)
	}
	path := strings.TrimPrefix(r.URL.Path, "/v1/bots")
	key, part, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	switch {
	case key == "automations" || key == "runs" || part == "automations" || part == "runs" || part == "stats":
		return s.routeAutomations(ctx, w, r, p, key, part)
	case key == "items":
		return s.routeBotItems(ctx, w, r, p, "", part)
	case key == "decisions":
		return s.routeBotDecisions(ctx, w, r, p, part)
	case key != "" && (part == "items" || part == "items/upsert"):
		return s.routeBotItems(ctx, w, r, p, key, strings.TrimPrefix(strings.TrimPrefix(part, "items"), "/"))
	}
	if key == "self" && part == "" && r.Method == "GET" {
		return s.botSelf(ctx, w, r.URL.Query().Get("sourceId"), p.NodeID)
	}
	if key == "" && path != "" || part != "" && part != "views" && part != "conversations" {
		return botError(404, "Unknown Bot route")
	}
	if r.Method == "GET" {
		if key == "" {
			rows, e := s.pool.Query(ctx, `SELECT `+botColumns+` FROM mira_bots WHERE $1 OR status<>'archived' ORDER BY pinned DESC,sort_order,name,id`, r.URL.Query().Get("includeArchived") == "1")
			if e != nil {
				return e
			}
			bots, e := pgx.CollectRows(rows, func(row pgx.CollectableRow) (botRecord, error) { return scanBot(row) })
			if e != nil {
				return e
			}
			return writeJSON(w, 200, map[string]any{"data": bots})
		}
		b, e := getBot(ctx, s.pool, key, false)
		if e != nil {
			return e
		}
		switch part {
		case "conversations":
			return s.listBotConversations(ctx, w, r, b.ID)
		case "views":
			return writeJSON(w, 200, map[string]any{"data": b.Views, "revision": b.Revision})
		}
		return writeJSON(w, 200, b)
	}
	var action string
	switch {
	case r.Method == "POST" && key == "":
		action = "bot.create"
	case r.Method == "PATCH" && key != "" && part == "":
		action = "bot.update"
	case r.Method == "POST" && part == "conversations":
		action = "bot.chat"
	case part == "views" && (r.Method == "POST" || r.Method == "PUT" || r.Method == "DELETE"):
		action = "bot.views." + strings.ToLower(r.Method)
	default:
		return botError(405, "Unsupported Bot operation")
	}
	return s.botWrite(ctx, w, r, p, action, func(tx pgx.Tx, op botOperation) (string, any, error) {
		b := botRecord{ID: uuid.NewString(), botConfig: botConfig{Status: "active", ContextFiles: []string{}, Views: []botView{}}}
		if key != "" {
			current, e := getBot(ctx, tx, key, true)
			if e != nil {
				return "", nil, e
			}
			b = current
			if op.Revision != nil && *op.Revision != b.Revision {
				return "", nil, botError(409, "Bot revision changed")
			}
		}
		switch part {
		case "conversations":
			result, e := s.chatBot(ctx, tx, b, op)
			return b.ID, result, e
		case "views":
			if e := s.editBotViews(ctx, tx, &b, r.Method, op); e != nil {
				return "", nil, e
			}
		default:
			if key != "" && op.Revision == nil && !(len(op.Fields) == 1 && hasBotField(op.Fields, "status")) {
				return "", nil, botError(400, "expectedRevision required for configuration changes")
			}
			if len(op.Fields) == 0 {
				return "", nil, botError(400, "Missing Bot configuration")
			}
			if b.Revision != 0 && hasBotField(op.Fields, "defaultAgent") {
				var next struct {
					DefaultAgent struct {
						Engine string `json:"engine"`
						NodeID string `json:"nodeId"`
					} `json:"defaultAgent"`
				}
				if rawAgent, err := json.Marshal(op.Fields); err == nil && json.Unmarshal(rawAgent, &next) == nil {
					engineChanged := next.DefaultAgent.Engine != "" && !strings.EqualFold(next.DefaultAgent.Engine, b.DefaultAgent.Engine)
					nodeChanged := next.DefaultAgent.NodeID != "" && !strings.EqualFold(next.DefaultAgent.NodeID, b.DefaultAgent.NodeID)
					if engineChanged {
						b.DefaultAgent.NodeAccountID, b.DefaultAgent.Model, b.DefaultAgent.Effort, b.DefaultAgent.Fast = "", "", "", false
					} else if nodeChanged {
						b.DefaultAgent.NodeAccountID = ""
					}
				}
			}
			if e := op.decode(&b.botConfig); e != nil {
				return "", nil, e
			}
			if e := s.validateBot(ctx, tx, &b, op.Fields); e != nil {
				return "", nil, e
			}
		}
		saved, e := saveBot(ctx, tx, b, op.Source)
		return b.ID, saved, e
	})
}

func saveBot(ctx context.Context, tx pgx.Tx, b botRecord, source string) (botRecord, error) {
	args := []any{b.ID, b.Slug, b.Name, b.Description, b.DefaultAgent, b.Cwd, b.TemplateID, b.PresetID, b.Instructions, b.ContextFiles, b.Views, b.Status, b.Pinned, b.SortOrder, source}
	query := `INSERT INTO mira_bots(id,slug,name,description,default_agent,cwd,template_id,preset_id,instructions,context_files,views,status,pinned,sort_order,updated_source,archived_at)
        VALUES($1,$2,$3,$4,$5,$6,nullif($7,''),nullif($8,'')::uuid,$9,$10,$11,$12,$13,$14,$15,CASE WHEN $12='archived' THEN now() END)`
	if b.Revision != 0 {
		query = `UPDATE mira_bots SET slug=$2,name=$3,description=$4,default_agent=$5,cwd=$6,template_id=nullif($7,''),preset_id=nullif($8,'')::uuid,
            instructions=$9,context_files=$10,views=$11,status=$12,pinned=$13,sort_order=$14,updated_source=$15,revision=revision+1,
            updated_at=now(),archived_at=CASE WHEN $12='archived' THEN coalesce(archived_at,now()) END WHERE id=$1`
	}
	result, err := scanBot(tx.QueryRow(ctx, query+" RETURNING "+botColumns, args...))
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return result, botError(409, "Bot slug already in use")
	}
	return result, err
}

// A receipt belongs to a principal and an exact route. Claim the UUID before
// locking resources, so retries work even after a rename or revision change.
type botOperation struct {
	ID, Source, NodeID string
	Revision           *int64
	Fields             map[string]json.RawMessage
	Digest             []byte
}

func (op botOperation) decode(out any) error {
	data, err := json.Marshal(op.Fields)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(out); err != nil {
		return botError(400, "Invalid Bot parameters: "+err.Error())
	}
	return nil
}

func (s *Server) botWrite(ctx context.Context, w http.ResponseWriter, r *http.Request, p *foundation.Principal, action string,
	apply func(pgx.Tx, botOperation) (string, any, error)) error {
	op := botOperation{Source: "admin_web", NodeID: p.NodeID}
	if p.Kind == "node" {
		op.Source = "cli"
	}
	if err := foundation.ReadJSON(r, &op.Fields, 8<<20); err != nil {
		return err
	}
	if json.Unmarshal(op.Fields["requestId"], &op.ID) != nil || !claudeUUID(op.ID) {
		return botError(400, "requestId must be a UUID")
	}
	if raw, ok := op.Fields["expectedRevision"]; ok {
		if json.Unmarshal(raw, &op.Revision) != nil || op.Revision == nil || *op.Revision < 1 {
			return botError(400, "Invalid expectedRevision")
		}
	}
	actor := p.SubjectID
	if p.Kind == "node" {
		actor = p.NodeID
	}
	scope := strings.Join([]string{p.Kind, actor, r.Method, r.URL.Path}, "|")
	raw, err := json.Marshal(op.Fields)
	if err != nil {
		return err
	}
	// PostgreSQL text and jsonb cannot store U+0000. Ignore escaped
	// backslashes so literal text such as a JSON example stays intact.
	if bytes.Contains(raw, []byte(`\u0000`)) && bytes.Contains(bytes.ReplaceAll(raw, []byte(`\\`), nil), []byte(`\u0000`)) {
		return botError(400, "Bot fields cannot contain NUL")
	}
	digest := sha256.Sum256(append([]byte(scope+"\n"), raw...))
	op.Digest = digest[:]
	delete(op.Fields, "requestId")
	delete(op.Fields, "expectedRevision")
	for k, v := range op.Fields {
		if bytes.Equal(v, []byte("null")) {
			if (k == "precheck" || k == "agentOverride") && strings.HasPrefix(action, "bot.automation.") {
				continue
			}
			if k == "snoozeUntil" || k == "ownerConversationId" || k == "botId" {
				op.Fields[k] = json.RawMessage(`""`)
				continue
			}
			return botError(400, "Use empty strings or arrays to clear fields")
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `INSERT INTO mira_bot_receipts(operation_id,scope,digest,response_json,source)
        VALUES($1,$2,$3,'{}',$4) ON CONFLICT DO NOTHING`, op.ID, scope, op.Digest, op.Source)
	if err != nil {
		return err
	}
	var response json.RawMessage
	if tag.RowsAffected() == 0 {
		err = tx.QueryRow(ctx, `SELECT response_json FROM mira_bot_receipts WHERE operation_id=$1 AND scope=$2 AND digest=$3`, op.ID, scope, op.Digest).Scan(&response)
		if errors.Is(err, pgx.ErrNoRows) {
			return botError(409, "Request ID already used with other input")
		}
		if err != nil {
			return err
		}
	} else {
		work := strings.HasPrefix(action, "bot.item.") || strings.HasPrefix(action, "bot.decision.")
		var writer string
		if work && hasBotField(op.Fields, "actorConversationId") {
			if json.Unmarshal(op.Fields["actorConversationId"], &writer) != nil || !claudeUUID(writer) {
				return botError(400, "Invalid actorConversationId")
			}
			delete(op.Fields, "actorConversationId")
			ep, e := conversationEndpointFrom(ctx, tx, writer)
			if e != nil {
				return e
			}
			if op.NodeID != "" && op.NodeID != ep.NodeID {
				return botError(403, "Source conversation is on another Node")
			}
		}
		botID, result, e := apply(tx, op)
		var conflict *decisionConflict
		if errors.As(e, &conflict) {
			if err = tx.Rollback(ctx); err != nil {
				return err
			}
			return writeJSON(w, 409, map[string]any{"code": "decision_conflict", "error": conflict.Error(), "current": conflict.current})
		}
		if e != nil {
			return e
		}
		if work {
			if e = touchAutomation(ctx, tx, op, writer, result); e != nil {
				return e
			}
		}
		response, e = json.Marshal(result)
		if e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, "UPDATE mira_bot_receipts SET response_json=$2 WHERE operation_id=$1", op.ID, response); e != nil {
			return e
		}
		if e = foundation.AppendAudit(ctx, tx, foundation.AuditEvent{
			Action: action, Principal: p, Request: r, RequestID: op.ID,
			Metadata: map[string]string{"botId": botID, "source": op.Source},
		}, s.config.Foundation.TrustProxyHeaders); e != nil {
			return e
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return writeJSON(w, 200, response)
}
