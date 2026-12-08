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
	"testing"
	"time"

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

	// 4. Conversation summary includes costEstimate and tokenUsage.
	conv := f.call("GET", "/v1/antigravity/conversations/"+id, nil)
	rawSummary, _ := json.Marshal(conv)
	if conv["costEstimate"] == nil || conv["tokenUsage"] == nil {
		t.Fatalf("conversation summary missing usage/cost: %s", rawSummary)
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
}
