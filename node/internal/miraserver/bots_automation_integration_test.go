package miraserver

import (
	"context"
	"fmt"
	"io"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/channel"
	"github.com/ssine/mira/node/internal/miraserver/views"
)

func autoRule(f *claudeFixture, fields map[string]any) string {
	f.t.Helper()
	fields["name"] = "Check"
	fields["prompt"] = "Check {{precheck_output}}"
	if fields["triggerKind"] == nil {
		fields["triggerKind"] = "manual"
	}
	return botPost(f, "/office/automations", fields)["id"].(string)
}

func autoTick(f *claudeFixture, w *automationWorker, now time.Time) {
	f.t.Helper()
	if err := w.tick(context.Background(), now); err != nil {
		f.t.Fatal(err)
	}
}

func latestRun(f *claudeFixture, id, status string) map[string]any {
	f.t.Helper()
	page := botCLI(f, "GET", "/automations/"+id+"/runs?limit=1", nil, 200)
	data := page["data"].([]any)
	if len(data) != 1 || object(data[0])["status"] != status {
		f.t.Fatalf("expected %s, got %.500v", status, page)
	}
	return object(data[0])
}

func TestBotAutomationRules(t *testing.T) {
	f := newClaudeFixture(t)
	botCLI(f, "POST", "", botInput(f), 200)
	for _, bad := range []map[string]any{
		{"triggerKind": "cron", "cronExpr": "* * * * *"}, {"triggerKind": "once", "runAt": "2026-01-01"}, {"triggerKind": "interval", "periodSeconds": 59},
		{"triggerKind": "manual", "precheck": map[string]any{"command": "not-absolute"}},
	} {
		bad["name"] = "bad"
		bad["prompt"] = "x"
		bad["requestId"] = uuidClaude()
		botCLI(f, "POST", "/office/automations", bad, 400)
	}
	in := map[string]any{"triggerKind": "manual"}
	id := autoRule(f, in)
	rule := botCLI(f, "GET", "/automations/"+id, nil, 200)
	if rule["enabled"] != false || rule["mode"] != "fresh" || rule["maxConsecutiveFailures"] != float64(3) || !reflect.DeepEqual(rule, botCLI(f, "POST", "/office/automations", in, 200)) {
		t.Fatal(rule)
	}
	for _, path := range []string{"/office/automations", "/automations"} {
		if len(botCLI(f, "GET", path, nil, 200)["data"].([]any)) != 1 {
			t.Fatal(path)
		}
	}
	patch := map[string]any{"enabled": true, "triggerKind": "cron", "cronExpr": "0 9 * * *", "timezone": "Asia/Shanghai", "expectedRevision": 1, "requestId": uuidClaude()}
	path := "/automations/" + id
	a := botCLI(f, "PATCH", path, patch, 200)
	next, err := time.Parse(time.RFC3339, a["nextRunAt"].(string))
	if err != nil || next.UTC().Hour() != 1 || a["revision"] != float64(2) {
		t.Fatal(a, err)
	}
	patch["requestId"] = uuidClaude()
	botCLI(f, "PATCH", path, patch, 409)
	orig := botPost(f, path+"/run", map[string]any{})
	if orig["status"] != "skipped_offline" {
		t.Fatal(orig)
	}
	retry := botPost(f, "/runs/"+orig["id"].(string)+"/rerun", map[string]any{"skipPrecheck": true})
	if retry["triggerKind"] != "rerun" || retry["scheduledFor"] != orig["scheduledFor"] {
		t.Fatal(retry)
	}
	page := botCLI(f, "GET", "/office/runs?limit=1", nil, 200)
	if page["nextCursor"] == "" {
		t.Fatal(page)
	}
	botCLI(f, "GET", "/office/stats?days=0", nil, 400)
	botCLI(f, "DELETE", path, map[string]any{"requestId": uuidClaude(), "expectedRevision": 2}, 200)
	botCLI(f, "GET", path, nil, 404)
}

