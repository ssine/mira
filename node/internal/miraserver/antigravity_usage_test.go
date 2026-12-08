package miraserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Read a previous sample through the public routes before and after a new login.
func TestAntigravityPlanHistoryAndLoginIsolation(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	id := uuidClaude()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.server.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,configured)VALUES($1,$2,'Google','google',true)", id, f.nodeID)
	path := "/v1/antigravity/accounts/" + id
	usage := map[string]any{"available": true, "loginId": "login-one", "windows": []any{map[string]any{"id": "3p-5h", "name": "Five hour", "window": "5h", "group": "Claude and GPT models", "remaining": 0, "resetsAt": nil, "extra": "private-fixture"}}}
	if _, err := googleUsageResult(usage, "other-login"); err == nil {
		t.Fatal("accepted usage from another login")
	}
	value, err := googleUsageResult(usage, "login-one")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(value)
	if strings.Contains(string(raw), "private-fixture") || strings.Contains(string(raw), "login-one") {
		t.Fatal("non-quota fields persisted")
	}
	at := time.Now()
	exec("INSERT INTO mira_agy_account_usage_samples(node_account_id,credential_revision,sample_slot,sampled_at,status,usage) VALUES($1,1,1,$2,'ok',$3)", id, at, raw)
	// Legacy/offline Nodes use the stored result, with an explicit stale marker.
	response := f.call("GET", path+"/usage", nil)
	if response["stale"] != true || !strings.Contains(response["message"].(string), "Upgrade") {
		t.Fatal("missing old-Node fallback", response)
	}
	history := func() map[string]any { return f.call("GET", path+"/usage-history?window=3p-5h&range=24h", nil) }
	h := history()
	point := h["points"].([]any)[0].(map[string]any)
	if point["remaining"] != float64(0) || point["resetsAt"] != nil || h["window"] != "3p-5h" {
		t.Fatal("quota history", h)
	}
	if h["windows"].(map[string]any)["3p-5h"] == nil {
		t.Fatal("window catalog missing")
	}
	exec("UPDATE mira_agy_accounts SET credential_revision=2,login_session='login-two' WHERE node_account_id=$1", id)
	if h = history(); len(h["points"].([]any)) != 0 {
		t.Fatal("old login history leaked")
	}
	if status, _ := f.request("GET", path+"/usage", nil, nil); status != 409 {
		t.Fatal("old login stale result returned", status)
	}
	exec("UPDATE mira_agy_accounts SET auth_type='api_key' WHERE node_account_id=$1", id)
	if status, _ := f.request("GET", path+"/usage-history", nil, nil); status != 409 {
		t.Fatal("API key quota history", status)
	}
}

