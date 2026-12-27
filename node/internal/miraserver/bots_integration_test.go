package miraserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

func botInput(f *claudeFixture) map[string]any {
	return map[string]any{"requestId": uuidClaude(), "name": "Office", "slug": "office", "cwd": "/work",
		"defaultAgent": agentPresetTarget{Engine: "claude", NodeID: f.nodeID},
		"contextFiles": []string{"MEMORY.md"}, "instructions": "private bot instructions"}
}
func botCLI(f *claudeFixture, method, path string, in any, want int) map[string]any {
	f.t.Helper()
	status, raw := f.request(method, "/v1/bots"+path, in, map[string]string{"Cookie": "", "X-Mira-CSRF": "", "Authorization": "Bearer " + f.token, "X-Mira-Client-Type": "cli"})
	if status != want {
		f.t.Fatalf("%s %s got %d want %d: %s", method, path, status, want, raw)
	}
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		f.t.Fatal(err)
	}
	return result
}

func TestBotsCRUD(t *testing.T) {
	f := newClaudeFixture(t)
	in := botInput(f)
	if status, _ := f.request("POST", "/v1/bots", in, map[string]string{"X-Mira-CSRF": ""}); status != 403 {
		t.Fatal(status)
	}
	b := botCLI(f, "POST", "", in, 200)
	if b["revision"] != float64(1) || b["updatedSource"] != "cli" {
		t.Fatal(b)
	}
	if !reflect.DeepEqual(b, botCLI(f, "POST", "", in, 200)) {
		t.Fatal("unstable create receipt")
	}
	id := b["id"].(string)
	if got := f.call("GET", "/v1/bots/"+id, nil); !reflect.DeepEqual(got, b) {
		t.Fatal(got)
	}
	in["name"] = "changed"
	botCLI(f, "POST", "", in, 409)
	in["requestId"] = uuidClaude()
	botCLI(f, "POST", "", in, 409)
	patch := map[string]any{"requestId": uuidClaude(), "expectedRevision": 1, "name": "Revised", "pinned": true, "defaultAgent": map[string]any{"model": "custom", "effort": "high", "fast": true}}
	updated := f.call("PATCH", "/v1/bots/office", patch)
	if updated["revision"] != float64(2) || updated["updatedSource"] != "admin_web" || object(updated["defaultAgent"])["engine"] != "claude" {
		t.Fatal(updated)
	}
	if !reflect.DeepEqual(updated, f.call("PATCH", "/v1/bots/office", patch)) {
		t.Fatal("unstable patch")
	}
	patch["requestId"] = uuidClaude()
	botCLI(f, "PATCH", "/office", patch, 409)
	switched := botCLI(f, "PATCH", "/office", map[string]any{"requestId": uuidClaude(), "expectedRevision": 2, "defaultAgent": map[string]any{"engine": "codex"}}, 200)
	if ag := object(switched["defaultAgent"]); ag["engine"] != "codex" || ag["model"] != nil || ag["effort"] != nil || ag["fast"] != nil || ag["nodeAccountId"] != "" {
		t.Fatalf("engine switch leaked old agent fields: %v", ag)
	}
	switchedBack := botCLI(f, "PATCH", "/office", map[string]any{"requestId": uuidClaude(), "expectedRevision": 3, "defaultAgent": map[string]any{"engine": "claude"}}, 200)
	if switchedBack["revision"] != float64(4) {
		t.Fatal(switchedBack)
	}
	var count int
	if err := f.server.pool.QueryRow(context.Background(), `SELECT count(*) FROM mira_audit_events WHERE action LIKE 'bot.%' AND metadata::text NOT LIKE '%private bot%'`).Scan(&count); err != nil || count != 4 {
		t.Fatal(count, err)
	}
	if st, _ := f.request("GET", "/v1/bots", nil, map[string]string{"Cookie": ""}); st != 401 {
		t.Fatal(st)
	}
	for _, bad := range []map[string]any{{"slug": "self"}, {"slug": "bad slug"}, {"views": []any{map[string]any{"name": "test", "kind": "url", "url": "javascript:alert(1)"}}}, {"cwd": "relative"}, {"unknown": true}} {
		bad["requestId"], bad["expectedRevision"] = uuidClaude(), 4
		botCLI(f, "PATCH", "/office", bad, 400)
	}
	view := map[string]any{"requestId": uuidClaude(), "kind": "file", "name": "report", "nodeId": f.nodeID, "path": "/work/report.html"}
	added := botCLI(f, "POST", "/office/views", view, 200)
	if len(added["views"].([]any)) != 1 {
		t.Fatal(added)
	}
	views := f.call("GET", "/v1/bots/office/views", nil)["data"].([]any)
	if !reflect.DeepEqual(views, added["views"]) {
		t.Fatal(views)
	}
	botCLI(f, "DELETE", "/office/views", map[string]any{"requestId": uuidClaude(), "id": object(views[0])["id"]}, 200)
	botCLI(f, "PUT", "/office/views", map[string]any{"requestId": uuidClaude(), "views": views, "expectedRevision": 6}, 200)
	botCLI(f, "PATCH", "/office", map[string]any{"requestId": uuidClaude(), "status": "archived"}, 200)
	if len(f.call("GET", "/v1/bots", nil)["data"].([]any)) != 0 || len(botCLI(f, "GET", "?includeArchived=1", nil, 200)["data"].([]any)) != 1 {
		t.Fatal("archive filter")
	}
	botCLI(f, "POST", "/office/conversations", map[string]any{"requestId": uuidClaude(), "message": "hello"}, 409)
	botCLI(f, "PATCH", "/office", map[string]any{"requestId": uuidClaude(), "status": "paused"}, 200)
	botCLI(f, "PATCH", "/office", map[string]any{"requestId": uuidClaude(), "status": "active"}, 200)
}

