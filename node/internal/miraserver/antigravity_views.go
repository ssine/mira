package miraserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/coldstore"
)

const (
	agyPricingDate      = "2026-12-06"
	geminiPricingSource = "https://ai.google.dev/gemini-api/docs/pricing"
	claudePricingSource = "https://docs.anthropic.com/en/docs/about-claude/pricing"
	agyMaxTokenCount    = int64(1) << 40
)

type agyPrice struct {
	input, cached, write, output int64 // nanodollars per token
	source                       string
}

// Public Gemini Developer API paid-tier list prices (nanodollars per token),
// longest prefix first. Output rates include thinking tokens, matching ACP
// Usage.OutputTokens (which includes thoughtTokens).
var agyGeminiPrices = []struct {
	prefix string
	price  agyPrice
}{
	{"gemini-4-carbon", agyPrice{input: 4_000, cached: 200, write: 4_000, output: 20_000, source: geminiPricingSource}},
	{"gemini-4-argon", agyPrice{input: 4_000, cached: 200, write: 4_000, output: 20_000, source: geminiPricingSource}},
	{"gemini-4-neon", agyPrice{input: 3_000, cached: 150, write: 3_000, output: 15_000, source: geminiPricingSource}},
	{"gemini-4-hydrogen", agyPrice{input: 1_500, cached: 75, write: 1_500, output: 7_500, source: geminiPricingSource}},
	{"gemini-3.8-flash", agyPrice{input: 750, cached: 75, write: 750, output: 3_750, source: geminiPricingSource}},
	{"gemini-3.7-flash", agyPrice{input: 750, cached: 75, write: 750, output: 3_750, source: geminiPricingSource}},
	{"gemini-3.6-flash", agyPrice{input: 750, cached: 75, write: 750, output: 3_750, source: geminiPricingSource}},
	{"gemini-3.5-flash", agyPrice{input: 1_500, cached: 150, write: 1_500, output: 9_000, source: geminiPricingSource}},
	{"gemini-3.1-pro", agyPrice{input: 2_000, cached: 200, write: 2_000, output: 12_000, source: geminiPricingSource}},
	{"gemini-3-pro", agyPrice{input: 2_000, cached: 200, write: 2_000, output: 12_000, source: geminiPricingSource}},
	{"gemini-3-flash", agyPrice{input: 500, cached: 50, write: 500, output: 3_000, source: geminiPricingSource}},
	{"gemini-2.5-pro", agyPrice{input: 1_250, cached: 125, write: 1_250, output: 10_000, source: geminiPricingSource}},
	{"gemini-2.5-flash-lite", agyPrice{input: 100, cached: 10, write: 100, output: 400, source: geminiPricingSource}},
	{"gemini-2.5-flash", agyPrice{input: 300, cached: 30, write: 300, output: 2_500, source: geminiPricingSource}},
}

var agyExcludedSuffixes = []string{"-lite", "-image", "-tts", "-transcribe", "-audio", "-embedding", "-live", "-robotics", "-omni"}

func agyModelPrice(model string) (agyPrice, bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return agyPrice{}, false
	}
	m = strings.TrimPrefix(m, "models/")
	for _, entry := range agyGeminiPrices {
		if m == entry.prefix {
			return entry.price, true
		}
		if strings.HasPrefix(m, entry.prefix+"-") {
			rest := m[len(entry.prefix):]
			excluded := false
			for _, bad := range agyExcludedSuffixes {
				if strings.Contains(rest, bad) {
					excluded = true
					break
				}
			}
			if !excluded {
				return entry.price, true
			}
		}
	}
	if cp, ok := claudeModelPrice(m); ok {
		return agyPrice{
			input:  cp.input,
			cached: cp.cacheRead,
			write:  cp.input * 5 / 4,
			output: cp.output,
			source: claudePricingSource,
		}, true
	}
	return agyPrice{}, false
}

type agyUsagePayload struct {
	InputTokens       *int64 `json:"inputTokens"`
	OutputTokens      *int64 `json:"outputTokens"`
	CachedReadTokens  *int64 `json:"cachedReadTokens"`
	CachedWriteTokens *int64 `json:"cachedWriteTokens"`
	ThoughtTokens     *int64 `json:"thoughtTokens"`
	TotalTokens       *int64 `json:"totalTokens"`
}

