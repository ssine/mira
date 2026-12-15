package miraserver

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/clauderuntime"
	"github.com/ssine/mira/node/internal/miraserver/coldstore"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

func claudeError(status int, message string) error {
	return &HTTPError{Status: status, Code: "claude_session", Message: message}
}
func claudeString(body map[string]any, key string) string { v, _ := body[key].(string); return v }
func claudeUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

type claudeSession struct {
	ID                             string    `json:"sessionId"`
	NodeID                         string    `json:"nodeId"`
	Cwd                            string    `json:"cwd"`
	Title                          string    `json:"title"`
	Model                          string    `json:"model"`
	Effort                         string    `json:"effort"`
	FastMode                       *bool     `json:"fastMode"` // This conversation's own choice; nil follows the account.
	AccountID                      string    `json:"nodeAccountId"`
	Archived                       bool      `json:"archived"`
	Revision                       int64     `json:"revision"`
	ActiveTurn                     *string   `json:"activeTurn"`
	Persistence                    string    `json:"persistence"`
	HistoryAcknowledgementRequired bool      `json:"historyAcknowledgementRequired"`
	ForkedFromSessionID            *string   `json:"forkedFromSessionId,omitempty"`
	ForkedFromTurnID               *string   `json:"forkedFromTurnId,omitempty"`
	CreatedAt                      time.Time `json:"createdAt"`
	UpdatedAt                      time.Time `json:"updatedAt"`
}

// Incomplete is historical evidence, not a request to acknowledge the same gap
// on every turn. Rebuild the acknowledgement boundary from accepted turn requests;
// a mirror failure or reconciled worker exit at/after that revision opens a new gap.
// This also recognizes acknowledgements made by older Servers without rewriting history.
// The gap predicate is served by a partial index (schema 45); keep it verbatim.
const claudeHistoryAcknowledgement = `CASE WHEN persistence='incomplete' THEN NOT COALESCE((
 SELECT NOT EXISTS(SELECT 1 FROM mira_claude_turns later
   WHERE later.session_id=ack.session_id AND later.revision>=ack.revision AND (
     later.error='Runtime ended without an acknowledged completion' OR EXISTS(
       SELECT 1 FROM mira_claude_events WHERE mira_claude_events.session_id=later.session_id AND mira_claude_events.turn_id=later.turn_id
       AND ` + foundation.ClaudeHistoryGapPredicate + `)))
 FROM mira_claude_turns ack WHERE ack.session_id=mira_claude_sessions.session_id
   AND ack.request->>'continueAcknowledgedHistory'='true' ORDER BY ack.revision DESC LIMIT 1
),false) ELSE false END`

const claudeSessionColumns = `session_id::text,node_id::text,cwd,title,model,effort,archived,revision,active_turn::text,persistence,created_at,updated_at,COALESCE(node_account_id::text,''),forked_from_session_id::text,forked_from_turn_id::text,fast_mode`
const claudeSessionColumnsQualified = `s.session_id::text,s.node_id::text,s.cwd,s.title,s.model,s.effort,s.archived,s.revision,s.active_turn::text,s.persistence,s.created_at,s.updated_at,COALESCE(s.node_account_id::text,''),s.forked_from_session_id::text,s.forked_from_turn_id::text,s.fast_mode`
const claudeColumns = claudeSessionColumns + `,` + claudeHistoryAcknowledgement

func scanClaude(row pgx.Row) (claudeSession, error) {
	var s claudeSession
	err := row.Scan(&s.ID, &s.NodeID, &s.Cwd, &s.Title, &s.Model, &s.Effort, &s.Archived, &s.Revision, &s.ActiveTurn, &s.Persistence, &s.CreatedAt, &s.UpdatedAt, &s.AccountID, &s.ForkedFromSessionID, &s.ForkedFromTurnID, &s.FastMode, &s.HistoryAcknowledgementRequired)
	if errors.Is(err, pgx.ErrNoRows) {
		err = claudeError(404, "Claude session not found")
	}
	return s, err
}

// claudeTurnFastMode resolves Fast Mode for a turn. A conversation keeps its
// own choice (nil follows the account); the account decides whether Fast Mode
// may be used at all. It returns the choice to store and what the worker runs.
func claudeTurnFastMode(body map[string]any, session *bool, accountAllows, nodeChooses bool) (*bool, bool, error) {
	choice := session
	if raw, provided := body["fastMode"]; provided {
		value, valid := raw.(bool)
		if !valid {
			return nil, false, claudeError(400, "Invalid fastMode")
		}
		// Older Nodes apply the account setting to every turn.
		if !nodeChooses {
			return nil, false, claudeError(409, "Upgrade this Node to choose Claude Fast Mode per conversation")
		}
		choice = &value
	}
	return choice, accountAllows && (choice == nil || *choice), nil
}
func claudeSubpath(value string) bool {
	return len(value) <= 1024 && !strings.ContainsAny(value, "\\\x00") && !strings.HasPrefix(value, "/") && (value == "" || path.Clean(value) == value && value != ".." && !strings.HasPrefix(value, "../"))
}
func claudeCwd(value, platform string) bool {
	if value == "" || len(value) > 4096 {
		return false
	}
	for _, r := range value {
		if r < 32 || r == 127 {
			return false
		}
	}
	if platform == "windows" {
		return strings.HasPrefix(value, `\\`) || len(value) > 2 && value[1] == ':' && (value[2] == '/' || value[2] == '\\')
	}
	return strings.HasPrefix(value, "/")
}

