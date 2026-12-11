package miraserver

import (
	"context"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/ssine/mira/node/internal/miraserver/nodes"
	"github.com/ssine/mira/node/internal/miraserver/views"
)

func TestAccountDeletionPreservesHistoryAndLatestSettings(t *testing.T) {
	pool := accountTestDatabase(t)
	ctx := context.Background()
	id, _ := randomUUID()
	other, _ := randomUUID()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO codex_nodes(node_id,node_key,hostname,platform,architecture,node_mode,node_version,capabilities,codex_installations,approval_status,desired_app_server,reported_app_server)
 VALUES($1::uuid,$1::text,'delete-test','linux','amd64','linux','test','{"appServer":true,"codexAccountsV1":true}','[]','approved','{"running":false}','{"status":"stopped"}')`, id)
	for _, a := range []string{id, other} {
		exec(`INSERT INTO mira_codex_accounts(account_id,name) VALUES($1::uuid,$1::text)`, a)
		exec(`INSERT INTO mira_node_codex_accounts(node_account_id,node_id,account_id,is_default,desired,reported) VALUES($1,$2,$1,$3,'{"running":false}','{"status":"stopped"}')`, a, id, a == id)
	}
	op, _ := randomUUID()
	exec(`INSERT INTO codex_store_heads(store_id,version,history_floor) VALUES('delete-test',1,0)`)
	exec(`INSERT INTO codex_store_events(store_id,operation_id,event_seq,previous_event_seq,result_version,appended_item_count) VALUES('delete-test',$1,1,0,1,3)`, op)
	for _, thread := range []string{"root", "child", "other"} {
		binding := id
		if thread == "other" {
			binding = other
		}
		exec(`INSERT INTO codex_thread_projections(store_id,thread_id,active_generation,item_count,state,through_event_seq,parent_thread_id) VALUES('delete-test',$1,1,2,jsonb_build_object('metadata',jsonb_build_object('updated_at',$2::text)),1,$3)`, thread, map[string]string{"root": "2026-10-01T01:00:00Z", "child": "2026-10-03T01:00:00Z", "other": "2026-10-04T01:00:00Z"}[thread], map[string]any{"child": "root"}[thread])
		exec(`INSERT INTO mira_codex_thread_runtimes(store_id,thread_id,node_id,node_account_id) VALUES('delete-test',$1,$2,$3)`, thread, id, binding)
		exec(`INSERT INTO codex_thread_events(store_id,thread_id,generation,item_seq,event_format_version,payload,payload_sha256,operation_id) VALUES('delete-test',$1,1,1,1,'{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"model":"fixture","reasoning_effort":"high","service_tier":"priority"}}}','fixture',$2)`, thread, op)
	}
	// Upstream omits service_tier when it resets to Standard. A subsequent
	// turn_context carries no tier in this runtime and must not restore Fast.
	exec(`INSERT INTO codex_thread_events(store_id,thread_id,generation,item_seq,event_format_version,payload,payload_sha256,operation_id) VALUES('delete-test','root',1,2,1,'{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"model":"fixture","reasoning_effort":"medium"}}}','fixture',$1)`, op)
	settings, err := views.New(pool).LatestAccountSettings(ctx, id)
	if err != nil || settings["threadId"] != "root" || settings["serviceTier"] == nil || *settings["serviceTier"].(*string) != "default" {
		t.Fatalf("latest settings: %v %v", settings, err)
	}
	before, err := GetThreadHistory(ctx, pool, "delete-test", "root", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	service := nodes.New(pool, nodes.Options{})
	request := httptest.NewRequest("DELETE", "/", nil)
	exec(`UPDATE codex_nodes SET desired_app_server='{"running":true}',reported_app_server='{"status":"running"}' WHERE node_id=$1`, id)
	result, err := service.DeleteAccount(ctx, request, nil, id, id)
	if err != nil || result.Status != 409 {
		t.Fatalf("running deletion: %+v %v", result, err)
	}
	exec(`UPDATE codex_nodes SET desired_app_server='{"running":false}',reported_app_server='{"status":"stopped"}' WHERE node_id=$1`, id)
	for i := 0; i < 2; i++ {
		result, err = service.DeleteAccount(ctx, request, nil, id, id)
		if err != nil || result.Status != 200 {
			t.Fatalf("delete: %+v %v", result, err)
		}
	}
	node, err := service.Get(ctx, id, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = nodes.SelectAccount(node, ""); err == nil {
		t.Fatal("deleted default was selected")
	}
	if _, err = nodes.SelectAccount(node, id); err == nil {
		t.Fatal("deleted explicit account was selected")
	}
	if _, err = nodes.SelectAccount(node, other); err != nil {
		t.Fatal("unrelated account was removed", err)
	}
	desired, err := service.DesiredAccounts(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(desired) != 2 || desired[0]["enabled"] != false {
		t.Fatalf("default tombstone absent from desired state: %v", desired)
	}
	after, err := GetThreadHistory(ctx, pool, "delete-test", "root", nil, nil)
	if err != nil || !reflect.DeepEqual(before.Body, after.Body) {
		t.Fatalf("history changed: %v", err)
	}
	var count int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM mira_codex_thread_runtimes WHERE node_account_id=$1`, id).Scan(&count); err != nil || count != 2 {
		t.Fatalf("historical bindings changed: %d %v", count, err)
	}
}