type agyCostTotals struct {
	observed, usagePartial       bool
	priced, unpriced             int64
	inputTokens, cachedTokens    int64
	outputTokens                 int64
	models, sources, reasons     []string
	input, cached, write, output big.Int
}

func agyAppendUnique(list []string, value string) []string {
	if value == "" {
		return list
	}
	for _, item := range list {
		if item == value {
			return list
		}
	}
	return append(list, value)
}

func agyAddPrice(target *big.Int, tokens, rate int64) {
	if tokens == 0 || rate == 0 {
		return
	}
	target.Add(target, new(big.Int).Mul(big.NewInt(tokens), big.NewInt(rate)))
}

func agyDollars(value *big.Int) float64 {
	result, _ := new(big.Rat).SetFrac(value, big.NewInt(1_000_000_000)).Float64()
	return result
}

func (t *agyCostTotals) applyUsage(usage *agyUsagePayload, model string) {
	if usage == nil {
		t.unpriced++
		t.usagePartial = true
		t.reasons = agyAppendUnique(t.reasons, "missing_request_usage")
		return
	}
	read := func(p *int64) (int64, bool) {
		if p == nil {
			return 0, true
		}
		if *p < 0 || *p >= agyMaxTokenCount {
			return 0, false
		}
		return *p, true
	}
	in, ok1 := read(usage.InputTokens)
	out, ok2 := read(usage.OutputTokens)
	cached, ok3 := read(usage.CachedReadTokens)
	write, ok4 := read(usage.CachedWriteTokens)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		t.unpriced++
		t.usagePartial = true
		t.reasons = agyAppendUnique(t.reasons, "invalid_usage")
		return
	}
	totalInput := in + cached + write
	if totalInput == 0 && out == 0 {
		t.observed = true
		return
	}
	t.observed = true
	t.inputTokens += totalInput
	t.cachedTokens += cached
	t.outputTokens += out
	model = stringsNoNUL(model)
	price, ok := agyModelPrice(model)
	if !ok {
		t.unpriced++
		t.reasons = agyAppendUnique(t.reasons, "unknown_model")
		return
	}
	agyAddPrice(&t.input, in, price.input)
	agyAddPrice(&t.cached, cached, price.cached)
	agyAddPrice(&t.write, write, price.write)
	agyAddPrice(&t.output, out, price.output)
	t.priced++
	t.models = agyAppendUnique(t.models, model)
	t.sources = agyAppendUnique(t.sources, price.source)
}

func (t *agyCostTotals) estimateMap() map[string]any {
	available := t.priced > 0 || (t.observed && t.unpriced == 0 && len(t.reasons) == 0)
	status := "unavailable"
	if available {
		status = "complete"
		if len(t.reasons) > 0 {
			status = "partial"
		}
	}
	var amount any
	if available {
		sum := new(big.Int).Add(&t.input, &t.cached)
		sum.Add(sum, &t.write)
		sum.Add(sum, &t.output)
		amount = agyDollars(sum)
	}
	source := geminiPricingSource
	if len(t.sources) > 0 {
		source = t.sources[0]
	}
	return map[string]any{
		"currency":         "USD",
		"basis":            "standard",
		"pricingDate":      agyPricingDate,
		"pricingSource":    source,
		"pricingSources":   append([]string{}, t.sources...),
		"status":           status,
		"amount":           amount,
		"breakdown":        map[string]any{"input": agyDollars(&t.input), "cached": agyDollars(&t.cached), "write": agyDollars(&t.write), "output": agyDollars(&t.output)},
		"models":           append([]string{}, t.models...),
		"pricedRequests":   t.priced,
		"unpricedRequests": t.unpriced,
		"reasons":          append([]string{}, t.reasons...),
	}
}

func (t *agyCostTotals) tokenUsageMap() map[string]any {
	status := "unavailable"
	var in, out, cached any
	if t.observed {
		in, out, cached = t.inputTokens, t.outputTokens, t.cachedTokens
		status = "complete"
		if t.usagePartial {
			status = "partial"
		}
	}
	return map[string]any{
		"inputTokens":       in,
		"outputTokens":      out,
		"cachedInputTokens": cached,
		"status":            status,
	}
}

