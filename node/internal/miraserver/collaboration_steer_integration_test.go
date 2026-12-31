package miraserver

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestCollaborationSteerCodex(t *testing.T) {
	f := newClaudeFixture(t)
	host, _, _ := f.reserved()
	turn := uuidClaude()
	h := &executionHistoryFixture{t: t, pool: f.server.pool, store: "personal", thread: uuidClaude(), binding: uuidClaude(), runtime: uuidClaude()}
	h.exec("INSERT INTO mira_codex_accounts(account_id,name) VALUES($1,'test')", h.binding)
	h.exec("INSERT INTO mira_node_codex_accounts(node_account_id,node_id,account_id,reported) VALUES($1,$2,$1,jsonb_build_object('status','running','runtimeId',$3::text))", h.binding, f.nodeID, h.runtime)
	h.exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"appServer":true,"codexAccountsV1":true}' WHERE node_id=$1`, f.nodeID)
	h.append("v2", map[string]any{"type": "session_meta", "payload": map[string]any{"id": h.thread, "cwd": "/work"}})
	h.exec(`INSERT INTO mira_codex_execution_routes(store_id,thread_id,generation,node_account_id,runtime_id,revision,state) VALUES($1,$2,1,$3,$4,1,'starting')`, h.store, h.thread, h.binding, h.runtime)
	h.append("v2", lifecycle("task_started", turn))

	ws := f.collabSocket()
	calls := make(chan map[string]any, 10)
	go func() {
		for {
			var frame map[string]any
			if ws.ReadJSON(&frame) != nil {
				return
			}
			if frame["type"] == "appserver.open" {
				calls <- frame
			}
			if frame["type"] != "appserver.message" {
				continue
			}
			var rpc map[string]any
			if json.Unmarshal([]byte(fmt.Sprint(frame["payload"])), &rpc) != nil || rpc["id"] == nil {
				continue
			}
			reply := map[string]any{"id": rpc["id"], "result": map[string]any{}}
			if rpc["method"] != "initialize" {
				calls <- rpc
				text := object(object(rpc["params"])["input"].([]any)[0])["text"]
				switch text {
				case "reject":
					reply["error"] = map[string]any{"code": -32600, "message": "turn finished"}
				case "wrong":
					reply["result"] = map[string]any{"turnId": "different"}
				default:
					reply["result"] = map[string]any{"turnId": turn}
				}
			}
			raw, _ := json.Marshal(reply)
			if ws.WriteJSON(map[string]any{"type": "appserver.message", "sessionId": frame["sessionId"], "payload": string(raw)}) != nil {
				return
			}
		}
	}()
	ordinary := collaborationInput{RequestID: uuidClaude(), Source: host, Target: h.thread, Message: "later"}
	if got := f.collabCLI("send", ordinary, 200); got["status"] != "queued" {
		t.Fatal(got)
	}
	in := collaborationInput{RequestID: uuidClaude(), Source: host, Target: h.thread, Message: "  correction\n", Notify: true}
	for range 2 {
		got := f.collabCLI("steer", in, 200)
		if got["kind"] != "steer" || got["status"] != "running" || got["turnId"] != turn {
			t.Fatal(got)
		}
	}
	open, rpc := <-calls, <-calls
	params := object(rpc["params"])
	if open["nodeAccountId"] != h.binding || open["runtimeId"] != h.runtime || rpc["method"] != "turn/steer" || params["threadId"] != h.thread || params["expectedTurnId"] != turn || object(params["input"].([]any)[0])["text"] != "[Mira Agent · "+host+"]\n\n"+in.Message || len(calls) != 0 {
		t.Fatal(open, rpc, len(calls))
	}
	h.route("running", turn)
	if got := f.collabCLI("self?sourceId="+h.thread, nil, 200); got["rootId"] != h.thread {
		t.Fatal("steer changed run ownership", got)
	}
	f.collabCLI("send", in, 409)
	changed := in
	changed.Message += "changed"
	f.collabCLI("steer", changed, 409)
	for text, want := range map[string]string{"reject": "failed", "wrong": "unknown"} {
		attempt := collaborationInput{RequestID: uuidClaude(), Target: h.thread, Message: text}
		for range 2 {
			if got := f.collabCLI("steer", attempt, 200); got["status"] != want || got["turnId"] != nil {
				t.Fatal(got)
			}
		}
		if len(calls) != 2 {
			t.Fatalf("calls for %s: %d", text, len(calls))
		}
		<-calls
		<-calls
	}
	h.append("v2", lifecycle("turn_complete", turn))
	if err := f.server.processCollaboration(t.Context(), in.RequestID, "running", false); err != nil {
		t.Fatal(err)
	}
	if got := f.collabCLI("steer", in, 200); got["status"] != "completed" || got["turnId"] != turn {
		t.Fatal(got)
	}
	in.RequestID = uuidClaude()
	f.collabCLI("steer", in, 409)
	if got := f.collabCLI("send", ordinary, 200); got["status"] != "queued" || len(calls) != 0 {
		t.Fatal(got)
	}
}

