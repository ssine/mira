package miraserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

var (
	conversationBatchPattern = regexp.MustCompile(`(?i)^/v1/conversation-batches/([0-9a-f-]{36})$`)
	agentPresetPattern       = regexp.MustCompile(`(?i)^/v1/agent-presets/([0-9a-f-]{36})$`)
)

const (
	batchMaxMembers       = 16
	batchLookupMaxThreads = 100
	batchListMaxLimit     = 200
	presetMaxCount        = 64
	presetMaxTargets      = 8
	presetMinTargets      = 2
	presetMaxNameRunes    = 120
)

type batchMemberInput struct {
	Engine    string `json:"engine"`
	ThreadID  string `json:"threadId"`
	SlotIndex int    `json:"slotIndex"`
}

type batchMemberView struct {
	Engine    string `json:"engine"`
	ThreadID  string `json:"threadId"`
	SlotIndex int    `json:"slotIndex"`
	CreatedAt string `json:"createdAt"`
}

type conversationBatchView struct {
	BatchID   string            `json:"batchId"`
	CreatedAt string            `json:"createdAt"`
	Members   []batchMemberView `json:"members"`
}

type agentPresetTarget struct {
	Engine        string `json:"engine"`
	NodeID        string `json:"nodeId,omitempty"`
	NodeAccountID string `json:"nodeAccountId"`
	Model         string `json:"model,omitempty"`
	Effort        string `json:"effort,omitempty"`
	Fast          bool   `json:"fast,omitempty"`
}

type agentPresetView struct {
	PresetID  string              `json:"presetId"`
	Name      string              `json:"name"`
	Targets   []agentPresetTarget `json:"targets"`
	CreatedAt string              `json:"createdAt"`
	UpdatedAt string              `json:"updatedAt"`
}

func validBatchEngine(engine string) bool {
	return engine == "codex" || engine == "claude" || engine == "antigravity"
}

func validateBatchUpsert(batchID string, members []batchMemberInput) (string, []batchMemberInput, error) {
	id := strings.ToLower(strings.TrimSpace(batchID))
	if !claudeUUID(id) {
		return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "batchId must be a UUID"}
	}
	if len(members) == 0 || len(members) > batchMaxMembers {
		return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "members must contain between 1 and 16 entries"}
	}
	cleaned := make([]batchMemberInput, 0, len(members))
	seen := make(map[string]struct{}, len(members))
	for _, member := range members {
		engine := strings.ToLower(strings.TrimSpace(member.Engine))
		threadID := strings.ToLower(strings.TrimSpace(member.ThreadID))
		if !validBatchEngine(engine) {
			return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "engine must be codex, claude or antigravity"}
		}
		if !claudeUUID(threadID) {
			return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "member threadId must be a UUID"}
		}
		if member.SlotIndex < 0 || member.SlotIndex > 63 {
			return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "slotIndex must be between 0 and 63"}
		}
		key := engine + ":" + threadID
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		cleaned = append(cleaned, batchMemberInput{Engine: engine, ThreadID: threadID, SlotIndex: member.SlotIndex})
	}
	return id, cleaned, nil
}

func validateAgentPreset(name string, targets []agentPresetTarget) (string, []agentPresetTarget, error) {
	cleanName := strings.TrimSpace(stringsNoNUL(name))
	if runes := utf8.RuneCountInString(cleanName); runes < 1 || runes > presetMaxNameRunes {
		return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "preset name must be between 1 and 120 characters"}
	}
	for _, r := range cleanName {
		if r < 0x20 || r == 0x7f {
			return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "preset name contains invalid control characters"}
		}
	}
	if len(targets) < presetMinTargets || len(targets) > presetMaxTargets {
		return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "targets must contain between 2 and 8 entries"}
	}
	cleaned := make([]agentPresetTarget, 0, len(targets))
	for _, target := range targets {
		engine := strings.ToLower(strings.TrimSpace(target.Engine))
		if !validBatchEngine(engine) {
			return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "target engine must be codex, claude or antigravity"}
		}
		nodeID := strings.ToLower(strings.TrimSpace(target.NodeID))
		if nodeID != "" && !claudeUUID(nodeID) {
			return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "target nodeId must be a UUID"}
		}
		accountID := strings.TrimSpace(stringsNoNUL(target.NodeAccountID))
		if len(accountID) > 128 || (accountID != "" && accountID != "claude-default" && !claudeUUID(accountID)) {
			return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "invalid target nodeAccountId"}
		}
		model := strings.TrimSpace(stringsNoNUL(target.Model))
		effort := strings.TrimSpace(stringsNoNUL(target.Effort))
		if len(model) > 256 || len(effort) > 64 {
			return "", nil, &HTTPError{Status: 400, Code: "invalid_request", Message: "target model or effort is too long"}
		}
		cleaned = append(cleaned, agentPresetTarget{
			Engine:        engine,
			NodeID:        nodeID,
			NodeAccountID: accountID,
			Model:         model,
			Effort:        effort,
			Fast:          target.Fast,
		})
	}
	return cleanName, cleaned, nil
}