func agyActiveMillis(start, end int64, intervals [][2]int64) int64 {
	if end <= start {
		return 0
	}
	sort.Slice(intervals, func(i, j int) bool { return intervals[i][0] < intervals[j][0] })
	covered, cursor := int64(0), start
	for _, iv := range intervals {
		from := max(iv[0], cursor)
		to := min(iv[1], end)
		if to > from {
			covered += to - from
			cursor = to
		}
	}
	return end - start - covered
}

type agyTurnMeta struct {
	id          string
	status      string
	inherited   bool
	startedAt   time.Time
	resultAt    time.Time
	finishedAt  time.Time
	hasResult   bool
	hasFinish   bool
	steerUsers  int64
	steerAcks   int64
	resultCount int64
	model       string
	totals      agyCostTotals
}

func (t *agyTurnMeta) completedAt() (time.Time, bool) {
	if t.status == "running" {
		return time.Time{}, false
	}
	if t.hasResult {
		return t.resultAt, true
	}
	if t.hasFinish {
		return t.finishedAt, true
	}
	return time.Time{}, false
}

func agyModelFromConfigUpdate(update map[string]any) string {
	opts, _ := update["configOptions"].([]any)
	for _, item := range opts {
		opt, _ := item.(map[string]any)
		if opt == nil {
			continue
		}
		if opt["category"] == "model" || opt["id"] == "model" {
			if value, _ := opt["currentValue"].(string); value != "" {
				return value
			}
		}
	}
	return ""
}

type agyMetrics struct {
	sessionTotals agyCostTotals
	turns         map[string]*agyTurnMeta
	turnOrder     []string
}

func (s *Server) agyComputeMetrics(ctx context.Context, sessionID, sessionModel string) (*agyMetrics, error) {
	return agyComputeMetricsQuery(ctx, s.pool, sessionID, sessionModel)
}

