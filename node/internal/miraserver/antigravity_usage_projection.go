package miraserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type agyQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type agyExecer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// agyUsageEventFilterSQL must stay textually aligned with the partial index
// predicate in mira_agy_events_usage_idx (Migration 65) so PostgreSQL serves
// both max(seq) watermark checks and metric scans directly from the index.
const agyUsageEventFilterSQL = `(payload::text ~ '"type"[[:space:]]*:[[:space:]]*"(user|steer_ack|result|finished)"' OR payload::text ~ '"sessionUpdate"[[:space:]]*:[[:space:]]*"config_option_update"')`

const agyUsageEventFilterAliasedSQL = `(e.payload::text ~ '"type"[[:space:]]*:[[:space:]]*"(user|steer_ack|result|finished)"' OR e.payload::text ~ '"sessionUpdate"[[:space:]]*:[[:space:]]*"config_option_update"')`

// agyUsageProjectionRevision fingerprints the active pricing tables and schema
// shape so future price-table updates transparently invalidate cached rows.
var agyUsageProjectionRevision = computeAgyUsageProjectionRevision()

func computeAgyUsageProjectionRevision() string {
	h := sha256.New()
	fmt.Fprintf(h, "agy-usage-v1|%s|%s|%s\n", agyPricingDate, geminiPricingSource, claudePricingSource)
	for _, s := range agyExcludedSuffixes {
		fmt.Fprintf(h, "excl:%s\n", s)
	}
	for _, e := range agyGeminiPrices {
		fmt.Fprintf(h, "g:%s:%d:%d:%d:%d:%s\n", e.prefix, e.price.input, e.price.cached, e.price.write, e.price.output, e.price.source)
	}
	for _, e := range claudePrices {
		fmt.Fprintf(h, "c:%s:%d:%d:%d\n", e.prefix, e.price.input, e.price.output, e.price.cacheRead)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

type agySessionWatermark struct {
	EventMaxSeq        int64
	TurnCount          int64
	FinishedTurnCount  int64
	InheritedTurnCount int64
	SubagentCount      int64
	SubagentEventCount int64
	SubagentUpdatedAt  *time.Time
	FallbackModel      string
	Forked             bool
	PricingRevision    string
}

func (w agySessionWatermark) equal(other agySessionWatermark) bool {
	return w.EventMaxSeq == other.EventMaxSeq &&
		w.TurnCount == other.TurnCount &&
		w.FinishedTurnCount == other.FinishedTurnCount &&
		w.InheritedTurnCount == other.InheritedTurnCount &&
		w.SubagentCount == other.SubagentCount &&
		w.SubagentEventCount == other.SubagentEventCount &&
		agyTimePtrEqual(w.SubagentUpdatedAt, other.SubagentUpdatedAt) &&
		w.FallbackModel == other.FallbackModel &&
		w.Forked == other.Forked &&
		w.PricingRevision == other.PricingRevision
}

type agySubagentWatermark struct {
	EventCount      int64
	EventsUpdatedAt *time.Time
	FallbackModel   string
	PricingRevision string
}

func (w agySubagentWatermark) equal(other agySubagentWatermark) bool {
	return w.EventCount == other.EventCount &&
		agyTimePtrEqual(w.EventsUpdatedAt, other.EventsUpdatedAt) &&
		w.FallbackModel == other.FallbackModel &&
		w.PricingRevision == other.PricingRevision
}

func agyTimePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

type agyUsagePayloadFields struct {
	CostEstimate      json.RawMessage `json:"costEstimate"`
	TokenUsage        json.RawMessage `json:"tokenUsage"`
	TokenUsageSummary json.RawMessage `json:"tokenUsageSummary"`
}

func agyDecodeUsagePayload(raw []byte) (map[string]any, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var p agyUsagePayloadFields
	if json.Unmarshal(raw, &p) != nil {
		return nil, false
	}
	if len(p.CostEstimate) == 0 || len(p.TokenUsage) == 0 || len(p.TokenUsageSummary) == 0 {
		return nil, false
	}
	return map[string]any{
		"costEstimate":      p.CostEstimate,
		"tokenUsage":        p.TokenUsage,
		"tokenUsageSummary": p.TokenUsageSummary,
	}, true
}

func agyComputeSessionProjection(ctx context.Context, q agyQuerier, sessionID string) (agySessionWatermark, map[string]any, []byte, error) {
	wm := agySessionWatermark{PricingRevision: agyUsageProjectionRevision}
	err := q.QueryRow(ctx, `SELECT
  s.model,
  s.forked_from_session_id IS NOT NULL,
  COALESCE((SELECT max(e.seq) FROM mira_agy_events e WHERE e.session_id=s.id AND `+agyUsageEventFilterAliasedSQL+`), 0),
  turn_agg.turn_count,
  turn_agg.finished_turn_count,
  turn_agg.inherited_turn_count,
  sub_agg.cnt,
  sub_ev_agg.cnt,
  sub_ev_agg.max_updated_at
FROM mira_agy_sessions s
LEFT JOIN LATERAL (
  SELECT count(*) AS turn_count,
         count(*) FILTER (WHERE status <> 'running') AS finished_turn_count,
         count(*) FILTER (WHERE inherited) AS inherited_turn_count
  FROM mira_agy_turns t WHERE t.session_id=s.id
) turn_agg ON true
LEFT JOIN LATERAL (
  SELECT count(*) AS cnt FROM mira_agy_subagents sub WHERE sub.session_id=s.id
) sub_agg ON true
LEFT JOIN LATERAL (
  SELECT count(*) AS cnt, max(updated_at) AS max_updated_at
  FROM mira_agy_subagent_events se WHERE se.session_id=s.id
) sub_ev_agg ON true
WHERE s.id=$1`, sessionID).Scan(
		&wm.FallbackModel,
		&wm.Forked,
		&wm.EventMaxSeq,
		&wm.TurnCount,
		&wm.FinishedTurnCount,
		&wm.InheritedTurnCount,
		&wm.SubagentCount,
		&wm.SubagentEventCount,
		&wm.SubagentUpdatedAt,
	)
	if err != nil {
		return wm, nil, nil, err
	}
	m, err := agyComputeMetricsQuery(ctx, q, sessionID, wm.FallbackModel)
	if err != nil {
		return wm, nil, nil, err
	}
	fields, err := agyUsageRollupQuery(ctx, q, sessionID, wm.FallbackModel, wm.Forked, &m.sessionTotals)
	if err != nil {
		return wm, nil, nil, err
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return wm, nil, nil, err
	}
	return wm, fields, raw, nil
}

func agyUpsertSessionUsage(ctx context.Context, exec agyExecer, sessionID string, wm agySessionWatermark, raw []byte, authoritative bool) error {
	query := `INSERT INTO mira_agy_session_usage(
  session_id,event_max_seq,turn_count,finished_turn_count,inherited_turn_count,
  subagent_count,subagent_event_count,subagent_updated_at,fallback_model,forked,pricing_revision,payload,updated_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,now())
ON CONFLICT (session_id) DO UPDATE SET
  event_max_seq=EXCLUDED.event_max_seq,
  turn_count=EXCLUDED.turn_count,
  finished_turn_count=EXCLUDED.finished_turn_count,
  inherited_turn_count=EXCLUDED.inherited_turn_count,
  subagent_count=EXCLUDED.subagent_count,
  subagent_event_count=EXCLUDED.subagent_event_count,
  subagent_updated_at=EXCLUDED.subagent_updated_at,
  fallback_model=EXCLUDED.fallback_model,
  forked=EXCLUDED.forked,
  pricing_revision=EXCLUDED.pricing_revision,
  payload=EXCLUDED.payload,
  updated_at=now()`
	if !authoritative {
		query += `
WHERE mira_agy_session_usage.pricing_revision <> EXCLUDED.pricing_revision
   OR (
     EXCLUDED.event_max_seq >= mira_agy_session_usage.event_max_seq
     AND EXCLUDED.turn_count >= mira_agy_session_usage.turn_count
     AND EXCLUDED.finished_turn_count >= mira_agy_session_usage.finished_turn_count
     AND EXCLUDED.inherited_turn_count >= mira_agy_session_usage.inherited_turn_count
     AND EXCLUDED.subagent_count >= mira_agy_session_usage.subagent_count
     AND EXCLUDED.subagent_event_count >= mira_agy_session_usage.subagent_event_count
     AND (
       mira_agy_session_usage.subagent_updated_at IS NULL
       OR (EXCLUDED.subagent_updated_at IS NOT NULL AND EXCLUDED.subagent_updated_at >= mira_agy_session_usage.subagent_updated_at)
     )
   )`
	}
	_, err := exec.Exec(ctx, query,
		sessionID,
		wm.EventMaxSeq,
		wm.TurnCount,
		wm.FinishedTurnCount,
		wm.InheritedTurnCount,
		wm.SubagentCount,
		wm.SubagentEventCount,
		wm.SubagentUpdatedAt,
		wm.FallbackModel,
		wm.Forked,
		wm.PricingRevision,
		string(raw),
	)
	return err
}

// agyRefreshSessionUsageTx updates mira_agy_session_usage inside an active
// write transaction that already owns the session row lock.
func agyRefreshSessionUsageTx(ctx context.Context, tx pgx.Tx, sessionID string) error {
	wm, _, raw, err := agyComputeSessionProjection(ctx, tx, sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return agyUpsertSessionUsage(ctx, tx, sessionID, wm, raw, true)
}

// agyEnsureSessionUsage recomputes one session's usage from a single
// REPEATABLE READ snapshot and writes the projection back monotonically.
func (s *Server) agyEnsureSessionUsage(ctx context.Context, sessionID string) (map[string]any, error) {
	roTx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, err
	}
	wm, fields, raw, err := agyComputeSessionProjection(ctx, roTx, sessionID)
	_ = roTx.Rollback(ctx)
	if err != nil {
		return nil, err
	}
	if err := agyUpsertSessionUsage(ctx, s.pool, sessionID, wm, raw, false); err != nil {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
			return nil, err
		}
	}
	return fields, nil
}

func agySubagentUsageFields(totals *agyCostTotals) map[string]any {
	usage := totals.tokenUsageMap()
	est := totals.estimateMap()
	return map[string]any{
		"costEstimate": est,
		"tokenUsage":   usage,
		"tokenUsageSummary": map[string]any{
			"total":             usage,
			"self":              usage,
			"includesSubagents": false,
			"scope":             "antigravity_subagent",
		},
	}
}

func agyComputeSubagentProjection(ctx context.Context, q agyQuerier, threadID string) (string, agySubagentWatermark, map[string]any, []byte, error) {
	var sessionID string
	wm := agySubagentWatermark{PricingRevision: agyUsageProjectionRevision}
	err := q.QueryRow(ctx, `SELECT
  sub.session_id::text,
  COALESCE(NULLIF(sub.model, ''), s.model),
  ev.cnt,
  ev.max_updated_at
FROM mira_agy_subagents sub
JOIN mira_agy_sessions s ON s.id=sub.session_id
LEFT JOIN LATERAL (
  SELECT count(*) AS cnt, max(updated_at) AS max_updated_at
  FROM mira_agy_subagent_events e WHERE e.thread_id=sub.thread_id
) ev ON true
WHERE sub.thread_id=$1`, threadID).Scan(
		&sessionID,
		&wm.FallbackModel,
		&wm.EventCount,
		&wm.EventsUpdatedAt,
	)
	if err != nil {
		return "", wm, nil, nil, err
	}
	totals, err := agySubagentEventTotalsQuery(ctx, q, "thread_id=$1", threadID, wm.FallbackModel)
	if err != nil {
		return "", wm, nil, nil, err
	}
	fields := agySubagentUsageFields(totals)
	raw, err := json.Marshal(fields)
	if err != nil {
		return "", wm, nil, nil, err
	}
	return sessionID, wm, fields, raw, nil
}

func agyUpsertSubagentUsage(ctx context.Context, exec agyExecer, threadID, sessionID string, wm agySubagentWatermark, raw []byte, authoritative bool) error {
	query := `INSERT INTO mira_agy_subagent_usage(
  thread_id,session_id,event_count,events_updated_at,fallback_model,pricing_revision,payload,updated_at
) VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,now())
ON CONFLICT (thread_id) DO UPDATE SET
  session_id=EXCLUDED.session_id,
  event_count=EXCLUDED.event_count,
  events_updated_at=EXCLUDED.events_updated_at,
  fallback_model=EXCLUDED.fallback_model,
  pricing_revision=EXCLUDED.pricing_revision,
  payload=EXCLUDED.payload,
  updated_at=now()`
	if !authoritative {
		query += `
WHERE mira_agy_subagent_usage.pricing_revision <> EXCLUDED.pricing_revision
   OR (
     EXCLUDED.event_count >= mira_agy_subagent_usage.event_count
     AND (
       mira_agy_subagent_usage.events_updated_at IS NULL
       OR (EXCLUDED.events_updated_at IS NOT NULL AND EXCLUDED.events_updated_at >= mira_agy_subagent_usage.events_updated_at)
     )
   )`
	}
	_, err := exec.Exec(ctx, query,
		threadID,
		sessionID,
		wm.EventCount,
		wm.EventsUpdatedAt,
		wm.FallbackModel,
		wm.PricingRevision,
		string(raw),
	)
	return err
}

func agyRefreshSubagentUsageTx(ctx context.Context, tx pgx.Tx, threadID string) error {
	sessionID, wm, _, raw, err := agyComputeSubagentProjection(ctx, tx, threadID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return agyUpsertSubagentUsage(ctx, tx, threadID, sessionID, wm, raw, true)
}

func (s *Server) agyEnsureSubagentUsage(ctx context.Context, threadID string) (map[string]any, error) {
	roTx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, err
	}
	sessionID, wm, fields, raw, err := agyComputeSubagentProjection(ctx, roTx, threadID)
	_ = roTx.Rollback(ctx)
	if err != nil {
		return nil, err
	}
	if err := agyUpsertSubagentUsage(ctx, s.pool, threadID, sessionID, wm, raw, false); err != nil {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
			return nil, err
		}
	}
	return fields, nil
}