func (server *Server) routeClaude(ctx context.Context, w http.ResponseWriter, r *http.Request) (bool, error) {
	if !strings.HasPrefix(r.URL.Path, "/v1/claude/") {
		return false, nil
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/claude/"), "/")
	scope := "admin"
	if len(parts) == 3 && parts[0] == "sessions" && (parts[2] == "entries" || parts[2] == "subkeys" || parts[2] == "events" && r.Method == "POST") {
		scope = "node"
	}
	actor, err := server.authorize(ctx, w, r, scope, authOptions{ClientType: "cli", CSRF: scope == "admin"})
	if err != nil || actor == nil {
		return true, err
	}
	if r.Method == "GET" && len(parts) == 2 && parts[0] == "accounts" && parts[1] == "cost-history" {
		result, err := server.claudeAccountCosts(ctx, r)
		if err != nil {
			return true, err
		}
		return true, writeJSON(w, 200, result)
	}
	if r.Method == "GET" && parts[0] == "conversations" {
		var result map[string]any
		if len(parts) == 1 {
			result, err = server.claudeConversationList(ctx, r)
		} else if len(parts) == 2 && claudeUUID(parts[1]) {
			result, err = server.claudeConversation(ctx, parts[1])
		} else {
			return true, claudeError(404, "Unknown conversation")
		}
		if err != nil {
			return true, err
		}
		return true, writeJSON(w, 200, result)
	}
	if len(parts) > 0 && parts[0] == "accounts" {
		return true, server.routeClaudeAccounts(ctx, w, r, actor, parts)
	}
	if len(parts) == 3 && parts[0] == "runtimes" && claudeUUID(parts[1]) && r.Method == "POST" {
		action := parts[2]
		if action != "prepare" && action != "status" && action != "describe" && action != "title" && action != "cache-status" && action != "cache-configure" {
			return true, claudeError(404, "Unknown runtime action")
		}
		node, err := server.nodes.Get(ctx, parts[1], false)
		if err != nil {
			return true, err
		}
		if node == nil || node.Capabilities["claudeRuntimeV1"] != true {
			return true, claudeError(409, "Node does not support managed Claude")
		}
		body, err := server.readBody(r)
		if err != nil {
			return true, err
		}
		if action == "cache-status" || action == "cache-configure" {
			if node.Capabilities["claudeSessionCacheV1"] != true {
				return true, claudeError(409, "Upgrade this Node to configure the Claude session cache")
			}
			params := map[string]any{"action": action}
			if action == "cache-configure" {
				limit, ok := body["maxBytes"].(float64)
				if !ok || limit < 0 || limit > 9007199254740991 || limit != math.Trunc(limit) {
					return true, claudeError(400, "maxBytes must be a nonnegative safe integer")
				}
				params["maxBytes"] = limit
			}
			result, err := server.channel.Invoke(ctx, parts[1], "claude", params, 20*time.Second)
			if err != nil {
				return true, err
			}
			return true, writeJSON(w, 200, result)
		}
		accountID := claudeString(body, "nodeAccountId")
		if accountID != "" {
			var valid bool
			if !claudeUUID(accountID) {
				return true, claudeError(400, "Invalid Claude account")
			}
			if err = server.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_claude_accounts WHERE node_account_id=$1 AND node_id=$2 AND enabled AND configured AND deleted_at IS NULL)`, accountID, parts[1]).Scan(&valid); err != nil {
				return true, err
			}
			if !valid {
				return true, claudeError(409, "Claude account is unavailable on this Node")
			}
		}
		params, timeout := map[string]any{"action": action, "nodeAccountId": accountID}, 30*time.Second
		if action == "title" {
			// A one-shot, tool-free native request. The prompt carries conversation
			// excerpts as data; the Node never resumes or writes a session for it.
			if node.Capabilities["claudeTitleV1"] != true {
				return true, claudeError(409, "Upgrade this Node to generate Claude titles")
			}
			prompt, model := claudeString(body, "prompt"), claudeString(body, "model")
			if prompt == "" || len(prompt) > 64*1024 || len(model) > 256 {
				return true, claudeError(400, "A title prompt of at most 64 KiB is required")
			}
			params["prompt"], params["model"], timeout = prompt, model, 90*time.Second
		}
		result, err := server.channel.Invoke(ctx, parts[1], "claude", params, timeout)
		if err != nil {
			return true, err
		}
		return true, writeJSON(w, 200, result)
	}
	if len(parts) == 1 && parts[0] == "sessions" {
		switch r.Method {
		case "GET":
			limit := 50
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			if offset < 0 {
				return true, claudeError(400, "Invalid offset")
			}
			rows, err := server.pool.Query(ctx, `SELECT `+claudeColumns+` FROM mira_claude_sessions WHERE archived=$1 ORDER BY updated_at DESC,session_id LIMIT $2 OFFSET $3`, r.URL.Query().Get("archived") == "1", limit+1, offset)
			if err != nil {
				return true, err
			}
			defer rows.Close()
			list := []claudeSession{}
			for rows.Next() {
				s, err := scanClaude(rows)
				if err != nil {
					return true, err
				}
				list = append(list, s)
			}
			if err = rows.Err(); err != nil {
				return true, err
			}
			var next any
			if len(list) > limit {
				list = list[:limit]
				next = offset + limit
			}
			return true, writeJSON(w, 200, map[string]any{"data": list, "nextOffset": next})
		case "POST":
			body, err := server.readBody(r)
			if err != nil {
				return true, err
			}
			created, err := server.createClaudeSession(ctx, body)
			if err != nil {
				return true, err
			}
			return true, writeJSON(w, 200, created)
		}
	}
	if len(parts) < 2 || parts[0] != "sessions" || !claudeUUID(parts[1]) {
		return true, claudeError(404, "Unknown Claude route")
	}
	id := parts[1]
	op := ""
	if len(parts) == 3 {
		op = parts[2]
	} else if len(parts) != 2 {
		return true, claudeError(404, "Unknown Claude route")
	}
	if scope == "node" {
		return true, server.claudeStorage(ctx, w, r, actor, id, op)
	}
	s, err := scanClaude(server.pool.QueryRow(ctx, `SELECT `+claudeColumns+` FROM mira_claude_sessions WHERE session_id=$1`, id))
	if err != nil {
		return true, err
	}
	if op == "timeline" && r.Method == "GET" {
		result, err := server.views.GetClaudeTimeline(ctx, id, r.URL.Query().Get("cursor"))
		if err != nil {
			return true, err
		}
		return true, writeJSON(w, result.Status, result.Body)
	}
	if op == "" && r.Method == "GET" {
		return true, writeJSON(w, 200, s)
	}
	if op == "" && r.Method == "PATCH" {
		b, err := server.readBody(r)
		if err != nil {
			return true, err
		}
		title := s.Title
		// A generated title must not replace a rename made while it was generated.
		if expected, ok := b["expectedTitle"].(string); ok && expected != s.Title {
			return true, claudeError(409, "会话标题已被修改，生成的标题未保存。")
		}
		if v, ok := b["title"].(string); ok {
			title = strings.ReplaceAll(v, "\x00", "")
			if len(title) > 1024 {
				return true, claudeError(400, "Title is too long")
			}
		}
		archived := s.Archived
		if v, ok := b["archived"].(bool); ok {
			archived = v
		}
		expected, compare := b["expectedTitle"].(string)
		tag, err := server.pool.Exec(ctx, `UPDATE mira_claude_sessions SET title=$2,archived=$3,updated_at=now() WHERE session_id=$1 AND (NOT $4 OR title=$5)`, id, title, archived, compare, expected)
		if err != nil {
			return true, err
		}
		if tag.RowsAffected() == 0 {
			return true, claudeError(409, "会话标题已被修改，生成的标题未保存。")
		}
		return true, writeJSON(w, 200, map[string]any{"ok": true})
	}
	if op == "image" && r.Method == "GET" {
		return true, server.claudeImage(ctx, w, r, id)
	}
	if (op == "events" || op == "history") && r.Method == "GET" {
		lazy := r.URL.Query().Get("images") == "lazy"
		cursor, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		if cursor < 0 {
			return true, claudeError(400, "Invalid cursor")
		}
		backward := r.URL.Query().Get("view") == "transcript"
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		if before < 0 {
			return true, claudeError(400, "Invalid history cursor")
		}
		// scope=root omits rows the root conversation view never renders: native
		// subagent messages/deltas (read through their own history) and thinking
		// token counters. Cursors still advance past the omitted rows.
		root := op == "events" && r.URL.Query().Get("scope") == "root"
		limit := 200
		if root {
			limit = claudeRootScanLimit
		}
		query := `SELECT seq,payload,turn_id::text,cold_sha256 FROM mira_claude_events WHERE session_id=$1 AND seq>$2 ORDER BY seq LIMIT $3`
		args := []any{id, cursor, limit + 1}
		if op == "history" {
			query = `SELECT seq,payload,NULL::text,cold_sha256 FROM mira_claude_entries WHERE session_id=$1 AND seq>$2 AND subpath=$4 ORDER BY seq LIMIT $3`
			args = append(args, r.URL.Query().Get("subpath"))
		}
		if backward {
			args = []any{id, before, limit + 1}
			query = `SELECT seq,payload,turn_id::text,cold_sha256 FROM mira_claude_events WHERE session_id=$1 AND ($2::bigint=0 OR seq<$2) AND event_type<>'stream_event' ORDER BY seq DESC LIMIT $3`
			if op == "history" {
				query = `SELECT seq,payload,NULL::text,cold_sha256 FROM mira_claude_entries WHERE session_id=$1 AND ($2::bigint=0 OR seq<$2) AND subpath=$4 ORDER BY seq DESC LIMIT $3`
				args = append(args, r.URL.Query().Get("subpath"))
			}
		}
		rows, err := server.pool.Query(ctx, query, args...)
		if err != nil {
			return true, err
		}
		defer rows.Close()
		data := []any{}
		frozen := map[int]string{}
		pageBytes, scanned := 0, 0
		var first, last int64
		more := false
		for rows.Next() {
			var seq int64
			var raw json.RawMessage
			var turnID, cold *string
			if err = rows.Scan(&seq, &raw, &turnID, &cold); err != nil {
				return true, err
			}
			// Placeholders keep the fields the omission rule reads.
			omitted := root && claudeRootOmitted(raw)
			size := coldstore.PlaceholderBytes(raw, cold)
			if lazy && coldstore.IsMedia(cold) {
				size = len(raw)
			}
			if scanned == limit || !omitted && (len(data) == 200 || len(data) > 0 && pageBytes+size > 4*1024*1024) {
				// Resume at this row on the next page.
				more = true
				break
			}
			scanned++
			if first == 0 {
				first = seq
			}
			last = seq
			if omitted {
				continue
			}
			pageBytes += size
			if cold != nil {
				frozen[len(data)] = *cold
			}
			data = append(data, map[string]any{"seq": seq, "payload": raw, "turnId": turnID})
		}
		if err = rows.Err(); err != nil {
			return true, err
		}
		rows.Close()
		if len(frozen) > 0 {
			shas := make([]string, 0, len(frozen))
			for _, sha := range frozen {
				if lazy && coldstore.IsMedia(&sha) {
					continue
				}
				shas = append(shas, sha)
			}
			if err = coldstore.Prefetch(ctx, shas); err != nil {
				return true, err
			}
			for index, sha := range frozen {
				value := []byte(data[index].(map[string]any)["payload"].(json.RawMessage))
				if lazy {
					value, err = coldstore.Projected(ctx, value, &sha)
				} else {
					value, err = coldstore.Hydrate(ctx, value, &sha)
				}
				if err != nil {
					return true, err
				}
				data[index].(map[string]any)["payload"] = json.RawMessage(value)
			}
		}
		if lazy {
			for _, item := range data {
				row := item.(map[string]any)
				value, _, err := claudeImages(row["payload"].(json.RawMessage), id, op, r.URL.Query().Get("subpath"), row["seq"].(int64))
				if err != nil {
					return true, err
				}
				row["payload"] = value
			}
		}
		if scanned > 0 && !backward {
			cursor = last
		}
		var earliest int64
		if backward && scanned > 0 {
			cursor, earliest = first, last
			for i, j := 0, len(data)-1; i < j; i, j = i+1, j-1 {
				data[i], data[j] = data[j], data[i]
			}
		}
		return true, writeJSON(w, 200, map[string]any{"data": data, "cursor": cursor, "earliest": earliest, "session": s, "hasMore": len(data) > 0, "more": more})
	}
	if op == "live" && r.Method == "GET" {
		return true, server.claudeLiveStream(ctx, w, r, id)
	}
	if op == "costs" && r.Method == "GET" {
		ids := r.URL.Query()["turnId"]
		if len(ids) > 200 {
			return true, claudeError(400, "Too many turn IDs")
		}
		for _, id := range ids {
			if !claudeUUID(id) {
				return true, claudeError(400, "Invalid turn ID")
			}
		}
		rows, err := server.pool.Query(ctx, `SELECT turn_id::text,cost_delta::float8,cost_partial FROM mira_claude_usage_deltas WHERE session_id=$1 AND turn_id=ANY($2::uuid[])`, s.ID, ids)
		if err != nil {
			return true, err
		}
		defer rows.Close()
		estimates := map[string]any{}
		for rows.Next() {
			var id string
			var amount *float64
			var partial bool
			if err = rows.Scan(&id, &amount, &partial); err != nil {
				return true, err
			}
			estimates[id] = claudeEstimate(amount, partial)
		}
		if err = rows.Err(); err != nil {
			return true, err
		}
		if s.ActiveTurn != nil && slices.Contains(ids, *s.ActiveTurn) {
			live, err := server.claudeLiveUsage(ctx, s)
			if err != nil {
				return true, err
			}
			if live != nil {
				estimates[*s.ActiveTurn] = claudeLiveEstimate(&live.amount, live.unpriced)
			}
		}
		return true, writeJSON(w, 200, map[string]any{"generation": 1, "turnCostEstimates": estimates})
	}
	if op == "children" && r.Method == "GET" {
		rows, err := server.pool.Query(ctx, `SELECT thread_id::text,subpath,parent_thread_id::text FROM mira_claude_transcripts WHERE session_id=$1 AND subpath<>'' ORDER BY subpath`, id)
		if err != nil {
			return true, err
		}
		defer rows.Close()
		data := []any{}
		for rows.Next() {
			var child, key string
			var parent *string
			if err = rows.Scan(&child, &key, &parent); err != nil {
				return true, err
			}
			data = append(data, map[string]any{"threadId": child, "subpath": key, "parentThreadId": parent, "rootThreadId": id, "sourceKind": "claude_subagent"})
		}
		if err = rows.Err(); err != nil {
			return true, err
		}
		return true, writeJSON(w, 200, map[string]any{"data": data})
	}
	if op == "turns" && r.Method == "POST" {
		return true, server.claudeStartTurn(ctx, w, r, s)
	}
	if op == "fork" && r.Method == "POST" {
		return true, server.claudeFork(ctx, w, r, s)
	}
	if op == "answer" && r.Method == "POST" {
		if s.ActiveTurn == nil {
			return true, claudeError(409, "No active question")
		}
		body, err := server.readBody(r)
		if err != nil {
			return true, err
		}
		questionID := claudeString(body, "questionId")
		if !claudeUUID(questionID) {
			return true, claudeError(400, "questionId is required")
		}
		var pending bool
		if err = server.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_claude_events WHERE event_id=$1 AND session_id=$2 AND turn_id=$3 AND event_type='mira_question')`, questionID, id, *s.ActiveTurn).Scan(&pending); err != nil {
			return true, err
		}
		if !pending {
			return true, claudeError(409, "Question does not belong to the active turn")
		}
		result, err := server.channel.Invoke(ctx, s.NodeID, "claude", map[string]any{"action": "answer", "turnId": *s.ActiveTurn, "questionId": body["questionId"], "answers": body["answers"]}, 30*time.Second)
		if err != nil {
			return true, err
		}
		return true, writeJSON(w, 200, result)
	}
	if op == "steer" && r.Method == "POST" {
		return true, server.claudeSteer(ctx, w, r, s)
	}
	if op == "read" && r.Method == "POST" {
		return true, server.claudeRead(ctx, w, r, id)
	}
	if op == "interrupt" && r.Method == "POST" {
		if s.ActiveTurn == nil {
			return true, writeJSON(w, 200, map[string]any{"stopped": true})
		}
		result, err := server.channel.Invoke(ctx, s.NodeID, "claude", map[string]any{"action": "interrupt", "turnId": *s.ActiveTurn}, 30*time.Second)
		if err != nil {
			return true, err
		}
		return true, writeJSON(w, 200, result)
	}
	if op == "cache" && r.Method == "GET" {
		subpath := r.URL.Query().Get("subpath")
		if !claudeSubpath(subpath) {
			return true, claudeError(400, "Invalid native transcript subpath")
		}
		result, err := server.claudeSessionCache(ctx, s, subpath)
		if err != nil {
			return true, err
		}
		w.Header().Set("Cache-Control", "no-store")
		return true, writeJSON(w, 200, result)
	}
	if op == "reconcile" && r.Method == "POST" {
		if s.ActiveTurn == nil {
			return true, writeJSON(w, 200, s)
		}
		target, err := scanClaudeExecution(server.pool.QueryRow(ctx, claudeExecutionSelect+` WHERE s.session_id=$1`, id))
		if err == pgx.ErrNoRows {
			return true, writeJSON(w, 200, map[string]any{"state": "stopped"})
		}
		if err != nil {
			return true, err
		}
		state, err := server.reconcileClaudeExecution(ctx, server.channel, target)
		if err != nil || state["state"] == "unknown" {
			return true, claudeExecutionUnknown(target, state)
		}
		return true, writeJSON(w, 200, state)
	}
	return true, claudeError(404, "Unknown Claude operation")
}

