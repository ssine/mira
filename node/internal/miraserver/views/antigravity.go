package views

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Service) describeAntigravity(ctx context.Context, id string) (map[string]any, bool, error) {
	var title, cwd string
	var updated time.Time
	var archived bool
	err := s.pool.QueryRow(ctx, `SELECT title,cwd,updated_at,archived FROM mira_agy_sessions WHERE id::text=$1`, id).Scan(&title, &cwd, &updated, &archived)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return map[string]any{"engine": "antigravity", "threadId": id, "sessionId": id, "generation": int64(1), "parentThreadId": nil, "title": title, "cwd": cwd, "archived": archived, "updatedAt": optionalTime(&updated), "complete": true, "children": []conversationChild{}}, true, nil
}

// The prose index groups adjacent text chunks. Tool events and terminal errors
// come directly from the native stream and retain their individual sequence.
func (s *Service) readAntigravityItems(ctx context.Context, id string, after int64, limit, toolLimit int) ([]conversationItem, *int64, error) {
	if limit <= 0 {
		limit = conversationMessagesDefault
	}
	limit = min(limit, conversationMessagesMax)
	batchSize := limit + 1
	cursor := after
	items := []conversationItem{}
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
					Type   string `json:"type"`
					Error  string `json:"error"`
					Update *struct {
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
				return items, &items[len(items)-1].Seq, nil
			}
			items = append(items, item)
		}
		err = rows.Err()
		rows.Close()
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
	return Result{Status: 200, Body: map[string]any{"engine": "antigravity", "rootThreadId": id, "lanes": []timelineLane{lane}, "delta": false, "partial": false, "truncated": false}}, nil
}
