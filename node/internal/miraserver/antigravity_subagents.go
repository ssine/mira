package miraserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	agySubagentSubpathPrefix = "subagent/"
	agyMaxSubagentsPerBatch  = 64
	agyMaxSubagentEvents     = 200
)

// agySubagentThreadID derives a deterministic RFC 4122 v5-shaped UUID for one
// native subagent inside a Mira Antigravity session. Both worker and server use
// the same formula so parent references and idempotent syncs agree on IDs.
func agySubagentThreadID(sessionID, nativeID string) string {
	sum := sha256.Sum256([]byte("mira-agy-subagent-v1:" + strings.ToLower(sessionID) + ":" + strings.ToLower(nativeID)))
	sum[6] = (sum[6] & 0x0f) | 0x50
	sum[8] = (sum[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func agySubagentTitle(role, typeName, nativeID string) string {
	short := nativeID
	if len(short) > 8 {
		short = short[:8]
	}
	if r := strings.TrimSpace(role); r != "" {
		return "子 Agent · " + r
	}
	if t := strings.TrimSpace(typeName); t != "" {
		return "子 Agent · " + t + " (" + short + ")"
	}
	return "子 Agent · " + short
}

func agyParseTimeOrNow(raw string) time.Time {
	if raw == "" {
		return time.Now().UTC()
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC()
	}
	return time.Now().UTC()
}

type agySubagentEventUpload struct {
	StepIndex int64           `json:"stepIndex"`
	Status    string          `json:"status"`
	CreatedAt string          `json:"createdAt"`
	Payload   json.RawMessage `json:"payload"`
}

type agySubagentUpload struct {
	NativeID       string                   `json:"nativeId"`
	ParentNativeID string                   `json:"parentNativeId"`
	Role           string                   `json:"role"`
	TypeName       string                   `json:"typeName"`
	Model          string                   `json:"model"`
	Status         string                   `json:"status"`
	StartedAt      string                   `json:"startedAt"`
	UpdatedAt      string                   `json:"updatedAt"`
	Events         []agySubagentEventUpload `json:"events"`
}

type agySubagentBatchRequest struct {
	RootNativeID string              `json:"rootNativeId"`
	Subagents    []agySubagentUpload `json:"subagents"`
}

func agyStoreSubagents(ctx context.Context, tx pgx.Tx, sessionID, turnID string, raw []byte) (map[string]string, error) {
	var req agySubagentBatchRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, claudeError(400, "Invalid Antigravity subagent batch")
	}
	if req.RootNativeID != "" && !claudeUUID(req.RootNativeID) {
		return nil, claudeError(400, "Invalid root native ID")
	}
	if len(req.Subagents) > agyMaxSubagentsPerBatch {
		return nil, claudeError(400, "Too many subagents in one batch")
	}
	totalEvents := 0
	threads := make(map[string]string, len(req.Subagents))
	for _, sub := range req.Subagents {
		if !claudeUUID(sub.NativeID) {
			return nil, claudeError(400, "Invalid subagent native ID")
		}
		if sub.ParentNativeID != "" && !claudeUUID(sub.ParentNativeID) {
			return nil, claudeError(400, "Invalid subagent parent native ID")
		}
		if req.RootNativeID != "" && strings.EqualFold(sub.NativeID, req.RootNativeID) {
			continue
		}
		totalEvents += len(sub.Events)
		if totalEvents > agyMaxSubagentEvents {
			return nil, claudeError(400, "Too many subagent events in one batch")
		}
		status := sub.Status
		switch status {
		case "", "running", "completed", "failed", "interrupted":
			if status == "" {
				status = "running"
			}
		default:
			return nil, claudeError(400, "Invalid subagent status")
		}

		threadID := agySubagentThreadID(sessionID, sub.NativeID)
		parentThreadID := sessionID
		var parentNativeArg any
		if sub.ParentNativeID != "" {
			parentNativeArg = sub.ParentNativeID
			if req.RootNativeID == "" || !strings.EqualFold(sub.ParentNativeID, req.RootNativeID) {
				parentThreadID = agySubagentThreadID(sessionID, sub.ParentNativeID)
			}
		}
		role := truncate(stringsNoNUL(strings.TrimSpace(sub.Role)), 256)
		typeName := truncate(stringsNoNUL(strings.TrimSpace(sub.TypeName)), 128)
		model := truncate(stringsNoNUL(strings.TrimSpace(sub.Model)), 128)
		startedAt := agyParseTimeOrNow(sub.StartedAt)
		updatedAt := agyParseTimeOrNow(sub.UpdatedAt)
		if updatedAt.Before(startedAt) {
			updatedAt = startedAt
		}

		_, err := tx.Exec(ctx, `INSERT INTO mira_agy_subagents(
  thread_id,session_id,native_id,parent_thread_id,parent_native_id,turn_id,role,type_name,model,status,started_at,updated_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
ON CONFLICT(session_id,native_id) DO UPDATE SET
  parent_thread_id = CASE WHEN mira_agy_subagents.parent_native_id IS NULL AND EXCLUDED.parent_native_id IS NOT NULL THEN EXCLUDED.parent_thread_id ELSE mira_agy_subagents.parent_thread_id END,
  parent_native_id = COALESCE(mira_agy_subagents.parent_native_id, EXCLUDED.parent_native_id),
  turn_id = COALESCE(EXCLUDED.turn_id, mira_agy_subagents.turn_id),
  role = CASE WHEN EXCLUDED.role <> '' THEN EXCLUDED.role ELSE mira_agy_subagents.role END,
  type_name = CASE WHEN EXCLUDED.type_name <> '' THEN EXCLUDED.type_name ELSE mira_agy_subagents.type_name END,
  model = CASE WHEN EXCLUDED.model <> '' THEN EXCLUDED.model ELSE mira_agy_subagents.model END,
  status = EXCLUDED.status,
  started_at = LEAST(mira_agy_subagents.started_at, EXCLUDED.started_at),
  updated_at = GREATEST(mira_agy_subagents.updated_at, EXCLUDED.updated_at)`,
			threadID, sessionID, sub.NativeID, parentThreadID, parentNativeArg, turnID, role, typeName, model, status, startedAt, updatedAt)
		if err != nil {
			return nil, err
		}

		changedEvents := false
		for _, ev := range sub.Events {
			if ev.StepIndex < 0 {
				return nil, claudeError(400, "Invalid subagent step index")
			}
			if len(ev.Payload) == 0 || !json.Valid(ev.Payload) {
				return nil, claudeError(400, "Invalid subagent event payload")
			}
			seq := ev.StepIndex + 1
			digest := agyDigest(ev.Payload)
			evStatus := truncate(stringsNoNUL(ev.Status), 32)
			evAt := agyParseTimeOrNow(ev.CreatedAt)
			tag, err := tx.Exec(ctx, `INSERT INTO mira_agy_subagent_events(thread_id,session_id,step_index,seq,status,payload,digest,created_at,updated_at)
 VALUES($1,$2,$3,$4,$5,$6::json,$7,$8,now())
 ON CONFLICT(thread_id,step_index) DO UPDATE SET
  status=EXCLUDED.status, payload=EXCLUDED.payload, digest=EXCLUDED.digest, updated_at=now()
 WHERE mira_agy_subagent_events.digest <> EXCLUDED.digest`,
				threadID, sessionID, ev.StepIndex, seq, evStatus, string(ev.Payload), digest, evAt)
			if err != nil {
				return nil, err
			}
			if tag.RowsAffected() > 0 {
				changedEvents = true
			}
		}

		if changedEvents {
			if err := agyRecomputeSubagentRollup(ctx, tx, threadID); err != nil {
				return nil, err
			}
		}
		threads[sub.NativeID] = threadID
	}
	if len(threads) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE mira_agy_sessions SET updated_at=GREATEST(updated_at,now()) WHERE id=$1`, sessionID); err != nil {
			return nil, err
		}
	}
	return threads, nil
}

func agyRecomputeSubagentRollup(ctx context.Context, tx pgx.Tx, threadID string) error {
	rows, err := tx.Query(ctx, `SELECT seq,payload::text FROM mira_agy_subagent_events WHERE thread_id=$1 ORDER BY seq`, threadID)
	if err != nil {
		return err
	}
	var maxSeq, inTok, cachedTok, outTok int64
	latestModel := ""
	for rows.Next() {
		var seq int64
		var raw string
		if err = rows.Scan(&seq, &raw); err != nil {
			rows.Close()
			return err
		}
		if seq > maxSeq {
			maxSeq = seq
		}
		var step struct {
			Type            string `json:"type"`
			Model           string `json:"model"`
			InputTokens     int64  `json:"input_tokens"`
			CacheReadTokens int64  `json:"cache_read_tokens"`
			OutputTokens    int64  `json:"output_tokens"`
		}
		if json.Unmarshal([]byte(raw), &step) != nil {
			continue
		}
		if step.Model != "" {
			latestModel = truncate(stringsNoNUL(step.Model), 128)
		}
		if step.Type == "PLANNER_RESPONSE" || step.InputTokens > 0 || step.CacheReadTokens > 0 || step.OutputTokens > 0 {
			if step.InputTokens > 0 && step.InputTokens < agyMaxTokenCount {
				inTok += step.InputTokens
			}
			if step.CacheReadTokens > 0 && step.CacheReadTokens < agyMaxTokenCount {
				cachedTok += step.CacheReadTokens
			}
			if step.OutputTokens > 0 && step.OutputTokens < agyMaxTokenCount {
				outTok += step.OutputTokens
			}
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE mira_agy_subagents
 SET next_seq=GREATEST(next_seq,$2),
     input_tokens=$3,
     cached_tokens=$4,
     output_tokens=$5,
     model=CASE WHEN $6<>'' THEN $6 ELSE model END
 WHERE thread_id=$1`, threadID, maxSeq+1, inTok, cachedTok, outTok, latestModel)
	return err
}

func agySettleSubagents(ctx context.Context, tx pgx.Tx, sessionID, terminalStatus string) error {
	settled := "completed"
	switch terminalStatus {
	case "interrupted":
		settled = "interrupted"
	case "failed":
		settled = "failed"
	}
	_, err := tx.Exec(ctx, `UPDATE mira_agy_subagents SET status=$2,updated_at=now() WHERE session_id=$1 AND status='running'`, sessionID, settled)
	return err
}

func (s *Server) agySubagentEventTotals(ctx context.Context, whereSQL string, arg string, fallbackModel string) (*agyCostTotals, error) {
	totals := &agyCostTotals{}
	rows, err := s.pool.Query(ctx, `SELECT payload::text FROM mira_agy_subagent_events WHERE `+whereSQL+` ORDER BY seq`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		var step struct {
			Type            string `json:"type"`
			Model           string `json:"model"`
			InputTokens     *int64 `json:"input_tokens"`
			CacheReadTokens *int64 `json:"cache_read_tokens"`
			OutputTokens    *int64 `json:"output_tokens"`
		}
		if json.Unmarshal([]byte(raw), &step) != nil {
			continue
		}
		if step.Type != "PLANNER_RESPONSE" && step.InputTokens == nil && step.CacheReadTokens == nil && step.OutputTokens == nil {
			continue
		}
		model := step.Model
		if model == "" {
			model = fallbackModel
		}
		totals.applyUsage(&agyUsagePayload{
			InputTokens:      step.InputTokens,
			CachedReadTokens: step.CacheReadTokens,
			OutputTokens:     step.OutputTokens,
		}, model)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return totals, nil
}

func agyCombineTotals(self, sub *agyCostTotals) *agyCostTotals {
	combined := &agyCostTotals{}
	for _, src := range []*agyCostTotals{self, sub} {
		if src == nil {
			continue
		}
		combined.observed = combined.observed || src.observed
		combined.usagePartial = combined.usagePartial || src.usagePartial
		combined.priced += src.priced
		combined.unpriced += src.unpriced
		combined.inputTokens += src.inputTokens
		combined.cachedTokens += src.cachedTokens
		combined.outputTokens += src.outputTokens
		combined.input.Add(&combined.input, &src.input)
		combined.cached.Add(&combined.cached, &src.cached)
		combined.write.Add(&combined.write, &src.write)
		combined.output.Add(&combined.output, &src.output)
		for _, m := range src.models {
			combined.models = agyAppendUnique(combined.models, m)
		}
		for _, srcURL := range src.sources {
			combined.sources = agyAppendUnique(combined.sources, srcURL)
		}
		for _, r := range src.reasons {
			combined.reasons = agyAppendUnique(combined.reasons, r)
		}
	}
	return combined
}

func agyTotalDollars(t *agyCostTotals) float64 {
	sum := new(big.Int).Add(&t.input, &t.cached)
	sum.Add(sum, &t.write)
	sum.Add(sum, &t.output)
	return agyDollars(sum)
}

func (s *Server) agySubagentCount(ctx context.Context, sessionID string) (direct int64, total int64, err error) {
	err = s.pool.QueryRow(ctx, `SELECT
 COALESCE(count(*) FILTER (WHERE parent_thread_id=$1),0),
 COALESCE(count(*),0)
 FROM mira_agy_subagents WHERE session_id=$1`, sessionID).Scan(&direct, &total)
	return direct, total, err
}

func (s *Server) agySubagentSummary(ctx context.Context, threadID string, includeUsage bool) (map[string]any, error) {
	var sessionID, nativeID, parentThreadID, role, typeName, subModel, status string
	var nodeID, acctID, cwd, sessionModel, effort string
	var archived bool
	var activeTurn *string
	var nextSeq, childCount, itemCount int64
	var startedAt, updatedAt time.Time
	err := s.pool.QueryRow(ctx, `SELECT
 sub.session_id::text, sub.native_id::text, sub.parent_thread_id::text,
 sub.role, sub.type_name, sub.model, sub.status, sub.next_seq,
 sub.started_at, sub.updated_at,
 s.node_id::text, s.account_id::text, s.cwd, s.model, s.effort, s.archived, s.active_turn::text,
 (SELECT count(*) FROM mira_agy_subagents c WHERE c.parent_thread_id=sub.thread_id),
 (SELECT count(*) FROM mira_agy_subagent_events e WHERE e.thread_id=sub.thread_id)
 FROM mira_agy_subagents sub
 JOIN mira_agy_sessions s ON s.id=sub.session_id
 WHERE sub.thread_id=$1`, threadID).Scan(
		&sessionID, &nativeID, &parentThreadID,
		&role, &typeName, &subModel, &status, &nextSeq,
		&startedAt, &updatedAt,
		&nodeID, &acctID, &cwd, &sessionModel, &effort, &archived, &activeTurn,
		&childCount, &itemCount,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, claudeError(404, "Antigravity conversation not found")
	}
	if err != nil {
		return nil, err
	}
	model := subModel
	if model == "" {
		model = sessionModel
	}
	actState := "idle"
	if status == "running" && activeTurn != nil && s.channel.IsConnected(nodeID) {
		actState = "running"
	}
	if itemCount == 0 && nextSeq > 1 {
		itemCount = nextSeq - 1
	}
	out := map[string]any{
		"engine":          agyEngine,
		"threadId":        threadID,
		"sessionId":       sessionID,
		"subpath":         agySubagentSubpathPrefix + nativeID,
		"nativeId":        nativeID,
		"parentThreadId":  parentThreadID,
		"listRoot":        false,
		"title":           agySubagentTitle(role, typeName, nativeID),
		"role":            role,
		"typeName":        typeName,
		"status":          status,
		"cwd":             cwd,
		"model":           model,
		"reasoningEffort": effort,
		"nodeId":          nodeID,
		"runtimeNodeId":   nodeID,
		"sourceNodeId":    nodeID,
		"nodeAccountId":   acctID,
		"archived":        archived,
		"generation":      int64(1),
		"itemCount":       itemCount,
		"childCount":      childCount,
		"descendantCount": childCount,
		"subagentCount":   childCount,
		"hasSubagents":    childCount > 0,
		"createdAt":       startedAt,
		"updatedAt":       updatedAt,
		"activity":        map[string]any{"state": actState, "generation": 1, "itemCount": itemCount},
	}
	if includeUsage {
		totals, err := s.agySubagentEventTotals(ctx, "thread_id=$1", threadID, model)
		if err != nil {
			return nil, err
		}
		usage := totals.tokenUsageMap()
		est := totals.estimateMap()
		out["tokenUsage"] = usage
		out["costEstimate"] = est
		out["tokenUsageSummary"] = map[string]any{
			"total":             usage,
			"self":              usage,
			"includesSubagents": false,
			"scope":             "antigravity_subagent",
		}
	}
	return out, nil
}

func (s *Server) agyListChildren(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	parent := q.Get("parentThreadId")
	if !claudeUUID(parent) {
		return claudeError(400, "Invalid parent")
	}
	cur := claudeListCursor{
		At:     time.Now().Add(24 * time.Hour),
		ID:     "ffffffff-ffff-ffff-ffff-ffffffffffff",
		Parent: parent,
	}
	if raw := q.Get("cursor"); raw != "" {
		buf, e := base64.RawURLEncoding.DecodeString(raw)
		if e != nil || json.Unmarshal(buf, &cur) != nil || !claudeUUID(cur.ID) || cur.Parent != parent {
			return claudeError(400, "Invalid cursor")
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT thread_id::text,started_at FROM mira_agy_subagents
 WHERE parent_thread_id=$1 AND (started_at,thread_id)<($2,$3::uuid)
 ORDER BY started_at DESC,thread_id DESC LIMIT 51`, parent, cur.At, cur.ID)
	if err != nil {
		return err
	}
	type ref struct {
		id string
		at time.Time
	}
	var refs []ref
	for rows.Next() {
		var x ref
		if err = rows.Scan(&x.id, &x.at); err != nil {
			rows.Close()
			return err
		}
		refs = append(refs, x)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	var next any
	if len(refs) > 50 {
		refs = refs[:50]
		last := refs[len(refs)-1]
		cur.ID = last.id
		cur.At = last.at
		b, _ := json.Marshal(cur)
		next = base64.RawURLEncoding.EncodeToString(b)
	}
	data := make([]map[string]any, 0, len(refs))
	for _, x := range refs {
		item, err := s.agySubagentSummary(ctx, x.id, false)
		if err != nil {
			return err
		}
		data = append(data, item)
	}
	return writeJSON(w, 200, map[string]any{"data": data, "paged": true, "nextCursor": next})
}

func (s *Server) agySubagentChildren(ctx context.Context, w http.ResponseWriter, sessionID string) error {
	rows, err := s.pool.Query(ctx, `SELECT thread_id::text,native_id::text,parent_thread_id::text,role,type_name,status
 FROM mira_agy_subagents WHERE session_id=$1 ORDER BY started_at,thread_id`, sessionID)
	if err != nil {
		return err
	}
	defer rows.Close()
	data := []map[string]any{}
	for rows.Next() {
		var threadID, nativeID, parentID, role, typeName, status string
		if err = rows.Scan(&threadID, &nativeID, &parentID, &role, &typeName, &status); err != nil {
			return err
		}
		data = append(data, map[string]any{
			"threadId":       threadID,
			"subpath":        agySubagentSubpathPrefix + nativeID,
			"nativeId":       nativeID,
			"parentThreadId": parentID,
			"rootThreadId":   sessionID,
			"title":          agySubagentTitle(role, typeName, nativeID),
			"role":           role,
			"typeName":       typeName,
			"status":         status,
			"sourceKind":     "antigravity_subagent",
		})
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"data": data})
}

func (s *Server) agySubagentHistory(ctx context.Context, w http.ResponseWriter, r *http.Request, sessionID string) error {
	q := r.URL.Query()
	subpath := q.Get("subpath")
	nativeID, ok := strings.CutPrefix(subpath, agySubagentSubpathPrefix)
	if !ok || !claudeUUID(nativeID) {
		return claudeError(400, "Invalid Antigravity subagent subpath")
	}
	threadID := agySubagentThreadID(sessionID, nativeID)
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_agy_subagents WHERE thread_id=$1 AND session_id=$2)`, threadID, sessionID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return claudeError(404, "Antigravity subagent not found")
	}
	session, err := s.agySessionBase(ctx, sessionID)
	if err != nil {
		return err
	}
	after := q.Has("after")
	field, cmp, order := "before", "<", "DESC"
	if after {
		field, cmp, order = "after", ">", "ASC"
	}
	cursor, parseErr := strconv.ParseInt(q.Get(field), 10, 64)
	if q.Has(field) && (parseErr != nil || cursor < 0) {
		return claudeError(400, "Invalid Antigravity subagent cursor")
	}
	if !after && cursor == 0 {
		cursor = 1 << 62
	}
	rows, err := s.pool.Query(ctx, `SELECT seq,payload,created_at FROM mira_agy_subagent_events WHERE thread_id=$1 AND seq`+cmp+`$2 ORDER BY seq `+order+` LIMIT 201`, threadID, cursor)
	if err != nil {
		return err
	}
	defer rows.Close()
	data := []map[string]any{}
	var more bool
	var totalBytes int
	for rows.Next() {
		if len(data) == 200 || totalBytes >= 4<<20 {
			more = true
			break
		}
		var seq int64
		var raw json.RawMessage
		var at time.Time
		if err = rows.Scan(&seq, &raw, &at); err != nil {
			return err
		}
		totalBytes += len(raw)
		data = append(data, map[string]any{"seq": seq, "payload": raw, "createdAt": at})
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if !after {
		for l, h := 0, len(data)-1; l < h; l, h = l+1, h-1 {
			data[l], data[h] = data[h], data[l]
		}
	}
	var first, last int64
	if len(data) > 0 {
		first = data[0]["seq"].(int64)
		last = data[len(data)-1]["seq"].(int64)
	}
	return writeJSON(w, 200, map[string]any{"session": session, "data": data, "earliest": first, "cursor": last, "more": more})
}