func TestBotAutomationSchedules(t *testing.T) {
	f := newClaudeFixture(t)
	botCLI(f, "POST", "", botInput(f), 200)
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	now := time.Now().UTC().Truncate(time.Second)
	online := false
	w := &automationWorker{Server: f.server, online: func(string) bool { return online }}
	skip := autoRule(f, map[string]any{"triggerKind": "interval", "periodSeconds": 60, "enabled": true, "missedPolicy": "skip"})
	merge := autoRule(f, map[string]any{"triggerKind": "interval", "periodSeconds": 60, "enabled": true})
	once := autoRule(f, map[string]any{"triggerKind": "once", "runAt": now.Add(-time.Hour), "enabled": true})
	cron := autoRule(f, map[string]any{"triggerKind": "cron", "cronExpr": "* * * * *", "timezone": "UTC", "enabled": true, "missedPolicy": "skip"})
	h.exec("UPDATE mira_bot_automations SET next_run_at=$1 WHERE id IN ($2,$3)", now, merge, skip)
	h.exec("UPDATE mira_bot_automations SET next_run_at=$1 WHERE id=$2", now.Add(-time.Hour), cron)
	botCLI(f, "PATCH", "/office", map[string]any{"status": "paused", "requestId": uuidClaude()}, 200)
	autoTick(f, w, now)
	if len(botCLI(f, "GET", "/office/runs", nil, 200)["data"].([]any)) != 0 {
		t.Fatal("paused Bot ran")
	}
	botCLI(f, "PATCH", "/office", map[string]any{"status": "active", "requestId": uuidClaude()}, 200)
	autoTick(f, w, now)
	autoTick(f, w, now)
	for _, id := range []string{skip, merge, once} {
		latestRun(f, id, "skipped_offline")
	}
	if len(botCLI(f, "GET", "/office/runs", nil, 200)["data"].([]any)) != 3 {
		t.Fatal("offline fan-out")
	}
	online = true
	autoTick(f, w, now.Add(2*time.Second))
	for _, id := range []string{merge, once} {
		run := latestRun(f, id, "queued")
		if run["triggerKind"] != "rerun" {
			t.Fatal(run)
		}
	}
	if botCLI(f, "GET", "/automations/"+once, nil, 200)["enabled"] != false {
		t.Fatal("once still active")
	}
	latestRun(f, skip, "skipped_offline")
	// Enabling an already coalesced once occurrence cannot enqueue it twice.
	botCLI(f, "PATCH", "/automations/"+once, map[string]any{"requestId": uuidClaude(), "enabled": true}, 200)
	autoTick(f, w, now.Add(3*time.Second))
	if len(botCLI(f, "GET", "/automations/"+once+"/runs", nil, 200)["data"].([]any)) != 2 {
		t.Fatal("replayed completed schedule")
	}
	autoTick(f, w, now.Add(time.Hour))
	latestRun(f, merge, "skipped_overlap")
	latestRun(f, skip, "skipped_offline")
	for _, id := range []string{cron, merge, skip} {
		a := botCLI(f, "GET", "/automations/"+id, nil, 200)
		next, e := time.Parse(time.RFC3339, a["nextRunAt"].(string))
		if e != nil || !next.After(now.Add(time.Hour)) {
			t.Fatal(a)
		}
	}
}

