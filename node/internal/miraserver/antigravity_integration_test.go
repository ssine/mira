package miraserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
	"github.com/ssine/mira/node/internal/miraserver/views"
)

// Runs without agy or a model. Exercise the same authenticated storage and
// read routes that native workers, browsers and the conversation CLI use.
func TestAntigravityCheckpointAndHistory(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	f.server.views = views.New(f.server.pool)
	id, acct, first := uuidClaude(), uuidClaude(), uuidClaude()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := f.server.pool.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type) VALUES($1,$2,'Test','api_key')", acct, f.nodeID)
	exec("INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title) VALUES($1,'',$2,$3,'/test','AGY receipt')", id, f.nodeID, acct)
	reserve := func(turn string, base any) {
		exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn) VALUES($1,$2,$3,$4,'fixture','',$5)", turn, id, f.nodeID, acct, base)
		exec("UPDATE mira_agy_sessions SET active_turn=$2 WHERE id=$1", id, turn)
	}
	reserve(first, nil)
	auth := map[string]string{"Cookie": "", "Authorization": "Bearer " + f.token}
	path := func(turn, op string) string { return "/v1/antigravity/storage/" + turn + "/" + op }
	request := func(method, turn, op string, body any, want int) string {
		t.Helper()
		status, data := f.request(method, path(turn, op), body, auth)
		if status != want {
			t.Fatalf("%s %s: %d %s", method, op, status, data)
		}
		return string(data)
	}
	if code, _ := f.request("GET", path(first, "base"), nil, map[string]string{"Cookie": ""}); code != 401 {
		t.Fatalf("unauthenticated base %d", code)
	}
	if code, _ := f.request("POST", "/v1/nodes/"+f.nodeID+"/invoke", map[string]any{"capability": "antigravity", "params": map[string]any{"action": "start"}}, auth); code != 400 {
		t.Fatalf("private control exposed: %d", code)
	}
	request("GET", uuidClaude(), "base", nil, 403)
	otherNode, otherKey := uuidClaude(), uuidClaude()
	secret := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	secretHash, valid := foundation.NodeSecretHash(secret)
	if !valid {
		t.Fatal("invalid fixture Node secret")
	}
	exec(`INSERT INTO codex_nodes(node_id,node_key,hostname,platform,architecture,node_mode,node_version,capabilities,codex_installations,approval_status,approved_at,last_seen_at)
 SELECT $1::uuid,$1::text,hostname,platform,architecture,node_mode,node_version,capabilities,codex_installations,approval_status,approved_at,last_seen_at FROM codex_nodes WHERE node_id=$2`, otherNode, f.nodeID)
	exec("INSERT INTO mira_node_credentials(credential_id,node_id,secret_hash) VALUES($1,$2,$3)", otherKey, otherNode, secretHash)
	otherAuth := map[string]string{"Cookie": "", "Authorization": "Bearer mira_node_" + otherKey + "_" + secret}
	for _, attempt := range []struct{ method, op string }{{"GET", "base"}, {"PUT", "parts/0"}, {"POST", "finish"}} {
		if code, _ := f.request(attempt.method, path(first, attempt.op), nil, otherAuth); code != 403 {
			t.Fatalf("other approved Node received %d for %s", code, attempt.op)
		}
	}
	sessionPath := "/v1/antigravity/sessions/" + id
	if state := f.call("POST", sessionPath+"/reconcile", map[string]any{})["state"]; state != "pending" {
		t.Fatalf("newly reserved turn was probed before dispatch: %v", state)
	}
	event := func(operation, payload string, code int) {
		t.Helper()
		request("POST", first, "events/"+operation, payload, code)
	}
	prose := func(value string) string {
		return fmt.Sprintf(`{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}`, value)
	}
	op := uuidClaude()
	event(op, prose("retained "), 200)
	event(op, prose("retained "), 200)
	event(op, prose("changed"), 409)
	event(uuidClaude(), prose("answer"), 200)
	event(uuidClaude(), `{"type":"acp","update":{"sessionUpdate":"tool_call","toolCallId":"x","title":"Example","content":[{"type":"content","content":{"type":"text","text":"tool evidence"}}],"extension":{"future":true}}}`, 200)
	// Store a separate TOASTed multibyte UTF-8 message whose 3-byte characters
	// straddle both 640-byte and 644-byte slices of left(body, 160), exercising
	// full detoasting on PostgreSQL 17.8/18.2.
	toasted := strings.Repeat("a", 639) + "条数" + strings.Repeat("中文回复内容测试。", 250)
	event(uuidClaude(), prose(toasted), 200)
	steer := uuidClaude()
	event(steer, `{"type":"user","text":"extra input","steer":true}`, 200)
	event(uuidClaude(), fmt.Sprintf(`{"type":"steer_ack","requestId":%q}`, steer), 200)
	proof := "opaque native fixture bytes"
	hash := sha256.Sum256([]byte(proof))
	manifest := sha256.Sum256([]byte(hex.EncodeToString(hash[:]) + "\n"))
	c := agyCheckpoint{NativeID: uuidClaude(), Version: "fixture", Count: 1, Bytes: int64(len(proof)), Hash: hex.EncodeToString(manifest[:])}
	request("POST", first, "finish", c, 409)
	request("PUT", first, "parts/0", proof, 200)
	request("PUT", first, "parts/0", proof, 200)
	request("PUT", first, "parts/0", "different", 409)
	t.Run("concurrent completion receipts", func(t *testing.T) {
		for i := 0; i < 4; i++ {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				t.Parallel()
				if status, response := f.request("POST", path(first, "finish"), c, auth); status != 200 {
					t.Fatalf("finish: %d %s", status, response)
				}
			})
		}
	})
	request("POST", first, "finish", c, 200)
	request("POST", first, "finish", agyCheckpoint{Error: "late"}, 409)
	event(uuidClaude(), prose("late"), 409)
	next := uuidClaude()
	reserve(next, first)
	input := map[string]any{"requestId": steer, "text": "extra input", "expectedTurnId": first}
	if receipt := f.call("POST", sessionPath+"/steer", input); receipt["replayed"] != true || receipt["turnId"] != first {
		t.Fatalf("late additional input lost its original receipt: %v", receipt)
	}
	input["text"] = "different input"
	if status, _ := f.request("POST", sessionPath+"/steer", input, nil); status != 409 {
		t.Fatalf("late additional input ID conflict: %d", status)
	}
	if data := request("GET", next, "base/0", nil, 200); data != proof {
		t.Fatalf("incorrect base: %q", data)
	}
	request("PUT", next, "parts/0", "unfinished replacement", 200)
	request("POST", next, "finish", agyCheckpoint{Error: "upload interrupted"}, 200)
	var saved string
	if err := f.server.pool.QueryRow(ctx, "SELECT saved_turn::text FROM mira_agy_sessions WHERE id=$1", id).Scan(&saved); err != nil || saved != first {
		t.Fatalf("published incomplete turn %q: %v", saved, err)
	}
	third := uuidClaude()
	reserve(third, first)
	exec("UPDATE mira_agy_chunks SET body='corrupted' WHERE session_id=$1 AND hash=$2", id, hex.EncodeToString(hash[:]))
	request("GET", third, "base/0", nil, 409)
	exec("UPDATE mira_agy_sessions SET active_turn=NULL WHERE id=$1", id)
	request("PUT", third, "parts/1", "stale", 409)
	result := f.call("GET", "/v1/conversations/search?engine=antigravity&q=retained%20answer", nil)
	hits := result["results"].([]any)
	if len(hits) != 1 || hits[0].(map[string]any)["threadId"] != id {
		t.Fatalf("search: %v", result)
	}
	messages := f.call("GET", "/v1/conversations/"+id+"/messages?tools=1", nil)
	if messages["engine"] != "antigravity" || !strings.Contains(fmt.Sprint(messages["items"]), "tool evidence") {
		t.Fatalf("CLI history %v", messages)
	}
	timeline := f.call("GET", "/v1/antigravity/sessions/"+id+"/timeline", nil)
	lanes, _ := timeline["lanes"].([]any)
	if timeline["engine"] != "antigravity" || len(lanes) != 1 {
		t.Fatalf("timeline %v", timeline)
	}
	lane := lanes[0].(map[string]any)
	if lane["title"] != "AGY receipt" || len(lane["turns"].([]any)) < 1 || len(lane["tools"].([]any)) != 1 || len(lane["messages"].([]any)) < 2 {
		t.Fatalf("timeline lane %v", lane)
	}
	if status, _ := f.request("GET", "/v1/antigravity/sessions/"+uuidClaude()+"/timeline", nil, nil); status != 404 {
		t.Fatalf("unknown session timeline status %d", status)
	}
}