func agyComputeMetricsQuery(ctx context.Context, q agyQuerier, sessionID, sessionModel string) (*agyMetrics, error) {
	m := &agyMetrics{turns: map[string]*agyTurnMeta{}}
	rows, err := q.Query(ctx, `SELECT id::text,status,created_at,inherited FROM mira_agy_turns WHERE session_id=$1 ORDER BY created_at,id`, sessionID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		turn := &agyTurnMeta{}
		if err = rows.Scan(&turn.id, &turn.status, &turn.startedAt, &turn.inherited); err != nil {
			rows.Close()
			return nil, err
		}
		m.turns[turn.id] = turn
		m.turnOrder = append(m.turnOrder, turn.id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	evRows, err := q.Query(ctx, `SELECT turn_id::text,created_at,payload::text FROM mira_agy_events
 WHERE session_id=$1 AND `+agyUsageEventFilterSQL+`
 ORDER BY seq`, sessionID)
	if err != nil {
		return nil, err
	}
	defer evRows.Close()
	currentModel := ""
	for evRows.Next() {
		var turnID, raw string
		var createdAt time.Time
		if err = evRows.Scan(&turnID, &createdAt, &raw); err != nil {
			return nil, err
		}
		turn := m.turns[turnID]
		if turn == nil {
			continue
		}
		var doc struct {
			Type   string `json:"type"`
			Steer  bool   `json:"steer"`
			Model  string `json:"model"`
			Result *struct {
				StopReason string           `json:"stopReason"`
				Usage      *agyUsagePayload `json:"usage"`
			} `json:"result"`
			Update map[string]any `json:"update"`
		}
		if json.Unmarshal([]byte(raw), &doc) != nil {
			continue
		}
		switch doc.Type {
		case "user":
			if doc.Steer {
				turn.steerUsers++
			} else if createdAt.Before(turn.startedAt) {
				turn.startedAt = createdAt
			}
			if doc.Model != "" {
				turn.model = doc.Model
				currentModel = doc.Model
			}
		case "steer_ack":
			turn.steerAcks++
		case "acp":
			if mod := agyModelFromConfigUpdate(doc.Update); mod != "" {
				turn.model = mod
				currentModel = mod
			}
		case "result":
			turn.resultCount++
			if !turn.hasResult || createdAt.After(turn.resultAt) {
				turn.resultAt = createdAt
				turn.hasResult = true
			}
			model := doc.Model
			if model == "" {
				model = turn.model
			}
			if model == "" {
				model = currentModel
			}
			if model == "" {
				model = sessionModel
			}
			if doc.Model != "" {
				currentModel = doc.Model
			}
			var usage *agyUsagePayload
			if doc.Result != nil {
				usage = doc.Result.Usage
			}
			turn.totals.applyUsage(usage, model)
			if !turn.inherited {
				m.sessionTotals.applyUsage(usage, model)
			}
		case "finished":
			if !turn.hasFinish || createdAt.After(turn.finishedAt) {
				turn.finishedAt = createdAt
				turn.hasFinish = true
			}
		}
	}
	if err = evRows.Err(); err != nil {
		return nil, err
	}
	// Each steered session/prompt returns its own usage slice from agy ACP.
	// Older Nodes (< 1.0.147) discarded steer responses, leaving only the
	// pre-steer primary result; mark those turns partial and omit outputRate.
	for _, tid := range m.turnOrder {
		turn := m.turns[tid]
		if turn == nil || turn.status == "running" || !turn.hasResult {
			continue
		}
		expected := int64(1) + max(turn.steerUsers, turn.steerAcks)
		if turn.resultCount < expected {
			missing := expected - turn.resultCount
			turn.totals.unpriced += missing
			turn.totals.usagePartial = true
			turn.totals.reasons = agyAppendUnique(turn.totals.reasons, "missing_request_usage")
			if !turn.inherited {
				m.sessionTotals.unpriced += missing
				m.sessionTotals.usagePartial = true
				m.sessionTotals.reasons = agyAppendUnique(m.sessionTotals.reasons, "missing_request_usage")
			}
		}
	}
	return m, nil
}

func (s *Server) agyUsageRollup(ctx context.Context, sessionID, sessionModel string, forked bool, selfTotals *agyCostTotals) (map[string]any, error) {
	return agyUsageRollupQuery(ctx, s.pool, sessionID, sessionModel, forked, selfTotals)
}

func agyUsageRollupQuery(ctx context.Context, q agyQuerier, sessionID, sessionModel string, forked bool, selfTotals *agyCostTotals) (map[string]any, error) {
	_, subCount, err := agySubagentCountQuery(ctx, q, sessionID)
	if err != nil {
		return nil, err
	}
	selfUsage := selfTotals.tokenUsageMap()
	totalTotals := selfTotals
	var subTotals *agyCostTotals
	if subCount > 0 {
		subTotals, err = agySubagentEventTotalsQuery(ctx, q, "session_id=$1", sessionID, sessionModel)
		if err != nil {
			return nil, err
		}
		totalTotals = agyCombineTotals(selfTotals, subTotals)
	}
	totalUsage := totalTotals.tokenUsageMap()
	est := totalTotals.estimateMap()
	scope := "antigravity_session"
	if forked {
		scope = "fork"
		est["scope"] = "fork"
	}
	summary := map[string]any{
		"total":             totalUsage,
		"self":              selfUsage,
		"includesSubagents": subCount > 0,
		"subagentCount":     subCount,
		"scope":             scope,
	}
	if subCount > 0 {
		est["includesSubagents"] = true
		est["subagentCount"] = subCount
		est["selfAmount"] = agyTotalDollars(selfTotals)
		est["subagentAmount"] = agyTotalDollars(subTotals)
		summary["subagents"] = subTotals.tokenUsageMap()
	}
	return map[string]any{
		"costEstimate":      est,
		"tokenUsage":        totalUsage,
		"tokenUsageSummary": summary,
	}, nil
}

func (s *Server) agyCosts(ctx context.Context, w http.ResponseWriter, r *http.Request, id string) error {
	var sessionModel string
	var forked bool
	err := s.pool.QueryRow(ctx, `SELECT model,forked_from_session_id IS NOT NULL FROM mira_agy_sessions WHERE id=$1`, id).Scan(&sessionModel, &forked)
	if errors.Is(err, pgx.ErrNoRows) {
		return claudeError(404, "Antigravity session not found")
	}
	if err != nil {
		return err
	}
	ids := r.URL.Query()["turnId"]
	if len(ids) > 200 {
		return claudeError(400, "Too many turn IDs")
	}
	for _, tid := range ids {
		if !claudeUUID(tid) {
			return claudeError(400, "Invalid turn ID")
		}
	}
	m, err := s.agyComputeMetrics(ctx, id, sessionModel)
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		ids = m.turnOrder
	}
	intervals := map[string][][2]int64{}
	if len(ids) > 0 {
		// Filter on raw JSON text and decode in Go so escaped NUL (\u0000) in
		// unrelated tool output fields never triggers PostgreSQL SQLSTATE 22P05.
		spanRows, err := s.pool.Query(ctx, `SELECT turn_id::text,created_at,payload::text
 FROM mira_agy_events
 WHERE session_id=$1 AND turn_id=ANY($2::uuid[])
  AND (payload::text ~ '"sessionUpdate"[[:space:]]*:[[:space:]]*"(tool_call|tool_call_update)"'
    OR payload::text ~ '"type"[[:space:]]*:[[:space:]]*"(question|answer)"')
 ORDER BY seq`, id, ids)
		if err != nil {
			return err
		}
		type spanBound struct{ start, end int64 }
		spans := map[string]map[string]*spanBound{}
		for spanRows.Next() {
			var turnID, raw string
			var at time.Time
			if err = spanRows.Scan(&turnID, &at, &raw); err != nil {
				spanRows.Close()
				return err
			}
			var doc struct {
				Type       string `json:"type"`
				QuestionID string `json:"questionId"`
				Update     *struct {
					SessionUpdate string `json:"sessionUpdate"`
					ToolCallID    string `json:"toolCallId"`
				} `json:"update"`
			}
			if json.Unmarshal([]byte(raw), &doc) != nil {
				continue
			}
			var key string
			if (doc.Type == "question" || doc.Type == "answer") && doc.QuestionID != "" {
				key = "q:" + doc.QuestionID
			} else if doc.Update != nil && (doc.Update.SessionUpdate == "tool_call" || doc.Update.SessionUpdate == "tool_call_update") && doc.Update.ToolCallID != "" {
				key = "t:" + doc.Update.ToolCallID
			} else {
				continue
			}
			byKey := spans[turnID]
			if byKey == nil {
				byKey = map[string]*spanBound{}
				spans[turnID] = byKey
			}
			ms := at.UnixMilli()
			bound := byKey[key]
			if bound == nil {
				byKey[key] = &spanBound{start: ms, end: ms}
			} else {
				if ms < bound.start {
					bound.start = ms
				}
				if ms > bound.end {
					bound.end = ms
				}
			}
		}
		spanRows.Close()
		if err = spanRows.Err(); err != nil {
			return err
		}
		for turnID, byKey := range spans {
			for _, bound := range byKey {
				if bound.end > bound.start {
					intervals[turnID] = append(intervals[turnID], [2]int64{bound.start, bound.end})
				}
			}
		}
	}
	estimates := map[string]any{}
	timings := map[string]any{}
	for _, tid := range ids {
		turn := m.turns[tid]
		if turn == nil || turn.status == "running" {
			continue
		}
		est := turn.totals.estimateMap()
		if endAt, ok := turn.completedAt(); ok {
			elapsed := max(int64(0), endAt.Sub(turn.startedAt).Milliseconds())
			timings[tid] = map[string]any{
				"elapsedMs":   elapsed,
				"completedAt": endAt.UTC().Format(time.RFC3339Nano),
			}
			usageComplete := turn.hasResult && turn.totals.outputTokens > 0 && !turn.totals.usagePartial
			if usageComplete && endAt.After(turn.startedAt) {
				active := agyActiveMillis(turn.startedAt.UnixMilli(), endAt.UnixMilli(), intervals[tid])
				if active > 0 {
					est["outputRate"] = map[string]any{
						"outputTokens": turn.totals.outputTokens,
						"activeMs":     active,
					}
				}
			}
		}
		if !turn.inherited {
			estimates[tid] = est
		}
	}
	rollup, err := s.agyUsageRollup(ctx, id, sessionModel, forked, &m.sessionTotals)
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{
		"generation":        1,
		"turnCostEstimates": estimates,
		"turnTimings":       timings,
		"costEstimate":      rollup["costEstimate"],
		"tokenUsage":        rollup["tokenUsage"],
		"tokenUsageSummary": rollup["tokenUsageSummary"],
	})
}