func TestBotAutomationPrecheck(t *testing.T) {
	f := newClaudeFixture(t)
	botCLI(f, "POST", "", botInput(f), 200)
	f.collabNode()
	now := time.Now().UTC()
	ctx := context.Background()
	exit := 2
	calls := 0
	w := &automationWorker{Server: f.server, online: func(string) bool { return true }}
	w.invoke = func(_ context.Context, node string, p map[string]any) (any, error) {
		calls++
		if node != f.nodeID {
			t.Error("wrong Node")
		}
		switch p["action"] {
		case "start":
			if p["cwd"] != "/work" || p["command"] != "/check" || !reflect.DeepEqual(p["args"], []any{";literal"}) {
				t.Error(p)
			}
			return map[string]any{"processId": "p", "running": true, "output": map[string]any{"cursor": 1, "chunks": []any{map[string]any{"stream": "stderr", "text": "not for model"}}}}, nil
		case "poll":
			if p["processId"] != "p" || p["cursor"] != int64(1) {
				t.Error(p)
			}
			return map[string]any{"processId": "p", "running": false, "exitCode": exit, "output": map[string]any{"cursor": 3, "chunks": []any{
				map[string]any{"stream": "stdout", "text": strings.Repeat("你", 25000) + "CHANGED"},
				map[string]any{"stream": "stderr", "text": "secret-error"}}}}, nil
		}
		return nil, fmt.Errorf("unexpected action")
	}
	id := autoRule(f, map[string]any{"precheck": map[string]any{"command": "/check", "args": []string{";literal"}, "passStdout": true}, "enabled": true, "maxConsecutiveFailures": 2})
	path := "/automations/" + id
	for i, code := range []int{2, 1, 2, 2, 0} {
		exit = code
		req := map[string]any{}
		run := botPost(f, path+"/run", req)
		if run["status"] != "prechecking" || !reflect.DeepEqual(run, botCLI(f, "POST", path+"/run", req, 200)) {
			t.Fatal(run)
		}
		autoTick(f, w, now)
		if latestRun(f, id, "prechecking")["precheckProcessId"] != "p" {
			t.Fatal("no process cursor")
		}
		// Another scheduler instance must poll, never start the command again.
		recovered := &automationWorker{Server: f.server, online: w.online, invoke: w.invoke}
		autoTick(f, recovered, now)
		r := latestRun(f, id, map[int]string{0: "queued", 1: "skipped_precheck", 2: "precheck_failed"}[code])
		if len(r["precheckOutput"].(string)) > 65536 || calls != 2*(i+1) {
			t.Fatal(calls)
		}
		if code != 0 {
			var n int
			if err := f.server.pool.QueryRow(ctx, "SELECT count(*) FROM mira_collaboration_requests").Scan(&n); err != nil || n != 0 {
				t.Fatal(n, err)
			}
			a := botCLI(f, "GET", path, nil, 200)
			if a["consecutiveFailures"] != float64([]int{1, 0, 1, 2}[i]) {
				t.Fatal(a)
			}
			if i == 3 {
				if a["pausedReason"] != "consecutive_failures" || a["enabled"] != false {
					t.Fatal(a)
				}
				d := object(botCLI(f, "GET", "/decisions", nil, 200)["data"].([]any)[0])
				if d["resolveMode"] != "record" || d["notifyLevel"] != "push" {
					t.Fatal(d)
				}
			}
			continue
		}
		var text, kind string
		var root bool
		if err := f.server.pool.QueryRow(ctx, "SELECT payload->>'text',kind,source_id IS NULL AND root_id=id FROM mira_collaboration_requests WHERE id=$1", run["id"]).Scan(&text, &kind, &root); err != nil || !root || kind != "create" || !strings.Contains(text, "scheduled_for=") || !strings.HasSuffix(text, "CHANGED") || len(text) > 8500 {
			t.Fatal(err, len(text), root, kind)
		}
	}
	stats := botCLI(f, "GET", "/office/stats", nil, 200)
	if stats["failures"] != float64(3) || stats["skippedPrecheck"] != float64(1) || stats["needsYou"] != float64(1) {
		t.Fatal(stats)
	}
}