func TestAntigravityCostsTimingsAndImages(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	f.server.views = views.New(f.server.pool)
	id, acct, turn1, turn2 := uuidClaude(), uuidClaude(), uuidClaude(), uuidClaude()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := f.server.pool.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type) VALUES($1,$2,'Test','google')", acct, f.nodeID)
	exec("INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title,model) VALUES($1,'',$2,$3,'/test','AGY metrics','gemini-4-neon-xhigh')", id, f.nodeID, acct)
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,status,created_at) VALUES($1,$2,$3,$4,'fixture','','completed',$5)", turn1, id, f.nodeID, acct, base)
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,status,created_at) VALUES($1,$2,$3,$4,'fixture','','completed',$5)", turn2, id, f.nodeID, acct, base.Add(60*time.Second))

	seq := 0
	addEv := func(turn string, at time.Time, payload string) int {
		seq++
		exec("INSERT INTO mira_agy_events(session_id,seq,turn_id,event_id,payload,digest,created_at) VALUES($1,$2,$3,$4,$5::json,'',$6)", id, seq, turn, uuidClaude(), payload, at)
		exec("UPDATE mira_agy_sessions SET next_seq=$2 WHERE id=$1", id, seq+1)
		return seq
	}

	png := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	addEv(turn1, base, `{"type":"user","text":"Inspect image","model":"gemini-4-neon-xhigh"}`)
	addEv(turn1, base.Add(2*time.Second), `{"type":"acp","update":{"sessionUpdate":"tool_call","toolCallId":"call_img","kind":"read","title":"File a.png","rawInput":{"Path":"/tmp/a.png"}}}`)
	imgSeq := addEv(turn1, base.Add(12*time.Second), fmt.Sprintf(`{"type":"acp","update":{"sessionUpdate":"tool_call_update","toolCallId":"call_img","status":"completed","rawOutput":"Showing binary file of type image/png","content":[{"type":"content","content":{"type":"text","text":"Showing binary file of type image/png"}},{"type":"content","content":{"type":"image","mimeType":"image/png","data":%q}}]}}`, png))
	// Tool output containing an escaped NUL byte must stay readable by CLI conversation read.
	addEv(turn1, base.Add(12*time.Second), `{"type":"acp","update":{"sessionUpdate":"tool_call_update","toolCallId":"call_nul","status":"completed","rawOutput":"ok\u0000tail"}}`)
	addEv(turn1, base.Add(28*time.Second), `{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Image looks good."}}}`)
	addEv(turn1, base.Add(30*time.Second), `{"type":"result","model":"gemini-4-neon-xhigh","result":{"stopReason":"end_turn","usage":{"inputTokens":10000,"cachedReadTokens":20000,"cachedWriteTokens":0,"outputTokens":3600,"thoughtTokens":1200,"totalTokens":33600}}}`)
	addEv(turn1, base.Add(33*time.Second), `{"type":"finished","status":"completed","error":""}`)

	// Turn 2 switches to Claude routed through AGY and uses cache writes.
	addEv(turn2, base.Add(60*time.Second), `{"type":"user","text":"Second turn","model":"claude-sonnet-5-5-medium"}`)
	addEv(turn2, base.Add(75*time.Second), `{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Done."}}}`)
	addEv(turn2, base.Add(75*time.Second), `{"type":"result","model":"claude-sonnet-5-5-medium","result":{"stopReason":"end_turn","usage":{"inputTokens":5000,"cachedReadTokens":10000,"cachedWriteTokens":2000,"outputTokens":1000,"totalTokens":18000}}}`)
	addEv(turn2, base.Add(76*time.Second), `{"type":"finished","status":"completed","error":""}`)

	// 1. /events strips inline image bytes into a lazy image URL.
	evResp := f.call("GET", "/v1/antigravity/sessions/"+id+"/events", nil)
	rows := evResp["data"].([]any)
	var imgRow map[string]any
	for _, item := range rows {
		m := item.(map[string]any)
		if int(m["seq"].(float64)) == imgSeq {
			imgRow = m
		}
	}
	if imgRow == nil {
		t.Fatalf("missing image row seq=%d", imgSeq)
	}
	parts := imgRow["payload"].(map[string]any)["update"].(map[string]any)["content"].([]any)
	imgBlock := parts[1].(map[string]any)["content"].(map[string]any)
	wantHref := fmt.Sprintf("/v1/antigravity/sessions/%s/image?seq=%d&index=0", id, imgSeq)
	if imgBlock["href"] != wantHref || imgBlock["data"] != nil {
		t.Fatalf("expected stripped href %q, got %+v", wantHref, imgBlock)
	}

	// 2. /image serves the exact data URL and validates bounds.
	imgData := f.call("GET", wantHref, nil)
	if imgData["url"] != "data:image/png;base64,"+png {
		t.Fatalf("unexpected image payload: %v", imgData)
	}
	if code, _ := f.request("GET", fmt.Sprintf("/v1/antigravity/sessions/%s/image?seq=%d&index=1", id, imgSeq), nil, nil); code != 404 {
		t.Fatalf("expected 404 for out-of-range image index, got %d", code)
	}
	if code, _ := f.request("GET", "/v1/antigravity/sessions/"+id+"/image?seq=0&index=0", nil, nil); code != 400 {
		t.Fatalf("expected 400 for invalid seq, got %d", code)
	}

	// 3. /costs computes per-turn costs, outputRate (excluding 10s tool span), timings, and session totals.
	costs := f.call("GET", fmt.Sprintf("/v1/antigravity/sessions/%s/costs?turnId=%s&turnId=%s", id, turn1, turn2), nil)
	turnCosts := costs["turnCostEstimates"].(map[string]any)
	t1Cost := turnCosts[turn1].(map[string]any)
	// Turn 1: (10000*3000 + 20000*150 + 3600*15000) / 1e9 = 0.087
	if math.Abs(t1Cost["amount"].(float64)-0.087) > 1e-9 || t1Cost["status"] != "complete" {
		t.Fatalf("turn1 cost mismatch: %+v", t1Cost)
	}
	rate := t1Cost["outputRate"].(map[string]any)
	if int64(rate["outputTokens"].(float64)) != 3600 || int64(rate["activeMs"].(float64)) != 20000 {
		t.Fatalf("turn1 outputRate mismatch (30s - 10s tool = 20s): %+v", rate)
	}
	timings := costs["turnTimings"].(map[string]any)
	t1Timing := timings[turn1].(map[string]any)
	if int64(t1Timing["elapsedMs"].(float64)) != 30000 {
		t.Fatalf("turn1 elapsedMs mismatch: %+v", t1Timing)
	}
	t2Cost := turnCosts[turn2].(map[string]any)
	// Turn 2 (claude-sonnet-5): (5000*2000 + 10000*200 + 2000*2500 + 1000*10000) / 1e9 = 0.027
	if math.Abs(t2Cost["amount"].(float64)-0.027) > 1e-9 || t2Cost["status"] != "complete" {
		t.Fatalf("turn2 cost mismatch: %+v", t2Cost)
	}
	sessionCost := costs["costEstimate"].(map[string]any)
	if math.Abs(sessionCost["amount"].(float64)-0.114) > 1e-9 {
		t.Fatalf("session total cost mismatch: %+v", sessionCost)
	}
	tokenUsage := costs["tokenUsage"].(map[string]any)
	if int64(tokenUsage["inputTokens"].(float64)) != 47000 || int64(tokenUsage["cachedInputTokens"].(float64)) != 30000 || int64(tokenUsage["outputTokens"].(float64)) != 4600 {
		t.Fatalf("session tokenUsage mismatch: %+v", tokenUsage)
	}

	// 4. Conversation summary and list endpoint both include costEstimate, tokenUsage, and tokenUsageSummary.
	conv := f.call("GET", "/v1/antigravity/conversations/"+id, nil)
	rawSummary, _ := json.Marshal(conv)
	if conv["costEstimate"] == nil || conv["tokenUsage"] == nil || conv["tokenUsageSummary"] == nil {
		t.Fatalf("conversation summary missing usage/cost: %s", rawSummary)
	}
	listResp := f.call("GET", "/v1/antigravity/conversations", nil)
	listRows := listResp["data"].([]any)
	if len(listRows) != 1 {
		t.Fatalf("expected 1 listed Antigravity conversation, got %d", len(listRows))
	}
	listed := listRows[0].(map[string]any)
	listedCost := listed["costEstimate"].(map[string]any)
	listedUsage := listed["tokenUsage"].(map[string]any)
	if math.Abs(listedCost["amount"].(float64)-0.114) > 1e-9 || listedCost["status"] != "complete" ||
		int64(listedUsage["inputTokens"].(float64)) != 47000 || int64(listedUsage["outputTokens"].(float64)) != 4600 ||
		listed["tokenUsageSummary"] == nil {
		t.Fatalf("listed Antigravity summary missing or mismatched usage/cost: %+v", listed)
	}

	// 5. CLI conversation read and timeline handle escaped NUL in tool outputs cleanly.
	messages := f.call("GET", "/v1/conversations/"+id+"/messages?tools=1", nil)
	if messages["engine"] != "antigravity" || !strings.Contains(fmt.Sprint(messages["items"]), "oktail") {
		t.Fatalf("expected NUL-sanitized tool output in CLI history: %v", messages)
	}
	timeline := f.call("GET", "/v1/antigravity/sessions/"+id+"/timeline", nil)
	if timeline["engine"] != "antigravity" || len(timeline["lanes"].([]any)) != 1 {
		t.Fatalf("timeline failed on NUL-bearing session: %v", timeline)
	}
}