// claudeSteer adds a message to the running turn. The request ID is the steer
// ID: the worker stores its mira_steer event under that ID before queueing, and
// a later mira_steer_rejected withdraws it. A lost reply is answered from those
// records once the turn has ended, never by dispatching the message again.
func (server *Server) claudeSteer(ctx context.Context, w http.ResponseWriter, r *http.Request, s claudeSession) error {
	b, err := server.readBody(r)
	if err != nil {
		return err
	}
	steerID := claudeString(b, "requestId")
	expected := claudeString(b, "expectedTurnId")
	text := claudeString(b, "text")
	if !claudeUUID(steerID) || !claudeUUID(expected) || strings.TrimSpace(text) == "" {
		return claudeError(400, "requestId, expectedTurnId and text are required")
	}
	if len(text) > 4*1024*1024 {
		return claudeError(400, "Message exceeds 4 MiB")
	}
	var turn string
	var seq int64
	err = server.pool.QueryRow(ctx, `SELECT turn_id::text,seq FROM mira_claude_events WHERE event_id=$1 AND session_id=$2 AND event_type='mira_steer'`, steerID, s.ID).Scan(&turn, &seq)
	if err == nil {
		var rejected bool
		if err = server.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_claude_events WHERE session_id=$1 AND turn_id=$2 AND seq>$3 AND event_type='mira_steer_rejected' AND payload->>'steerId'=$4)`, s.ID, turn, seq, steerID).Scan(&rejected); err != nil {
			return err
		}
		if rejected {
			return server.claudeSteerUnavailable(ctx, server.channel, s.ID, turn)
		}
		if s.ActiveTurn == nil || *s.ActiveTurn != turn {
			return writeJSON(w, 200, map[string]any{"accepted": true, "turnId": turn, "replayed": true})
		}
		// The worker still owns the turn and reports the verdict it already reached.
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if s.ActiveTurn == nil || *s.ActiveTurn != expected {
		return server.claudeSteerUnavailable(ctx, server.channel, s.ID, expected)
	}
	node, err := server.nodes.Get(ctx, s.NodeID, false)
	if err != nil {
		return err
	}
	if node == nil || node.Capabilities["claudeSteerV1"] != true {
		return &HTTPError{Status: 409, Code: "steer_unsupported", Message: "请先升级此执行节点，才能在 Claude 运行时追加消息"}
	}
	result, err := server.channel.Invoke(ctx, s.NodeID, "claude", map[string]any{"action": "steer", "turnId": expected, "steerId": steerID, "text": text, "attachments": b["attachments"]}, 30*time.Second)
	if err != nil {
		return err
	}
	verdict, _ := result.(map[string]any)
	if verdict["accepted"] == true {
		return writeJSON(w, 200, map[string]any{"accepted": true, "turnId": expected})
	}
	switch verdict["reason"] {
	case "turn_finishing":
		return server.claudeSteerUnavailable(ctx, server.channel, s.ID, expected)
	case "invalid_input":
		message, _ := verdict["message"].(string)
		return claudeError(400, "Claude 无法读取这条消息："+message)
	}
	// The worker keeps this verdict for the request; once the turn ends, a retry
	// finds the recorded rejection and the Web sends the message as a new turn.
	return claudeError(503, "Claude 未能记录这条消息，它不会加入本轮；本轮结束后重试会作为新一轮发送")
}

// Mira describes how it displays a turn, keeps Claude's messages in the user's
// language and asks for one opening sentence. It sets no reporting cadence, so
// later updates keep Claude Code's native frequency. The Developer Message file
// comes later.
const claudeMiraInstructions = "You are running in Mira on a trusted execution Node. Use the Mira CLI instructions below to inspect and operate other authorized devices.\n" +
	"In Mira, the user follows your work in a web transcript: your text appears as messages, each tool call is shown only by its description as a one-line status, and tool output and thinking are collapsed.\n" +
	"- Write your messages and the final answer in the language of the user's latest message, even when tools, logs or reminders are in English. Keep code, commands, paths and identifiers unchanged.\n" +
	"- When you start on a request, first say in one short sentence what you will do.\n"

func (server *Server) claudeStartTurn(ctx context.Context, w http.ResponseWriter, r *http.Request, s claudeSession) error {
	b, err := server.readBody(r)
	if err != nil {
		return err
	}
	return server.startClaudeSession(ctx, b, s, func(value any) error { return writeJSON(w, 200, value) })
}

func (server *Server) startClaudeSession(ctx context.Context, b map[string]any, s claudeSession, reply func(any) error) error {
	var err error
	turnID := claudeString(b, "requestId")
	text := claudeString(b, "text")
	nodeID := claudeString(b, "nodeId")
	if nodeID == "" {
		nodeID = s.NodeID
	}
	if !claudeUUID(turnID) || !claudeUUID(nodeID) || strings.TrimSpace(text) == "" {
		return claudeError(400, "requestId, nodeId and text are required")
	}
	if len(text) > 4*1024*1024 {
		return claudeError(400, "Message exceeds 4 MiB")
	}
	request, _ := json.Marshal(b)
	var previous []byte
	var owner string
	replayErr := server.pool.QueryRow(ctx, `SELECT request,session_id::text FROM mira_claude_turns WHERE turn_id=$1`, turnID).Scan(&previous, &owner)
	if replayErr == nil {
		if owner != s.ID || string(previous) != string(request) {
			return claudeError(409, "Turn request ID already used")
		}
		return reply(map[string]any{"turnId": turnID, "replayed": true})
	}
	if !errors.Is(replayErr, pgx.ErrNoRows) {
		return replayErr
	}
	node, err := server.nodes.Get(ctx, nodeID, false)
	if err != nil {
		return err
	}
	if node == nil || node.ApprovalStatus != "approved" || node.Capabilities["claudeRuntimeV1"] != true || !server.channel.IsConnected(nodeID) {
		return claudeError(409, "Execution Node is unavailable")
	}
	cwd := claudeString(b, "cwd")
	if cwd == "" {
		cwd = s.Cwd
	}
	if !claudeCwd(cwd, node.Platform) {
		return claudeError(400, "Choose an absolute workspace path compatible with the execution Node")
	}
	status, err := server.channel.Invoke(ctx, nodeID, "claude", map[string]any{"action": "status"}, 30*time.Second)
	if err != nil {
		return err
	}
	state, _ := status.(map[string]any)
	if state["status"] != "ready" {
		return claudeError(409, "Prepare the Claude runtime before sending")
	}
	instructions, err := server.channel.RuntimeInstructions(ctx, nodeID)
	if err != nil {
		return err
	}
	instructions = claudeMiraInstructions + instructions
	instructions, err = server.withPrompt(ctx, s.ID, instructions)
	if err != nil {
		return err
	}
	tx, err := server.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	s, err = scanClaude(tx.QueryRow(ctx, `SELECT `+claudeSessionColumns+`,false FROM mira_claude_sessions WHERE session_id=$1 FOR UPDATE`, s.ID))
	if err != nil {
		return err
	}
	var prior []byte
	var priorSession string
	err = tx.QueryRow(ctx, `SELECT request,session_id::text FROM mira_claude_turns WHERE turn_id=$1`, turnID).Scan(&prior, &priorSession)
	if err == nil {
		if priorSession != s.ID || string(prior) != string(request) {
			return claudeError(409, "Turn request ID already used")
		}
		return reply(map[string]any{"turnId": turnID, "replayed": true})
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if s.ActiveTurn != nil {
		return claudeError(409, "A Claude turn is already active; stop it before starting another")
	}
	// Take a fresh snapshot after acquiring the session lock: a writer that held
	// it before us may have recorded a new gap while the locking SELECT waited.
	if err = tx.QueryRow(ctx, `SELECT `+claudeHistoryAcknowledgement+` FROM mira_claude_sessions WHERE session_id=$1`, s.ID).Scan(&s.HistoryAcknowledgementRequired); err != nil {
		return err
	}

	var saved bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_claude_entries WHERE session_id=$1 AND subpath='')`, s.ID).Scan(&saved)
	if err != nil {
		return err
	}
	if !saved {
		var priorTurns bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_claude_turns WHERE session_id=$1)`, s.ID).Scan(&priorTurns); err != nil {
			return err
		}
		if priorTurns {
			return claudeError(409, "No acknowledged native Claude history is available. Start a new conversation instead of falling back to local history.")
		}
	}
	if s.HistoryAcknowledgementRequired && b["continueAcknowledgedHistory"] != true {
		return claudeError(409, "Claude history is incomplete. Inspect the saved history before explicitly continuing with acknowledged history.")
	}
	revision := s.Revision + 1
	accountID := s.AccountID
	if raw, present := b["nodeAccountId"]; present {
		var valid bool
		accountID, valid = raw.(string)
		if !valid {
			return claudeError(400, "Invalid Claude account")
		}
	}
	account, err := claudeAccountForTurn(ctx, tx, nodeID, accountID)
	if err != nil {
		return err
	}
	if accountID != "" {
		if node.Capabilities["claudeAccountsV1"] != true {
			return claudeError(409, "Upgrade this Node to use managed Claude accounts")
		}
		if _, err = server.channel.Invoke(ctx, nodeID, "claude", map[string]any{"action": "status", "nodeAccountId": accountID}, 30*time.Second); err != nil {
			return err
		}
	}
	model := claudeString(b, "model")
	if _, provided := b["model"]; !provided && accountID == s.AccountID {
		model = s.Model
	}
	if model == "" {
		model = account.Model
	}
	effort := claudeString(b, "effort")
	if _, provided := b["effort"]; !provided {
		effort = s.Effort
	}
	if effort == "" && model == account.Model {
		effort = account.Effort
	}
	if !clauderuntime.ValidEffort(effort) {
		return claudeError(400, "Invalid effort")
	}
	fastChoice, fastMode, err := claudeTurnFastMode(b, s.FastMode, account.FastMode, node.Capabilities["claudeFastModeV1"] == true)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `INSERT INTO mira_claude_turns(turn_id,session_id,node_id,revision,request,runtime_id,node_account_id,account_name)
 VALUES($1,$2,$3,$4,$5::json,$6,NULLIF($7,'')::uuid,(SELECT name FROM mira_claude_accounts WHERE node_account_id=NULLIF($7,'')::uuid))`, turnID, s.ID, nodeID, revision, request, state["runtimeId"], accountID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE mira_claude_sessions SET active_turn=$2,node_id=$3,revision=$4,model=$5,effort=$6,cwd=$7,node_account_id=NULLIF($8,'')::uuid,fast_mode=$9,persistence=CASE WHEN persistence='incomplete' THEN persistence ELSE 'pending' END,updated_at=now() WHERE session_id=$1`, s.ID, turnID, nodeID, revision, model, effort, cwd, accountID, fastChoice)
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}

	params := map[string]any{"runtimeId": state["runtimeId"], "action": "start", "sessionId": s.ID, "turnId": turnID, "revision": revision, "cwd": cwd, "model": model, "effort": effort, "fastMode": fastMode, "text": text, "attachments": b["attachments"], "resume": saved, "instructions": instructions, "nodeAccountId": accountID,
		// Workers batch events in order, relay deltas ephemerally and heartbeat.
		"eventBatchV1": true}
	result, err := server.channel.Invoke(ctx, nodeID, "claude", params, 30*time.Second)
	// A timeout is ambiguous. Keep the reservation until the owner reports exit;
	// neither an HTTP retry nor a reconnect may run the prompt again.
	if err != nil {
		return err
	}
	return reply(map[string]any{"turnId": turnID, "runtime": result})
}