func TestBotAutomationUnknown(t *testing.T) {
	f := newClaudeFixture(t)
	botCLI(f, "POST", "", botInput(f), 200)
	f.collabNode()
	id := autoRule(f, map[string]any{"enabled": true, "maxRunsPerDay": 1})
	run := botPost(f, "/automations/"+id+"/run", map[string]any{})
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	h.exec("UPDATE mira_collaboration_requests SET status='unknown' WHERE id=$1", run["id"])
	w := &automationWorker{Server: f.server}
	autoTick(f, w, time.Now().UTC())
	latestRun(f, id, "unknown")
	if a := botCLI(f, "GET", "/automations/"+id, nil, 200); a["pausedReason"] != "uncertain_run" || a["enabled"] != false {
		t.Fatal(a)
	}
	botCLI(f, "POST", "/automations/"+id+"/run", map[string]any{"requestId": uuidClaude()}, 409)
}

func TestBotAutomationReuseQuiet(t *testing.T) {
	f := newClaudeFixture(t)
	botCLI(f, "POST", "", botInput(f), 200)
	f.collabNode()
	id := autoRule(f, map[string]any{"enabled": true, "mode": "reuse"})
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	ctx := context.Background()
	session := uuidClaude()
	w := &automationWorker{Server: f.server}
	for i, reply := range []string{" NO_REPLY\n", "nothing new", "NO_REPLY", "NO_REPLY extra", "NO_REPLY"} {
		run := botPost(f, "/automations/"+id+"/run", map[string]any{})
		turn := run["id"].(string)
		if i == 0 {
			h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$2,$3,'/work')", session, turn, f.nodeID)
			if err := pgx.BeginFunc(ctx, f.server.pool, func(tx pgx.Tx) error { return bindBotConversation(ctx, tx, turn, session) }); err != nil {
				t.Fatal(err)
			}
		} else if run["conversationId"] != session {
			t.Fatal(run)
		}
		h.exec("UPDATE mira_collaboration_requests SET target_id=$1,turn_id=id::text,status='running' WHERE id=$2", session, turn)
		h.exec("INSERT INTO mira_claude_turns(turn_id,session_id,node_id,revision,request) VALUES($1,$2,$3,$4,'{}')", turn, session, f.nodeID, i+1)
		h.exec("UPDATE mira_claude_sessions SET active_turn=$1 WHERE session_id=$2", turn, session)
		autoTick(f, w, time.Now().UTC())
		if latestRun(f, id, "running")["turnId"] != turn {
			t.Fatal("missing turn")
		}
		if i == 1 {
			botPost(f, "/automations/noop", map[string]any{"sourceConversationId": session, "detail": "nothing"})
		}
		if i == 4 {
			botPost(f, "/automations/noop", map[string]any{"sourceConversationId": session})
			botPost(f, "/items/upsert", map[string]any{"sourceConversationId": session, "title": "updated", "externalKey": "ticket"})
		}
		if i == 2 {
			botPost(f, "/items/upsert", map[string]any{"sourceConversationId": session, "title": "created", "externalKey": "ticket"})
		}
		h.exec(`INSERT INTO mira_claude_events(event_id,session_id,turn_id,event_type,payload) VALUES($1,$2,$3,'result',$4::json)`, uuidClaude(), session, turn, fmt.Sprintf(`{"type":"result","result":%q,"total_cost_usd":%d}`, reply, i+1))
		h.exec("UPDATE mira_claude_turns SET status='completed',completed_at=now() WHERE turn_id=$1", turn)
		h.exec("UPDATE mira_claude_sessions SET active_turn=NULL WHERE session_id=$1", session)
		h.exec("UPDATE mira_collaboration_requests SET status='completed' WHERE id=$1", turn)
		autoTick(f, w, time.Now().UTC())
		status := "quiet"
		if i > 1 {
			status = "completed"
		}
		latestRun(f, id, status)
		var original string
		if err := f.server.pool.QueryRow(ctx, "SELECT payload->>'result' FROM mira_claude_events WHERE turn_id=$1", turn).Scan(&original); err != nil || original != reply {
			t.Fatal(original, err)
		}
		if err := pgx.BeginFunc(ctx, f.server.pool, func(tx pgx.Tx) error { return enqueuePush(ctx, tx, "claude", "", session, 1, turn, "Check", 1) }); err != nil {
			t.Fatal(err)
		}
	}
	stats := botCLI(f, "GET", "/office/stats?days=7", nil, 200)
	if stats["quiet"] != float64(2) || stats["modelRuns"] != float64(5) || stats["newItems"] != float64(1) || object(stats["cost"])["usd"] != float64(5) || object(stats["cost"])["sessions"] != float64(1) {
		t.Fatal(stats)
	}
	h.exec("UPDATE mira_claude_sessions SET archived=true WHERE session_id=$1", session)
	a := botCLI(f, "GET", "/automations/"+id, nil, 200)
	if a["enabled"] != false || a["pausedReason"] != "conversation_unavailable" || a["stickyConversationId"] != "" {
		t.Fatal(a)
	}
}