func TestAntigravitySteerCompletenessAndPagination(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	f.server.views = views.New(f.server.pool)
	id, acct := uuidClaude(), uuidClaude()
	turnPartial, turnComplete := uuidClaude(), uuidClaude()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := f.server.pool.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type) VALUES($1,$2,'Test','google')", acct, f.nodeID)
	exec("INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title,model) VALUES($1,'',$2,$3,'/test','AGY steer & pagination','gemini-4-neon-xhigh')", id, f.nodeID, acct)
	base := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,status,created_at) VALUES($1,$2,$3,$4,'fixture','','completed',$5)", turnPartial, id, f.nodeID, acct, base)
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,status,created_at) VALUES($1,$2,$3,$4,'fixture','','completed',$5)", turnComplete, id, f.nodeID, acct, base.Add(100*time.Second))

	seq := 0
	addEv := func(turn string, at time.Time, payload string) int {
		seq++
		exec("INSERT INTO mira_agy_events(session_id,seq,turn_id,event_id,payload,digest,created_at) VALUES($1,$2,$3,$4,$5::json,'',$6)", id, seq, turn, uuidClaude(), payload, at)
		exec("UPDATE mira_agy_sessions SET next_seq=$2 WHERE id=$1", id, seq+1)
		return seq
	}
	addMsg := func(itemSeq int, role, body string, at time.Time) {
		exec("INSERT INTO mira_conversation_messages(engine,store_id,thread_id,generation,item_seq,role,body,recorded_at) VALUES('antigravity','',$1,1,$2,$3,$4,$5)", id, itemSeq, role, body, at)
	}

	// Turn 1: historical steered turn (< 1.0.147) where steer's result event was not saved.
	s1 := addEv(turnPartial, base, `{"type":"user","text":"Start work","model":"gemini-4-neon-xhigh"}`)
	addMsg(s1, "user", "Start work", base)
	s2 := addEv(turnPartial, base.Add(10*time.Second), `{"type":"user","text":"Also fix corner","steer":true}`)
	addMsg(s2, "user", "Also fix corner", base.Add(10*time.Second))
	addEv(turnPartial, base.Add(10*time.Second), `{"type":"steer_ack","requestId":"r1"}`)
	// False-positive regex matches inside agent_message_chunk prose (both indexed and chunk-appended).
	s4 := addEv(turnPartial, base.Add(11*time.Second), `{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Discussing \"sessionUpdate\": \"tool_call\" at boundary"}}}`)
	addMsg(s4, "assistant", `Discussing "sessionUpdate": "tool_call" at boundary`, base.Add(11*time.Second))
	addEv(turnPartial, base.Add(11*time.Second), `{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"More \"sessionUpdate\": \"tool_call_update\" prose"}}}`)
	addEv(turnPartial, base.Add(11*time.Second), `{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"And \"type\": \"finished\", \"error\": \"none\" prose"}}}`)
	addEv(turnPartial, base.Add(12*time.Second), `{"type":"acp","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"Check layout"}}`)
	addEv(turnPartial, base.Add(22*time.Second), `{"type":"acp","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","rawOutput":"ok"}}`)
	addEv(turnPartial, base.Add(60*time.Second), `{"type":"result","model":"gemini-4-neon-xhigh","result":{"stopReason":"end_turn","usage":{"inputTokens":2000,"cachedReadTokens":1000,"outputTokens":500,"totalTokens":3500}}}`)
	addEv(turnPartial, base.Add(61*time.Second), `{"type":"finished","status":"completed","error":""}`)

	// Turn 2: complete steered turn (1.0.147+) with both primary and steer results.
	sEndUser := addEv(turnComplete, base.Add(100*time.Second), `{"type":"user","text":"Follow up","model":"gemini-4-neon-xhigh"}`)
	addMsg(sEndUser, "user", "Follow up", base.Add(100*time.Second))
	sSteer := addEv(turnComplete, base.Add(110*time.Second), `{"type":"user","text":"Include tests","steer":true}`)
	addMsg(sSteer, "user", "Include tests", base.Add(110*time.Second))
	addEv(turnComplete, base.Add(110*time.Second), `{"type":"steer_ack","requestId":"r2"}`)
	addEv(turnComplete, base.Add(115*time.Second), `{"type":"acp","update":{"sessionUpdate":"tool_call","toolCallId":"c2","title":"Run tests"}}`)
	addEv(turnComplete, base.Add(125*time.Second), `{"type":"acp","update":{"sessionUpdate":"tool_call_update","toolCallId":"c2","status":"completed","rawOutput":"pass"}}`)
	sFinal := addEv(turnComplete, base.Add(138*time.Second), `{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"All done."}}}`)
	addMsg(sFinal, "assistant", "All done.", base.Add(138*time.Second))
	addEv(turnComplete, base.Add(140*time.Second), `{"type":"result","steer":true,"model":"gemini-4-neon-xhigh","result":{"stopReason":"end_turn","usage":{"inputTokens":10000,"cachedReadTokens":20000,"outputTokens":3000,"totalTokens":33000}}}`)
	addEv(turnComplete, base.Add(140*time.Second), `{"type":"result","model":"gemini-4-neon-xhigh","result":{"stopReason":"end_turn","usage":{"inputTokens":5000,"cachedReadTokens":10000,"outputTokens":1000,"totalTokens":16000}}}`)
	addEv(turnComplete, base.Add(141*time.Second), `{"type":"finished","status":"completed","error":""}`)

	// 1. Steer completeness checks in /costs.
	costs := f.call("GET", fmt.Sprintf("/v1/antigravity/sessions/%s/costs?turnId=%s&turnId=%s", id, turnPartial, turnComplete), nil)
	turnCosts := costs["turnCostEstimates"].(map[string]any)
	partialCost := turnCosts[turnPartial].(map[string]any)
	if partialCost["status"] != "partial" || partialCost["outputRate"] != nil {
		t.Fatalf("expected partial status and omitted outputRate for missing steer result, got %+v", partialCost)
	}
	if !strings.Contains(fmt.Sprint(partialCost["reasons"]), "missing_request_usage") {
		t.Fatalf("expected missing_request_usage reason, got %+v", partialCost)
	}
	timings := costs["turnTimings"].(map[string]any)
	if int64(timings[turnPartial].(map[string]any)["elapsedMs"].(float64)) != 60000 {
		t.Fatalf("expected elapsedMs preserved on partial steered turn, got %+v", timings[turnPartial])
	}

	completeCost := turnCosts[turnComplete].(map[string]any)
	// (15000*3000 + 30000*150 + 4000*15000) / 1e9 = 0.1095
	if completeCost["status"] != "complete" || math.Abs(completeCost["amount"].(float64)-0.1095) > 1e-9 {
		t.Fatalf("expected complete summed steer cost 0.1095, got %+v", completeCost)
	}
	rate := completeCost["outputRate"].(map[string]any)
	if int64(rate["outputTokens"].(float64)) != 4000 || int64(rate["activeMs"].(float64)) != 30000 {
		t.Fatalf("expected summed outputRate (4000 tok / 30s active), got %+v", rate)
	}
	if costs["costEstimate"].(map[string]any)["status"] != "partial" || costs["tokenUsage"].(map[string]any)["status"] != "partial" {
		t.Fatalf("expected session totals marked partial when any turn missed steer usage: %+v", costs)
	}

	// 2. Paginated CLI conversation read must cross false-positive regex rows without premature truncation.
	var collected []map[string]any
	after := int64(0)
	for pages := 0; pages < 20; pages++ {
		url := fmt.Sprintf("/v1/conversations/%s/messages?tools=1&limit=2&after=%d", id, after)
		page := f.call("GET", url, nil)
		for _, raw := range page["items"].([]any) {
			collected = append(collected, raw.(map[string]any))
		}
		if page["nextCursor"] == nil {
			break
		}
		next := int64(page["nextCursor"].(float64))
		if next <= after {
			t.Fatalf("non-advancing cursor: %d <= %d", next, after)
		}
		after = next
	}
	// Expected valid items: 2 users + 1 assistant + 2 tool events (turn 1) + 2 users + 2 tool events + 1 assistant (turn 2) = 10 items.
	if len(collected) != 10 {
		t.Fatalf("expected 10 items across pages (no truncation or lost boundary row), got %d: %+v", len(collected), collected)
	}
	for i := 1; i < len(collected); i++ {
		if collected[i]["seq"].(float64) <= collected[i-1]["seq"].(float64) {
			t.Fatalf("non-monotonic seq at %d: %+v", i, collected)
		}
	}
	if collected[len(collected)-1]["text"] != "All done." {
		t.Fatalf("expected pagination to reach final assistant message, got %+v", collected[len(collected)-1])
	}
}

func TestAntigravityTitleAndCompaction(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	f.server.views = views.New(f.server.pool)
	id, acct, turn1 := uuidClaude(), uuidClaude(), uuidClaude()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := f.server.pool.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,configured) VALUES($1,$2,'Test','api_key',true)", acct, f.nodeID)
	exec("INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title,model) VALUES($1,'',$2,$3,'/test','Initial prompt','gemini-4-neon-xhigh')", id, f.nodeID, acct)
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,status,created_at) VALUES($1,$2,$3,$4,'fixture','','completed',$5)", turn1, id, f.nodeID, acct, base)

	// 1. Title endpoint enforces antigravityTitleV1 capability and prompt bounds.
	if status, raw := f.request("POST", "/v1/antigravity/runtimes/"+f.nodeID+"/title", map[string]any{"nodeAccountId": acct, "prompt": "x"}, nil); status != 409 {
		t.Fatalf("title without antigravityTitleV1: %d %s", status, raw)
	}
	exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"antigravityRuntimeV1":true,"antigravityTitleV1":true}' WHERE node_id=$1`, f.nodeID)
	if status, raw := f.request("POST", "/v1/antigravity/runtimes/"+f.nodeID+"/title", map[string]any{"nodeAccountId": acct, "prompt": ""}, nil); status != 400 {
		t.Fatalf("empty title prompt: %d %s", status, raw)
	}
	if status, raw := f.request("POST", "/v1/antigravity/runtimes/"+f.nodeID+"/title", map[string]any{"nodeAccountId": acct, "prompt": strings.Repeat("a", 65*1024)}, nil); status != 400 {
		t.Fatalf("oversized title prompt: %d %s", status, raw)
	}

	// 2. PATCH title enforces expectedTitle CAS so concurrent manual renames win.
	if status, raw := f.request("PATCH", "/v1/antigravity/sessions/"+id, map[string]any{"title": "Stale generated", "expectedTitle": "Different"}, nil); status != 409 {
		t.Fatalf("stale expectedTitle should conflict: %d %s", status, raw)
	}
	updated := f.call("PATCH", "/v1/antigravity/sessions/"+id, map[string]any{"title": "精准标题", "expectedTitle": "Initial prompt"})
	if updated["title"] != "精准标题" {
		t.Fatalf("expected updated title, got %v", updated["title"])
	}

	// 3. Compaction events appear in CLI conversation read with pre->post tokens and summary.
	seq := 0
	addEv := func(at time.Time, payload string) int {
		seq++
		exec("INSERT INTO mira_agy_events(session_id,seq,turn_id,event_id,payload,digest,created_at) VALUES($1,$2,$3,$4,$5::json,'',$6)", id, seq, turn1, uuidClaude(), payload, at)
		exec("UPDATE mira_agy_sessions SET next_seq=$2 WHERE id=$1", id, seq+1)
		return seq
	}
	s1 := addEv(base, `{"type":"user","text":"Continue work"}`)
	exec("INSERT INTO mira_conversation_messages(engine,store_id,thread_id,generation,item_seq,role,body,recorded_at) VALUES('antigravity','',$1,1,$2,'user','Continue work',$3)", id, s1, base)
	addEv(base.Add(2*time.Second), `{"type":"compaction","stepIdx":3,"trigger":"auto","preTokens":180400,"summary":"摘要：已完成步骤 A"}`)
	s3 := addEv(base.Add(3*time.Second), `{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Resumed cleanly."}}}`)
	exec("INSERT INTO mira_conversation_messages(engine,store_id,thread_id,generation,item_seq,role,body,recorded_at) VALUES('antigravity','',$1,1,$2,'assistant','Resumed cleanly.',$3)", id, s3, base.Add(3*time.Second))
	addEv(base.Add(4*time.Second), `{"type":"acp","update":{"sessionUpdate":"usage_update","used":12500,"size":1048576}}`)

	messages := f.call("GET", "/v1/conversations/"+id+"/messages?tools=1", nil)
	items := messages["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("expected 3 items (user, compaction, assistant), got %d: %+v", len(items), items)
	}
	comp := items[1].(map[string]any)
	if comp["kind"] != "compaction" || comp["text"] != "较早的上下文已自动压缩（180,400 → 12,500 tokens）。" || comp["summary"] != "摘要：已完成步骤 A" {
		t.Fatalf("unexpected compaction item: %+v", comp)
	}
}