func (server *Server) claudeStorage(ctx context.Context, w http.ResponseWriter, r *http.Request, actor *foundation.Principal, id, op string) error {
	tx, err := server.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Storage writes need ownership only; do not rescan historical gap evidence on
	// every streamed event or transcript batch. Reads and turn acceptance derive it.
	s, err := scanClaude(tx.QueryRow(ctx, `SELECT `+claudeSessionColumns+`,false FROM mira_claude_sessions WHERE session_id=$1 FOR UPDATE`, id))
	if err != nil {
		return err
	}
	revision, _ := strconv.ParseInt(r.Header.Get("X-Mira-Claude-Revision"), 10, 64)
	turn := r.Header.Get("X-Mira-Claude-Turn")
	if s.NodeID != actor.NodeID || revision != s.Revision || !claudeUUID(turn) {
		return claudeError(409, "Stale or foreign Claude runtime")
	}
	var owns bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_claude_turns WHERE turn_id=$1 AND session_id=$2 AND node_id=$3 AND revision=$4)`, turn, id, actor.NodeID, revision).Scan(&owns); err != nil {
		return err
	}
	if !owns {
		return claudeError(403, "Runtime does not own this turn")
	}
	subpath := r.URL.Query().Get("subpath")
	if !claudeSubpath(subpath) {
		return claudeError(400, "Invalid native transcript subpath")
	}
	if op == "subkeys" && r.Method == "GET" {
		rows, err := tx.Query(ctx, `SELECT subpath FROM mira_claude_transcripts WHERE session_id=$1 AND subpath<>'' ORDER BY subpath`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		keys := []string{}
		for rows.Next() {
			var key string
			if err = rows.Scan(&key); err != nil {
				return err
			}
			keys = append(keys, key)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		return writeJSON(w, 200, map[string]any{"subkeys": keys})
	}
	if op == "entries" && r.Method == "GET" {
		var after int64
		if r.URL.Query().Get("cache") == "1" {
			var end int64
			if err = tx.QueryRow(ctx, `SELECT coalesce((SELECT next_seq-1 FROM mira_claude_transcripts WHERE session_id=$1 AND subpath=$2),0)`, id, subpath).Scan(&end); err != nil {
				return err
			}
			after, err = strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
			if err != nil || after < 0 {
				return claudeError(400, "Invalid native cache cursor")
			}
			// Raw records are immutable and contiguous. Validate the cached prefix
			// against PostgreSQL before returning only its missing suffix. A stale
			// cursor (including after a restore) falls back to the complete stream.
			if after > end {
				after = 0
			}
			// Digests cover canonical bytes; a frozen row's content address
			// is that digest, so no download is needed.
			if after > 0 {
				var raw []byte
				var cold *string
				if err = tx.QueryRow(ctx, `SELECT payload,cold_sha256 FROM mira_claude_entries WHERE session_id=$1 AND subpath=$2 AND seq=$3`, id, subpath, after).Scan(&raw, &cold); err != nil {
					return err
				}
				if coldstore.ContentDigest(raw, cold) != r.URL.Query().Get("prefix") {
					after = 0
				}
			}
			var prefix string
			if end > 0 {
				var raw []byte
				var cold *string
				if err = tx.QueryRow(ctx, `SELECT payload,cold_sha256 FROM mira_claude_entries WHERE session_id=$1 AND subpath=$2 AND seq=$3`, id, subpath, end).Scan(&raw, &cold); err != nil {
					return err
				}
				prefix = coldstore.ContentDigest(raw, cold)
			}
			w.Header().Set("X-Mira-Claude-Cache-Version", "1")
			w.Header().Set("X-Mira-Claude-Cache-Start", strconv.FormatInt(after, 10))
			w.Header().Set("X-Mira-Claude-Cache-End", strconv.FormatInt(end, 10))
			w.Header().Set("X-Mira-Claude-Cache-Prefix", prefix)
		}
		// Fetch frozen bodies before the first byte, so an unavailable
		// bucket fails the load cleanly instead of truncating the stream.
		if err = prefetchClaudeEntries(ctx, tx, id, subpath, after); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT payload,cold_sha256 FROM mira_claude_entries WHERE session_id=$1 AND subpath=$2 AND seq>$3 ORDER BY seq`, id, subpath, after)
		if err != nil {
			return err
		}
		defer rows.Close()
		w.Header().Set("Content-Type", "application/x-ndjson")
		for rows.Next() {
			var raw []byte
			var cold *string
			if err = rows.Scan(&raw, &cold); err != nil {
				return err
			}
			if raw, err = coldstore.Hydrate(ctx, raw, cold); err != nil {
				return err
			}
			if _, err = w.Write(append(raw, '\n')); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	if r.Method != "POST" {
		return claudeError(405, "Unsupported storage operation")
	}
	if op == "entries" {
		operation := r.URL.Query().Get("operationId")
		if !claudeUUID(operation) {
			return claudeError(400, "operationId is required")
		}
		child := id
		var parent any
		if subpath != "" {
			child, _ = randomUUID()
			// Native subpaths identify the root collection, not necessarily a direct parent.
			// Preserve unknown nested parentage in raw entries instead of inventing a tree.
		}
		_, err = tx.Exec(ctx, `INSERT INTO mira_claude_transcripts(session_id,subpath,thread_id,parent_thread_id,source_kind) VALUES($1,$2,$3,$4,CASE WHEN $2='' THEN 'claude_session' ELSE 'claude_subagent' END) ON CONFLICT(session_id,subpath) DO NOTHING`, id, subpath, child, parent)
		if err != nil {
			return err
		}
		hash := sha256.New()
		hash.Write([]byte(subpath + "\n"))
		scanner := bufio.NewScanner(io.TeeReader(r.Body, hash))
		scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)
		var seq int64
		if err = tx.QueryRow(ctx, `SELECT next_seq FROM mira_claude_transcripts WHERE session_id=$1 AND subpath=$2`, id, subpath).Scan(&seq); err != nil {
			return err
		}
		var started, latest *time.Time
		for scanner.Scan() {
			raw := scanner.Bytes()
			var entry map[string]json.RawMessage
			if err = json.Unmarshal(raw, &entry); err != nil || entry == nil {
				return claudeError(400, "Invalid raw transcript entry")
			}
			// Native record times feed the per-transcript activity projection.
			var stamp string
			if json.Unmarshal(entry["timestamp"], &stamp) == nil {
				if at, e := time.Parse(time.RFC3339Nano, stamp); e == nil {
					if started == nil || at.Before(*started) {
						started = &at
					}
					if latest == nil || at.After(*latest) {
						latest = &at
					}
				}
			}
			var uuid string
			_ = json.Unmarshal(entry["uuid"], &uuid)
			var key any
			if uuid != "" {
				key = uuid
			}
			stored, media, err := coldstore.Pack(ctx, tx, raw)
			if err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `INSERT INTO mira_claude_entries(session_id,subpath,seq,entry_uuid,payload,cold_sha256) VALUES($1,$2,$3,$4,$5::json,$6) ON CONFLICT(session_id,subpath,entry_uuid) DO NOTHING`, id, subpath, seq, key, stored, media)
			if err != nil {
				return err
			}
			seq += tag.RowsAffected()
		}
		if err = scanner.Err(); err != nil {
			return claudeError(400, "Unable to read transcript batch (maximum single record: 64 MiB)")
		}
		digest := hex.EncodeToString(hash.Sum(nil))
		var previous, owner string
		err = tx.QueryRow(ctx, `SELECT digest,session_id::text FROM mira_claude_operations WHERE operation_id=$1`, operation).Scan(&previous, &owner)
		if err == nil {
			if previous != digest || owner != id {
				return claudeError(409, "Storage operation ID reused with different content")
			}
			return writeJSON(w, 200, map[string]any{"replayed": true})
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO mira_claude_operations VALUES($1,$2,$3)`, operation, id, digest)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE mira_claude_transcripts SET next_seq=$3,
 started_at=CASE WHEN $4::timestamptz IS NULL THEN started_at ELSE least(coalesce(started_at,$4),$4) END,
 updated_at=CASE WHEN $5::timestamptz IS NULL THEN updated_at ELSE greatest(coalesce(updated_at,$5),$5) END
 WHERE session_id=$1 AND subpath=$2`, id, subpath, seq, started, latest)
		if err != nil {
			return err
		}
	} else if op == "events" {
		var b struct {
			EventID string            `json:"eventId"`
			Payload json.RawMessage   `json:"payload"`
			Items   []claudeBatchItem `json:"items"`
		}
		if err = foundation.ReadJSON(r, &b, server.config.Foundation.MaxBodyBytes); err != nil {
			return err
		}
		batch := b.Items != nil
		if !batch {
			if !claudeUUID(b.EventID) || len(b.Payload) == 0 {
				return claudeError(400, "eventId and payload are required")
			}
			b.Items = []claudeBatchItem{{EventID: b.EventID, Payload: b.Payload}}
		}
		if len(b.Items) > 4096 {
			return claudeError(400, "Too many Claude events in one batch")
		}
		// Ephemeral items are positioned after the session's latest durable event,
		// read under the same session lock that serializes appends.
		var durable int64
		if err = tx.QueryRow(ctx, `SELECT coalesce((SELECT seq FROM mira_claude_events WHERE session_id=$1 ORDER BY seq DESC LIMIT 1),0)`, id).Scan(&durable); err != nil {
			return err
		}
		live := []claudeLiveItem{}
		running, completed := false, false
		for _, item := range b.Items {
			if len(item.Payload) == 0 {
				return claudeError(400, "Every Claude event needs a payload")
			}
			if item.Ephemeral {
				live = append(live, claudeLiveItem{AfterSeq: durable, Payload: item.Payload, root: !claudeRootOmitted(item.Payload)})
				continue
			}
			if !claudeUUID(item.EventID) {
				return claudeError(400, "Durable Claude events need a UUID eventId")
			}
			seq, kind, err := claudeAppendEvent(ctx, tx, id, turn, item.EventID, item.Payload)
			if err != nil {
				return err
			}
			if seq > durable {
				durable = seq
			}
			switch kind {
			case claudeEventCompleted:
				completed = true
			case claudeEventInserted:
				running = true
			}
		}
		if running && !completed {
			// One status write per batch, not one row update per streamed event.
			if _, err = tx.Exec(ctx, `UPDATE mira_claude_turns SET status='running' WHERE turn_id=$1 AND completed_at IS NULL AND status<>'running'`, turn); err != nil {
				return err
			}
		}
		if err = tx.Commit(ctx); err != nil {
			return err
		}
		// An authenticated write from the owning turn proves its worker is alive.
		// Only positive observations come from writes; stopping still needs proof.
		// Completion retires the positive observation instead of letting it linger.
		observed, reason := "running", ""
		if completed {
			observed, reason = "unknown", "history"
		}
		server.rememberClaudeExecution(claudeExecutionTarget{session: id, turn: turn, node: actor.NodeID, revision: revision}, observed, reason)
		server.claudeLive.publish(id, turn, durable, live)
		if batch {
			return writeJSON(w, 200, map[string]any{"ok": true, "seq": durable})
		}
		return writeJSON(w, 200, map[string]any{"ok": true})
	} else {
		return claudeError(404, fmt.Sprintf("Unknown storage operation %s", op))
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	if op == "entries" && r.Method == "POST" {
		server.rememberClaudeExecution(claudeExecutionTarget{session: id, turn: turn, node: actor.NodeID, revision: revision}, "running", "")
	}
	return writeJSON(w, 200, map[string]any{"ok": true})
}