func TestBotsFirstTurnAndCallback(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	caller, acct := uuidClaude(), uuidClaude()
	h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$1,$2,'/work')", caller, f.nodeID)
	h.exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"antigravityRuntimeV1":true}' WHERE node_id=$1`, f.nodeID)
	h.exec(`INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,configured) VALUES($1,$2,'test','api_key',true)`, acct, f.nodeID)
	botCLI(f, "GET", "/self?sourceId="+caller, nil, 404)
	if prompt, err := f.server.withPrompt(ctx, caller, "base"); err != nil || prompt != "base" {
		t.Fatal(prompt, err)
	}
	turns := f.collabNode()
	stop := f.server.startCollaboration(ctx)
	defer stop()
	receive := func() map[string]any {
		t.Helper()
		select {
		case turn := <-turns:
			return turn
		case <-time.After(7 * time.Second):
			t.Fatalf("no turn: %v", botCLI(f, "GET", "/office/conversations", nil, 200))
			return nil
		}
	}
	in := botInput(f)
	h.exec("INSERT INTO mira_prompt_templates(id,name,prompt) VALUES($1,'research','use {{cwd}}')", uuidClaude())
	in["templateId"] = "research"
	bot := botCLI(f, "POST", "", in, 200)
	for i, engine := range []string{"claude", "antigravity"} {
		req := map[string]any{"requestId": uuidClaude(), "message": "test"}
		role := "home"
		if i == 1 {
			botCLI(f, "PATCH", "/office", map[string]any{"requestId": uuidClaude(), "expectedRevision": 1,
				"defaultAgent": agentPresetTarget{NodeID: f.nodeID, Engine: engine, NodeAccountID: acct}}, 200)
			role = "side"
			req["role"], req["sourceId"], req["notify"] = role, caller, true
		}
		r := botCLI(f, "POST", "/office/conversations", req, 200)
		if r["sourceId"] != nil || r["requestId"] != req["requestId"] || r["kind"] != "create" {
			t.Fatal(r)
		}
		first := receive()
		id, _ := first["sessionId"].(string)
		if engine == "antigravity" {
			id = first["session"].(string)
		}
		v := botCLI(f, "GET", "/self?sourceId="+id, nil, 200)
		if v["botId"] != bot["id"] || v["role"] != role || v["engine"] != engine || v["conversationId"] != id {
			t.Fatal(v)
		}
		if !reflect.DeepEqual(r, botCLI(f, "POST", "/office/conversations", req, 200)) {
			t.Fatal("chat replay")
		}
		prompt := fmt.Sprint(first["instructions"])
		for _, needle := range []string{"MIRA_BOT_CONTEXT_V1_BEGIN", "MEMORY.md", "private bot instructions", "use /work"} {
			if strings.Count(prompt, needle) != 1 {
				t.Fatalf("missing/duplicated %s in %s", needle, prompt)
			}
		}
		var root string
		if err := f.server.pool.QueryRow(ctx, "SELECT root_id::text FROM mira_collaboration_requests WHERE id=$1 AND source_id IS NULL AND target_id=$2", r["requestId"], id).Scan(&root); err != nil || root != id {
			t.Fatal(root, err)
		}
		if engine == "claude" {
			resumed := botCLI(f, "POST", "/office/conversations", map[string]any{"requestId": uuidClaude(), "message": "next"}, 200)
			if resumed["kind"] != "send" || resumed["targetId"] != id {
				t.Fatal(resumed)
			}
		} else {
			h.exec("UPDATE mira_agy_turns SET status='completed' WHERE id=$1", req["requestId"])
			h.exec("UPDATE mira_agy_sessions SET active_turn=NULL WHERE id=$1", id)
			callback := receive()
			if callback["sessionId"] != caller || !strings.Contains(fmt.Sprint(callback["text"]), id) {
				t.Fatal(callback)
			}
			h.exec("UPDATE mira_agy_sessions SET archived=true WHERE id=$1", id)
			if len(botCLI(f, "GET", "/office/conversations", nil, 200)["data"].([]any)) != 1 {
				t.Fatal("archived side still listed")
			}
		}
	}
}