func TestCollaborationSteerNative(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := t.Context()
	h := &executionHistoryFixture{t: t, pool: f.server.pool}
	host, _, _ := f.reserved()
	claude, ct, _ := f.reserved()
	agy, at, account := uuidClaude(), uuidClaude(), uuidClaude()
	h.exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"antigravityRuntimeV1":true,"claudeSteerV1":true}' WHERE node_id=$1`, f.nodeID)
	h.exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type) VALUES($1,$2,'Test','api_key')", account, f.nodeID)
	h.exec("INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title,active_turn) VALUES($1,'',$2,$3,'/test','AGY',$4)", agy, f.nodeID, account, at)
	h.exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest) VALUES($1,$2,$3,$4,'fixture','')", at, agy, f.nodeID, account)
	ws := f.collabSocket()
	calls := make(chan map[string]any, 8)
	go func() {
		for {
			var b map[string]any
			if ws.ReadJSON(&b) != nil {
				return
			}
			if b["type"] != "request" {
				continue
			}
			p := object(b["params"])
			calls <- p
			result := map[string]any{"accepted": true}
			if p["turn"] != nil {
				result["turnId"] = p["turn"]
			}
			if ws.WriteJSON(map[string]any{"type": "response", "requestId": b["requestId"], "ok": true, "result": result}) != nil {
				return
			}
		}
	}()
	for target, turn := range map[string]string{claude: ct, agy: at} {
		in := collaborationInput{RequestID: uuidClaude(), Source: host, Target: target, Message: "update"}
		got := f.collabCLI("steer", in, 200)
		if got["turnId"] != turn || got["status"] != "running" {
			t.Fatal(got)
		}
		p := <-calls
		if p["action"] != "steer" || p["text"] != "[Mira Agent · "+host+"]\n\nupdate" {
			t.Fatal(p)
		}
		if target == claude && (p["turnId"] != ct || p["steerId"] != in.RequestID) {
			t.Fatal(p)
		}
		if target == agy && (p["turn"] != at || p["runtimeId"] != "fixture" || p["requestId"] != in.RequestID) {
			t.Fatal(p)
		}
		ids := collaborationInput{RequestIDs: []string{in.RequestID}}
		f.collabCLI("cancel", ids, 200)
		if err := f.server.processCollaboration(ctx, in.RequestID, "running", true); err != nil {
			t.Fatal(err)
		}
		if got := f.collabCLI("wait", ids, 200); object(got["data"].([]any)[0])["status"] != "cancelled" || len(calls) != 0 {
			t.Fatal(got, len(calls))
		}
	}
	h.exec("UPDATE mira_collaboration_runs SET state='paused' WHERE root_id=$1", host)
	f.collabCLI("steer", collaborationInput{Source: host, Target: agy, Message: "paused", RequestID: uuidClaude()}, 409)
	h.exec("UPDATE mira_collaboration_runs SET state='active' WHERE root_id=$1", host)
	// Simulate an owner changing between acceptance and the dispatch guard.
	if _, attempted, err := f.server.dispatchCollaboration(ctx, &collaborationReceipt{Kind: "steer", Target: agy, Engine: agyEngine},
		collaborationPayload{ExpectedTurn: uuidClaude(), Agent: agentPresetTarget{Engine: agyEngine, NodeID: f.nodeID, NodeAccountID: account}}); err == nil || attempted || len(calls) != 0 {
		t.Fatal(err, attempted, len(calls))
	}
}

func TestCollaborationWaitConsumesOnlyOwnPendingNotices(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := t.Context()
	h := &executionHistoryFixture{t: t, pool: f.server.pool}
	host, _, _ := f.reserved()
	target, _, _ := f.reserved()
	newTask := func(status string) string {
		id := uuidClaude()
		f.collabCLI("send", collaborationInput{RequestID: id, Source: host, Target: target, Message: "work", Notify: true}, 200)
		h.exec("UPDATE mira_collaboration_requests SET status=$2,turn_id=id::text,payload=NULL WHERE id=$1", id, status)
		return id
	}
	notify := func(id string) {
		t.Helper()
		if err := f.server.processCollaboration(ctx, id, "completed", false); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id string, subscribed bool, callback string) {
		t.Helper()
		var state string
		var active bool
		err := f.server.pool.QueryRow(ctx, `SELECT q.notify, coalesce(c.status,'') || CASE WHEN c.payload IS NULL THEN '' ELSE '+body' END
 FROM mira_collaboration_requests q LEFT JOIN mira_collaboration_requests c ON c.origin_request=q.id WHERE q.id=$1`, id).Scan(&active, &state)
		if err != nil || state != callback || active != subscribed {
			t.Fatalf("request %s subscription=%v notice=%q want %v %q: %v", id, active, state, subscribed, callback, err)
		}
	}
	wait := func(source string, ids ...string) bool {
		return f.collabCLI("wait", collaborationInput{Source: source, RequestIDs: ids}, 200)["pending"] == true
	}
	first, second := newTask("completed"), newTask("running")
	notify(first)
	if !wait(host, first, second) || wait("", first) || wait(target, first) {
		t.Fatal("unexpected wait status")
	}
	check(first, false, "queued+body")
	check(second, true, "")
	h.exec("UPDATE mira_collaboration_requests SET status='completed' WHERE id=$1", second)
	if wait(host, first, second) {
		t.Fatal("still pending")
	}
	notify(first)
	notify(second)
	check(first, false, "cancelled")
	check(second, false, "")
	// An in-flight busy retry must not requeue a notice withdrawn by wait.
	third := newTask("completed")
	notify(third)
	var notice string
	if err := f.server.pool.QueryRow(ctx, "UPDATE mira_collaboration_requests SET status='dispatching' WHERE origin_request=$1 RETURNING id::text", third).Scan(&notice); err != nil {
		t.Fatal(err)
	}
	wait(host, third)
	if err := f.server.processCollaboration(ctx, notice, "dispatching", false); err != nil {
		t.Fatal(err)
	}
	check(third, false, "cancelled")
	// A callback that has already launched its own turn cannot be withdrawn.
	fourth := newTask("completed")
	notify(fourth)
	h.exec("UPDATE mira_collaboration_requests SET status='running',turn_id=id::text,payload=NULL WHERE origin_request=$1", fourth)
	wait(host, fourth)
	check(fourth, false, "running")
}
