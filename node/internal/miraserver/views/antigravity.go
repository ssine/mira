package views

import (
	"context"
	"errors"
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
	rows, err := s.pool.Query(ctx, `SELECT seq,role,body,created_at,tool_id,title,status,input,output FROM (
 SELECT item_seq AS seq,role,body,recorded_at AS created_at,'','','','',''
 FROM mira_conversation_messages WHERE engine='antigravity' AND store_id='' AND thread_id=$1 AND generation=1 AND item_seq>$2
 UNION ALL SELECT seq,CASE WHEN payload->>'type'='finished' THEN 'error' ELSE 'tool' END,
 COALESCE(payload->>'error',''),created_at,COALESCE(payload->'update'->>'toolCallId',''),COALESCE(payload->'update'->>'title',''),
 COALESCE(payload->'update'->>'status',''),COALESCE(payload->'update'->>'rawInput',''),
 COALESCE(payload->'update'->>'rawOutput',payload->'update'->>'content','')
 FROM mira_agy_events WHERE session_id=$1::text::uuid AND seq>$2 AND (payload->'update'->>'sessionUpdate' IN ('tool_call','tool_call_update') OR payload->>'type'='finished' AND COALESCE(payload->>'error','')<>'')
 ) z(seq,role,body,created_at,tool_id,title,status,input,output) ORDER BY seq LIMIT $3`, id, after, limit+1)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	items := []conversationItem{}
	for rows.Next() {
		if len(items) == limit {
			return items, &items[len(items)-1].Seq, nil
		}
		var item conversationItem
		var at time.Time
		var key, name, status, input, output string
		if err = rows.Scan(&item.Seq, &item.Kind, &item.Text, &at, &key, &name, &status, &input, &output); err != nil {
			return nil, nil, err
		}
		item.RecordedAt = optionalTime(&at)
		if item.Kind == "tool" {
			var out *string
			if output != "" {
				out = &output
			}
			item.Tool = newConversationTool(key, name, status, input, out, toolLimit)
		}
		items = append(items, item)
	}
	return items, nil, rows.Err()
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
	rows, err = s.pool.Query(ctx, `SELECT turn_id::text,COALESCE(payload->'update'->>'toolCallId',''),coalesce(max(payload->'update'->>'title'),'Tool'),min(seq),min(created_at),max(created_at),bool_or(payload->'update'->>'status' IN ('completed','failed'))
 FROM mira_agy_events WHERE session_id=$1 AND payload->'update'->>'sessionUpdate' IN ('tool_call','tool_call_update') GROUP BY 1,2 ORDER BY min(seq)`, id)
	if err != nil {
		return Result{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var tool timelineTool
		var start, end time.Time
		var done *bool
		if err = rows.Scan(&tool.TurnID, &tool.ID, &tool.Name, &tool.Seq, &start, &end, &done); err != nil {
			return Result{}, err
		}
		tool.Start, tool.End, tool.Open, tool.Kind = start.UnixMilli(), max(start.UnixMilli(), end.UnixMilli()), done == nil || !*done, "tool"
		lane.Tools = append(lane.Tools, tool)
	}
	if err = rows.Err(); err != nil {
		return Result{}, err
	}
	return Result{Status: 200, Body: map[string]any{"engine": "antigravity", "rootThreadId": id, "lanes": []timelineLane{lane}, "delta": false, "partial": false, "truncated": false}}, nil
}