func TestAntigravityTurnFork(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	f.server.views = views.New(f.server.pool)
	srcID, acct := uuidClaude(), uuidClaude()
	turn1, turn2, turn3 := uuidClaude(), uuidClaude(), uuidClaude()
	native1, native2 := uuidClaude(), uuidClaude()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := f.server.pool.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,configured) VALUES($1,$2,'ForkTest','google',true)", acct, f.nodeID)
	exec("INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title,model) VALUES($1,'',$2,$3,'/test','Origin','gemini-4-neon-xhigh')", srcID, f.nodeID, acct)
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	seedCheckpoint := func(turnID, nativeID string, payload []byte) {
		h := sha256.Sum256(payload)
		partHash := hex.EncodeToString(h[:])
		manifest := sha256.Sum256([]byte(partHash + "\n"))
		exec("INSERT INTO mira_agy_chunks(session_id,hash,body) VALUES($1,$2,$3) ON CONFLICT DO NOTHING", srcID, partHash, payload)
		exec("INSERT INTO mira_agy_parts(turn_id,ordinal,session_id,hash,size) VALUES($1,0,$2,$3,$4)", turnID, srcID, partHash, len(payload))
		exec("UPDATE mira_agy_turns SET native_id=$2,runtime_version='1.5.25',chunk_count=1,byte_count=$3,manifest_hash=$4 WHERE id=$1", turnID, nativeID, len(payload), hex.EncodeToString(manifest[:]))
	}
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn,status,created_at) VALUES($1,$2,$3,$4,'rt','',NULL,'completed',$5)", turn1, srcID, f.nodeID, acct, base)
	seedCheckpoint(turn1, native1, []byte("checkpoint-turn-1"))
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn,status,created_at) VALUES($1,$2,$3,$4,'rt','',$5,'completed',$6)", turn2, srcID, f.nodeID, acct, turn1, base.Add(30*time.Second))
	seedCheckpoint(turn2, native2, []byte("checkpoint-turn-2"))
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn,status,created_at) VALUES($1,$2,$3,$4,'rt','',$5,'failed',$6)", turn3, srcID, f.nodeID, acct, turn2, base.Add(60*time.Second))
	exec("UPDATE mira_agy_sessions SET saved_turn=$2 WHERE id=$1", srcID, turn2)

	seq := 0
	addEv := func(turnID string, at time.Time, payload string) int {
		seq++
		exec("INSERT INTO mira_agy_events(session_id,seq,turn_id,event_id,payload,digest,created_at) VALUES($1,$2,$3,$4,$5::json,'',$6)", srcID, seq, turnID, uuidClaude(), payload, at)
		exec("UPDATE mira_agy_sessions SET next_seq=$2 WHERE id=$1", srcID, seq+1)
		return seq
	}
	s1 := addEv(turn1, base, `{"type":"user","text":"Remember 42","model":"gemini-4-neon-xhigh"}`)
	exec("INSERT INTO mira_conversation_messages(engine,store_id,thread_id,generation,item_seq,role,body,recorded_at) VALUES('antigravity','',$1,1,$2,'user','Remember 42',$3)", srcID, s1, base)
	s2 := addEv(turn1, base.Add(2*time.Second), `{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Noted 42."}}}`)
	exec("INSERT INTO mira_conversation_messages(engine,store_id,thread_id,generation,item_seq,role,body,recorded_at) VALUES('antigravity','',$1,1,$2,'assistant','Noted 42.',$3)", srcID, s2, base.Add(2*time.Second))
	addEv(turn1, base.Add(3*time.Second), `{"type":"result","model":"gemini-4-neon-xhigh","result":{"stopReason":"end_turn","usage":{"inputTokens":10000,"outputTokens":1000}}}`)
	addEv(turn1, base.Add(4*time.Second), `{"type":"finished","status":"completed"}`)

	s5 := addEv(turn2, base.Add(30*time.Second), `{"type":"user","text":"Remember 99","model":"gemini-4-neon-xhigh"}`)
	exec("INSERT INTO mira_conversation_messages(engine,store_id,thread_id,generation,item_seq,role,body,recorded_at) VALUES('antigravity','',$1,1,$2,'user','Remember 99',$3)", srcID, s5, base.Add(30*time.Second))
	s6 := addEv(turn2, base.Add(32*time.Second), `{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Noted 99."}}}`)
	exec("INSERT INTO mira_conversation_messages(engine,store_id,thread_id,generation,item_seq,role,body,recorded_at) VALUES('antigravity','',$1,1,$2,'assistant','Noted 99.',$3)", srcID, s6, base.Add(32*time.Second))
	addEv(turn2, base.Add(33*time.Second), `{"type":"result","model":"gemini-4-neon-xhigh","result":{"stopReason":"end_turn","usage":{"inputTokens":20000,"outputTokens":2000}}}`)
	addEv(turn2, base.Add(34*time.Second), `{"type":"finished","status":"completed"}`)

	addEv(turn3, base.Add(60*time.Second), `{"type":"user","text":"Broken"}`)
	addEv(turn3, base.Add(61*time.Second), `{"type":"finished","status":"failed","error":"boom"}`)

	// Validation errors: bad requestId, missing turn, failed turn.
	if st, raw := f.request("POST", "/v1/antigravity/sessions/"+srcID+"/fork", map[string]any{"requestId": "not-uuid"}, nil); st != 400 {
		t.Fatalf("bad requestId: %d %s", st, raw)
	}
	if st, raw := f.request("POST", "/v1/antigravity/sessions/"+srcID+"/fork", map[string]any{"requestId": uuidClaude(), "lastTurnId": uuidClaude()}, nil); st != 404 {
		t.Fatalf("missing turn: %d %s", st, raw)
	}
	if st, raw := f.request("POST", "/v1/antigravity/sessions/"+srcID+"/fork", map[string]any{"requestId": uuidClaude(), "lastTurnId": turn3}, nil); st != 409 {
		t.Fatalf("failed turn should be rejected: %d %s", st, raw)
	}

	// Fork at Turn 1; check idempotency and conflict on changed parameters.
	reqID := uuidClaude()
	forkRes := f.call("POST", "/v1/antigravity/sessions/"+srcID+"/fork", map[string]any{"requestId": reqID, "lastTurnId": turn1})
	forkID := forkRes["sessionId"].(string)
	if forkID != reqID {
		t.Fatalf("expected fork sessionId=%s, got %s", reqID, forkID)
	}
	replay := f.call("POST", "/v1/antigravity/sessions/"+srcID+"/fork", map[string]any{"requestId": reqID, "lastTurnId": turn1})
	if replay["sessionId"] != forkID {
		t.Fatalf("idempotent replay returned %v", replay)
	}
	if st, raw := f.request("POST", "/v1/antigravity/sessions/"+srcID+"/fork", map[string]any{"requestId": reqID, "lastTurnId": turn2}, nil); st != 409 {
		t.Fatalf("conflicting replay should fail: %d %s", st, raw)
	}

	summary := f.call("GET", "/v1/antigravity/sessions/"+forkID, nil)
	if summary["title"] != "Origin (1)" || summary["forkedFromSessionId"] != srcID || summary["forkedFromTurnId"] != turn1 {
		t.Fatalf("unexpected fork summary: %+v", summary)
	}
	if summary["readState"].(map[string]any)["unread"] != false {
		t.Fatalf("fresh fork should start read: %+v", summary["readState"])
	}
	costEst := summary["costEstimate"].(map[string]any)
	usageSummary := summary["tokenUsageSummary"].(map[string]any)
	if costEst["amount"] != nil || costEst["scope"] != "fork" || usageSummary["scope"] != "fork" {
		t.Fatalf("inherited turn must not count toward fork cost: cost=%+v usage=%+v", costEst, usageSummary)
	}

	// Cloned events & search messages must contain ONLY Turn 1.
	evResp := f.call("GET", "/v1/antigravity/sessions/"+forkID+"/events?before=0", nil)
	evData := evResp["data"].([]any)
	if len(evData) != 4 {
		t.Fatalf("expected 4 events from turn 1 only, got %d", len(evData))
	}
	cliMsgs := f.call("GET", "/v1/conversations/"+forkID+"/messages", nil)
	cliItems := cliMsgs["items"].([]any)
	if len(cliItems) != 2 || cliItems[1].(map[string]any)["text"] != "Noted 42." {
		t.Fatalf("expected only turn 1 prose messages, got %+v", cliItems)
	}

	// Simulate first post-fork turn: GET base must report fork=true and Turn 1's checkpoint bytes.
	var savedTurnID string
	if err := f.server.pool.QueryRow(ctx, "SELECT saved_turn::text FROM mira_agy_sessions WHERE id=$1", forkID).Scan(&savedTurnID); err != nil {
		t.Fatal(err)
	}
	postTurn1 := uuidClaude()
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn,created_at) VALUES($1,$2,$3,$4,'rt','',$5,$6)", postTurn1, forkID, f.nodeID, acct, savedTurnID, base.Add(90*time.Second))
	exec("UPDATE mira_agy_sessions SET active_turn=$2 WHERE id=$1", forkID, postTurn1)

	nodeHeaders := map[string]string{"Authorization": "Bearer " + f.token}
	st, rawBase := f.request("GET", "/v1/antigravity/storage/"+postTurn1+"/base", nil, nodeHeaders)
	if st != 200 {
		t.Fatalf("GET base failed: %d %s", st, rawBase)
	}
	var baseMeta agyCheckpoint
	if err := json.Unmarshal(rawBase, &baseMeta); err != nil || !baseMeta.Fork || baseMeta.NativeID != native1 {
		t.Fatalf("expected fork=true nativeId=%s, got %+v (err=%v)", native1, baseMeta, err)
	}
	st, partBytes := f.request("GET", "/v1/antigravity/storage/"+postTurn1+"/base/0", nil, nodeHeaders)
	if st != 200 || string(partBytes) != "checkpoint-turn-1" {
		t.Fatalf("expected Turn 1 checkpoint bytes, got %d %q", st, string(partBytes))
	}

	// Complete postTurn1 with new usage and checkpoint; verify cost counts ONLY postTurn1 and next turn has fork=false.
	postNative := uuidClaude()
	postChunk := []byte("checkpoint-post-fork")
	ph := sha256.Sum256(postChunk)
	partHashHex := hex.EncodeToString(ph[:])
	postManifest := sha256.Sum256([]byte(partHashHex + "\n"))
	if st, raw := f.request("POST", "/v1/antigravity/storage/"+postTurn1+"/events/"+uuidClaude(), map[string]any{
		"type": "result", "model": "gemini-4-neon-xhigh",
		"result": map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 5000, "outputTokens": 500}},
	}, nodeHeaders); st != 200 {
		t.Fatalf("post-fork result event: %d %s", st, raw)
	}
	if st, raw := f.request("PUT", "/v1/antigravity/storage/"+postTurn1+"/parts/0", string(postChunk), nodeHeaders); st != 200 {
		t.Fatalf("put part: %d %s", st, raw)
	}
	if st, raw := f.request("POST", "/v1/antigravity/storage/"+postTurn1+"/finish", agyCheckpoint{
		NativeID: postNative, Version: "1.5.25", Count: 1, Bytes: int64(len(postChunk)), Hash: hex.EncodeToString(postManifest[:]),
	}, nodeHeaders); st != 200 {
		t.Fatalf("finish postTurn1: %d %s", st, raw)
	}

	costsResp := f.call("GET", "/v1/antigravity/sessions/"+forkID+"/costs", nil)
	turnEstimates := costsResp["turnCostEstimates"].(map[string]any)
	if _, hasInherited := turnEstimates[savedTurnID]; hasInherited {
		t.Fatalf("inherited turn should be omitted from turnCostEstimates: %+v", turnEstimates)
	}
	if _, hasPost := turnEstimates[postTurn1]; !hasPost {
		t.Fatalf("post-fork turn missing from turnCostEstimates: %+v", turnEstimates)
	}
	// gemini-4-neon: 5000*3000 + 500*15000 = 22_500_000 nanodollars = $0.0225
	gotAmount := costsResp["costEstimate"].(map[string]any)["amount"].(float64)
	if gotAmount < 0.0224 || gotAmount > 0.0226 {
		t.Fatalf("expected post-fork session cost 0.0225, got %v", gotAmount)
	}

	postTurn2 := uuidClaude()
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn,created_at) VALUES($1,$2,$3,$4,'rt','',$5,$6)", postTurn2, forkID, f.nodeID, acct, postTurn1, base.Add(120*time.Second))
	exec("UPDATE mira_agy_sessions SET active_turn=$2 WHERE id=$1", forkID, postTurn2)
	st, rawBase2 := f.request("GET", "/v1/antigravity/storage/"+postTurn2+"/base", nil, nodeHeaders)
	if st != 200 {
		t.Fatalf("GET base2: %d %s", st, rawBase2)
	}
	var baseMeta2 agyCheckpoint
	if err := json.Unmarshal(rawBase2, &baseMeta2); err != nil || baseMeta2.Fork || baseMeta2.NativeID != postNative {
		t.Fatalf("second post-fork turn must have fork=false nativeId=%s, got %+v", postNative, baseMeta2)
	}

	// Whole-conversation fork (omitting lastTurnId) clones through saved_turn (Turn 2) with title "Origin (2)".
	wholeFork := f.call("POST", "/v1/antigravity/sessions/"+srcID+"/fork", map[string]any{"requestId": uuidClaude()})
	wholeSummary := f.call("GET", "/v1/antigravity/sessions/"+wholeFork["sessionId"].(string), nil)
	if wholeSummary["title"] != "Origin (2)" || wholeSummary["forkedFromTurnId"] != turn2 {
		t.Fatalf("unexpected whole fork summary: %+v", wholeSummary)
	}
	// Legacy raw-v1 fork at Turn 2 should skip duplicating Turn 1's bulky raw-v1 parts.
	var wholeForkParts int
	if err := f.server.pool.QueryRow(ctx, "SELECT count(*) FROM mira_agy_parts WHERE session_id=$1", wholeFork["sessionId"].(string)).Scan(&wholeForkParts); err != nil {
		t.Fatal(err)
	}
	if wholeForkParts != 1 {
		t.Fatalf("expected only target raw-v1 turn parts copied, got %d", wholeForkParts)
	}
}