func TestBotsCodexFirstTurn(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	h := executionHistoryFixture{t: t, pool: f.server.pool, store: "personal", thread: uuidClaude(), binding: uuidClaude(), runtime: uuidClaude()}
	h.exec("INSERT INTO mira_codex_accounts(account_id,name) VALUES($1,'test')", h.binding)
	h.exec("INSERT INTO mira_node_codex_accounts(node_account_id,node_id,account_id,reported) VALUES($1,$2,$1,jsonb_build_object('status','running','runtimeId',$3::text))", h.binding, f.nodeID, h.runtime)
	h.exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"appServer":true,"codexAccountsV1":true}' WHERE node_id=$1`, f.nodeID)
	h.append("v2", map[string]any{"type": "session_meta", "payload": map[string]any{"id": h.thread, "cwd": "/work"}})
	instructions := make(chan string, 2)
	turns := f.mockCodexTurns(h.thread, instructions)
	stop := f.server.startCollaboration(ctx)
	defer stop()
	in := botInput(f)
	in["defaultAgent"] = agentPresetTarget{Engine: "codex", NodeID: f.nodeID, NodeAccountID: h.binding}
	bot := botCLI(f, "POST", "", in, 200)
	req := map[string]any{"requestId": uuidClaude(), "message": "test"}
	botCLI(f, "POST", "/office/conversations", req, 200)
	select {
	case msg := <-turns:
		if msg != "test" {
			t.Fatal(msg)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("Codex did not receive the first turn")
	}
	if got := <-instructions; strings.Count(got, "MIRA_BOT_CONTEXT_V1_BEGIN") != 1 || !strings.Contains(got, "MEMORY.md") {
		t.Fatal(got)
	}
	if self := botCLI(f, "GET", "/self?sourceId="+h.thread, nil, 200); self["engine"] != "codex" || self["botId"] != bot["id"] {
		t.Fatal(self)
	}
	if got, err := f.server.withPrompt(ctx, h.thread, "base"); err != nil || strings.Count(got, "MIRA_BOT_CONTEXT_V1_BEGIN") != 1 {
		t.Fatal(got, err)
	}
	h.exec(`INSERT INTO mira_thread_actions(store_id,thread_id,generation,action,operation_id) VALUES('personal',$1,1,'archive',gen_random_uuid())`, h.thread)
	if len(botCLI(f, "GET", "/office/conversations", nil, 200)["data"].([]any)) != 0 {
		t.Fatal("archived Codex home")
	}
}