func TestBotAutomationPrecheckTimeout(t *testing.T) {
	f := newClaudeFixture(t)
	botCLI(f, "POST", "", botInput(f), 200)
	f.collabNode()
	now := time.Now().UTC()
	w := f.server.automationWorker()
	id := autoRule(f, map[string]any{"triggerKind": "once", "runAt": now, "enabled": true, "precheck": map[string]any{"command": "/check", "timeoutSeconds": 10}})
	var signals []string
	w.invoke = func(ctx context.Context, node string, p map[string]any) (any, error) {
		if p["action"] == "signal" {
			signals = append(signals, p["signal"].(string))
			return map[string]any{}, nil
		}
		return map[string]any{"processId": "long", "running": true}, nil
	}
	autoTick(f, w, now)
	latestRun(f, id, "prechecking")
	autoTick(f, w, now.Add(11*time.Second))
	latestRun(f, id, "prechecking")
	autoTick(f, w, now.Add(17*time.Second))
	latestRun(f, id, "precheck_failed")
	if !reflect.DeepEqual(signals, []string{"SIGTERM", "SIGKILL"}) {
		t.Fatal("missing timeout signal")
	}
	path := "/automations/" + id + "/run"
	w.invoke = func(context.Context, string, map[string]any) (any, error) { return nil, fmt.Errorf("start failed") }
	botPost(f, path, map[string]any{})
	autoTick(f, w, now)
	latestRun(f, id, "precheck_failed")
	w.invoke = func(context.Context, string, map[string]any) (any, error) {
		return nil, &channel.Error{Status: 504, Code: "capability_timeout"}
	}
	botPost(f, path, map[string]any{})
	autoTick(f, w, now)
	latestRun(f, id, "unknown")
	if r := botPost(f, path, map[string]any{"skipPrecheck": true}); r["status"] != "queued" {
		t.Fatal(r)
	}
}

func TestBotAutomationNodeProcess(t *testing.T) {
	f := newClaudeFixture(t)
	botCLI(f, "POST", "", botInput(f), 200)
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	h.exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"processes":true}' WHERE node_id=$1`, f.nodeID)
	ws := f.collabSocket()
	received := make(chan error, 1)
	go func() {
		for {
			var frame map[string]any
			if err := ws.ReadJSON(&frame); err != nil {
				received <- err
				return
			}
			if frame["type"] != "request" {
				continue
			}
			p := object(frame["params"])
			if frame["capability"] != "process" || p["command"] != "/check" || p["action"] != "start" || p["cwd"] != "/work" {
				received <- fmt.Errorf("unexpected process request")
				return
			}
			received <- ws.WriteJSON(map[string]any{"type": "response", "requestId": frame["requestId"], "ok": true, "result": map[string]any{"processId": "native", "running": false, "exitCode": 1}})
			return
		}
	}()
	id := autoRule(f, map[string]any{"precheck": map[string]any{"command": "/check"}})
	botPost(f, "/automations/"+id+"/run", map[string]any{})
	autoTick(f, f.server.automationWorker(), time.Now().UTC())
	latestRun(f, id, "skipped_precheck")
	select {
	case err := <-received:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no Node request")
	}
}

