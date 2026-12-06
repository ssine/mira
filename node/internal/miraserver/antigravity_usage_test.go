package miraserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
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