func TestNativeAccountSoftDeletePreservesHistory(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	f.server.views = views.New(f.server.pool)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.server.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE codex_nodes SET capabilities = capabilities || '{"antigravityRuntimeV1":true,"accountEgressV1":true}'::jsonb WHERE node_id=$1`, f.nodeID)

	agyID, agySess, agyTurn := uuidClaude(), uuidClaude(), uuidClaude()
	exec(`INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,enabled,configured) VALUES($1,$2,'AGY-A','google',true,true)`, agyID, f.nodeID)
	exec(`INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title) VALUES($1,'',$2,$3,'/work','AGY history')`, agySess, f.nodeID, agyID)
	exec(`INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,status) VALUES($1,$2,$3,$4,'rt','','running')`, agyTurn, agySess, f.nodeID, agyID)

	// Cannot delete while enabled or while a turn is running.
	if status, body := f.request("DELETE", "/v1/antigravity/accounts/"+agyID, nil, nil); status != 409 {
		t.Fatalf("delete running AGY account = %d %s", status, body)
	}
	exec(`UPDATE mira_agy_turns SET status='completed' WHERE id=$1`, agyTurn)
	if status, body := f.request("DELETE", "/v1/antigravity/accounts/"+agyID, nil, nil); status != 409 {
		t.Fatalf("delete enabled AGY account = %d %s", status, body)
	}
	if status, body := f.request("PATCH", "/v1/antigravity/accounts/"+agyID, map[string]any{"enabled": false}, nil); status != 200 {
		t.Fatalf("disable AGY account = %d %s", status, body)
	}
	for i := 0; i < 2; i++ {
		if status, body := f.request("DELETE", "/v1/antigravity/accounts/"+agyID, nil, nil); status != 200 {
			t.Fatalf("delete AGY account (attempt %d) = %d %s", i+1, status, body)
		}
	}
	if status, body := f.request("PATCH", "/v1/antigravity/accounts/"+agyID, map[string]any{"enabled": true}, nil); status != 409 {
		t.Fatalf("re-enable deleted AGY account = %d %s", status, body)
	}
	if status, body := f.request("POST", "/v1/accounts/antigravity/"+agyID+"/egress", map[string]any{"type": "http", "server": "127.0.0.1", "port": 8080, "profile": "google"}, nil); status != 409 {
		t.Fatalf("egress on deleted AGY account = %d %s", status, body)
	}
	if status, body := f.request("POST", "/v1/antigravity/sessions", map[string]any{"requestId": uuidClaude(), "nodeId": f.nodeID, "nodeAccountId": agyID, "cwd": "/work"}, nil); status != 409 {
		t.Fatalf("new session on deleted AGY account = %d %s", status, body)
	}
	if status, body := f.request("GET", "/v1/antigravity/conversations/"+agySess, nil, nil); status != 200 {
		t.Fatalf("read historical AGY session = %d %s", status, body)
	}

	claudeID, claudeSess, claudeTurn := uuidClaude(), uuidClaude(), uuidClaude()
	exec(`INSERT INTO mira_claude_accounts(node_account_id,node_id,name,auth_type,enabled,configured) VALUES($1,$2,'Claude-A','subscription',true,true)`, claudeID, f.nodeID)
	exec(`INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd,title,node_account_id,active_turn) VALUES($1,$2,$3,'/work','Claude history',$4,$5)`, claudeSess, uuidClaude(), f.nodeID, claudeID, claudeTurn)

	if status, body := f.request("DELETE", "/v1/claude/accounts/"+claudeID, nil, nil); status != 409 {
		t.Fatalf("delete active Claude account = %d %s", status, body)
	}
	exec(`UPDATE mira_claude_sessions SET active_turn=NULL WHERE session_id=$1`, claudeSess)
	if status, body := f.request("DELETE", "/v1/claude/accounts/"+claudeID, nil, nil); status != 409 {
		t.Fatalf("delete enabled Claude account = %d %s", status, body)
	}
	if status, body := f.request("PATCH", "/v1/claude/accounts/"+claudeID, map[string]any{"enabled": false}, nil); status != 200 {
		t.Fatalf("disable Claude account = %d %s", status, body)
	}
	for i := 0; i < 2; i++ {
		if status, body := f.request("DELETE", "/v1/claude/accounts/"+claudeID, nil, nil); status != 200 {
			t.Fatalf("delete Claude account (attempt %d) = %d %s", i+1, status, body)
		}
	}
	if status, body := f.request("PATCH", "/v1/claude/accounts/"+claudeID, map[string]any{"enabled": true}, nil); status != 409 {
		t.Fatalf("re-enable deleted Claude account = %d %s", status, body)
	}
	if status, body := f.request("POST", "/v1/accounts/claude/"+claudeID+"/egress", map[string]any{"type": "http", "server": "127.0.0.1", "port": 8080, "profile": "claude"}, nil); status != 409 {
		t.Fatalf("egress on deleted Claude account = %d %s", status, body)
	}
	if status, body := f.request("POST", "/v1/claude/sessions", map[string]any{"requestId": uuidClaude(), "nodeId": f.nodeID, "cwd": "/work", "nodeAccountId": claudeID}, nil); status != 409 {
		t.Fatalf("new session on deleted Claude account = %d %s", status, body)
	}
	if status, body := f.request("GET", "/v1/claude/conversations/"+claudeSess, nil, nil); status != 200 {
		t.Fatalf("read historical Claude session = %d %s", status, body)
	}

	node, err := f.server.nodes.Get(ctx, f.nodeID, false)
	if err != nil || node == nil {
		t.Fatalf("get node: %v", err)
	}
	if len(node.AntigravityAccounts) != 1 || node.AntigravityAccounts[0]["deletedAt"] == nil {
		t.Fatalf("AGY deletedAt missing from node payload: %#v", node.AntigravityAccounts)
	}
	if len(node.ClaudeAccounts) != 1 || node.ClaudeAccounts[0]["deletedAt"] == nil {
		t.Fatalf("Claude deletedAt missing from node payload: %#v", node.ClaudeAccounts)
	}
	beat, err := f.server.nodes.Heartbeat(ctx, f.nodeID, map[string]any{"reportedAppServer": map[string]any{"status": "stopped"}})
	if err != nil || beat.Status != 200 {
		t.Fatalf("heartbeat: %#v %v", beat, err)
	}
	body := beat.Body.(map[string]any)
	if labels, _ := body["claudeAccounts"].([]map[string]any); len(labels) != 0 {
		t.Fatalf("deleted Claude account leaked to launcher labels: %#v", labels)
	}
	if labels, _ := body["antigravityAccounts"].([]map[string]any); len(labels) != 0 {
		t.Fatalf("deleted AGY account leaked to launcher labels: %#v", labels)
	}
	var auditCount int
	if err = f.server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_audit_events WHERE action IN ('antigravity_account.deleted','claude_account.deleted') AND target_node_id=$1`, f.nodeID).Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatalf("audit count = %d, err = %v", auditCount, err)
	}
}
