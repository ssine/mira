package miraserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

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