// claudeBatchItem is one ordered entry of a worker event batch. Durable items
// are appended to PostgreSQL; ephemeral items (streaming deltas, token counters)
// are only relayed to live subscribers, positioned after the preceding durable seq.
type claudeBatchItem struct {
	EventID   string          `json:"eventId"`
	Payload   json.RawMessage `json:"payload"`
	Ephemeral bool            `json:"ephemeral"`
}

type claudeEventKind int

const (
	claudeEventReplayed claudeEventKind = iota
	claudeEventInserted
	claudeEventCompleted
)

// claudeAppendEvent appends one durable SDK/lifecycle event inside the caller's
// session-locked transaction and returns its seq. Exact replays are idempotent;
// a reused event ID with different content conflicts.
func claudeAppendEvent(ctx context.Context, tx pgx.Tx, id, turn, eventID string, payload json.RawMessage) (int64, claudeEventKind, error) {
	var event struct {
		Type        string `json:"type"`
		Subtype     string `json:"subtype"`
		Failed      bool   `json:"failed"`
		Degraded    bool   `json:"degraded"`
		Interrupted bool   `json:"interrupted"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		return 0, 0, err
	}
	var seq int64
	stored, media, err := coldstore.Pack(ctx, tx, payload)
	if err != nil {
		return 0, 0, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO mira_claude_events(event_id,session_id,turn_id,payload,event_type,cold_sha256) VALUES($1,$2,$3,$4::json,$5,$6) ON CONFLICT(event_id) DO NOTHING RETURNING seq`, eventID, id, turn, stored, strings.ReplaceAll(event.Type, "\x00", ""), media).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		var previous []byte
		var eventSession, eventTurn string
		var cold *string
		if err = tx.QueryRow(ctx, `SELECT seq,session_id::text,turn_id::text,payload,cold_sha256 FROM mira_claude_events WHERE event_id=$1`, eventID).Scan(&seq, &eventSession, &eventTurn, &previous, &cold); err != nil {
			return 0, 0, err
		}
		if eventSession != id || eventTurn != turn || coldstore.ContentDigest(previous, cold) != coldstore.Digest(payload) {
			return 0, 0, claudeError(409, "Event ID reused with different content")
		}
		return seq, claudeEventReplayed, nil
	}
	if err != nil {
		return 0, 0, err
	}
	if event.Type == "system" && event.Subtype == "mirror_error" || event.Degraded {
		if _, err = tx.Exec(ctx, `UPDATE mira_claude_sessions SET persistence='incomplete' WHERE session_id=$1`, id); err != nil {
			return 0, 0, err
		}
	}
	if event.Type != "mira_completed" {
		return seq, claudeEventInserted, nil
	}
	status := "completed"
	if event.Interrupted {
		status = "interrupted"
	}
	if event.Failed {
		status = "failed"
	}
	// Push and native notification queues currently resolve Codex
	// ThreadStore identities only. Claude completion must not depend
	// on whether the administrator has subscribed to those queues.
	if _, err = tx.Exec(ctx, `UPDATE mira_claude_turns SET status=$2,completed_at=now() WHERE turn_id=$1 AND completed_at IS NULL`, turn, status); err != nil {
		return 0, 0, err
	}
	_, err = tx.Exec(ctx, `UPDATE mira_claude_sessions SET active_turn=NULL,persistence=CASE WHEN persistence='incomplete' OR NOT EXISTS(SELECT 1 FROM mira_claude_entries WHERE session_id=$1 AND subpath='') THEN 'incomplete' ELSE 'saved' END,updated_at=now() WHERE session_id=$1 AND active_turn=$2`, id, turn)
	return seq, claudeEventCompleted, err
}