func (server *Server) routeBatches(ctx context.Context, response http.ResponseWriter, request *http.Request) (bool, error) {
	path := request.URL.Path
	if path == "/v1/conversation-batches" {
		switch request.Method {
		case http.MethodGet:
			return true, server.listConversationBatches(ctx, response, request)
		case http.MethodPost:
			return true, server.upsertConversationBatch(ctx, response, request)
		default:
			return true, foundation.WriteErrorJSON(response, 405, "GET or POST required", "method_not_allowed")
		}
	}
	if match := pathMatch(conversationBatchPattern, path); match != nil {
		if request.Method != http.MethodGet {
			return true, foundation.WriteErrorJSON(response, 405, "GET required", "method_not_allowed")
		}
		return true, server.getConversationBatch(ctx, response, request, strings.ToLower(match[1]))
	}
	if path == "/v1/agent-presets" {
		switch request.Method {
		case http.MethodGet:
			return true, server.listAgentPresets(ctx, response, request)
		case http.MethodPost:
			return true, server.createAgentPreset(ctx, response, request)
		default:
			return true, foundation.WriteErrorJSON(response, 405, "GET or POST required", "method_not_allowed")
		}
	}
	if match := pathMatch(agentPresetPattern, path); match != nil {
		if request.Method != http.MethodDelete {
			return true, foundation.WriteErrorJSON(response, 405, "DELETE required", "method_not_allowed")
		}
		return true, server.deleteAgentPreset(ctx, response, request, strings.ToLower(match[1]))
	}
	return false, nil
}