func TestBotAutomationNativeCostsAndPush(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	botCLI(f, "POST", "", botInput(f), 200)
	h := executionHistoryFixture{t: t, pool: f.server.pool, store: "personal", thread: uuidClaude(), binding: uuidClaude(), runtime: uuidClaude()}
	f.collabNode()
	acct, agy := uuidClaude(), uuidClaude()
	h.exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"appServer":true,"antigravityRuntimeV1":true}' WHERE node_id=$1`, f.nodeID)
	h.exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,configured) VALUES($1,$2,'test','api_key',true)", acct, f.nodeID)
	h.exec("INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title,model) VALUES($1,'',$2,$3,'/work','Bot','gemini-4-neon-xhigh')", agy, f.nodeID, acct)
	h.exec("INSERT INTO mira_node_notification_subscriptions(node_id,session_id) SELECT $1,session_id FROM mira_admin_sessions LIMIT 1", f.nodeID)
	h.exec("INSERT INTO mira_push_subscriptions(endpoint,p256dh,auth,session_id) SELECT 'https://example.invalid','test','test',session_id FROM mira_admin_sessions LIMIT 1")
	// Positive control: ordinary conversations still reach both queues.
	if err := pgx.BeginFunc(ctx, f.server.pool, func(tx pgx.Tx) error {
		return enqueuePush(ctx, tx, "codex", "personal", uuidClaude(), 1, "ordinary", "ordinary", 1)
	}); err != nil {
		t.Fatal(err)
	}
	for _, engine := range []string{"codex", agyEngine} {
		agent := agentPresetTarget{Engine: engine, NodeID: f.nodeID}
		session := h.thread
		if engine == agyEngine {
			agent.NodeAccountID = acct
			session = agy
		}
		id := autoRule(f, map[string]any{"agentOverride": agent})
		r := botPost(f, "/automations/"+id+"/run", map[string]any{})
		turn := r["id"].(string)
		h.exec("UPDATE mira_collaboration_requests SET status='dispatching' WHERE id=$1", turn)
		var payload collaborationPayload
		if err := f.server.pool.QueryRow(ctx, "SELECT payload FROM mira_collaboration_requests WHERE id=$1", turn).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if err := f.server.bindCreation(ctx, &collaborationReceipt{ID: turn, Root: turn}, payload, session); err != nil {
			t.Fatal(err)
		}
		if engine == "codex" {
			usage := map[string]any{"input_tokens": 10000, "cached_input_tokens": 2000, "output_tokens": 100}
			h.append("v2", map[string]any{"type": "session_meta", "payload": map[string]any{"id": session, "cwd": "/work"}},
				lifecycle("task_started", turn), map[string]any{"type": "turn_context", "payload": map[string]any{"model": "gpt-6-astra", "turn_id": turn}},
				map[string]any{"type": "event_msg", "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "payload": map[string]any{"type": "token_count", "turn_id": turn, "info": map[string]any{"total_token_usage": usage, "last_token_usage": usage}}},
				map[string]any{"type": "event_msg", "payload": map[string]any{"type": "task_complete", "turn_id": turn, "last_agent_message": "NO_REPLY"}})
			if err := pgx.BeginFunc(ctx, f.server.pool, func(tx pgx.Tx) error {
				return enqueuePush(ctx, tx, "codex", "personal", session, 1, turn, "automation", 5)
			}); err != nil {
				t.Fatal(err)
			}
		} else {
			h.exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest,status) VALUES($1,$2,$3,$4,'fixture','','completed')", turn, session, f.nodeID, acct)
			for _, msg := range []string{`{"type":"user","text":"Check","model":"gemini-4-neon-xhigh"}`,
				`{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"NO_"}}}`,
				`{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"REPLY"}}}`,
				`{"type":"result","model":"gemini-4-neon-xhigh","result":{"stopReason":"end_turn","usage":{"inputTokens":10000,"cachedReadTokens":20000,"cachedWriteTokens":0,"outputTokens":3600,"thoughtTokens":1200,"totalTokens":33600}}}`} {
				if err := pgx.BeginFunc(ctx, f.server.pool, func(tx pgx.Tx) error { return agyAppendEvent(ctx, tx, session, turn, uuidClaude(), []byte(msg)) }); err != nil {
					t.Fatal(err)
				}
			}
		}
		h.exec("UPDATE mira_collaboration_requests SET status='completed',turn_id=id::text WHERE id=$1", turn)
		autoTick(f, f.server.automationWorker(), time.Now().UTC())
		quiet := latestRun(f, id, "quiet")
		if quiet["generation"] != float64(1) || quiet["conversationId"] != session {
			t.Fatal(quiet)
		}
	}
	var pwa, android int
	if err := f.server.pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM mira_push_deliveries),(SELECT count(*) FROM mira_node_notification_deliveries)").Scan(&pwa, &android); err != nil || pwa != 1 || android != 1 {
		t.Fatal(pwa, android, err)
	}
	stop := views.New(f.server.pool).StartAccountCostProjector(ctx, log.New(io.Discard, "", 0))
	defer stop()
	for deadline := time.Now().Add(4 * time.Second); ; {
		cost := object(botCLI(f, "GET", "/office/stats", nil, 200)["cost"])
		amounts := object(cost["byEngine"])
		if cost["covered"] == float64(2) && amounts["codex"].(float64) > 0 && amounts[agyEngine].(float64) > 0 && cost["usd"] == amounts["codex"].(float64)+amounts[agyEngine].(float64) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(cost)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestBotAutomationFirstTurn(t *testing.T) {
	f := newClaudeFixture(t)
	botCLI(f, "POST", "", botInput(f), 200)
	turns := f.collabNode()
	id := autoRule(f, map[string]any{"triggerKind": "once", "runAt": time.Now().Add(-time.Minute), "enabled": true})
	ctx := context.Background()
	stop := f.server.startCollaboration(ctx)
	defer stop()
	var session string
	select {
	case event := <-turns:
		session = event["sessionId"].(string)
		if !strings.Contains(fmt.Sprint(event["text"]), "scheduled_for=") || !strings.Contains(fmt.Sprint(event["instructions"]), "bot auto noop") {
			t.Fatal("missing automation context")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("no automation turn")
	}
	self := botCLI(f, "GET", "/self?sourceId="+session, nil, 200)
	if self["automationId"] != id || self["role"] != "automation" || self["runId"] == "" {
		t.Fatal(self)
	}
	botPost(f, "/automations/noop", map[string]any{"sourceConversationId": session, "runId": self["runId"]})
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	h.exec("UPDATE mira_claude_turns SET status='completed',completed_at=now() WHERE turn_id=$1", self["runId"])
	h.exec("UPDATE mira_claude_sessions SET active_turn=NULL WHERE session_id=$1", session)
	for deadline := time.Now().Add(8 * time.Second); ; {
		var status string
		if err := f.server.pool.QueryRow(ctx, `SELECT r.status FROM mira_bot_runs r JOIN mira_collaboration_requests q ON q.id=r.collaboration_request_id
   WHERE r.id=$1 AND q.root_id=$2 AND q.source_id IS NULL AND q.remaining IS NULL`, self["runId"], session).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status == "quiet" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(status)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(botCLI(f, "GET", "/office/conversations", nil, 200)["data"].([]any)) != 0 {
		t.Fatal("quiet conversation visible")
	}
	if len(botCLI(f, "GET", "/office/conversations?includeQuiet=1", nil, 200)["data"].([]any)) != 1 {
		t.Fatal("missing history")
	}
}