func TestAntigravityDeltaChainFailureCleanupAndCacheEndpoints(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	f.server.views = views.New(f.server.pool)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := f.server.pool.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`UPDATE codex_nodes SET capabilities = capabilities || '{"antigravityRuntimeV1":true,"antigravitySessionCacheV1":true,"antigravitySessionCacheStatusV1":true}'::jsonb WHERE node_id=$1`, f.nodeID)
	acct, sessID := uuidClaude(), uuidClaude()
	exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,configured) VALUES($1,$2,'DeltaAcct','google',true)", acct, f.nodeID)
	exec("INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title,model) VALUES($1,'',$2,$3,'/test','Delta','gemini-4-neon-xhigh')", sessID, f.nodeID, acct)

	nodeHeaders := map[string]string{"Authorization": "Bearer " + f.token}
	manifestHex := func(data []byte) string {
		h := sha256.Sum256(data)
		m := sha256.Sum256([]byte(hex.EncodeToString(h[:]) + "\n"))
		return hex.EncodeToString(m[:])
	}
	shaHex := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return hex.EncodeToString(h[:])
	}

	// Turn 1: zstd-v2 keyframe.
	t1, nativeID := uuidClaude(), uuidClaude()
	kfWire := []byte("fake-zstd-keyframe-bytes")
	kfContent := shaHex("uncompressed-turn-1")
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn) VALUES($1,$2,$3,$4,'rt','',NULL)", t1, sessID, f.nodeID, acct)
	exec("UPDATE mira_agy_sessions SET active_turn=$2 WHERE id=$1", sessID, t1)
	if st, raw := f.request("PUT", "/v1/antigravity/storage/"+t1+"/parts/0", string(kfWire), nodeHeaders); st != 200 {
		t.Fatalf("t1 put: %d %s", st, raw)
	}
	if st, raw := f.request("POST", "/v1/antigravity/storage/"+t1+"/finish", agyCheckpoint{
		NativeID: nativeID, Version: "1.5.25", Count: 1, Bytes: int64(len(kfWire)), Hash: manifestHex(kfWire),
		Format: agyFormatZstdV2, ContentSHA256: kfContent,
	}, nodeHeaders); st != 200 {
		t.Fatalf("t1 finish: %d %s", st, raw)
	}

	// Turn 2: delta-v2 referencing Turn 1.
	t2 := uuidClaude()
	d2Wire := []byte("fake-delta-turn-2")
	d2Content := shaHex("uncompressed-turn-2")
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn) VALUES($1,$2,$3,$4,'rt','',$5)", t2, sessID, f.nodeID, acct, t1)
	exec("UPDATE mira_agy_sessions SET active_turn=$2 WHERE id=$1", sessID, t2)
	if st, raw := f.request("PUT", "/v1/antigravity/storage/"+t2+"/parts/0", string(d2Wire), nodeHeaders); st != 200 {
		t.Fatalf("t2 put: %d %s", st, raw)
	}
	if st, raw := f.request("POST", "/v1/antigravity/storage/"+t2+"/finish", agyCheckpoint{
		NativeID: nativeID, Version: "1.5.25", Count: 1, Bytes: int64(len(d2Wire)), Hash: manifestHex(d2Wire),
		Format: agyFormatDeltaV2, DeltaBaseTurn: t1, ContentSHA256: d2Content,
	}, nodeHeaders); st != 200 {
		t.Fatalf("t2 finish: %d %s", st, raw)
	}

	// Turn 3: stages a large orphan chunk then fails -> parts and unreferenced chunks must be deleted immediately.
	t3 := uuidClaude()
	orphanWire := []byte("orphan-chunk-that-must-be-reclaimed")
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn) VALUES($1,$2,$3,$4,'rt','',$5)", t3, sessID, f.nodeID, acct, t2)
	exec("UPDATE mira_agy_sessions SET active_turn=$2 WHERE id=$1", sessID, t3)
	if st, raw := f.request("PUT", "/v1/antigravity/storage/"+t3+"/parts/0", string(orphanWire), nodeHeaders); st != 200 {
		t.Fatalf("t3 put: %d %s", st, raw)
	}
	if st, raw := f.request("POST", "/v1/antigravity/storage/"+t3+"/finish", agyCheckpoint{Error: "failed mid-save"}, nodeHeaders); st != 200 {
		t.Fatalf("t3 finish error: %d %s", st, raw)
	}
	var orphanParts, sessionChunks int
	if err := f.server.pool.QueryRow(ctx, "SELECT count(*) FROM mira_agy_parts WHERE turn_id=$1", t3).Scan(&orphanParts); err != nil {
		t.Fatal(err)
	}
	if err := f.server.pool.QueryRow(ctx, "SELECT count(*) FROM mira_agy_chunks WHERE session_id=$1", sessID).Scan(&sessionChunks); err != nil {
		t.Fatal(err)
	}
	if orphanParts != 0 || sessionChunks != 2 {
		t.Fatalf("expected failed turn parts=0 and session chunks=2, got parts=%d chunks=%d", orphanParts, sessionChunks)
	}

	// Turn 4: GET base returns 2-link chain [t1, t2] and GET chain/{tid}/0 serves both links while rejecting unrelated turns.
	t4 := uuidClaude()
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn) VALUES($1,$2,$3,$4,'rt','',$5)", t4, sessID, f.nodeID, acct, t2)
	exec("UPDATE mira_agy_sessions SET active_turn=$2 WHERE id=$1", sessID, t4)
	st, rawBase := f.request("GET", "/v1/antigravity/storage/"+t4+"/base", nil, nodeHeaders)
	if st != 200 {
		t.Fatalf("t4 base: %d %s", st, rawBase)
	}
	var meta agyCheckpoint
	if err := json.Unmarshal(rawBase, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.TurnID != t2 || meta.Format != agyFormatDeltaV2 || meta.ContentSHA256 != d2Content || len(meta.Chain) != 2 ||
		meta.Chain[0].TurnID != t1 || meta.Chain[0].Format != agyFormatZstdV2 ||
		meta.Chain[1].TurnID != t2 || meta.Chain[1].Format != agyFormatDeltaV2 {
		t.Fatalf("unexpected delta chain meta: %+v", meta)
	}
	if st, b := f.request("GET", "/v1/antigravity/storage/"+t4+"/chain/"+t1+"/0", nil, nodeHeaders); st != 200 || string(b) != string(kfWire) {
		t.Fatalf("chain t1 part: %d %q", st, string(b))
	}
	if st, b := f.request("GET", "/v1/antigravity/storage/"+t4+"/chain/"+t2+"/0", nil, nodeHeaders); st != 200 || string(b) != string(d2Wire) {
		t.Fatalf("chain t2 part: %d %q", st, string(b))
	}
	if st, _ := f.request("GET", "/v1/antigravity/storage/"+t4+"/chain/"+t3+"/0", nil, nodeHeaders); st != 403 {
		t.Fatalf("unrelated turn in chain should return 403, got %d", st)
	}
	// Finish t4 as failed to release active_turn before fork & cache tests.
	if st, raw := f.request("POST", "/v1/antigravity/storage/"+t4+"/finish", agyCheckpoint{Error: "cancelled"}, nodeHeaders); st != 200 {
		t.Fatalf("t4 cancel: %d %s", st, raw)
	}

	// Fork at Turn 2: verify delta_base_turn is remapped and both keyframe + delta links are preserved.
	forkReq := uuidClaude()
	forkRes := f.call("POST", "/v1/antigravity/sessions/"+sessID+"/fork", map[string]any{"requestId": forkReq, "lastTurnId": t2})
	forkID := forkRes["sessionId"].(string)
	var forkSaved string
	if err := f.server.pool.QueryRow(ctx, "SELECT saved_turn::text FROM mira_agy_sessions WHERE id=$1", forkID).Scan(&forkSaved); err != nil {
		t.Fatal(err)
	}
	forkPost := uuidClaude()
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,base_turn) VALUES($1,$2,$3,$4,'rt','',$5)", forkPost, forkID, f.nodeID, acct, forkSaved)
	exec("UPDATE mira_agy_sessions SET active_turn=$2 WHERE id=$1", forkID, forkPost)
	st, forkBaseRaw := f.request("GET", "/v1/antigravity/storage/"+forkPost+"/base", nil, nodeHeaders)
	if st != 200 {
		t.Fatalf("fork base: %d %s", st, forkBaseRaw)
	}
	var forkMeta agyCheckpoint
	if err := json.Unmarshal(forkBaseRaw, &forkMeta); err != nil {
		t.Fatal(err)
	}
	if !forkMeta.Fork || len(forkMeta.Chain) != 2 || forkMeta.Chain[0].Format != agyFormatZstdV2 || forkMeta.Chain[1].Format != agyFormatDeltaV2 || forkMeta.Chain[0].TurnID == t1 {
		t.Fatalf("expected remapped 2-link fork chain, got %+v", forkMeta)
	}
	if st, b := f.request("GET", "/v1/antigravity/storage/"+forkPost+"/chain/"+forkMeta.Chain[0].TurnID+"/0", nil, nodeHeaders); st != 200 || string(b) != string(kfWire) {
		t.Fatalf("fork keyframe part: %d %q", st, string(b))
	}

	// Cache status/configure + GET sessions/{id}/cache validation against Server saved_turn.
	var mu sync.Mutex
	cacheResp := map[string]any{
		"state": "cached", "turnId": t2, "nativeId": nativeID, "runtimeVersion": "1.5.25",
		"manifestHash": manifestHex(d2Wire), "contentSha256": d2Content,
		"bytes": float64(5 * 1024 * 1024), "brainBytes": float64(2 * 1024 * 1024),
	}
	var lastAction string
	var configuredLimit float64
	dialer := websocket.Dialer{Subprotocols: []string{"mira-node-v1", "auth." + base64.RawURLEncoding.EncodeToString([]byte(f.token))}}
	ws, _, err := dialer.Dial("ws"+strings.TrimPrefix(f.endpoint, "http")+"/v1/nodes/"+f.nodeID+"/connect", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	go func() {
		for {
			var msg map[string]any
			if ws.ReadJSON(&msg) != nil {
				return
			}
			if msg["type"] != "request" || msg["capability"] != agyEngine {
				continue
			}
			params, _ := msg["params"].(map[string]any)
			act, _ := params["action"].(string)
			mu.Lock()
			lastAction = act
			var res map[string]any
			switch act {
			case "cache-session":
				res = map[string]any{}
				for k, v := range cacheResp {
					res[k] = v
				}
			case "cache-status":
				res = map[string]any{"maxBytes": float64(4 << 30), "usedBytes": float64(1024), "entries": float64(1), "cleanupPending": false}
			case "cache-configure":
				configuredLimit, _ = params["maxBytes"].(float64)
				res = map[string]any{"maxBytes": configuredLimit, "usedBytes": float64(0), "entries": float64(0), "cleanupPending": false}
			default:
				res = map[string]any{}
			}
			mu.Unlock()
			_ = ws.WriteJSON(map[string]any{"type": "response", "requestId": msg["requestId"], "ok": true, "result": res})
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !f.server.channel.IsConnected(f.nodeID) && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if !f.server.channel.IsConnected(f.nodeID) {
		t.Fatal("mock node channel did not connect")
	}
	stRes := f.call("POST", "/v1/antigravity/runtimes/"+f.nodeID+"/cache-status", map[string]any{})
	mu.Lock()
	gotAct := lastAction
	mu.Unlock()
	if gotAct != "cache-status" || stRes["entries"].(float64) != 1 {
		t.Fatalf("unexpected cache-status: action=%s resp=%+v", gotAct, stRes)
	}
	cfgRes := f.call("POST", "/v1/antigravity/runtimes/"+f.nodeID+"/cache-configure", map[string]any{"maxBytes": float64(2 << 30)})
	mu.Lock()
	gotAct, gotLim := lastAction, configuredLimit
	mu.Unlock()
	if gotAct != "cache-configure" || gotLim != float64(2<<30) || cfgRes["maxBytes"].(float64) != float64(2<<30) {
		t.Fatalf("unexpected cache-configure: %+v", cfgRes)
	}
	hit := f.call("GET", "/v1/antigravity/sessions/"+sessID+"/cache", nil)
	if hit["state"] != "loaded" {
		t.Fatalf("expected loaded cache hit, got %+v", hit)
	}
	mu.Lock()
	cacheResp["contentSha256"] = shaHex("stale-content")
	mu.Unlock()
	stale := f.call("GET", "/v1/antigravity/sessions/"+sessID+"/cache", nil)
	if stale["state"] != "unloaded" {
		t.Fatalf("expected unloaded on stale contentSha256, got %+v", stale)
	}
	mu.Lock()
	cacheResp["state"] = "disabled"
	mu.Unlock()
	disabled := f.call("GET", "/v1/antigravity/sessions/"+sessID+"/cache", nil)
	if disabled["state"] != "unloaded" {
		t.Fatalf("expected unloaded when disabled, got %+v", disabled)
	}
}

func TestAntigravitySubagentsStorageViewsCostsAndCLI(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.server.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	acct := uuidClaude()
	sessID := uuidClaude()
	turnID := uuidClaude()
	rootNative := uuidClaude()
	childNative := uuidClaude()
	grandNative := uuidClaude()

	exec("UPDATE codex_nodes SET capabilities = capabilities || '{\"antigravityRuntimeV1\":true,\"antigravitySubagentsV1\":true}'::jsonb WHERE node_id=$1", f.nodeID)
	exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,configured,enabled) VALUES($1,$2,'Sub','api_key',true,true)", acct, f.nodeID)
	exec("INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title,model) VALUES($1,'',$2,$3,'/tmp','Root With Subagents','gemini-4-neon-xhigh')", sessID, f.nodeID, acct)
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest) VALUES($1,$2,$3,$4,'rt','')", turnID, sessID, f.nodeID, acct)
	exec("UPDATE mira_agy_sessions SET active_turn=$2 WHERE id=$1", sessID, turnID)

	nodeHeaders := map[string]string{"Authorization": "Bearer " + f.token}
	shaHex := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	manifestHex := func(raw []byte) string { return shaHex(shaHex(string(raw)) + "\n") }

	// Parent turn result usage.
	evBody, _ := json.Marshal(map[string]any{
		"type":  "result",
		"model": "gemini-4-neon-xhigh",
		"result": map[string]any{
			"stopReason": "end_turn",
			"usage":      map[string]any{"inputTokens": 1000, "cachedReadTokens": 0, "outputTokens": 200},
		},
	})
	if st, body := f.request("POST", "/v1/antigravity/storage/"+turnID+"/events/"+uuidClaude(), string(evBody), nodeHeaders); st != 200 {
		t.Fatalf("append parent result: %d %s", st, body)
	}

	// Upload depth-1 child + depth-2 nested grandchild via POST /storage/{turn}/subagents.
	batchPayload, _ := json.Marshal(map[string]any{
		"rootNativeId": rootNative,
		"subagents": []map[string]any{
			{
				"nativeId":       childNative,
				"parentNativeId": rootNative,
				"role":           "Batch 1 Auditor",
				"typeName":       "perf_auditor",
				"model":          "gemini-4-neon-xhigh",
				"status":         "running",
				"startedAt":      "2026-12-08T18:50:00Z",
				"updatedAt":      "2026-12-08T18:50:05Z",
				"events": []map[string]any{
					{
						"stepIndex": 0, "status": "DONE", "createdAt": "2026-12-08T18:50:00Z",
						"payload": map[string]any{"step_index": 0, "source": "SYSTEM", "type": "SYSTEM_MESSAGE", "status": "DONE", "content": "Audit batch 1"},
					},
					{
						"stepIndex": 1, "status": "DONE", "createdAt": "2026-12-08T18:50:02Z",
						"payload": map[string]any{
							"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
							"model": "gemini-4-neon-xhigh", "input_tokens": 5000, "cache_read_tokens": 2000, "output_tokens": 400,
							"thinking": "Analyzing batch 1", "content": "Batch 1 done.",
							"tool_calls": []map[string]any{{"name": "run_command", "args": map[string]any{"CommandLine": "echo ok"}}},
						},
					},
					{
						"stepIndex": 2, "status": "DONE", "createdAt": "2026-12-08T18:50:03Z",
						"payload": map[string]any{"step_index": 2, "source": "MODEL", "type": "GENERIC", "status": "DONE", "content": "ok"},
					},
				},
			},
			{
				"nativeId":       grandNative,
				"parentNativeId": childNative,
				"role":           "Leaf Helper",
				"typeName":       "research",
				"model":          "gemini-3.6-flash",
				"status":         "running",
				"startedAt":      "2026-12-08T18:50:01Z",
				"updatedAt":      "2026-12-08T18:50:04Z",
				"events": []map[string]any{
					{
						"stepIndex": 0, "status": "DONE", "createdAt": "2026-12-08T18:50:01Z",
						"payload": map[string]any{
							"step_index": 0, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
							"model": "gemini-3.6-flash", "input_tokens": 3000, "cache_read_tokens": 0, "output_tokens": 100,
							"content": "Leaf result",
						},
					},
				},
			},
		},
	})
	st, body := f.request("POST", "/v1/antigravity/storage/"+turnID+"/subagents", string(batchPayload), nodeHeaders)
	if st != 200 {
		t.Fatalf("upload subagents: %d %s", st, body)
	}
	// Idempotent retry must succeed and not double-count tokens.
	if st, body := f.request("POST", "/v1/antigravity/storage/"+turnID+"/subagents", string(batchPayload), nodeHeaders); st != 200 {
		t.Fatalf("retry subagents: %d %s", st, body)
	}

	// Finish turn -> running subagents must settle to completed.
	wire := []byte("checkpoint-bytes")
	if st, b := f.request("PUT", "/v1/antigravity/storage/"+turnID+"/parts/0", string(wire), nodeHeaders); st != 200 {
		t.Fatalf("put part: %d %s", st, b)
	}
	finBody, _ := json.Marshal(map[string]any{
		"nativeId": rootNative, "version": "1.5.25", "chunks": 1, "bytes": len(wire),
		"hash": manifestHex(wire), "format": agyFormatZstdV2, "contentSha256": shaHex("packed"), "interrupted": false,
	})
	if st, b := f.request("POST", "/v1/antigravity/storage/"+turnID+"/finish", string(finBody), nodeHeaders); st != 200 {
		t.Fatalf("finish: %d %s", st, b)
	}

	childThreadID := agySubagentThreadID(sessID, childNative)
	grandThreadID := agySubagentThreadID(sessID, grandNative)

	// Root conversation summary reports counts and subagent cost/usage rollup.
	rootSummary := f.call("GET", "/v1/antigravity/conversations/"+sessID, nil)
	if int(rootSummary["childCount"].(float64)) != 1 || int(rootSummary["subagentCount"].(float64)) != 2 || rootSummary["hasSubagents"] != true {
		t.Fatalf("unexpected root subagent counts: %+v", rootSummary)
	}
	usageSum := rootSummary["tokenUsageSummary"].(map[string]any)
	if usageSum["includesSubagents"] != true || int(usageSum["subagentCount"].(float64)) != 2 {
		t.Fatalf("unexpected root tokenUsageSummary: %+v", usageSum)
	}
	subUsage := usageSum["subagents"].(map[string]any)
	// child: 5000+2000=7000 in, 2000 cached, 400 out; grand: 3000 in, 0 cached, 100 out -> 10000 in, 2000 cached, 500 out
	if int(subUsage["inputTokens"].(float64)) != 10000 || int(subUsage["cachedInputTokens"].(float64)) != 2000 || int(subUsage["outputTokens"].(float64)) != 500 {
		t.Fatalf("unexpected subagent token rollup: %+v", subUsage)
	}
	costEst := rootSummary["costEstimate"].(map[string]any)
	if costEst["includesSubagents"] != true || costEst["subagentAmount"].(float64) <= 0 || costEst["selfAmount"].(float64) <= 0 {
		t.Fatalf("unexpected root costEstimate with subagents: %+v", costEst)
	}

	// Sidebar root list directly includes subagent cost/usage rollup.
	rootList := f.call("GET", "/v1/antigravity/conversations", nil)["data"].([]any)
	if len(rootList) != 1 {
		t.Fatalf("expected 1 root conversation, got %d", len(rootList))
	}
	listedRoot := rootList[0].(map[string]any)
	listedRootCost := listedRoot["costEstimate"].(map[string]any)
	if listedRootCost["includesSubagents"] != true || listedRootCost["subagentAmount"].(float64) <= 0 || listedRootCost["selfAmount"].(float64) <= 0 {
		t.Fatalf("listed root missing subagent cost rollup: %+v", listedRootCost)
	}
	if listedRoot["tokenUsageSummary"].(map[string]any)["includesSubagents"] != true {
		t.Fatalf("listed root missing tokenUsageSummary rollup: %+v", listedRoot["tokenUsageSummary"])
	}

	// Sidebar view=children for root returns depth-1 child; for child returns depth-2 grandchild.
	// Both directly include projected tokenUsage, costEstimate, and tokenUsageSummary.
	rootChildren := f.call("GET", "/v1/antigravity/conversations?view=children&parentThreadId="+sessID, nil)
	list := rootChildren["data"].([]any)
	if len(list) != 1 {
		t.Fatalf("expected 1 direct child, got %d: %+v", len(list), list)
	}
	childItem := list[0].(map[string]any)
	if childItem["threadId"] != childThreadID || childItem["subpath"] != "subagent/"+childNative ||
		childItem["title"] != "子 Agent · Batch 1 Auditor" || childItem["status"] != "completed" ||
		int(childItem["childCount"].(float64)) != 1 {
		t.Fatalf("unexpected depth-1 child item: %+v", childItem)
	}
	childListUsage := childItem["tokenUsage"].(map[string]any)
	childListCost := childItem["costEstimate"].(map[string]any)
	if int(childListUsage["inputTokens"].(float64)) != 7000 || int(childListUsage["cachedInputTokens"].(float64)) != 2000 ||
		int(childListUsage["outputTokens"].(float64)) != 400 || childListCost["amount"].(float64) <= 0 ||
		childItem["tokenUsageSummary"].(map[string]any)["scope"] != "antigravity_subagent" {
		t.Fatalf("depth-1 child list item missing projected usage/cost: %+v", childItem)
	}
	nestedChildren := f.call("GET", "/v1/antigravity/conversations?view=children&parentThreadId="+childThreadID, nil)
	nestedList := nestedChildren["data"].([]any)
	if len(nestedList) != 1 || nestedList[0].(map[string]any)["threadId"] != grandThreadID {
		t.Fatalf("expected depth-2 grandchild %s, got %+v", grandThreadID, nestedList)
	}
	grandItem := nestedList[0].(map[string]any)
	if grandItem["costEstimate"].(map[string]any)["amount"].(float64) <= 0 ||
		int(grandItem["tokenUsage"].(map[string]any)["inputTokens"].(float64)) != 3000 {
		t.Fatalf("depth-2 grandchild list item missing projected usage/cost: %+v", grandItem)
	}

	// Direct child conversation summary and history endpoint.
	childDetail := f.call("GET", "/v1/antigravity/conversations/"+childThreadID, nil)
	if childDetail["parentThreadId"] != sessID || childDetail["costEstimate"].(map[string]any)["amount"].(float64) <= 0 {
		t.Fatalf("unexpected child detail: %+v", childDetail)
	}
	hist := f.call("GET", "/v1/antigravity/sessions/"+sessID+"/history?subpath=subagent/"+childNative+"&view=transcript&before=0", nil)
	if len(hist["data"].([]any)) != 3 {
		t.Fatalf("expected 3 subagent history events, got %+v", hist)
	}

	// CLI / views integration: root lists children, child reads prose & tools, timeline has lanes.
	vs := views.New(f.server.pool)
	rootView, err := vs.ReadConversationMessages(ctx, "", sessID, views.MessagesOptions{Tools: true})
	if err != nil || rootView.Status != 200 {
		t.Fatalf("root CLI view: %v %+v", err, rootView)
	}
	rootViewRaw, _ := json.Marshal(rootView.Body)
	if !strings.Contains(string(rootViewRaw), childThreadID) {
		t.Fatalf("root CLI view missing child %s: %s", childThreadID, rootViewRaw)
	}
	childView, err := vs.ReadConversationMessages(ctx, "", childThreadID, views.MessagesOptions{Tools: true})
	if err != nil || childView.Status != 200 {
		t.Fatalf("child CLI view: %v %+v", err, childView)
	}
	childViewRaw, _ := json.Marshal(childView.Body)
	if !strings.Contains(string(childViewRaw), "Batch 1 done.") || !strings.Contains(string(childViewRaw), "run_command") {
		t.Fatalf("child CLI view missing expected content: %s", childViewRaw)
	}
	childProse, err := vs.ReadConversationMessages(ctx, "", childThreadID, views.MessagesOptions{Tools: false})
	if err != nil || childProse.Status != 200 {
		t.Fatalf("child prose CLI view: %v %+v", err, childProse)
	}
	if !strings.Contains(fmt.Sprint(childProse.Body), "Batch 1 done.") {
		t.Fatalf("child prose view missing assistant text: %+v", childProse.Body)
	}
	tl, err := vs.GetAntigravityTimeline(ctx, sessID)
	if err != nil || tl.Status != 200 {
		t.Fatalf("timeline: %v %+v", err, tl)
	}
	tlRaw, _ := json.Marshal(tl.Body)
	if !strings.Contains(string(tlRaw), childThreadID) || !strings.Contains(string(tlRaw), grandThreadID) {
		t.Fatalf("timeline missing subagent lanes: %s", tlRaw)
	}
}