func agyNormalizeImageMime(mimeType string) string {
	m := strings.ToLower(strings.TrimSpace(mimeType))
	if m == "image/jpg" {
		m = "image/jpeg"
	}
	switch m {
	case "image/png", "image/jpeg", "image/webp", "image/gif", "image/bmp", "image/avif":
		return m
	default:
		return ""
	}
}

func agyValidBase64(data string) bool {
	if data == "" {
		return false
	}
	for i := 0; i < len(data); i++ {
		c := data[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=' || c == '\r' || c == '\n' {
			continue
		}
		return false
	}
	return true
}

// agyExtractEventImages walks typed ACP image content blocks in one canonical
// event. When hrefFor is non-nil, inline base64 bytes are replaced with lazy
// server image URLs so event pages stay small.
func agyExtractEventImages(raw []byte, hrefFor func(index int) string) ([]byte, []string, bool) {
	if !bytes.Contains(raw, []byte(`"image"`)) && !bytes.Contains(raw, []byte(`"audio"`)) {
		return raw, nil, false
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return raw, nil, false
	}
	update, _ := doc["update"].(map[string]any)
	if update == nil {
		return raw, nil, false
	}
	var urls []string
	changed := false
	visitBlock := func(block map[string]any) {
		if hrefFor != nil && block["type"] == "audio" && strings.HasPrefix(claudeString(block, "mimeType"), "audio/") && agyValidBase64(claudeString(block, "data")) {
			delete(block, "data")
			block["text"] = "[音频]"
			changed = true
			return
		}
		if block == nil || block["type"] != "image" {
			return
		}
		mime := agyNormalizeImageMime(claudeString(block, "mimeType"))
		data := claudeString(block, "data")
		if mime == "" || !agyValidBase64(data) {
			return
		}
		idx := len(urls)
		urls = append(urls, "data:"+mime+";base64,"+data)
		if hrefFor != nil {
			delete(block, "data")
			block["mimeType"] = mime
			block["href"] = hrefFor(idx)
			changed = true
		}
	}
	switch content := update["content"].(type) {
	case map[string]any:
		visitBlock(content)
	case []any:
		for _, item := range content {
			part, _ := item.(map[string]any)
			if part == nil {
				continue
			}
			if part["type"] == "image" || part["type"] == "audio" {
				visitBlock(part)
			} else if nested, _ := part["content"].(map[string]any); nested != nil {
				visitBlock(nested)
			}
		}
	}
	if !changed {
		return raw, urls, false
	}
	rewritten, err := json.Marshal(doc)
	if err != nil {
		return raw, urls, false
	}
	return rewritten, urls, true
}