func TestAntigravityPlanUsageSamplerActivityAndIdle(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.server.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"antigravityUsageV1":true}' WHERE node_id=$1`, f.nodeID)
	dialer := websocket.Dialer{Subprotocols: []string{"mira-node-v1", "auth." + base64.RawURLEncoding.EncodeToString([]byte(f.token))}}
	ws, _, err := dialer.Dial("ws"+strings.TrimPrefix(f.endpoint, "http")+"/v1/nodes/"+f.nodeID+"/connect", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	var usageReads atomic.Int32
	var writes sync.Mutex
	go func() {
		for {
			var message map[string]any
			if ws.ReadJSON(&message) != nil {
				return
			}
			if message["type"] != "request" || message["capability"] != agyEngine {
				continue
			}
			params, _ := message["params"].(map[string]any)
			if params["action"] != "usage" {
				t.Errorf("unexpected Antigravity action: %v", params["action"])
				continue
			}
			usageReads.Add(1)
			result := map[string]any{
				"available": true,
				"loginId":   "login-agy",
				"windows": []any{map[string]any{
					"id": "gemini-weekly", "name": "Weekly", "window": "7d", "group": "Gemini",
					"remaining": 88, "resetsAt": time.Now().Add(48 * time.Hour).UnixMilli(),
				}},
			}
			writes.Lock()
			_ = ws.WriteJSON(map[string]any{"type": "response", "requestId": message["requestId"], "ok": true, "result": result})
			writes.Unlock()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var connected bool
		if f.server.channel.IsConnected(f.nodeID) {
			_ = f.server.pool.QueryRow(ctx, `SELECT COALESCE((channel_status->>'connected')::boolean,false) FROM codex_nodes WHERE node_id=$1`, f.nodeID).Scan(&connected)
		}
		if connected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Node did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}

	id := uuidClaude()
	exec(`INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,configured,enabled,credential_revision,login_session)
	 VALUES($1,$2,'AGY','google',true,true,1,'login-agy')`, id, f.nodeID)

	// Initial sample runs immediately.
	if err = f.server.samplePlanUsage(ctx, googlePlan); err != nil {
		t.Fatal(err)
	}
	if usageReads.Load() != 1 {
		t.Fatalf("initial Antigravity sample reads=%d, want 1", usageReads.Load())
	}

	// Idle account with a 10-minute-old sample skips both sampler and passive browser read.
	tenMinAgo := time.Now().Add(-10 * time.Minute)
	exec(`UPDATE mira_agy_account_usage_samples SET sampled_at=$2,sample_slot=$3 WHERE node_account_id=$1`, id, tenMinAgo, tenMinAgo.UnixMilli()/300000)
	f.server.planUsage.mu.Lock()
	f.server.planUsage.entries = nil
	f.server.planUsage.mu.Unlock()
	if err = f.server.samplePlanUsage(ctx, googlePlan); err != nil {
		t.Fatal(err)
	}
	passive := f.call("GET", "/v1/antigravity/accounts/"+id+"/usage", nil)
	if usageReads.Load() != 1 || passive["stale"] != false {
		t.Fatalf("idle Antigravity account triggered read: reads=%d passive=%#v", usageReads.Load(), passive)
	}

	// Recording an Antigravity event after the last sample triggers the 5-minute poll.
	sessionID, turnID, eventID := uuidClaude(), uuidClaude(), uuidClaude()
	exec(`INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title) VALUES($1,'',$2,$3,'/tmp','fixture')`, sessionID, f.nodeID, id)
	exec(`INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,status,created_at) VALUES($1,$2,$3,$4,'rt-1','','completed',$5)`, turnID, sessionID, f.nodeID, id, tenMinAgo.Add(-time.Minute))
	exec(`INSERT INTO mira_agy_events(session_id,seq,turn_id,event_id,payload,digest,created_at) VALUES($1,1,$2,$3,'{}','',$4)`, sessionID, turnID, eventID, time.Now().Add(-time.Minute))
	f.server.planUsage.mu.Lock()
	f.server.planUsage.entries = nil
	f.server.planUsage.mu.Unlock()
	if err = f.server.samplePlanUsage(ctx, googlePlan); err != nil {
		t.Fatal(err)
	}
	if usageReads.Load() != 2 {
		t.Fatalf("active Antigravity event did not trigger 5m sample: reads=%d", usageReads.Load())
	}

	// After 2 hours of inactivity the idle fallback triggers a sample automatically.
	overTwoHours := time.Now().Add(-2*time.Hour - time.Minute)
	exec(`DELETE FROM mira_agy_account_usage_samples WHERE node_account_id=$1 AND sampled_at < now()-interval '5 minutes'`, id)
	exec(`UPDATE mira_agy_account_usage_samples SET sampled_at=$2,sample_slot=$3 WHERE node_account_id=$1`, id, overTwoHours, overTwoHours.UnixMilli()/300000)
	exec(`UPDATE mira_agy_events SET created_at=$2 WHERE event_id=$1`, eventID, overTwoHours.Add(-time.Minute))
	f.server.planUsage.mu.Lock()
	f.server.planUsage.entries = nil
	f.server.planUsage.mu.Unlock()
	if err = f.server.samplePlanUsage(ctx, googlePlan); err != nil {
		t.Fatal(err)
	}
	if usageReads.Load() != 3 {
		t.Fatalf("2-hour idle fallback did not trigger Antigravity sample: reads=%d", usageReads.Load())
	}
}