func TestAntigravityUsageProjectionRebuildAndInvalidation(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.server.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	acct, sessID, turn1 := uuidClaude(), uuidClaude(), uuidClaude()
	rootNative, childNative := uuidClaude(), uuidClaude()
	exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,configured,enabled) VALUES($1,$2,'Proj','google',true,true)", acct, f.nodeID)
	exec("INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title,model) VALUES($1,'',$2,$3,'/proj','Projection Test','gemini-4-neon-xhigh')", sessID, f.nodeID, acct)
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest) VALUES($1,$2,$3,$4,'rt','')", turn1, sessID, f.nodeID, acct)
	exec("UPDATE mira_agy_sessions SET active_turn=$2 WHERE id=$1", sessID, turn1)

	nodeHeaders := map[string]string{"Authorization": "Bearer " + f.token}
	shaHex := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	manifestHex := func(raw []byte) string { return shaHex(shaHex(string(raw)) + "\n") }

	// 1. Write-through populates projection rows via normal storage APIs, including NUL-bearing tool output.
	if st, b := f.request("POST", "/v1/antigravity/storage/"+turn1+"/events/"+uuidClaude(),
		`{"type":"user","text":"hello","model":"gemini-4-neon-xhigh"}`, nodeHeaders); st != 200 {
		t.Fatalf("user event: %d %s", st, b)
	}
	if st, b := f.request("POST", "/v1/antigravity/storage/"+turn1+"/events/"+uuidClaude(),
		`{"type":"acp","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","rawOutput":"a\u0000b"}}`, nodeHeaders); st != 200 {
		t.Fatalf("nul tool event: %d %s", st, b)
	}
	// gemini-4-neon: 10000*3000 + 2000*15000 = 60_000_000 nanodollars = $0.06
	if st, b := f.request("POST", "/v1/antigravity/storage/"+turn1+"/events/"+uuidClaude(),
		`{"type":"result","model":"gemini-4-neon-xhigh","result":{"stopReason":"end_turn","usage":{"inputTokens":10000,"outputTokens":2000}}}`, nodeHeaders); st != 200 {
		t.Fatalf("result event: %d %s", st, b)
	}
	// Subagent: gemini-4-neon: 5000*3000 + 1000*15000 = 30_000_000 nanodollars = $0.03
	subBatch, _ := json.Marshal(map[string]any{
		"rootNativeId": rootNative,
		"subagents": []map[string]any{{
			"nativeId": childNative, "parentNativeId": rootNative, "role": "Helper", "typeName": "research",
			"model": "gemini-4-neon-xhigh", "status": "running",
			"events": []map[string]any{{
				"stepIndex": 0, "status": "DONE",
				"payload": map[string]any{"step_index": 0, "type": "PLANNER_RESPONSE", "model": "gemini-4-neon-xhigh", "input_tokens": 5000, "output_tokens": 1000},
			}},
		}},
	})
	if st, b := f.request("POST", "/v1/antigravity/storage/"+turn1+"/subagents", string(subBatch), nodeHeaders); st != 200 {
		t.Fatalf("subagents: %d %s", st, b)
	}
	wire := []byte("cp")
	if st, b := f.request("PUT", "/v1/antigravity/storage/"+turn1+"/parts/0", string(wire), nodeHeaders); st != 200 {
		t.Fatalf("part: %d %s", st, b)
	}
	finBody, _ := json.Marshal(map[string]any{
		"nativeId": rootNative, "version": "1.5.25", "chunks": 1, "bytes": len(wire),
		"hash": manifestHex(wire), "format": agyFormatZstdV2, "contentSha256": shaHex("packed"),
	})
	if st, b := f.request("POST", "/v1/antigravity/storage/"+turn1+"/finish", string(finBody), nodeHeaders); st != 200 {
		t.Fatalf("finish: %d %s", st, b)
	}

	childThreadID := agySubagentThreadID(sessID, childNative)

	// Verify both projection tables were populated by write-through BEFORE any read.
	var sessRev, subRev string
	var sessUpdatedAt, subUpdatedAt time.Time
	if err := f.server.pool.QueryRow(ctx, `SELECT pricing_revision,updated_at FROM mira_agy_session_usage WHERE session_id=$1`, sessID).Scan(&sessRev, &sessUpdatedAt); err != nil {
		t.Fatalf("missing session projection after write-through: %v", err)
	}
	if err := f.server.pool.QueryRow(ctx, `SELECT pricing_revision,updated_at FROM mira_agy_subagent_usage WHERE thread_id=$1`, childThreadID).Scan(&subRev, &subUpdatedAt); err != nil {
		t.Fatalf("missing subagent projection after write-through: %v", err)
	}
	if sessRev != agyUsageProjectionRevision || subRev != agyUsageProjectionRevision {
		t.Fatalf("unexpected pricing revisions: sess=%q sub=%q want=%q", sessRev, subRev, agyUsageProjectionRevision)
	}

	assertAmounts := func(wantRoot, wantChild float64) {
		t.Helper()
		list := f.call("GET", "/v1/antigravity/conversations", nil)["data"].([]any)
		var root map[string]any
		for _, item := range list {
			m := item.(map[string]any)
			if m["sessionId"] == sessID {
				root = m
			}
		}
		if root == nil {
			t.Fatalf("session %s missing from list", sessID)
		}
		gotRoot := root["costEstimate"].(map[string]any)["amount"].(float64)
		if math.Abs(gotRoot-wantRoot) > 1e-9 {
			t.Fatalf("root list cost = %v, want %v (full=%+v)", gotRoot, wantRoot, root["costEstimate"])
		}
		children := f.call("GET", "/v1/antigravity/conversations?view=children&parentThreadId="+sessID, nil)["data"].([]any)
		if len(children) != 1 {
			t.Fatalf("expected 1 child, got %d", len(children))
		}
		gotChild := children[0].(map[string]any)["costEstimate"].(map[string]any)["amount"].(float64)
		if math.Abs(gotChild-wantChild) > 1e-9 {
			t.Fatalf("child list cost = %v, want %v", gotChild, wantChild)
		}
	}

	// 2. Fresh reads hit the cached projection without rewriting updated_at.
	assertAmounts(0.09, 0.03)
	var afterHitSessAt, afterHitSubAt time.Time
	if err := f.server.pool.QueryRow(ctx, `SELECT updated_at FROM mira_agy_session_usage WHERE session_id=$1`, sessID).Scan(&afterHitSessAt); err != nil {
		t.Fatal(err)
	}
	if err := f.server.pool.QueryRow(ctx, `SELECT updated_at FROM mira_agy_subagent_usage WHERE thread_id=$1`, childThreadID).Scan(&afterHitSubAt); err != nil {
		t.Fatal(err)
	}
	if !afterHitSessAt.Equal(sessUpdatedAt) || !afterHitSubAt.Equal(subUpdatedAt) {
		t.Fatalf("cache hit unexpectedly rewrote projection rows")
	}

	// 3. Non-usage streaming prose events do not invalidate mira_agy_session_usage.
	exec(`INSERT INTO mira_agy_events(session_id,seq,turn_id,event_id,payload,digest) VALUES($1,99,$2,$3,'{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"stream"}}}','')`, sessID, turn1, uuidClaude())
	assertAmounts(0.09, 0.03)
	var afterProseAt time.Time
	if err := f.server.pool.QueryRow(ctx, `SELECT updated_at FROM mira_agy_session_usage WHERE session_id=$1`, sessID).Scan(&afterProseAt); err != nil {
		t.Fatal(err)
	}
	if !afterProseAt.Equal(sessUpdatedAt) {
		t.Fatalf("streaming prose event unnecessarily invalidated session usage projection")
	}

	// 4. Clearing projection tables triggers transparent self-heal on next list read.
	exec(`DELETE FROM mira_agy_session_usage`)
	exec(`DELETE FROM mira_agy_subagent_usage`)
	assertAmounts(0.09, 0.03)
	var rebuiltSess, rebuiltSub int
	if err := f.server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_agy_session_usage WHERE session_id=$1`, sessID).Scan(&rebuiltSess); err != nil {
		t.Fatal(err)
	}
	if err := f.server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_agy_subagent_usage WHERE thread_id=$1`, childThreadID).Scan(&rebuiltSub); err != nil {
		t.Fatal(err)
	}
	if rebuiltSess != 1 || rebuiltSub != 1 {
		t.Fatalf("expected both projections rebuilt on read, got sess=%d sub=%d", rebuiltSess, rebuiltSub)
	}

	// 5. Stale pricing_revision triggers recomputation and overwrites bogus cached payload.
	exec(`UPDATE mira_agy_session_usage SET pricing_revision='stale', payload='{}'::jsonb WHERE session_id=$1`, sessID)
	exec(`UPDATE mira_agy_subagent_usage SET pricing_revision='stale', payload='{}'::jsonb WHERE thread_id=$1`, childThreadID)
	assertAmounts(0.09, 0.03)
	if err := f.server.pool.QueryRow(ctx, `SELECT pricing_revision FROM mira_agy_session_usage WHERE session_id=$1`, sessID).Scan(&sessRev); err != nil || sessRev != agyUsageProjectionRevision {
		t.Fatalf("session pricing_revision not refreshed: %q err=%v", sessRev, err)
	}
	if err := f.server.pool.QueryRow(ctx, `SELECT pricing_revision FROM mira_agy_subagent_usage WHERE thread_id=$1`, childThreadID).Scan(&subRev); err != nil || subRev != agyUsageProjectionRevision {
		t.Fatalf("subagent pricing_revision not refreshed: %q err=%v", subRev, err)
	}

	// 6. Direct SQL event write (simulating rolled-back server) invalidates session projection automatically.
	// Add +10000 input tokens on gemini-4-neon = +$0.03 => root becomes $0.12.
	exec(`INSERT INTO mira_agy_events(session_id,seq,turn_id,event_id,payload,digest) VALUES($1,100,$2,$3,'{"type":"result","model":"gemini-4-neon-xhigh","result":{"stopReason":"end_turn","usage":{"inputTokens":10000,"outputTokens":0}}}','')`, sessID, turn1, uuidClaude())
	assertAmounts(0.12, 0.03)

	// 7. In-place subagent event update invalidates both subagent and parent session projections.
	// Change subagent step 0 from 5000 in / 1000 out ($0.03) to 15000 in / 1000 out ($0.06) => root becomes $0.15.
	exec(`UPDATE mira_agy_subagent_events SET payload='{"step_index":0,"type":"PLANNER_RESPONSE","model":"gemini-4-neon-xhigh","input_tokens":15000,"output_tokens":1000}'::json, updated_at=updated_at+interval '1 second' WHERE thread_id=$1 AND step_index=0`, childThreadID)
	assertAmounts(0.15, 0.06)

	// 8. Fork write-through sets scope="fork" in mira_agy_session_usage immediately, visible in list.
	forkReq := uuidClaude()
	f.call("POST", "/v1/antigravity/sessions/"+sessID+"/fork", map[string]any{"requestId": forkReq, "lastTurnId": turn1})
	var forkFlag bool
	if err := f.server.pool.QueryRow(ctx, `SELECT forked FROM mira_agy_session_usage WHERE session_id=$1`, forkReq).Scan(&forkFlag); err != nil || !forkFlag {
		t.Fatalf("fork write-through missing in mira_agy_session_usage: forked=%v err=%v", forkFlag, err)
	}
	forkList := f.call("GET", "/v1/antigravity/conversations", nil)["data"].([]any)
	var foundFork map[string]any
	for _, item := range forkList {
		m := item.(map[string]any)
		if m["sessionId"] == forkReq {
			foundFork = m
		}
	}
	if foundFork == nil || foundFork["costEstimate"].(map[string]any)["scope"] != "fork" || foundFork["costEstimate"].(map[string]any)["amount"] != nil {
		t.Fatalf("forked session list entry unexpected: %+v", foundFork)
	}
}
