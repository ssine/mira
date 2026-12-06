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