const agySessionPageColumns = `id,node_id,account_id,cwd,title,model,effort,archived,active_turn,next_seq,read_seq,latest_prose,created_at,updated_at,forked_from_session_id,forked_from_turn_id,auto_title_after,auto_title_attempts`

const agySessionUsageJoinSQL = `
SELECT
  s.id::text, s.node_id::text, s.account_id::text, s.cwd, s.title, s.model, s.effort, s.archived,
  s.active_turn::text, s.next_seq-1, s.read_seq, s.latest_prose,
  COALESCE((SELECT execution_known FROM mira_agy_turns t WHERE t.id=s.active_turn), false),
  s.created_at, s.updated_at,
  s.forked_from_session_id::text, s.forked_from_turn_id::text,
  COALESCE((SELECT count(*) FROM mira_agy_subagents sub WHERE sub.parent_thread_id=s.id), 0),
  sub_agg.cnt,
  CASE WHEN s.auto_title_after IS NOT NULL THEN 'pending' WHEN s.auto_title_attempts>0 THEN 'failed' ELSE '' END,
  COALESCE((SELECT max(e.seq) FROM mira_agy_events e WHERE e.session_id=s.id AND ` + agyUsageEventFilterAliasedSQL + `), 0),
  turn_agg.turn_count,
  turn_agg.finished_turn_count,
  turn_agg.inherited_turn_count,
  sub_ev_agg.cnt,
  sub_ev_agg.max_updated_at,
  u.event_max_seq, u.turn_count, u.finished_turn_count, u.inherited_turn_count,
  u.subagent_count, u.subagent_event_count, u.subagent_updated_at,
  u.fallback_model, u.forked, u.pricing_revision, u.payload
FROM page s
LEFT JOIN LATERAL (
  SELECT count(*) AS cnt FROM mira_agy_subagents sub WHERE sub.session_id=s.id
) sub_agg ON true
LEFT JOIN LATERAL (
  SELECT count(*) AS turn_count,
         count(*) FILTER (WHERE status <> 'running') AS finished_turn_count,
         count(*) FILTER (WHERE inherited) AS inherited_turn_count
  FROM mira_agy_turns t WHERE t.session_id=s.id
) turn_agg ON true
LEFT JOIN LATERAL (
  SELECT count(*) AS cnt, max(updated_at) AS max_updated_at
  FROM mira_agy_subagent_events se WHERE se.session_id=s.id
) sub_ev_agg ON true
LEFT JOIN mira_agy_session_usage u ON u.session_id=s.id`