// claudeRead acknowledges a rendered snapshot with the Codex read contract.
// Claude sessions have one generation; positions only advance and never past
// recorded events, and recency is untouched.
func (server *Server) claudeRead(ctx context.Context, w http.ResponseWriter, r *http.Request, id string) error {
	var b struct {
		Generation int64 `json:"generation"`
		ItemCount  int64 `json:"itemCount"`
	}
	if err := foundation.ReadJSON(r, &b, server.config.Foundation.MaxBodyBytes); err != nil {
		return err
	}
	if b.Generation != 1 || b.ItemCount < 0 {
		return &HTTPError{Status: 409, Code: "stale_read_position", Message: "Read position does not match this conversation"}
	}
	var latest, read int64
	var future bool
	err := server.pool.QueryRow(ctx, `WITH updated AS (
 UPDATE mira_claude_sessions SET read_seq=GREATEST(read_seq,$2) WHERE session_id=$1
  AND $2<=coalesce((SELECT max(seq) FROM mira_claude_events WHERE session_id=$1),0) RETURNING read_seq)
 SELECT coalesce((SELECT read_seq FROM updated),(SELECT read_seq FROM mira_claude_sessions WHERE session_id=$1)),
  NOT EXISTS(SELECT 1 FROM updated),`+claudeLatestProse, id, b.ItemCount).Scan(&read, &future, &latest)
	if err != nil {
		return err
	}
	if future {
		return &HTTPError{Status: 409, Code: "stale_read_position", Message: "Read position is ahead of recorded history"}
	}
	return writeJSON(w, 200, map[string]any{"generation": 1, "latestItemSeq": latest, "readItemCount": read, "unread": latest > read})
}