func TestBotsRecoveryRotationAndFreshRoots(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	bot := botCLI(f, "POST", "", botInput(f), 200)
	path := "/office/conversations"
	create := func(rotate bool) string {
		t.Helper()
		request, target := uuidClaude(), uuidClaude()
		input := map[string]any{"requestId": request, "newHome": rotate, "message": "start"}
		botCLI(f, "POST", path, input, 200)
		botCLI(f, "POST", path, map[string]any{"requestId": uuidClaude(), "message": "collision"}, 409)
		h.exec("UPDATE mira_collaboration_requests SET status='dispatching' WHERE id=$1", request)
		h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$2,$3,'/work')", target, request, f.nodeID)
		if err := f.server.recoverCollaboration(ctx); err != nil {
			t.Fatal(err)
		}
		var status string
		if err := f.server.pool.QueryRow(ctx, `SELECT status FROM mira_collaboration_requests WHERE id=$1 AND root_id=$2 AND target_id=$2 AND payload IS NULL`, request, target).Scan(&status); err != nil || status != "unknown" {
			t.Fatal(err, status)
		}
		if self := botCLI(f, "GET", "/self?sourceId="+target, nil, 200); self["role"] != "home" {
			t.Fatal(self)
		}
		return target
	}
	first := create(false)
	failed := uuidClaude()
	botCLI(f, "POST", path, map[string]any{"requestId": failed, "newHome": true, "message": "start"}, 200)
	h.exec("UPDATE mira_collaboration_requests SET status='failed',payload=NULL WHERE id=$1", failed)
	if self := botCLI(f, "GET", "/self?sourceId="+first, nil, 200); self["role"] != "home" {
		t.Fatal(self)
	}
	home := create(true)
	if self := botCLI(f, "GET", "/self?sourceId="+first, nil, 200); self["role"] != "side" {
		t.Fatal(self)
	}
	h.exec(`INSERT INTO mira_bot_automations(id,bot_id,name,trigger_kind,mode,sticky_conversation_id,prompt,enabled)
        VALUES(gen_random_uuid(),$1,'watch','manual','reuse',$2,'check',true)`, bot["id"], home)

	tx, err := f.server.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	b, err := getBot(ctx, tx, "office", true)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < collaborationLimit+2; i++ {
		request, target := uuidClaude(), uuidClaude()
		digest := sha256.Sum256([]byte(request))
		op := botOperation{ID: request, Source: "system", Digest: digest[:]}
		in := collaborationInput{RequestID: request, Message: "inspect", Source: home}
		if err = f.server.createBotConversation(ctx, tx, b, op, in, botBinding{Role: "automation", Quiet: true}); err != nil {
			t.Fatal(err)
		}
		var payload collaborationPayload
		if err = tx.QueryRow(ctx, "UPDATE mira_collaboration_requests SET status='dispatching' WHERE id=$1 AND source_id IS NULL RETURNING payload", request).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		r := collaborationReceipt{ID: request, Root: request}
		if err = bindCreationTx(ctx, tx, &r, payload, target); err != nil || r.Root != target {
			t.Fatal(r, err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.server.pool.QueryRow(ctx, "SELECT count(*) FROM mira_collaboration_requests WHERE root_id=$1 AND source_id IS NOT NULL", home).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	normal := len(botCLI(f, "GET", path, nil, 200)["data"].([]any))
	all := len(botCLI(f, "GET", path+"?includeQuiet=1", nil, 200)["data"].([]any))
	if all-normal != collaborationLimit+2 {
		t.Fatal(normal, all)
	}
	h.exec("UPDATE mira_claude_sessions SET archived=true WHERE session_id=$1", home)
	h.exec("UPDATE mira_claude_sessions SET archived=false WHERE session_id=$1", home)
	if err = f.server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_bot_automations WHERE NOT enabled AND sticky_conversation_id IS NULL AND revision=2`).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	h.exec("DELETE FROM mira_claude_sessions WHERE session_id=$1", home)
	if got, e := f.server.withPrompt(ctx, home, "base"); e != nil || got != "base" {
		t.Fatal(got, e)
	}
	create(false)
}

func TestBotsSchemaAndRollbackContract(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	pool := f.server.pool
	if err := foundation.InitializeDatabase(ctx, pool, 67); err != nil {
		t.Fatal(err)
	}
	h := executionHistoryFixture{t: t, pool: pool}
	// Version 67 can still insert ordinary collaboration messages and archive sessions.
	thread := uuidClaude()
	h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$1,$2,'/work')", thread, f.nodeID)
	h.exec("INSERT INTO mira_collaboration_runs(root_id) VALUES($1)", thread)
	h.exec(`INSERT INTO mira_collaboration_requests(id,root_id,engine,kind,digest) VALUES(gen_random_uuid(),$1,'claude','send','x')`, thread)
	h.exec("UPDATE mira_claude_sessions SET archived=true WHERE session_id=$1", thread)
	h.exec("DELETE FROM mira_claude_sessions WHERE session_id=$1", thread)
	bot := botCLI(f, "POST", "", botInput(f), 200)["id"]
	item, rule := uuidClaude(), uuidClaude()
	h.exec(`INSERT INTO mira_bot_items(id,bot_id,title,external_key) VALUES($1,$2,'first','topic')`, item, bot)
	mustReject := func(sql string, args ...any) {
		t.Helper()
		if _, e := pool.Exec(ctx, sql, args...); e == nil {
			t.Fatal("accepted invalid write", sql)
		}
	}
	insert := `INSERT INTO mira_bot_items(id,bot_id,title,external_key) VALUES(gen_random_uuid(),$1,'second','topic')`
	mustReject(insert, bot)
	h.exec("UPDATE mira_bot_items SET state='done',closed_at=now() WHERE id=$1", item)
	h.exec(insert, bot)
	h.exec("INSERT INTO mira_bot_items(id,title) VALUES($1,'ordinary')", thread)
	decision := `INSERT INTO mira_bot_decisions(id,item_id,title,resolve_mode) VALUES(gen_random_uuid(),$1,'question','record')`
	h.exec(decision, thread)
	mustReject(decision, thread)
	h.exec(`INSERT INTO mira_bot_automations(id,bot_id,name,trigger_kind,prompt) VALUES($1,$2,'test','manual','inspect')`, rule, bot)
	var defaults bool
	if err := pool.QueryRow(ctx, "SELECT NOT enabled AND max_consecutive_failures=3 FROM mira_bot_automations WHERE id=$1", rule).Scan(&defaults); err != nil || !defaults {
		t.Fatal(defaults, err)
	}
	run := `INSERT INTO mira_bot_runs(id,bot_id,automation_id,trigger_kind,status,scheduled_for) VALUES(gen_random_uuid(),$1,$2,'scheduled','queued','2026-01-01')`
	h.exec(run, bot, rule)
	mustReject(strings.ReplaceAll(run, "2026-01-01", "2026-01-02"), bot, rule)
	h.exec("UPDATE mira_bot_runs SET status='completed',finished_at=now()")
	mustReject(run, bot, rule)
}

func TestBotsConcurrentReceipts(t *testing.T) {
	f := newClaudeFixture(t)
	botCLI(f, "POST", "", botInput(f), 200)
	type reply struct {
		status int
		body   string
	}
	submit := func(method, path string, body map[string]any, results chan<- reply) {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, "/v1/bots/office"+path, strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+f.token)
		req.Header.Set("X-Mira-Client-Type", "cli")
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		f.server.ServeHTTP(recorder, req)
		results <- reply{recorder.Code, recorder.Body.String()}
	}
	results := make(chan reply, 8)
	request := uuidClaude()
	for i := 0; i < 8; i++ {
		go submit("POST", "/conversations", map[string]any{"requestId": request, "message": "one task"}, results)
	}
	for i := 0; i < 8; i++ {
		r := <-results
		if r.status != 200 || !strings.Contains(r.body, request) {
			t.Fatal(r)
		}
	}
	var count int
	if err := f.server.pool.QueryRow(context.Background(), "SELECT count(*) FROM mira_collaboration_requests").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	for i := 0; i < 2; i++ {
		go submit("PATCH", "", map[string]any{"requestId": uuidClaude(), "name": fmt.Sprint("Bot ", i), "expectedRevision": 1}, results)
	}
	a, b := <-results, <-results
	if !(a.status == 409 && b.status == 200 || a.status == 200 && b.status == 409) {
		t.Fatal(a, b)
	}
}