func agyReferenceEventImages(sessionID string, seq int64, raw json.RawMessage) json.RawMessage {
	rewritten, _, changed := agyExtractEventImages(raw, func(index int) string {
		return fmt.Sprintf("/v1/antigravity/sessions/%s/image?seq=%d&index=%d", url.PathEscape(sessionID), seq, index)
	})
	if !changed {
		return raw
	}
	return json.RawMessage(rewritten)
}

func (s *Server) agyImage(ctx context.Context, w http.ResponseWriter, r *http.Request, id string) error {
	q := r.URL.Query()
	seq, err1 := strconv.ParseInt(q.Get("seq"), 10, 64)
	index, err2 := strconv.ParseInt(q.Get("index"), 10, 64)
	if err1 != nil || err2 != nil || seq < 1 || index < 0 {
		return claudeError(400, "Invalid Antigravity image reference")
	}
	var raw []byte
	var cold *string
	err := s.pool.QueryRow(ctx, `SELECT payload,cold_sha256 FROM mira_agy_events WHERE session_id=$1 AND seq=$2`, id, seq).Scan(&raw, &cold)
	if errors.Is(err, pgx.ErrNoRows) {
		return claudeError(404, "Antigravity image not found")
	}
	if err != nil {
		return err
	}
	if raw, err = coldstore.Projected(ctx, raw, cold); err != nil {
		return err
	}
	_, urls, _ := agyExtractEventImages(raw, nil)
	if index >= int64(len(urls)) {
		return claudeError(404, "Antigravity image not found")
	}
	value, err := coldstore.ResolveDataURL(ctx, raw, cold, urls[index])
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"url": value})
}