// claudeSessionCache observes the owning Node's disposable transcript cache.
// Only a prefix that still matches PostgreSQL counts as loaded: that is what
// the next turn's worker would reuse instead of downloading the transcript.
func (server *Server) claudeSessionCache(ctx context.Context, s claudeSession, subpath string) (map[string]any, error) {
	result := map[string]any{"state": "unknown", "nodeId": s.NodeID, "checkedAt": time.Now().UTC().Format(time.RFC3339Nano), "message": ""}
	node, err := server.nodes.Get(ctx, s.NodeID, false)
	if err != nil {
		return nil, err
	}
	switch {
	case node == nil || !server.channel.IsConnected(s.NodeID):
		result["state"] = "offline"
		return result, nil
	case node.Capabilities["claudeSessionCacheStatusV1"] != true:
		result["message"] = "升级该节点后可显示 Claude 缓存状态"
		return result, nil
	}
	value, err := server.channel.Invoke(ctx, s.NodeID, "claude", map[string]any{"action": "cache-session", "sessionId": s.ID, "subpath": subpath}, 8*time.Second)
	observed, _ := value.(map[string]any)
	if err != nil || observed == nil {
		result["message"] = "暂时无法读取节点缓存"
		return result, nil
	}
	result["checkedAt"] = time.Now().UTC().Format(time.RFC3339Nano)
	var end int64
	var payload []byte
	var cold *string
	cursor, _ := integer(observed["cursor"])
	prefix, _ := observed["prefix"].(string)
	err = server.pool.QueryRow(ctx, `SELECT coalesce((SELECT next_seq-1 FROM mira_claude_transcripts WHERE session_id=$1 AND subpath=$2),0),
		(SELECT payload FROM mira_claude_entries WHERE session_id=$1 AND subpath=$2 AND seq=$3),
		(SELECT cold_sha256 FROM mira_claude_entries WHERE session_id=$1 AND subpath=$2 AND seq=$3)`, s.ID, subpath, cursor).Scan(&end, &payload, &cold)
	if err != nil {
		return nil, err
	}
	digest := coldstore.ContentDigest(payload, cold)
	switch {
	case observed["state"] == "disabled":
		result["state"], result["message"] = "unloaded", "节点已关闭 Claude 会话缓存，继续执行时从服务器完整加载"
	case observed["state"] != "cached":
		result["state"], result["message"] = "unloaded", "节点没有可用缓存，继续执行时从服务器完整加载"
	case payload == nil || cursor > end || digest != prefix:
		result["state"], result["message"] = "unloaded", "节点缓存已过期，继续执行时从服务器完整加载"
	default:
		bytes, _ := integer(observed["bytes"])
		message := fmt.Sprintf("缓存 %d 条记录 · %.1f MB", cursor, float64(bytes)/1024/1024)
		if behind := end - cursor; behind > 0 {
			message += fmt.Sprintf(" · 继续执行时增量同步 %d 条", behind)
		}
		result["state"], result["message"] = "loaded", message
	}
	return result, nil
}

