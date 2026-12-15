package miraserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/coldstore"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

const agyEngine = "antigravity"

func stringsNoNUL(s string) string { return strings.ReplaceAll(s, "\x00", "") }
func (s *Server) routeAntigravity(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	p := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/antigravity/"), "/")
	scope := "admin"
	if p[0] == "storage" {
		scope = "node"
	}
	actor, err := s.authorize(ctx, w, r, scope, authOptions{ClientType: "cli", CSRF: scope == "admin"})
	if err != nil || actor == nil {
		return err
	}
	if scope == "node" {
		return s.agyStorage(ctx, w, r, actor.NodeID, p[1:])
	}
	switch p[0] {
	case "accounts":
		return s.agyAccounts(ctx, w, r, p[1:], actor)
	case "runtimes":
		if len(p) != 3 || !claudeUUID(p[1]) || r.Method != "POST" {
			break
		}
		if p[2] != "prepare" && p[2] != "status" && p[2] != "describe" && p[2] != "title" && p[2] != "cache-status" && p[2] != "cache-configure" {
			break
		}
		b, e := s.readBody(r)
		if e != nil {
			return e
		}
		if p[2] == "cache-status" || p[2] == "cache-configure" {
			n, e := s.nodes.Get(ctx, p[1], false)
			if e != nil {
				return e
			}
			if n == nil || n.ApprovalStatus != "approved" || n.Capabilities["antigravitySessionCacheV1"] != true {
				return claudeError(409, "Upgrade this Node to configure the Antigravity session cache")
			}
			params := map[string]any{"action": p[2]}
			if p[2] == "cache-configure" {
				limit, ok := b["maxBytes"].(float64)
				if !ok || math.IsNaN(limit) || math.IsInf(limit, 0) || limit < 0 || limit > 9007199254740991 || limit != math.Trunc(limit) {
					return claudeError(400, "maxBytes must be a nonnegative safe integer")
				}
				params["maxBytes"] = limit
			}
			v, e := s.agyInvokeTimeout(ctx, p[1], params, 20*time.Second)
			if e != nil {
				return e
			}
			return writeJSON(w, 200, v)
		}
		acct := claudeString(b, "nodeAccountId")
		if p[2] == "title" {
			normalize := b["normalize"] == true
			text, err := s.requestAgyTitle(ctx, p[1], acct, claudeString(b, "prompt"), claudeString(b, "model"), normalize)
			if err != nil {
				return err
			}
			if normalize {
				return writeJSON(w, 200, map[string]string{"title": text})
			}
			return writeJSON(w, 200, map[string]string{"text": text})
		}
		if p[2] == "describe" {
			if e = s.agyAccountReady(ctx, s.pool, p[1], acct); e != nil {
				return e
			}
		}
		v, e := s.agyInvoke(ctx, p[1], map[string]any{"action": p[2], "account": acct})
		if e != nil {
			return e
		}
		return writeJSON(w, 200, v)
	case "conversations":
		if r.Method != "GET" {
			break
		}
		if len(p) == 1 {
			return s.agyList(ctx, w, r)
		}
		if len(p) == 2 && claudeUUID(p[1]) {
			v, e := s.agyConversation(ctx, p[1])
			if e != nil {
				return e
			}
			return writeJSON(w, 200, v)
		}
	case "sessions":
		if len(p) == 1 && r.Method == "POST" {
			return s.agyCreate(ctx, w, r)
		}
		if len(p) < 2 || !claudeUUID(p[1]) {
			break
		}
		id := p[1]
		if len(p) == 2 {
			if r.Method == "PATCH" {
				b, e := s.readBody(r)
				if e != nil {
					return e
				}
				if t, ok := b["title"].(string); ok {
					t = stringsNoNUL(t)
					if len(t) > 1024 {
						return claudeError(400, "Title too long")
					}
					expected, compare := b["expectedTitle"].(string)
					if compare {
						expected = stringsNoNUL(expected)
					}
					tag, err := s.pool.Exec(ctx, "UPDATE mira_agy_sessions SET title=$2,auto_title_attempts=NULL,auto_title_after=NULL WHERE id=$1 AND (NOT $3 OR title=$4)", id, t, compare, expected)
					e = err
					if e == nil && tag.RowsAffected() == 0 && compare {
						var exists bool
						if err := s.pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM mira_agy_sessions WHERE id=$1)", id).Scan(&exists); err != nil {
							return err
						}
						if !exists {
							return claudeError(404, "Antigravity session not found")
						}
						return claudeError(409, "会话标题已被修改，生成的标题未保存。")
					}
				} else if b["cancelAutoTitle"] == true {
					_, e = s.pool.Exec(ctx, "UPDATE mira_agy_sessions SET auto_title_attempts=NULL,auto_title_after=NULL WHERE id=$1 AND auto_title_after IS NOT NULL", id)
				} else if a, ok := b["archived"].(bool); ok {
					_, e = s.pool.Exec(ctx, "UPDATE mira_agy_sessions SET archived=$2 WHERE id=$1", id, a)
				} else {
					return claudeError(400, "Expected title, cancelAutoTitle or archived")
				}
				if e != nil {
					return e
				}
			} else if r.Method != "GET" {
				break
			}
			v, e := s.agySession(ctx, id)
			if e != nil {
				return e
			}
			return writeJSON(w, 200, v)
		}
		if len(p) != 3 {
			break
		}
		if p[2] == "read" && r.Method == "POST" {
			var pos struct {
				Generation int64
				ItemCount  int64
			}
			if err := foundation.ReadJSON(r, &pos, s.config.Foundation.MaxBodyBytes); err != nil {
				return err
			}
			if pos.Generation != 1 || pos.ItemCount < 0 {
				return claudeError(409, "Invalid read position")
			}
			var read, latest int64
			err := s.pool.QueryRow(ctx, "UPDATE mira_agy_sessions SET read_seq=greatest(read_seq,$2) WHERE id=$1 AND $2<next_seq RETURNING read_seq,latest_prose", id, pos.ItemCount).Scan(&read, &latest)
			if errors.Is(err, pgx.ErrNoRows) {
				return claudeError(409, "Stale read position")
			}
			if err != nil {
				return err
			}
			return writeJSON(w, 200, agyReadState(read, latest))
		}
		if p[2] == "timeline" && r.Method == "GET" {
			v, e := s.views.GetAntigravityTimeline(ctx, id)
			if e != nil {
				return e
			}
			return writeJSON(w, v.Status, v.Body)
		}
		if p[2] == "costs" && r.Method == "GET" {
			return s.agyCosts(ctx, w, r, id)
		}
		if p[2] == "image" && r.Method == "GET" {
			return s.agyImage(ctx, w, r, id)
		}
		if p[2] == "cache" && r.Method == "GET" {
			return s.agySessionCache(ctx, w, id)
		}
		if p[2] == "events" && r.Method == "GET" {
			return s.agyEvents(ctx, w, r, id)
		}
		if p[2] == "history" && r.Method == "GET" {
			return s.agySubagentHistory(ctx, w, r, id)
		}
		if p[2] == "children" && r.Method == "GET" {
			return s.agySubagentChildren(ctx, w, id)
		}
		if r.Method == "POST" {
			if p[2] == "turns" {
				return s.agyStart(ctx, w, r, id)
			}
			if p[2] == "fork" {
				return s.agyFork(ctx, w, r, id)
			}
			if p[2] == "reconcile" || p[2] == "steer" || p[2] == "answer" || p[2] == "interrupt" {
				return s.agyControl(ctx, w, r, id, p[2])
			}
		}
	}
	return claudeError(404, "Unknown Antigravity operation")
}