type agyScannedSession struct {
	id      string
	summary map[string]any
	usage   map[string]any
	stale   bool
}

func (s *Server) agyScanSummaryWithUsage(row pgx.Row) (agyScannedSession, error) {
	var id, node, acct, cwd, title, model, effort, titleStatus string
	var archived, known bool
	var active, forkedFromSession, forkedFromTurn *string
	var count, read, latest, childCount, subagentCount int64
	var created, updated time.Time

	cur := agySessionWatermark{PricingRevision: agyUsageProjectionRevision}
	var cEventMaxSeq, cTurnCount, cFinishedCount, cInheritedCount, cSubCount, cSubEvCount *int64
	var cSubUpdatedAt *time.Time
	var cModel, cRevision *string
	var cForked *bool
	var cPayload []byte

	err := row.Scan(
		&id, &node, &acct, &cwd, &title, &model, &effort, &archived,
		&active, &count, &read, &latest, &known, &created, &updated,
		&forkedFromSession, &forkedFromTurn, &childCount, &subagentCount, &titleStatus,
		&cur.EventMaxSeq, &cur.TurnCount, &cur.FinishedTurnCount, &cur.InheritedTurnCount,
		&cur.SubagentEventCount, &cur.SubagentUpdatedAt,
		&cEventMaxSeq, &cTurnCount, &cFinishedCount, &cInheritedCount,
		&cSubCount, &cSubEvCount, &cSubUpdatedAt,
		&cModel, &cForked, &cRevision, &cPayload,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return agyScannedSession{}, claudeError(404, "Antigravity session not found")
	}
	if err != nil {
		return agyScannedSession{}, err
	}
	state := "idle"
	if active != nil {
		state = "unknown"
		if known && s.channel.IsConnected(node) {
			state = "running"
		}
	}
	summary := map[string]any{
		"engine": agyEngine, "threadId": id, "sessionId": id,
		"nodeId": node, "runtimeNodeId": node, "sourceNodeId": node,
		"nodeAccountId": acct, "cwd": cwd, "title": title, "autoTitleStatus": titleStatus,
		"model": model, "reasoningEffort": effort, "generation": 1, "itemCount": count,
		"readState": agyReadState(read, latest), "listRoot": true, "archived": archived,
		"activeTurn": active, "forkedFromSessionId": forkedFromSession, "forkedFromTurnId": forkedFromTurn,
		"childCount": childCount, "descendantCount": subagentCount, "subagentCount": subagentCount,
		"hasSubagents": subagentCount > 0, "createdAt": created, "updatedAt": updated,
		"activity": map[string]any{"state": state, "turnId": active, "itemCount": count, "generation": 1},
	}
	cur.SubagentCount = subagentCount
	cur.FallbackModel = model
	cur.Forked = forkedFromSession != nil

	var usage map[string]any
	stale := true
	if cEventMaxSeq != nil && cTurnCount != nil && cFinishedCount != nil && cInheritedCount != nil &&
		cSubCount != nil && cSubEvCount != nil && cModel != nil && cForked != nil && cRevision != nil {
		cached := agySessionWatermark{
			EventMaxSeq:        *cEventMaxSeq,
			TurnCount:          *cTurnCount,
			FinishedTurnCount:  *cFinishedCount,
			InheritedTurnCount: *cInheritedCount,
			SubagentCount:      *cSubCount,
			SubagentEventCount: *cSubEvCount,
			SubagentUpdatedAt:  cSubUpdatedAt,
			FallbackModel:      *cModel,
			Forked:             *cForked,
			PricingRevision:    *cRevision,
		}
		if cur.equal(cached) {
			if decoded, ok := agyDecodeUsagePayload(cPayload); ok {
				usage = decoded
				stale = false
			}
		}
	}
	return agyScannedSession{id: id, summary: summary, usage: usage, stale: stale}, nil
}