// claudeRootScanLimit bounds the raw rows one scope=root page may examine, so a
// burst of omitted subagent rows cannot turn one request into a table scan.
const claudeRootScanLimit = 2000

// claudeRootOmitted reports raw SDK events the root conversation view ignores:
// subagent assistant/user/stream rows (shown in the subagent's own transcript)
// and thinking-token counters. Lifecycle, result and system records are kept.
func claudeRootOmitted(raw json.RawMessage) bool {
	var e struct {
		Type     string          `json:"type"`
		Subtype  string          `json:"subtype"`
		ParentID json.RawMessage `json:"parent_tool_use_id"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return false
	}
	switch e.Type {
	case "assistant", "user", "stream_event":
		return len(e.ParentID) > 0 && string(e.ParentID) != "null"
	case "system":
		return e.Subtype == "thinking_tokens"
	}
	return false
}

func (server *Server) createClaudeSession(ctx context.Context, body map[string]any) (claudeSession, error) {
	var err error
	requestID, nodeID, cwd := claudeString(body, "requestId"), claudeString(body, "nodeId"), claudeString(body, "cwd")
	if !claudeUUID(requestID) || !claudeUUID(nodeID) || cwd == "" || strings.ContainsRune(cwd, 0) {
		return claudeSession{}, claudeError(400, "requestId, nodeId and an absolute cwd are required")
	}
	node, err := server.nodes.Get(ctx, nodeID, false)
	if err != nil {
		return claudeSession{}, err
	}
	if node == nil || node.ApprovalStatus != "approved" || node.Capabilities["claudeRuntimeV1"] != true {
		return claudeSession{}, claudeError(409, "Choose an approved Claude-capable Node")
	}
	encoded, _ := json.Marshal(body)
	digest := sha256.Sum256(encoded)
	creationDigest := hex.EncodeToString(digest[:])
	if !claudeCwd(cwd, node.Platform) {
		return claudeSession{}, claudeError(400, "cwd must be an absolute path on the execution Node")
	}
	id, _ := randomUUID()
	accountID := claudeString(body, "nodeAccountId")
	if accountID != "" {
		var valid bool
		if !claudeUUID(accountID) {
			return claudeSession{}, claudeError(400, "Invalid Claude account")
		}
		if err = server.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_claude_accounts WHERE node_account_id=$1 AND node_id=$2 AND deleted_at IS NULL)`, accountID, nodeID).Scan(&valid); err != nil {
			return claudeSession{}, err
		}
		if !valid {
			return claudeSession{}, claudeError(409, "Claude account is unavailable on this Node")
		}
	}
	title := strings.ReplaceAll(claudeString(body, "title"), "\x00", "")
	if len(title) > 512 {
		title = string([]rune(title)[:min(128, len([]rune(title)))])
	}
	_, err = server.pool.Exec(ctx, `INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd,title,model,create_digest,node_account_id) VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,'')::uuid) ON CONFLICT(request_id) DO NOTHING`, id, requestID, nodeID, cwd, title, claudeString(body, "model"), creationDigest, accountID)
	if err != nil {
		return claudeSession{}, err
	}
	s, err := scanClaude(server.pool.QueryRow(ctx, `SELECT `+claudeColumns+` FROM mira_claude_sessions WHERE request_id=$1`, requestID))
	if err != nil {
		return claudeSession{}, err
	}
	var storedDigest string
	if err = server.pool.QueryRow(ctx, `SELECT create_digest FROM mira_claude_sessions WHERE session_id=$1`, s.ID).Scan(&storedDigest); err != nil {
		return claudeSession{}, err
	}
	if storedDigest != creationDigest {
		return claudeSession{}, claudeError(409, "Creation request ID was already used with different parameters")
	}
	return s, nil
}
