package views

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func antigravitySubagentTitle(role, typeName, nativeID string) string {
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

func (s *Service) listAntigravityChildren(ctx context.Context, parentID string) ([]conversationChild, error) {
	rows, err := s.pool.Query(ctx, `SELECT thread_id::text,role,type_name,native_id::text FROM mira_agy_subagents WHERE parent_thread_id::text=$1 ORDER BY started_at,thread_id`, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	children := []conversationChild{}
	for rows.Next() {
		var cid, role, typeName, nativeID string
		if err = rows.Scan(&cid, &role, &typeName, &nativeID); err != nil {
			return nil, err
		}
		t := antigravitySubagentTitle(role, typeName, nativeID)
		children = append(children, conversationChild{ThreadID: cid, Title: &t})
	}
	return children, rows.Err()
}

func (s *Service) describeAntigravity(ctx context.Context, id string) (map[string]any, bool, error) {
	var title, cwd string
	var updated time.Time
	var archived bool
	err := s.pool.QueryRow(ctx, `SELECT title,cwd,updated_at,archived FROM mira_agy_sessions WHERE id::text=$1`, id).Scan(&title, &cwd, &updated, &archived)
	if err == nil {
		children, err := s.listAntigravityChildren(ctx, id)
		if err != nil {
			return nil, false, err
		}
		return map[string]any{"engine": "antigravity", "threadId": id, "sessionId": id, "generation": int64(1), "parentThreadId": nil, "title": title, "cwd": cwd, "archived": archived, "updatedAt": optionalTime(&updated), "complete": true, "children": children}, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, err
	}
	var sessionID, nativeID, parentID, role, typeName string
	err = s.pool.QueryRow(ctx, `SELECT sub.session_id::text,sub.native_id::text,sub.parent_thread_id::text,sub.role,sub.type_name,s.cwd,sub.updated_at,s.archived
 FROM mira_agy_subagents sub JOIN mira_agy_sessions s ON s.id=sub.session_id WHERE sub.thread_id::text=$1`, id).Scan(
		&sessionID, &nativeID, &parentID, &role, &typeName, &cwd, &updated, &archived,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	children, err := s.listAntigravityChildren(ctx, id)
	if err != nil {
		return nil, false, err
	}
	return map[string]any{
		"engine": "antigravity", "threadId": id, "sessionId": sessionID, "subpath": "subagent/" + nativeID,
		"generation": int64(1), "parentThreadId": parentID, "title": antigravitySubagentTitle(role, typeName, nativeID),
		"cwd": cwd, "archived": archived, "updatedAt": optionalTime(&updated), "complete": true, "children": children,
	}, true, nil
}

// The prose index groups adjacent text chunks. Tool events and terminal errors
// come directly from the native stream and retain their individual sequence.
func (s *Service) readAntigravityItems(ctx context.Context, id, subpath string, after int64, limit, toolLimit int, includeTools bool) ([]conversationItem, *int64, error) {
	if subpath != "" {
		return s.readAntigravitySubagentItems(ctx, id, after, limit, toolLimit, includeTools)
	}
	if limit <= 0 {
		limit = conversationMessagesDefault
	}
	limit = min(limit, conversationMessagesMax)
	batchSize := limit + 1
	cursor := after
	items := []conversationItem{}
	type compactionRef struct {
		index     int
		trigger   string
		preTokens int64
		seq       int64
	}
	var pendingPost []compactionRef
	hydrateCompactions := func() {
		for _, ref := range pendingPost {
			if ref.index < len(items) {
				if post := s.antigravityNextUsedTokens(ctx, id, ref.seq); post > 0 {
					items[ref.index].Text = antigravityCompactionText(ref.trigger, ref.preTokens, post)
				}
			}
		}
		pendingPost = nil
	}
	// Match on raw JSON text and unmarshal in Go so escaped NUL (\u0000) in tool
	// payloads never triggers PostgreSQL SQLSTATE 22P05 during ->/->> access.
	// Loop across SQL batches whenever Go skips a false-positive regex match so
	// pagination never returns nextCursor=nil while later events still exist.
	for {
		rows, err := s.pool.Query(ctx, `SELECT seq,role,body,created_at,raw_payload FROM (
 SELECT item_seq AS seq,role,body,recorded_at AS created_at,''
 FROM mira_conversation_messages WHERE engine='antigravity' AND store_id='' AND thread_id=$1 AND generation=1 AND item_seq>$2
 UNION ALL SELECT seq,'raw','',created_at,payload::text
 FROM mira_agy_events WHERE session_id=$1::text::uuid AND seq>$2
  AND (payload::text ~ '"sessionUpdate"[[:space:]]*:[[:space:]]*"(tool_call|tool_call_update)"'
    OR payload::text ~ '"type"[[:space:]]*:[[:space:]]*"compaction"'
    OR payload::text ~ '"type"[[:space:]]*:[[:space:]]*"finished"' AND payload::text ~ '"error"[[:space:]]*:[[:space:]]*"[^"]')
 ) z(seq,role,body,created_at,raw_payload) ORDER BY seq, (role = 'raw') LIMIT $3`, id, cursor, batchSize)
		if err != nil {
			return nil, nil, err
		}
		scanned := 0
		lastSeq := cursor
		for rows.Next() {
			scanned++
			var item conversationItem
			var at time.Time
			var rawPayload string
			if err = rows.Scan(&item.Seq, &item.Kind, &item.Text, &at, &rawPayload); err != nil {
				rows.Close()
				return nil, nil, err
			}
			if item.Seq > lastSeq {
				lastSeq = item.Seq
			}
			item.RecordedAt = optionalTime(&at)
			if item.Kind == "raw" {
				var doc struct {
					Type       string `json:"type"`
					Error      string `json:"error"`
					Trigger    string `json:"trigger"`
					PreTokens  int64  `json:"preTokens"`
					PostTokens int64  `json:"postTokens"`
					Summary    string `json:"summary"`
					Update     *struct {
						SessionUpdate string          `json:"sessionUpdate"`
						ToolCallID    string          `json:"toolCallId"`
						Title         string          `json:"title"`
						Status        string          `json:"status"`
						RawInput      json.RawMessage `json:"rawInput"`
						RawOutput     json.RawMessage `json:"rawOutput"`
						Content       json.RawMessage `json:"content"`
					} `json:"update"`
				}
				if json.Unmarshal([]byte(rawPayload), &doc) != nil {
					continue
				}
				if doc.Type == "finished" && doc.Error != "" {
					item.Kind = "error"
					item.Text = strings.ReplaceAll(doc.Error, "\x00", "")
			} else if doc.Type == "compaction" {
					item.Kind = "compaction"
					item.Text = antigravityCompactionText(doc.Trigger, doc.PreTokens, doc.PostTokens)
					item.Summary = strings.ReplaceAll(doc.Summary, "\x00", "")
					if doc.PostTokens <= 0 {
						pendingPost = append(pendingPost, compactionRef{index: len(items), trigger: doc.Trigger, preTokens: doc.PreTokens, seq: item.Seq})
					}
				} else if doc.Update != nil && (doc.Update.SessionUpdate == "tool_call" || doc.Update.SessionUpdate == "tool_call_update") {
					item.Kind = "tool"
					decodeField := func(raw json.RawMessage) string {
						if len(raw) == 0 || string(raw) == "null" {
							return ""
						}
						var str string
						if json.Unmarshal(raw, &str) == nil {
							return strings.ReplaceAll(str, "\x00", "")
						}
						return strings.ReplaceAll(string(raw), "\x00", "")
					}
					input := decodeField(doc.Update.RawInput)
					output := decodeField(doc.Update.RawOutput)
					if output == "" {
						output = decodeField(doc.Update.Content)
					}
					var out *string
					if output != "" {
						out = &output
					}
					item.Tool = newConversationTool(doc.Update.ToolCallID, doc.Update.Title, doc.Update.Status, input, out, toolLimit)
				} else {
					continue
				}
			}
			if len(items) == limit {
				rows.Close()
				hydrateCompactions()
				return items, &items[len(items)-1].Seq, nil
			}
			items = append(items, item)
		}
		err = rows.Err()
		rows.Close()
		hydrateCompactions()
		if err != nil {
			return nil, nil, err
		}
		if scanned < batchSize || lastSeq <= cursor {
			return items, nil, nil
		}
		cursor = lastSeq
	}
}

func (s *Service) GetAntigravityTimeline(ctx context.Context, id string) (Result, error) {
	var title string
	if err := s.pool.QueryRow(ctx, `SELECT title FROM mira_agy_sessions WHERE id=$1`, id).Scan(&title); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errorResult(404, "session not found", "not_found"), nil
		}
		return Result{}, err
	}
	lane := timelineLane{ThreadID: id, Title: &title, Turns: []timelineTurn{}, Tools: []timelineTool{}, Messages: []timelineMessage{}}
	rows, err := s.pool.Query(ctx, `SELECT t.id::text,t.created_at,COALESCE(max(e.created_at),t.created_at),t.status FROM mira_agy_turns t LEFT JOIN mira_agy_events e ON e.turn_id=t.id WHERE t.session_id=$1 GROUP BY t.id ORDER BY t.created_at`, id)
	if err != nil {
		return Result{}, err
	}
	for rows.Next() {
		var turn timelineTurn
		var start, end time.Time
		if err = rows.Scan(&turn.ID, &start, &end, &turn.Status); err != nil {
			rows.Close()
			return Result{}, err
		}
		turn.Start, turn.End, turn.Open = start.UnixMilli(), max(start.UnixMilli(), end.UnixMilli()), turn.Status == "running"
		lane.Turns = append(lane.Turns, turn)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return Result{}, err
	}
	// Concatenate an empty string so PostgreSQL hands a whole value to left():
	// PG 17.8/18.2 can fail with "invalid byte sequence" when left() slices a
	// TOASTed multibyte text column mid-character (see loadSuggestCorpus).
	rows, err = s.pool.Query(ctx, `SELECT item_seq,role,left(body||'',160),recorded_at FROM mira_conversation_messages WHERE engine='antigravity' AND store_id='' AND thread_id=$1 AND generation=1 ORDER BY item_seq`, id)
	if err != nil {
		return Result{}, err
	}
	for rows.Next() {
		var msg timelineMessage
		var at time.Time
		if err = rows.Scan(&msg.Seq, &msg.Role, &msg.Preview, &at); err != nil {
			rows.Close()
			return Result{}, err
		}
		msg.Preview = previewText(msg.Preview)
		msg.At = at.UnixMilli()
		lane.Messages = append(lane.Messages, msg)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return Result{}, err
	}
	// Filter on raw JSON text and decode in Go so escaped NUL (\u0000) inside a
	// tool payload never breaks the timeline query with SQLSTATE 22P05.
	rows, err = s.pool.Query(ctx, `SELECT turn_id::text,seq,created_at,payload::text
 FROM mira_agy_events WHERE session_id=$1 AND payload::text ~ '"sessionUpdate"[[:space:]]*:[[:space:]]*"(tool_call|tool_call_update)"' ORDER BY seq`, id)
	if err != nil {
		return Result{}, err
	}
	defer rows.Close()
	type toolKey struct{ turnID, callID string }
	toolIndex := map[toolKey]int{}
	for rows.Next() {
		var turnID, raw string
		var seq int64
		var at time.Time
		if err = rows.Scan(&turnID, &seq, &at, &raw); err != nil {
			return Result{}, err
		}
		var doc struct {
			Update *struct {
				SessionUpdate string `json:"sessionUpdate"`
				ToolCallID    string `json:"toolCallId"`
				Title         string `json:"title"`
				Status        string `json:"status"`
			} `json:"update"`
		}
		if json.Unmarshal([]byte(raw), &doc) != nil || doc.Update == nil {
			continue
		}
		if doc.Update.SessionUpdate != "tool_call" && doc.Update.SessionUpdate != "tool_call_update" {
			continue
		}
		ms := at.UnixMilli()
		done := doc.Update.Status == "completed" || doc.Update.Status == "failed"
		key := toolKey{turnID: turnID, callID: doc.Update.ToolCallID}
		if idx, exists := toolIndex[key]; exists {
			tool := &lane.Tools[idx]
			if ms < tool.Start {
				tool.Start = ms
			}
			if ms > tool.End {
				tool.End = ms
			}
			if doc.Update.Title != "" {
				tool.Name = doc.Update.Title
			}
			if done {
				tool.Open = false
			}
		} else {
			name := doc.Update.Title
			if name == "" {
				name = "Tool"
			}
			toolIndex[key] = len(lane.Tools)
			lane.Tools = append(lane.Tools, timelineTool{
				TurnID: turnID,
				ID:     doc.Update.ToolCallID,
				Name:   name,
				Seq:    seq,
				Start:  ms,
				End:    ms,
				Open:   !done,
				Kind:   "tool",
			})
		}
	}
	if err = rows.Err(); err != nil {
		return Result{}, err
	}
	lanes := []timelineLane{lane}
	subRows, err := s.pool.Query(ctx, `SELECT thread_id::text,parent_thread_id::text,role,type_name,native_id::text,status,started_at,updated_at
 FROM mira_agy_subagents WHERE session_id=$1 ORDER BY started_at,thread_id`, id)
	if err != nil {
		return Result{}, err
	}
	for subRows.Next() {
		var subID, parentID, role, typeName, nativeID, status string
		var startedAt, updatedAt time.Time
		if err = subRows.Scan(&subID, &parentID, &role, &typeName, &nativeID, &status, &startedAt, &updatedAt); err != nil {
			subRows.Close()
			return Result{}, err
		}
		t := antigravitySubagentTitle(role, typeName, nativeID)
		p := parentID
		startMs := startedAt.UnixMilli()
		endMs := max(startMs, updatedAt.UnixMilli())
		lanes = append(lanes, timelineLane{
			ThreadID:       subID,
			ParentThreadID: &p,
			Title:          &t,
			Turns:          []timelineTurn{{ID: subID, Start: startMs, End: endMs, Open: status == "running", Status: status}},
			Tools:          []timelineTool{},
			Messages:       []timelineMessage{},
		})
	}
	subRows.Close()
	if err = subRows.Err(); err != nil {
		return Result{}, err
	}
	return Result{Status: 200, Body: map[string]any{"engine": "antigravity", "rootThreadId": id, "lanes": lanes, "delta": false, "partial": false, "truncated": false}}, nil
}

func (s *Service) readAntigravitySubagentItems(ctx context.Context, threadID string, after int64, limit, toolLimit int, includeTools bool) ([]conversationItem, *int64, error) {
	if limit <= 0 {
		limit = conversationMessagesDefault
	}
	limit = min(limit, conversationMessagesMax)
	rows, err := s.pool.Query(ctx, `SELECT seq,payload::text,created_at FROM mira_agy_subagent_events WHERE thread_id::text=$1 AND seq>$2 ORDER BY seq LIMIT $3`, threadID, after, limit+1)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	items := []conversationItem{}
	for rows.Next() {
		var seq int64
		var raw string
		var at time.Time
		if err = rows.Scan(&seq, &raw, &at); err != nil {
			return nil, nil, err
		}
		var step struct {
			Source    string `json:"source"`
			Type      string `json:"type"`
			Status    string `json:"status"`
			Content   string `json:"content"`
			ToolCalls []struct {
				Name string          `json:"name"`
				Args json.RawMessage `json:"args"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal([]byte(raw), &step) != nil {
			continue
		}
		content := strings.ReplaceAll(step.Content, "\x00", "")
		var produced []conversationItem
		switch step.Type {
		case "SYSTEM_MESSAGE", "USER_INPUT":
			if strings.TrimSpace(content) != "" {
				produced = append(produced, conversationItem{Seq: seq, Kind: "user", Text: content, RecordedAt: optionalTime(&at)})
			}
		case "PLANNER_RESPONSE":
			if strings.TrimSpace(content) != "" {
				produced = append(produced, conversationItem{Seq: seq, Kind: "assistant", Text: content, RecordedAt: optionalTime(&at)})
			}
			if includeTools {
				for idx, tc := range step.ToolCalls {
					input := strings.ReplaceAll(string(tc.Args), "\x00", "")
					produced = append(produced, conversationItem{
						Seq:        seq,
						Kind:       "tool",
						RecordedAt: optionalTime(&at),
						Tool:       newConversationTool(fmt.Sprintf("step-%d-%d", seq, idx), tc.Name, "completed", input, nil, toolLimit),
					})
				}
			}
		default:
			if includeTools && strings.TrimSpace(content) != "" {
				status := "completed"
				if strings.EqualFold(step.Status, "ERROR") {
					status = "failed"
				}
				out := content
				produced = append(produced, conversationItem{
					Seq:        seq,
					Kind:       "tool",
					RecordedAt: optionalTime(&at),
					Tool:       newConversationTool(fmt.Sprintf("step-%d", seq), step.Type, status, "", &out, toolLimit),
				})
			}
		}
		for _, item := range produced {
			if len(items) == limit {
				last := items[len(items)-1].Seq
				return items, &last, nil
			}
			items = append(items, item)
		}
	}
	return items, nil, rows.Err()
}

func antigravityCompactionText(trigger string, preTokens, postTokens int64) string {
	prefix := "较早的上下文已自动压缩"
	if trigger == "manual" {
		prefix = "较早的上下文已压缩"
	}
	switch {
	case preTokens > 0 && postTokens > 0:
		return fmt.Sprintf("%s（%s → %s tokens）。", prefix, groupedInteger(preTokens), groupedInteger(postTokens))
	case preTokens > 0:
		return fmt.Sprintf("%s（压缩前 %s tokens）。", prefix, groupedInteger(preTokens))
	default:
		return prefix + "。"
	}
}

func (s *Service) antigravityNextUsedTokens(ctx context.Context, id string, afterSeq int64) int64 {
	rows, err := s.pool.Query(ctx, `SELECT payload::text FROM mira_agy_events
 WHERE session_id=$1::text::uuid AND seq>$2
  AND (payload::text ~ '"sessionUpdate"[[:space:]]*:[[:space:]]*"usage_update"'
    OR payload::text ~ '"type"[[:space:]]*:[[:space:]]*"compaction"')
 ORDER BY seq LIMIT 8`, id, afterSeq)
	if err != nil {
		return 0
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) != nil {
			return 0
		}
		var doc struct {
			Type   string `json:"type"`
			Update *struct {
				SessionUpdate string `json:"sessionUpdate"`
				Used          int64  `json:"used"`
			} `json:"update"`
		}
		if json.Unmarshal([]byte(raw), &doc) != nil {
			continue
		}
		if doc.Type == "compaction" {
			return 0
		}
		if doc.Update != nil && doc.Update.SessionUpdate == "usage_update" && doc.Update.Used > 0 {
			return doc.Update.Used
		}
	}
	return 0
}