type agyQuery interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (s *Server) agyAccountReady(ctx context.Context, q agyQuery, node, id string) error {
	if !claudeUUID(node) || !claudeUUID(id) {
		return claudeError(400, "Choose an Antigravity Node and account")
	}
	var ok bool
	err := q.QueryRow(ctx, `SELECT enabled AND configured AND deleted_at IS NULL FROM mira_agy_accounts WHERE node_account_id=$1 AND node_id=$2 FOR SHARE`, id, node).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !ok {
		return claudeError(409, "Antigravity account unavailable on this Node")
	}
	return err
}
func (s *Server) agyInvoke(ctx context.Context, node string, b map[string]any) (any, error) {
	return s.agyInvokeTimeout(ctx, node, b, 40*time.Second)
}
func (s *Server) agyInvokeTimeout(ctx context.Context, node string, b map[string]any, timeout time.Duration) (any, error) {
	n, e := s.nodes.Get(ctx, node, false)
	if e != nil {
		return nil, e
	}
	if n == nil || n.ApprovalStatus != "approved" || n.Capabilities["antigravityRuntimeV1"] != true || !s.channel.IsConnected(node) {
		return nil, claudeError(409, "Antigravity execution Node unavailable")
	}
	return s.channel.Invoke(ctx, node, agyEngine, b, timeout)
}
func (s *Server) agyCreate(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	b, e := s.readBody(r)
	if e != nil {
		return e
	}
	return s.createAgySession(ctx, b, b["autoTitle"] == true, func(value any) error { return writeJSON(w, 200, value) })
}