func (s *Server) agyAttachSessionUsage(ctx context.Context, item agyScannedSession) (map[string]any, error) {
	usage := item.usage
	if item.stale || usage == nil {
		var err error
		usage, err = s.agyEnsureSessionUsage(ctx, item.id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, claudeError(404, "Antigravity session not found")
		}
		if err != nil {
			return nil, err
		}
	}
	for k, v := range usage {
		item.summary[k] = v
	}
	return item.summary, nil
}

const agySubagentPageColumns = `thread_id,session_id,native_id,parent_thread_id,role,type_name,model,status,next_seq,started_at,updated_at`

const agySubagentUsageJoinSQL = `
SELECT
  sub.thread_id::text, sub.session_id::text, sub.native_id::text, sub.parent_thread_id::text,
  sub.role, sub.type_name, sub.model, sub.status, sub.next_seq,
  sub.started_at, sub.updated_at,
  s.node_id::text, s.account_id::text, s.cwd, s.model, s.effort, s.archived, s.active_turn::text,
  COALESCE((SELECT count(*) FROM mira_agy_subagents c WHERE c.parent_thread_id=sub.thread_id), 0),
  ev.cnt,
  ev.max_updated_at,
  u.event_count, u.events_updated_at, u.fallback_model, u.pricing_revision, u.payload
FROM page sub
JOIN mira_agy_sessions s ON s.id=sub.session_id
LEFT JOIN LATERAL (
  SELECT count(*) AS cnt, max(updated_at) AS max_updated_at
  FROM mira_agy_subagent_events e WHERE e.thread_id=sub.thread_id
) ev ON true
LEFT JOIN mira_agy_subagent_usage u ON u.thread_id=sub.thread_id`