func (server *Server) upsertConversationBatch(ctx context.Context, response http.ResponseWriter, request *http.Request) error {
	principal, err := server.authorize(ctx, response, request, "admin", authOptions{CSRF: true})
	if err != nil || principal == nil {
		return err
	}
	storeID, err := viewStoreID(request)
	if err != nil {
		return err
	}
	var body struct {
		BatchID string             `json:"batchId"`
		Members []batchMemberInput `json:"members"`
	}
	if err := foundation.ReadJSON(request, &body, 64<<10); err != nil {
		return err
	}
	batchID, members, err := validateBatchUpsert(body.BatchID, body.Members)
	if err != nil {
		return err
	}
	tx, err := server.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, member := range members {
		var existingBatch string
		err := tx.QueryRow(ctx, `SELECT batch_id::text FROM mira_conversation_batches WHERE engine=$1 AND thread_id=$2`, member.Engine, member.ThreadID).Scan(&existingBatch)
		if err == nil {
			if existingBatch != batchID {
				return &HTTPError{Status: 409, Code: "batch_conflict", Message: "conversation already belongs to another batch"}
			}
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO mira_conversation_batches(batch_id,engine,thread_id,slot_index)
		  VALUES($1::uuid,$2,$3,$4) ON CONFLICT(batch_id,engine,thread_id) DO NOTHING`,
			batchID, member.Engine, member.ThreadID, member.SlotIndex); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	batch, found, err := server.readConversationBatch(ctx, storeID, batchID)
	if err != nil {
		return err
	}
	if !found {
		return writeJSON(response, 200, conversationBatchView{BatchID: batchID, Members: []batchMemberView{}})
	}
	return writeJSON(response, 200, batch)
}

func (server *Server) getConversationBatch(ctx context.Context, response http.ResponseWriter, request *http.Request, batchID string) error {
	principal, err := server.authorize(ctx, response, request, "trusted", authOptions{ClientType: "cli"})
	if err != nil || principal == nil {
		return err
	}
	storeID, err := viewStoreID(request)
	if err != nil {
		return err
	}
	batch, found, err := server.readConversationBatch(ctx, storeID, batchID)
	if err != nil {
		return err
	}
	if !found {
		return foundation.WriteErrorJSON(response, 404, "conversation batch not found", "not_found")
	}
	return writeJSON(response, 200, batch)
}

func (server *Server) listConversationBatches(ctx context.Context, response http.ResponseWriter, request *http.Request) error {
	principal, err := server.authorize(ctx, response, request, "trusted", authOptions{ClientType: "cli"})
	if err != nil || principal == nil {
		return err
	}
	storeID, err := viewStoreID(request)
	if err != nil {
		return err
	}
	query := request.URL.Query()
	rawThreads := query["threadId"]
	var batchIDs []string
	if len(rawThreads) > 0 {
		if len(rawThreads) > batchLookupMaxThreads {
			return &HTTPError{Status: 400, Code: "invalid_request", Message: "too many threadId parameters"}
		}
		threadIDs := make([]string, 0, len(rawThreads))
		for _, id := range rawThreads {
			cleaned := strings.ToLower(strings.TrimSpace(id))
			if !claudeUUID(cleaned) {
				return &HTTPError{Status: 400, Code: "invalid_request", Message: "invalid threadId"}
			}
			threadIDs = append(threadIDs, cleaned)
		}
		rows, err := server.pool.Query(ctx, `SELECT DISTINCT batch_id::text FROM mira_conversation_batches WHERE thread_id = ANY($1::text[])`, threadIDs)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			batchIDs = append(batchIDs, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	} else {
		limit := int(boundedQueryInteger(query.Get("limit"), 100, 1, batchListMaxLimit))
		rows, err := server.pool.Query(ctx, `SELECT batch_id::text FROM mira_conversation_batches
		  GROUP BY batch_id ORDER BY MAX(created_at) DESC, batch_id DESC LIMIT $1`, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			batchIDs = append(batchIDs, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if len(batchIDs) == 0 {
		return writeJSON(response, 200, map[string]any{"data": []conversationBatchView{}})
	}
	batches, err := server.readConversationBatches(ctx, storeID, batchIDs)
	if err != nil {
		return err
	}
	return writeJSON(response, 200, map[string]any{"data": batches})
}

func (server *Server) readConversationBatch(ctx context.Context, storeID, batchID string) (conversationBatchView, bool, error) {
	batches, err := server.readConversationBatches(ctx, storeID, []string{batchID})
	if err != nil {
		return conversationBatchView{}, false, err
	}
	if len(batches) == 0 {
		return conversationBatchView{}, false, nil
	}
	return batches[0], true, nil
}

func (server *Server) readConversationBatches(ctx context.Context, storeID string, batchIDs []string) ([]conversationBatchView, error) {
	rows, err := server.pool.Query(ctx, `SELECT m.batch_id::text, m.engine, m.thread_id, m.slot_index, m.created_at
	  FROM mira_conversation_batches m
	  WHERE m.batch_id = ANY($1::uuid[])
	    AND NOT (m.engine = 'codex' AND EXISTS (
	      SELECT 1 FROM mira_thread_actions d WHERE d.store_id = $2 AND d.thread_id = m.thread_id AND d.action = 'delete'
	    ))
	  ORDER BY m.slot_index ASC, m.created_at ASC, m.thread_id ASC`, batchIDs, storeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byID := make(map[string]*conversationBatchView, len(batchIDs))
	earliest := make(map[string]time.Time, len(batchIDs))
	for rows.Next() {
		var batchID, engine, threadID string
		var slotIndex int
		var createdAt time.Time
		if err := rows.Scan(&batchID, &engine, &threadID, &slotIndex, &createdAt); err != nil {
			return nil, err
		}
		entry := byID[batchID]
		if entry == nil {
			entry = &conversationBatchView{BatchID: batchID, Members: []batchMemberView{}}
			byID[batchID] = entry
			earliest[batchID] = createdAt
		} else if createdAt.Before(earliest[batchID]) {
			earliest[batchID] = createdAt
		}
		entry.Members = append(entry.Members, batchMemberView{
			Engine:    engine,
			ThreadID:  threadID,
			SlotIndex: slotIndex,
			CreatedAt: createdAt.UTC().Format(time.RFC3339Nano),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := make([]conversationBatchView, 0, len(byID))
	for _, id := range batchIDs {
		if entry := byID[id]; entry != nil && len(entry.Members) > 0 {
			entry.CreatedAt = earliest[id].UTC().Format(time.RFC3339Nano)
			result = append(result, *entry)
		}
	}
	return result, nil
}

func (server *Server) listAgentPresets(ctx context.Context, response http.ResponseWriter, request *http.Request) error {
	principal, err := server.authorize(ctx, response, request, "admin", authOptions{})
	if err != nil || principal == nil {
		return err
	}
	rows, err := server.pool.Query(ctx, `SELECT preset_id::text, name, targets, created_at, updated_at
	  FROM mira_agent_presets ORDER BY created_at ASC, preset_id ASC LIMIT $1`, presetMaxCount)
	if err != nil {
		return err
	}
	defer rows.Close()
	presets := []agentPresetView{}
	for rows.Next() {
		var preset agentPresetView
		var rawTargets []byte
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&preset.PresetID, &preset.Name, &rawTargets, &createdAt, &updatedAt); err != nil {
			return err
		}
		if err := json.Unmarshal(rawTargets, &preset.Targets); err != nil {
			preset.Targets = []agentPresetTarget{}
		}
		preset.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
		preset.UpdatedAt = updatedAt.UTC().Format(time.RFC3339Nano)
		presets = append(presets, preset)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return writeJSON(response, 200, map[string]any{"data": presets})
}

func (server *Server) createAgentPreset(ctx context.Context, response http.ResponseWriter, request *http.Request) error {
	principal, err := server.authorize(ctx, response, request, "admin", authOptions{CSRF: true})
	if err != nil || principal == nil {
		return err
	}
	var body struct {
		PresetID string              `json:"presetId"`
		Name     string              `json:"name"`
		Targets  []agentPresetTarget `json:"targets"`
	}
	if err := foundation.ReadJSON(request, &body, 32<<10); err != nil {
		return err
	}
	name, targets, err := validateAgentPreset(body.Name, body.Targets)
	if err != nil {
		return err
	}
	presetID := strings.ToLower(strings.TrimSpace(body.PresetID))
	if presetID == "" {
		presetID = uuid.NewString()
	} else if !claudeUUID(presetID) {
		return &HTTPError{Status: 400, Code: "invalid_request", Message: "presetId must be a UUID"}
	}
	encodedTargets, err := json.Marshal(targets)
	if err != nil {
		return err
	}
	var count int
	if err := server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_agent_presets WHERE preset_id <> $1::uuid`, presetID).Scan(&count); err != nil {
		return err
	}
	if count >= presetMaxCount {
		return &HTTPError{Status: 409, Code: "preset_limit_reached", Message: "at most 64 agent presets may be saved"}
	}
	var createdAt, updatedAt time.Time
	if err := server.pool.QueryRow(ctx, `INSERT INTO mira_agent_presets(preset_id,name,targets)
	  VALUES($1::uuid,$2,$3::jsonb)
	  ON CONFLICT(preset_id) DO UPDATE SET name=EXCLUDED.name, targets=EXCLUDED.targets, updated_at=NOW()
	  RETURNING created_at, updated_at`, presetID, name, encodedTargets).Scan(&createdAt, &updatedAt); err != nil {
		return err
	}
	return writeJSON(response, 201, agentPresetView{
		PresetID:  presetID,
		Name:      name,
		Targets:   targets,
		CreatedAt: createdAt.UTC().Format(time.RFC3339Nano),
		UpdatedAt: updatedAt.UTC().Format(time.RFC3339Nano),
	})
}

func (server *Server) deleteAgentPreset(ctx context.Context, response http.ResponseWriter, request *http.Request, presetID string) error {
	principal, err := server.authorize(ctx, response, request, "admin", authOptions{CSRF: true})
	if err != nil || principal == nil {
		return err
	}
	tag, err := server.pool.Exec(ctx, `DELETE FROM mira_agent_presets WHERE preset_id=$1::uuid`, presetID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return foundation.WriteErrorJSON(response, 404, "agent preset not found", "not_found")
	}
	return writeJSON(response, 200, map[string]any{"deleted": true, "presetId": presetID})
}