func (s *Server) createAgySession(ctx context.Context, b map[string]any, autoTitle bool, reply func(any) error) error {
	var e error
	id, node, account, cwd := claudeString(b, "requestId"), claudeString(b, "nodeId"), claudeString(b, "nodeAccountId"), claudeString(b, "cwd")
	if !claudeUUID(id) || !claudeUUID(node) {
		return claudeError(400, "Invalid session request")
	}
	raw, _ := json.Marshal(b)
	digest := agyDigest(raw)
	var prior []byte
	receipt := func() error {
		if !bytes.Equal(digest, prior) {
			return claudeError(409, "Session request ID already used")
		}
		return reply(map[string]string{"sessionId": id})
	}
	err := s.pool.QueryRow(ctx, "SELECT creation_digest FROM mira_agy_sessions WHERE id=$1", id).Scan(&prior)
	if err == nil {
		return receipt()
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	n, e := s.nodes.Get(ctx, node, false)
	if e != nil {
		return e
	}
	if n == nil || n.Capabilities["antigravityRuntimeV1"] != true || !claudeCwd(cwd, n.Platform) {
		return claudeError(400, "Choose an Antigravity Node and absolute workspace path")
	}
	if e = s.agyAccountReady(ctx, s.pool, node, account); e != nil {
		return e
	}
	e = s.pool.QueryRow(ctx, `INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title,model,auto_title_attempts)
        VALUES($1,$2,$3,$4,$5,$6,$7,CASE WHEN $8 THEN 0 END)
        ON CONFLICT(id) DO UPDATE SET id=excluded.id RETURNING creation_digest`,
		id, digest, node, account, cwd, truncate(claudeString(b, "title"), 400), claudeString(b, "model"), autoTitle).Scan(&prior)
	if e != nil {
		return e
	}
	return receipt()
}

// Mira describes how it displays an Antigravity turn, keeps messages in the
// user's language, asks for a brief opening when tools are needed, and adds
// restrained milestone updates for long multi-step work (Antigravity's native
// baseline often runs dozens of tool calls silently). Because Antigravity loads
// GEMINI.md as high-priority user rules, scope conditions and guardrails are
// explicit so simple replies, parallel tool batches and early reasoning are not
// disrupted. The Developer instructions file comes later.
const antigravityMiraInstructions = "You are running in Mira on a trusted execution Node. Use the Mira CLI instructions below to inspect and operate other authorized devices.\n" +
	"In Mira, the user follows your work in a web transcript: your text appears as messages, each tool call is shown only as a one-line status, and tool output and thinking are collapsed.\n" +
	"- Write your messages and the final answer in the language of the user's latest message, even when tools, logs or reminders are in English. Keep code, commands, paths and identifiers unchanged.\n" +
	"- When a request needs tools, start with one short sentence saying what you will do, emitted alongside your first tool call(s) without stopping to wait for the user.\n" +
	"- During long multi-step work, send a brief 1-2 sentence update alongside your next tool call(s) only at meaningful milestones (a confirmed finding, a completed phase, a blocker, or a change of plan). Keep updates sparse: do not narrate routine tool calls, split parallel tool batches, or report unverified guesses.\n"

func antigravityInstructions(runtime string) string {
	trimmed := strings.TrimLeft(runtime, "\n")
	if strings.TrimSpace(trimmed) == "" {
		return strings.TrimRight(antigravityMiraInstructions, "\n")
	}
	return antigravityMiraInstructions + "\n" + trimmed
}

func (s *Server) agyStart(ctx context.Context, w http.ResponseWriter, r *http.Request, session string) error {
	b, e := s.readBody(r)
	if e != nil {
		return e
	}
	return s.startAgySession(ctx, b, session, func(value any) error { return writeJSON(w, 200, value) })
}

func (s *Server) startAgySession(ctx context.Context, b map[string]any, session string, reply func(any) error) error {
	var e error
	id := claudeString(b, "requestId")
	text := claudeString(b, "text")
	if !claudeUUID(id) || strings.TrimSpace(text) == "" {
		return claudeError(400, "requestId and text are required")
	}
	raw, _ := json.Marshal(b)
	digest := agyDigest(raw)
	checkReplay := func(q agyQuery) (bool, error) {
		var prior []byte
		var owner string
		e := q.QueryRow(ctx, "SELECT session_id::text,request_digest FROM mira_agy_turns WHERE id=$1", id).Scan(&owner, &prior)
		if errors.Is(e, pgx.ErrNoRows) {
			return false, nil
		}
		if e != nil {
			return false, e
		}
		if owner != session || !bytes.Equal(prior, digest) {
			return false, claudeError(409, "Turn request ID already used")
		}
		return true, nil
	}
	replay := func() error { return reply(map[string]any{"turnId": id, "replayed": true}) }
	if found, e := checkReplay(s.pool); e != nil {
		return e
	} else if found {
		return replay()
	}
	summary, e := s.agySessionBase(ctx, session)
	if e != nil {
		return e
	}
	node, acct, cwd := claudeString(b, "nodeId"), claudeString(b, "nodeAccountId"), claudeString(b, "cwd")
	if node == "" {
		node = summary["nodeId"].(string)
	}
	if acct == "" {
		acct = summary["nodeAccountId"].(string)
	}
	if cwd == "" {
		cwd = summary["cwd"].(string)
	}
	if !claudeUUID(node) {
		return claudeError(400, "Invalid Node")
	}
	n, e := s.nodes.Get(ctx, node, false)
	if e != nil {
		return e
	}
	if n == nil || !claudeCwd(cwd, n.Platform) {
		return claudeError(400, "Invalid workspace")
	}
	status, e := s.agyInvoke(ctx, node, map[string]any{"action": "status"})
	if e != nil {
		return e
	}
	state, _ := status.(map[string]any)
	runtimeID := claudeString(state, "runtimeId")
	if runtimeID == "" || state["status"] != "ready" {
		return claudeError(409, "Prepare Antigravity before sending")
	}
	instructions, e := s.channel.RuntimeInstructions(ctx, node)
	if e != nil {
		return e
	}
	instructions = antigravityInstructions(instructions)
	instructions, e = s.withPrompt(ctx, session, instructions)
	if e != nil {
		return e
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var active, base *string
	if e = tx.QueryRow(ctx, "SELECT active_turn::text,saved_turn::text FROM mira_agy_sessions WHERE id=$1 FOR UPDATE", session).Scan(&active, &base); e != nil {
		return e
	}
	if found, e := checkReplay(tx); e != nil {
		return e
	} else if found {
		return replay()
	}
	if active != nil {
		return claudeError(409, "An Antigravity turn is already active")
	}
	if e = s.agyAccountReady(ctx, tx, node, acct); e != nil {
		return e
	}
	model, effort := claudeString(b, "model"), claudeString(b, "effort")
	_, e = tx.Exec(ctx, `INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn) VALUES($1,$2,$3,$4,$5,$6,$7)`, id, session, node, acct, runtimeID, digest, base)
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `UPDATE mira_agy_sessions SET active_turn=$2,node_id=$3,account_id=$4,cwd=$5,model=$6,effort=$7,
        auto_title_after=CASE WHEN next_seq=1 AND auto_title_attempts=0 AND forked_from_session_id IS NULL
          THEN now() ELSE auto_title_after END WHERE id=$1`, session, id, node, acct, cwd, model, effort)
	if e != nil {
		return e
	}
	userEvent := map[string]any{"type": "user", "text": text, "attachments": b["attachments"]}
	if model != "" {
		userEvent["model"] = model
	}
	user, _ := json.Marshal(userEvent)
	if e = agyAppendEvent(ctx, tx, session, id, id, user); e != nil {
		return e
	}
	if e = tx.Commit(ctx); e != nil {
		return e
	}
	_, e = s.agyInvoke(ctx, node, map[string]any{"action": "start", "turn": id, "session": session, "runtimeId": runtimeID, "account": acct, "cwd": cwd, "text": text, "model": model, "effort": effort, "attachments": b["attachments"], "instructions": instructions})
	if e != nil { // A lost dispatch acknowledgement cannot justify rerunning the prompt.
		_, _ = s.agyReconcile(ctx, session, id, node, runtimeID)
		return e
	}
	if _, e = s.pool.Exec(ctx, "UPDATE mira_agy_turns SET execution_known=true WHERE id=$1 AND status='running'", id); e != nil {
		return e
	}
	return reply(map[string]string{"turnId": id})
}

func (s *Server) agyReconcile(ctx context.Context, session, turn, node, runtimeID string) (any, error) {
	v, e := s.agyInvoke(ctx, node, map[string]any{"action": "reconcile", "turn": turn, "runtimeId": runtimeID})
	if e != nil {
		return nil, e
	}
	m, _ := v.(map[string]any)
	if m["state"] == "stopped" {
		tx, e := s.pool.Begin(ctx)
		if e != nil {
			return nil, e
		}
		defer tx.Rollback(ctx)
		var active *string
		if e = tx.QueryRow(ctx, "SELECT active_turn::text FROM mira_agy_sessions WHERE id=$1 FOR UPDATE", session).Scan(&active); e != nil {
			return nil, e
		}
		if active != nil && *active == turn {
			c := agyCheckpoint{Error: "The Antigravity worker stopped before a checkpoint was acknowledged"}
			raw, _ := json.Marshal(c)
			if e = s.agyFinish(ctx, tx, session, turn, "", c, raw); e != nil {
				return nil, e
			}
			if e = tx.Commit(ctx); e != nil {
				return nil, e
			}
		}
	}
	if m["state"] != "stopped" {
		known := m["state"] == "running"
		if _, e = s.pool.Exec(ctx, "UPDATE mira_agy_turns SET execution_known=$2 WHERE id=$1 AND status='running' AND execution_known<>$2", turn, known); e != nil {
			return nil, e
		}
		if !known {
			return nil, &HTTPError{Status: 409, Code: "execution_unknown", Message: "原运行实例尚未确认退出，已保留本轮占用。"}
		}
	}
	return v, nil
}
func (s *Server) agyControl(ctx context.Context, w http.ResponseWriter, r *http.Request, session, action string) error {
	b, e := s.readBody(r)
	if e != nil {
		return e
	}
	expected := claudeString(b, "expectedTurnId")
	if action != "reconcile" && !claudeUUID(expected) {
		return claudeError(400, "expectedTurnId is required")
	}
	if action == "steer" {
		op := claudeString(b, "requestId")
		if !claudeUUID(op) || strings.TrimSpace(claudeString(b, "text")) == "" {
			return claudeError(400, "Additional input needs a request ID and text")
		}
		var original []byte
		var owner string
		var accepted bool
		err := s.pool.QueryRow(ctx, `SELECT e.turn_id::text,e.payload,EXISTS(SELECT 1 FROM mira_agy_events a WHERE a.turn_id=e.turn_id AND a.payload::text ~ '"type"[[:space:]]*:[[:space:]]*"steer_ack"' AND a.payload::text LIKE '%'||$2::text||'%')
  FROM mira_agy_events e WHERE e.session_id=$1 AND e.event_id=$2::text::uuid`, session, op).Scan(&owner, &original, &accepted)
		if err == nil {
			var prior map[string]any
			_ = json.Unmarshal(original, &prior)
			if expected != owner || prior["steer"] != true || prior["text"] != b["text"] || !reflect.DeepEqual(prior["attachments"], b["attachments"]) {
				return claudeError(409, "Additional input ID conflict")
			}
			if accepted {
				return writeJSON(w, 200, map[string]any{"accepted": true, "turnId": owner, "replayed": true})
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	var turn, node, runtimeID string
	var dispatchPending bool
	e = s.pool.QueryRow(ctx, `SELECT t.id::text,t.node_id::text,t.runtime_id,
  NOT t.execution_known AND t.created_at >= now()-interval '40 seconds'
  FROM mira_agy_sessions s JOIN mira_agy_turns t ON t.id=s.active_turn WHERE s.id=$1`, session).Scan(&turn, &node, &runtimeID, &dispatchPending)
	if errors.Is(e, pgx.ErrNoRows) {
		return claudeError(409, "Turn has finished")
	}
	if e != nil {
		return e
	}
	if expected := claudeString(b, "expectedTurnId"); expected != "" && expected != turn {
		return claudeError(409, "Turn changed")
	}
	var v any
	if action == "reconcile" {
		// A negative probe fences future starts on the Node. Allow a newly
		// committed reservation to reach the runtime before issuing that probe.
		if dispatchPending {
			return writeJSON(w, 200, map[string]string{"state": "pending"})
		}
		v, e = s.agyReconcile(ctx, session, turn, node, runtimeID)
	} else {
		b["action"] = action
		b["turn"] = turn
		b["runtimeId"] = runtimeID
		v, e = s.agyInvoke(ctx, node, b)
	}
	if e != nil {
		return e
	}
	return writeJSON(w, 200, v)
}

const agySummary = `SELECT id::text,node_id::text,account_id::text,cwd,title,model,effort,archived,active_turn::text,next_seq-1,read_seq,latest_prose,COALESCE((SELECT execution_known FROM mira_agy_turns t WHERE t.id=active_turn),false),created_at,updated_at,forked_from_session_id::text,forked_from_turn_id::text,COALESCE((SELECT count(*) FROM mira_agy_subagents sub WHERE sub.parent_thread_id=mira_agy_sessions.id),0),COALESCE((SELECT count(*) FROM mira_agy_subagents sub WHERE sub.session_id=mira_agy_sessions.id),0),
 CASE WHEN auto_title_after IS NOT NULL THEN 'pending' WHEN auto_title_attempts>0 THEN 'failed' ELSE '' END FROM mira_agy_sessions `

func (s *Server) agyReadSummary(row pgx.Row) (map[string]any, error) {
	var id, node, acct, cwd, title, model, effort string
	var titleStatus string
	var archived, known bool
	var active, forkedFromSession, forkedFromTurn *string
	var count, read, latest, childCount, subagentCount int64
	var created, updated time.Time
	err := row.Scan(&id, &node, &acct, &cwd, &title, &model, &effort, &archived, &active, &count, &read, &latest, &known, &created, &updated, &forkedFromSession, &forkedFromTurn, &childCount, &subagentCount, &titleStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, claudeError(404, "Antigravity session not found")
	}
	if err != nil {
		return nil, err
	}
	state := "idle"
	if active != nil {
		state = "unknown"
		if known && s.channel.IsConnected(node) {
			state = "running"
		}
	}
	return map[string]any{"engine": agyEngine, "threadId": id, "sessionId": id, "nodeId": node, "runtimeNodeId": node, "sourceNodeId": node, "nodeAccountId": acct, "cwd": cwd, "title": title, "autoTitleStatus": titleStatus, "model": model, "reasoningEffort": effort, "generation": 1, "itemCount": count, "readState": agyReadState(read, latest), "listRoot": true, "archived": archived, "activeTurn": active, "forkedFromSessionId": forkedFromSession, "forkedFromTurnId": forkedFromTurn, "childCount": childCount, "descendantCount": subagentCount, "subagentCount": subagentCount, "hasSubagents": subagentCount > 0, "createdAt": created, "updatedAt": updated, "activity": map[string]any{"state": state, "turnId": active, "itemCount": count, "generation": 1}}, nil
}
func (s *Server) agySessionBase(ctx context.Context, id string) (map[string]any, error) {
	return s.agyReadSummary(s.pool.QueryRow(ctx, agySummary+"WHERE id=$1", id))
}
func (s *Server) agyConversation(ctx context.Context, id string) (map[string]any, error) {
	v, err := s.agySession(ctx, id)
	if err == nil {
		return v, nil
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) && httpErr.Status == 404 {
		return s.agySubagentSummary(ctx, id)
	}
	return nil, err
}
func (s *Server) agySession(ctx context.Context, id string) (map[string]any, error) {
	row := s.pool.QueryRow(ctx, `WITH page AS (SELECT `+agySessionPageColumns+` FROM mira_agy_sessions WHERE id=$1)`+agySessionUsageJoinSQL, id)
	scanned, err := s.agyScanSummaryWithUsage(row)
	if err != nil {
		return nil, err
	}
	return s.agyAttachSessionUsage(ctx, scanned)
}
func (s *Server) agyList(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	archived := q.Get("archived") == "1"
	project := q.Get("projectKey")
	data := []map[string]any{}
	projects := []map[string]any{}
	if q.Get("view") == "children" {
		return s.agyListChildren(ctx, w, r)
	}
	var pair []string
	if project != "" && (json.Unmarshal([]byte(project), &pair) != nil || len(pair) != 2) {
		return claudeError(400, "Invalid project")
	}
	cur := claudeListCursor{At: time.Now().Add(24 * time.Hour), ID: "ffffffff-ffff-ffff-ffff-ffffffffffff", Archived: archived, Project: project}
	if v := q.Get("cursor"); v != "" {
		buf, e := base64.RawURLEncoding.DecodeString(v)
		if e != nil || json.Unmarshal(buf, &cur) != nil || !claudeUUID(cur.ID) || cur.Archived != archived || cur.Project != project {
			return claudeError(400, "Invalid cursor")
		}
	}
	var node, cwd string
	if len(pair) == 2 {
		node, cwd = pair[0], pair[1]
	}
	rows, e := s.pool.Query(ctx, `WITH page AS (
  SELECT `+agySessionPageColumns+` FROM mira_agy_sessions
  WHERE archived=$1 AND ($2='' OR node_id::text=$3 AND `+claudeProjectNormalized+`=$4) AND (updated_at,id)<($5,$6::uuid)
  ORDER BY updated_at DESC,id DESC LIMIT 51
)`+agySessionUsageJoinSQL+` ORDER BY s.updated_at DESC, s.id DESC`, archived, project, node, cwd, cur.At, cur.ID)
	if e != nil {
		return e
	}
	defer rows.Close()
	var scanned []agyScannedSession
	for rows.Next() {
		v, e := s.agyScanSummaryWithUsage(rows)
		if e != nil {
			return e
		}
		scanned = append(scanned, v)
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		return e
	}
	var next any
	if len(scanned) > 50 {
		scanned = scanned[:50]
		last := scanned[49]
		cur.ID = last.id
		cur.At = last.summary["updatedAt"].(time.Time)
		raw, _ := json.Marshal(cur)
		next = base64.RawURLEncoding.EncodeToString(raw)
	}
	for _, item := range scanned {
		attached, e := s.agyAttachSessionUsage(ctx, item)
		if e != nil {
			return e
		}
		data = append(data, attached)
	}
	rows, e = s.pool.Query(ctx, `SELECT node_id::text,`+claudeProjectNormalized+`,max(cwd),count(*),max(updated_at) FROM mira_agy_sessions WHERE archived=$1 GROUP BY 1,2`, archived)
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var node, normalized, cwd string
		var n int
		var at time.Time
		if e = rows.Scan(&node, &normalized, &cwd, &n, &at); e != nil {
			return e
		}
		key, _ := json.Marshal([]string{node, normalized})
		projects = append(projects, map[string]any{"key": string(key), "nodeId": node, "cwd": cwd, "count": n, "updatedAt": at})
	}
	if e = rows.Err(); e != nil {
		return e
	}
	return writeJSON(w, 200, map[string]any{"data": data, "projects": projects, "nextCursor": next, "paged": true})
}
func (s *Server) agyEvents(ctx context.Context, w http.ResponseWriter, r *http.Request, id string) error {
	session, e := s.agySessionBase(ctx, id)
	if e != nil {
		return e
	}
	q := r.URL.Query()
	after := q.Has("after")
	field, cmp, order := "before", "<", "DESC"
	if after {
		field, cmp, order = "after", ">", "ASC"
	}
	cursor, err := strconv.ParseInt(q.Get(field), 10, 64)
	if q.Has(field) && (err != nil || cursor < 0) {
		return claudeError(400, "Invalid Antigravity event cursor")
	}
	if !after && cursor == 0 {
		cursor = 1 << 62
	}
	rows, e := s.pool.Query(ctx, "SELECT seq,turn_id::text,payload,created_at,cold_sha256 FROM mira_agy_events WHERE session_id=$1 AND seq"+cmp+"$2 ORDER BY seq "+order+" LIMIT 201", id, cursor)
	if e != nil {
		return e
	}
	defer rows.Close()
	data := []map[string]any{}
	var more bool
	var bytes int
	for rows.Next() {
		if len(data) == 200 || bytes >= 4<<20 {
			more = true
			break
		}
		var seq int64
		var turn string
		var raw json.RawMessage
		var at time.Time
		var cold *string
		if e = rows.Scan(&seq, &turn, &raw, &at, &cold); e != nil {
			return e
		}
		if raw, e = coldstore.Projected(ctx, raw, cold); e != nil {
			return e
		}
		raw = agyReferenceEventImages(id, seq, raw)
		bytes += len(raw)
		data = append(data, map[string]any{"seq": seq, "turnId": turn, "payload": raw, "createdAt": at})
	}
	if e = rows.Err(); e != nil {
		return e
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

func agyReadState(read, latest int64) map[string]any {
	return map[string]any{"generation": 1, "latestItemSeq": latest, "readItemCount": read, "unread": latest > read}
}

func (s *Server) agySessionCache(ctx context.Context, w http.ResponseWriter, id string) error {
	var nodeID string
	var activeTurn, savedTurn, nativeID, version, manifestHash, contentSHA *string
	err := s.pool.QueryRow(ctx, `SELECT s.node_id::text,s.active_turn::text,s.saved_turn::text,
 t.native_id::text,t.runtime_version,t.manifest_hash,t.content_sha256
 FROM mira_agy_sessions s LEFT JOIN mira_agy_turns t ON t.id=s.saved_turn WHERE s.id=$1`, id).Scan(
		&nodeID, &activeTurn, &savedTurn, &nativeID, &version, &manifestHash, &contentSHA,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return claudeError(404, "Antigravity session not found")
	}
	if err != nil {
		return err
	}
	result := map[string]any{"state": "unknown", "nodeId": nodeID, "checkedAt": time.Now().UTC().Format(time.RFC3339Nano), "message": ""}
	node, err := s.nodes.Get(ctx, nodeID, false)
	if err != nil {
		return err
	}
	switch {
	case node == nil || !s.channel.IsConnected(nodeID):
		result["state"] = "offline"
		return writeJSON(w, 200, result)
	case node.Capabilities["antigravitySessionCacheStatusV1"] != true:
		result["message"] = "升级该节点后可显示 Antigravity 缓存状态"
		return writeJSON(w, 200, result)
	}
	value, err := s.channel.Invoke(ctx, nodeID, agyEngine, map[string]any{"action": "cache-session", "sessionId": id}, 8*time.Second)
	observed, _ := value.(map[string]any)
	if err != nil || observed == nil {
		result["message"] = "暂时无法读取节点缓存"
		return writeJSON(w, 200, result)
	}
	result["checkedAt"] = time.Now().UTC().Format(time.RFC3339Nano)
	obsState, _ := observed["state"].(string)
	saved := ""
	if savedTurn != nil {
		saved = *savedTurn
	}
	savedNative := ""
	if nativeID != nil {
		savedNative = *nativeID
	}
	savedVer := ""
	if version != nil {
		savedVer = *version
	}
	savedManifest := ""
	if manifestHash != nil {
		savedManifest = *manifestHash
	}
	savedContent := ""
	if contentSHA != nil {
		savedContent = *contentSHA
	}
	switch {
	case obsState == "running" && activeTurn != nil:
		result["state"], result["message"] = "loaded", "运行中 · 会话目录驻留在节点磁盘上"
	case obsState == "disabled":
		result["state"], result["message"] = "unloaded", "节点已关闭 Antigravity 会话缓存，继续执行时从服务器恢复"
	case saved == "":
		result["state"], result["message"] = "unloaded", "尚无已保存快照"
	case obsState != "cached":
		result["state"], result["message"] = "unloaded", "节点没有可用缓存，继续执行时从服务器恢复"
	case claudeString(observed, "turnId") != saved ||
		claudeString(observed, "nativeId") != savedNative ||
		claudeString(observed, "runtimeVersion") != savedVer ||
		savedContent == "" || claudeString(observed, "contentSha256") != savedContent ||
		(savedManifest != "" && claudeString(observed, "manifestHash") != savedManifest):
		result["state"], result["message"] = "unloaded", "节点缓存已过期，继续执行时从服务器恢复"
	default:
		bytes, _ := integer(observed["bytes"])
		brainBytes, _ := integer(observed["brainBytes"])
		message := fmt.Sprintf("已缓存 · %.1f MB", float64(bytes)/1024/1024)
		if brainBytes > 0 {
			message += fmt.Sprintf("（含本地 brain %.1f MB）", float64(brainBytes)/1024/1024)
		}
		result["state"], result["message"] = "loaded", message
	}
	return writeJSON(w, 200, result)
}

// Probe only the recorded owner. A disconnected Node cannot prove that its
// worker stopped; keeping that reservation prevents a duplicate model run.
func (s *Server) startAntigravityReconciliation(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		var after string
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			rows, e := s.pool.Query(ctx, `SELECT s.id::text,t.id::text,t.node_id::text,t.runtime_id FROM mira_agy_sessions s JOIN mira_agy_turns t ON t.id=s.active_turn WHERE s.id::text>$1 AND t.created_at<now()-interval '40 seconds' ORDER BY s.id LIMIT 16`, after)
			if e != nil {
				continue
			}
			var targets [][4]string
			for rows.Next() {
				var t [4]string
				if e = rows.Scan(&t[0], &t[1], &t[2], &t[3]); e != nil {
					break
				}
				targets = append(targets, t)
			}
			rows.Close()
			if e != nil || rows.Err() != nil {
				continue
			}
			after = ""
			if len(targets) == 16 {
				after = targets[len(targets)-1][0]
			}
			for _, t := range targets {
				if ctx.Err() != nil {
					return
				}
				if !s.channel.IsConnected(t[2]) {
					continue
				}
				probe, stop := context.WithTimeout(ctx, 3*time.Second)
				_, _ = s.agyReconcile(probe, t[0], t[1], t[2], t[3])
				stop()
			}
		}
	}()
	return func() { cancel(); <-done }
}