type agyScannedSubagent struct {
	threadID string
	summary  map[string]any
	usage    map[string]any
	stale    bool
}

func (s *Server) agyScanSubagentWithUsage(row pgx.Row) (agyScannedSubagent, error) {
	var threadID, sessionID, nativeID, parentThreadID, role, typeName, subModel, status string
	var nodeID, acctID, cwd, sessionModel, effort string
	var archived bool
	var activeTurn *string
	var nextSeq, childCount, itemCount int64
	var startedAt, updatedAt time.Time

	cur := agySubagentWatermark{PricingRevision: agyUsageProjectionRevision}
	var cEventCount *int64
	var cEventsUpdatedAt *time.Time
	var cModel, cRevision *string
	var cPayload []byte

	err := row.Scan(
		&threadID, &sessionID, &nativeID, &parentThreadID,
		&role, &typeName, &subModel, &status, &nextSeq,
		&startedAt, &updatedAt,
		&nodeID, &acctID, &cwd, &sessionModel, &effort, &archived, &activeTurn,
		&childCount, &cur.EventCount, &cur.EventsUpdatedAt,
		&cEventCount, &cEventsUpdatedAt, &cModel, &cRevision, &cPayload,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return agyScannedSubagent{}, claudeError(404, "Antigravity conversation not found")
	}
	if err != nil {
		return agyScannedSubagent{}, err
	}
	model := subModel
	if model == "" {
		model = sessionModel
	}
	actState := "idle"
	if status == "running" && activeTurn != nil && s.channel.IsConnected(nodeID) {
		actState = "running"
	}
	itemCount = cur.EventCount
	if itemCount == 0 && nextSeq > 1 {
		itemCount = nextSeq - 1
	}
	summary := map[string]any{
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
	cur.FallbackModel = model

	var usage map[string]any
	stale := true
	if cEventCount != nil && cModel != nil && cRevision != nil {
		cached := agySubagentWatermark{
			EventCount:      *cEventCount,
			EventsUpdatedAt: cEventsUpdatedAt,
			FallbackModel:   *cModel,
			PricingRevision: *cRevision,
		}
		if cur.equal(cached) {
			if decoded, ok := agyDecodeUsagePayload(cPayload); ok {
				usage = decoded
				stale = false
			}
		}
	}
	return agyScannedSubagent{threadID: threadID, summary: summary, usage: usage, stale: stale}, nil
}

func (s *Server) agyAttachSubagentUsage(ctx context.Context, item agyScannedSubagent) (map[string]any, error) {
	usage := item.usage
	if item.stale || usage == nil {
		var err error
		usage, err = s.agyEnsureSubagentUsage(ctx, item.threadID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, claudeError(404, "Antigravity conversation not found")
		}
		if err != nil {
			return nil, err
		}
	}
	for k, v := range usage {
		item.summary[k] = v
	}
	return item.summary, nil
}
