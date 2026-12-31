package miraserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ssine/mira/node/internal/miraserver/channel"
)

func (f *claudeFixture) collabCLI(op string, body any, want int) map[string]any {
	f.t.Helper()
	raw, _ := json.Marshal(body)
	method := "POST"
	if body == nil {
		method = "GET"
	}
	r, _ := http.NewRequest(method, f.endpoint+collabPrefix+op, strings.NewReader(string(raw)))
	r.Header.Set("Authorization", "Bearer "+f.token)
	r.Header.Set("X-Mira-Client-Type", "cli")
	r.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		f.t.Fatalf("%s: %d %s", op, resp.StatusCode, raw)
	}
	out := map[string]any{}
	if err = json.Unmarshal(raw, &out); err != nil {
		f.t.Fatal(err)
	}
	if op != "create" && strings.Contains(string(raw), "remainingCreates") {
		f.t.Fatalf("leaked quota %s", raw)
	}
	return out
}
func (f *claudeFixture) collabSocket() *websocket.Conn {
	t := f.t
	dialer := websocket.Dialer{Subprotocols: []string{"mira-node-v1", "auth." + base64.RawURLEncoding.EncodeToString([]byte(f.token))}}
	ws, _, err := dialer.Dial("ws"+strings.TrimPrefix(f.endpoint, "http")+"/v1/nodes/"+f.nodeID+"/connect", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ws.Close()
		for i := 0; i < 100 && f.server.channel.IsConnected(f.nodeID); i++ {
			time.Sleep(time.Millisecond)
		}
	})
	return ws
}
func (f *claudeFixture) collabNode() <-chan map[string]any {
	ws := f.collabSocket()
	turns := make(chan map[string]any, 16)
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
			result := map[string]any{"status": "ready", "runtimeId": "fixture"}
			if p["action"] == "start" || p["action"] == "interrupt" {
				turns <- p
			}
			if ws.WriteJSON(map[string]any{"type": "response", "requestId": b["requestId"], "ok": true, "result": result}) != nil {
				return
			}
		}
	}()
	return turns
}
func TestCollaborationTitleUTF8Boundaries(t *testing.T) {
	for _, tc := range []struct {
		text  string
		limit int
		want  string
	}{
		{"abc", 2, "ab"},
		{"中", 0, ""},
		{"a中", 2, "a"},
		{"a中", 3, "a"},
		{"a中b", 4, "a中"},
		{"ab🙂c", 5, "ab"},
		{"aé", 2, "a"},
		{"中🙂", 7, "中🙂"},
	} {
		if got := truncate(tc.text, tc.limit); got != tc.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", tc.text, tc.limit, got, tc.want)
		}
	}
}

func TestCollaborationActivity(t *testing.T) {
	f := newClaudeFixture(t)
	f.collabCLI("activity", nil, 403)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.server.pool.Exec(context.Background(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want ...string) {
		t.Helper()
		got, ok := f.call("GET", collabPrefix+"activity", nil)["waiting"].([]any)
		if !ok || len(got) != len(want) {
			t.Fatalf("waiting = %v, want %v", got, want)
		}
		seen := map[any]bool{}
		for _, id := range got {
			seen[id] = true
		}
		for _, id := range want {
			if !seen[id] {
				t.Fatalf("missing %s in %v", id, got)
			}
		}
	}
	host, child, middle, leaf := uuidClaude(), uuidClaude(), uuidClaude(), uuidClaude()
	exec("INSERT INTO mira_collaboration_runs(root_id) VALUES($1)", host)
	add := func(source, target any, kind, status string, notify bool) string {
		t.Helper()
		id := uuidClaude()
		exec(`INSERT INTO mira_collaboration_requests(id,root_id,source_id,target_id,kind,engine,status,notify,digest)
 VALUES($1,$2,$3,$4,$5,'claude',$6,$7,'x')`, id, host, source, target, kind, status, notify)
		return id
	}
	add(host, child, "create", "completed", false)
	add(child, middle, "create", "completed", false)
	check() // A configured run and creation history do not imply activity.
	request := add(middle, nil, "create", "queued", true)
	check(host, child, middle)
	exec("UPDATE mira_collaboration_requests SET status='running',target_id=$2 WHERE id=$1", request, leaf)
	check(host, child, middle)
	exec("UPDATE mira_collaboration_requests SET status='completed' WHERE id=$1", request)
	check(host, child, middle) // The subscription has not been consumed yet.
	exec("UPDATE mira_collaboration_requests SET notify=false WHERE id=$1", request)
	callback := add(leaf, middle, "completion", "dispatching", false)
	check(host, child, middle)
	exec("UPDATE mira_collaboration_requests SET status='completed' WHERE id=$1", callback)
	check()
	add(nil, uuidClaude(), "create", "running", false)
	check() // A standalone CLI launch has no waiting conversation.
	add(child, leaf, "send", "running", false)
	add(host, leaf, "send", "queued", false)
	exec("UPDATE mira_collaboration_runs SET state='paused' WHERE root_id=$1", host)
	check(host, child)
	exec("UPDATE mira_collaboration_runs SET state='stopped' WHERE root_id=$1", host)
	check()
}

func TestCollaborationRoundTrip(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	host := uuidClaude()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.server.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$1,$2,'/work')", host, f.nodeID)
	account := uuidClaude()
	exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"antigravityRuntimeV1":true}' WHERE node_id=$1`, f.nodeID)
	exec(`INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,configured) VALUES($1,$2,'test','api_key',true)`, account, f.nodeID)
	if len(f.collabCLI("agents", nil, 200)["data"].([]any)) < 1 {
		t.Fatal("missing agents")
	}
	f.collabCLI("templates", nil, 200)
	f.collabCLI("templates", map[string]any{}, 403)
	// Byte 100 is only the first byte of 一. PostgreSQL must get a valid
	// title while the participant receives the entire original task.
	title := strings.Repeat("中", 33)
	config := promptConfiguration{ThreadID: host, Name: "Auto", Prompt: collaborationPrompt, TopicID: uuidClaude(), Topic: &originalTask{Text: "  " + title + "一起研究\n不要改代码。\n"}, Targets: []agentPresetTarget{{Engine: "antigravity", NodeID: f.nodeID, NodeAccountID: account}, {Engine: "claude", NodeID: f.nodeID}}}
	f.call("POST", collabPrefix+"configure", config)
	turns := f.collabNode()
	stop := f.server.startCollaboration(ctx)
	defer stop()
	receive := func() map[string]any {
		t.Helper()
		select {
		case p := <-turns:
			return p
		case <-time.After(8 * time.Second):
			t.Fatalf("no turn: %v", f.call("GET", collabPrefix+"overview?threadId="+host, nil))
			return nil
		}
	}
	in := collaborationInput{Source: host, Agent: "a1", TopicID: config.TopicID, Notify: true, Cwd: "/work/a1"}
	a := f.collabCLI("create", in, 200)
	if a["remainingCreates"] != float64(31) || a["targetId"] == "" {
		t.Fatal(a)
	}
	id := a["targetId"].(string)
	requestID := a["requestId"].(string)
	parents := f.call("POST", collabPrefix+"parents", promptConfiguration{ThreadIDs: []string{id, host}})
	if object(parents["parents"])[id] != host {
		t.Fatal(parents)
	}
	overview := f.call("GET", collabPrefix+"overview?threadId="+id, nil)
	if overview["rootId"] != host || overview["collaborative"] != true || strings.Contains(fmt.Sprint(overview), "remainingCreates") {
		t.Fatal(overview)
	}
	var savedTitle string
	var pending bool
	if err := f.server.pool.QueryRow(ctx, "SELECT title,auto_title_after IS NOT NULL FROM mira_agy_sessions WHERE id=$1", id).Scan(&savedTitle, &pending); err != nil || savedTitle != title || !pending {
		t.Fatalf("unexpected participant title %q, pending %v, err %v", savedTitle, pending, err)
	}
	first := receive()
	if first["text"] != config.Topic.Text || first["session"] != id || strings.Contains(fmt.Sprint(first["instructions"]), "仅供主持人") {
		t.Fatalf("independent task was rewritten: %v", first["text"])
	}
	if replay := f.collabCLI("create", in, 200); replay["targetId"] != id {
		t.Fatal(replay)
	}
	in.Cwd = "/changed"
	f.collabCLI("create", in, 409)
	if child := f.collabCLI("self?sourceId="+id, nil, 200); child["parentId"] != host {
		t.Fatal(child)
	}
	exec("UPDATE mira_agy_turns SET status='completed' WHERE id=$1", requestID)
	exec("UPDATE mira_agy_sessions SET active_turn=NULL WHERE id=$1", id)
	back := receive()
	if back["sessionId"] != host || !strings.Contains(fmt.Sprint(back["text"]), requestID) || !strings.Contains(fmt.Sprint(back["instructions"]), "--original "+config.TopicID) || !strings.Contains(fmt.Sprint(back["text"]), config.TopicID) {
		t.Fatal(back)
	}
	if f.collabCLI("wait", collaborationInput{RequestIDs: []string{requestID}}, 200)["pending"] != false {
		t.Fatal("unfinished")
	}
	second := collaborationInput{RequestID: uuidClaude(), Source: id, Target: host, Message: "new request"}
	f.collabCLI("send", second, 200)
	f.collabCLI("cancel", collaborationInput{RequestIDs: []string{second.RequestID}}, 200)
	select {
	case m := <-turns:
		t.Fatalf("unexpected recursive callback %v", m)
	case <-time.After(1200 * time.Millisecond):
	}
	f.collabCLI("parents?archived=0", nil, 403)
	directory := func(query string) []any {
		return f.call("GET", collabPrefix+"parents?"+query, nil)["data"].([]any)
	}
	edges := directory("archived=0")
	if len(edges) != 1 || object(edges[0])["threadId"] != id || object(edges[0])["parentId"] != host ||
		object(edges[0])["runtimeNodeId"] != f.nodeID || object(edges[0])["cwd"] != "/work/a1" ||
		object(edges[0])["engine"] != "antigravity" || object(edges[0])["parentEngine"] != "claude" {
		t.Fatal(edges)
	}
	if len(directory("cursor="+id)) != 0 {
		t.Fatal("cursor repeated a child")
	}
	exec("UPDATE mira_claude_sessions SET archived=true WHERE session_id=$1", host)
	if len(directory("archived=0")) != 0 || len(directory("archived=1")) != 0 {
		t.Fatal("split archive filters must leave the child reachable")
	}
	exec("UPDATE mira_agy_sessions SET archived=true WHERE id=$1", id)
	if len(directory("archived=1")) != 1 {
		t.Fatal("archived pair lost its relationship")
	}
}
func TestCollaborationSharedLimit(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	root, child := uuidClaude(), uuidClaude()
	config := promptConfiguration{ThreadID: root, Name: "template", Prompt: "test", TopicID: uuidClaude(), Topic: &originalTask{Text: "test"}, Targets: []agentPresetTarget{{Engine: "claude", NodeID: f.nodeID}, {Engine: "claude", NodeID: f.nodeID}}}
	f.call("POST", collabPrefix+"configure", config)
	var wg sync.WaitGroup
	failures := make(chan error, 40)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			source := root
			if i%2 == 1 {
				source = child
			}
			input := collaborationInput{Source: source, Agent: "a1", RequestID: uuidClaude(), Cwd: "/work", Message: "x"}
			failures <- f.server.queueCollaboration(ctx, "create", f.nodeID, root, conversationEndpoint{}, input, []byte(input.RequestID))
		}()
	}
	wg.Wait()
	close(failures)
	ok := 0
	for err := range failures {
		if err == nil {
			ok++
		} else if !strings.Contains(err.Error(), "remainingCreates=0") {
			t.Fatal(err)
		}
	}
	if ok != 32 {
		t.Fatalf("created %d", ok)
	}
}

func (f *claudeFixture) mockCodexTurns(thread string, instructions chan<- string) <-chan string {
	ws := f.collabSocket()
	received := make(chan string, 2)
	go func() {
		for {
			var frame map[string]any
			if ws.ReadJSON(&frame) != nil {
				return
			}
			if frame["type"] != "appserver.message" {
				continue
			}
			var rpc map[string]any
			if json.Unmarshal([]byte(fmt.Sprint(frame["payload"])), &rpc) != nil || rpc["id"] == nil {
				continue
			}
			reply := func(m any) {
				encoded, _ := json.Marshal(m)
				_ = ws.WriteJSON(map[string]any{"type": "appserver.message", "sessionId": frame["sessionId"], "payload": string(encoded)})
			}
			result := map[string]any{}
			finalStatus := "completed"
			turn := uuidClaude()
			switch rpc["method"] {
			case "thread/start", "thread/resume":
				if instructions != nil {
					instructions <- fmt.Sprint(object(rpc["params"])["developerInstructions"])
				}
				result["thread"] = map[string]any{"id": thread}
			case "turn/start":
				result["turn"] = map[string]any{"id": turn, "status": "inProgress"}
				body := fmt.Sprint(object(object(rpc["params"])["input"].([]any)[0])["text"])
				if strings.HasPrefix(body, "[Mira Agent") {
					finalStatus = "failed"
				}
				received <- body
			}
			reply(map[string]any{"id": rpc["id"], "result": result})
			if rpc["method"] == "turn/start" {
				for _, method := range []string{"started", "completed"} {
					status := "inProgress"
					if method == "completed" {
						status = finalStatus
					}
					reply(map[string]any{"method": "turn/" + method, "params": map[string]any{"threadId": thread, "turn": map[string]any{"id": turn, "status": status}}})
				}
			}
		}
	}()
	return received
}

func TestCollaborationCodex(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	host, acct, runtime := uuidClaude(), uuidClaude(), uuidClaude()
	h := &executionHistoryFixture{t: t, pool: f.server.pool, store: "personal", thread: uuidClaude(), binding: acct, runtime: runtime}
	h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$1,$2,'/work')", host, f.nodeID)
	h.exec("INSERT INTO mira_codex_accounts(account_id,name) VALUES($1,'test')", acct)
	h.exec("INSERT INTO mira_node_codex_accounts(node_account_id,node_id,account_id,reported) VALUES($1,$2,$1,jsonb_build_object('status','running','runtimeId',$3::text))", acct, f.nodeID, runtime)
	h.exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"appServer":true,"codexAccountsV1":true}' WHERE node_id=$1`, f.nodeID)
	h.append("v2", map[string]any{"type": "session_meta", "payload": map[string]any{"id": h.thread, "cwd": "/work"}})
	topicID := uuidClaude()
	f.call("POST", collabPrefix+"configure", promptConfiguration{ThreadID: host, Name: "Auto", Prompt: collaborationPrompt, TopicID: topicID, Topic: &originalTask{Text: "  原始需求  \n"}, Targets: []agentPresetTarget{{Engine: "codex", NodeID: f.nodeID, NodeAccountID: acct}, {Engine: "claude", NodeID: f.nodeID}}})
	received := f.mockCodexTurns(h.thread, nil)
	stop := f.server.startCollaboration(ctx)
	defer stop()
	for _, op := range []string{"create", "send"} {
		in := collaborationInput{RequestID: uuidClaude(), Source: host, Message: "  原始需求  \n"}
		want := in.Message
		wantStatus := "completed"
		if op == "create" {
			in.Agent, in.TopicID, in.RequestID, in.Message = "a1", topicID, "", ""
		} else {
			in.Target = h.thread
			wantStatus = "failed"
			want = "[Mira Agent · " + host + "]\n\n" + in.Message
			// Both send and wake must resume past tool output containing a NUL.
			// Nested type fields must not override the real turn's permissions.
			h.append("v2",
				map[string]any{"type": "turn_context", "payload": map[string]any{
					"approval_policy": "never", "sandbox_policy": map[string]any{"type": "read-only"},
					"unknown": "preserve\x00this",
				}},
				map[string]any{"type": "response_item", "payload": map[string]any{
					"type": "function_call_output", "output": "before\x00after", "nested": map[string]any{"type": "turn_context"},
				}})
			raw, err := channel.LatestTurnContext(ctx, h.pool, h.store, h.thread, 1)
			if err != nil || !strings.Contains(string(raw), `preserve\u0000this`) {
				t.Fatalf("lost the original turn context: %v", err)
			}
			settings, err := channel.RecoveryResumeSettings(raw)
			if err != nil || settings["sandbox"] != "read-only" || settings["approvalPolicy"] != "never" {
				t.Fatalf("incorrect resume permissions: %v, %v", settings, err)
			}
		}
		r := f.collabCLI(op, in, 200)
		if r["targetId"] != h.thread {
			t.Fatal(r)
		}
		if self := f.collabCLI("self?sourceId="+h.thread, nil, 200); self["parentId"] != host || self["rootId"] != host {
			t.Fatal(self)
		}
		select {
		case got := <-received:
			if want != got {
				t.Fatalf("unexpected body %q", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal(f.call("GET", collabPrefix+"overview?threadId="+host, nil))
		}
		until := time.Now().Add(5 * time.Second)
		for {
			wait := f.collabCLI("wait", collaborationInput{RequestIDs: []string{r["requestId"].(string)}}, 200)
			if wait["pending"] != true || time.Now().After(until) {
				if object(wait["data"].([]any)[0])["status"] != wantStatus {
					t.Fatal(wait)
				}
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	// A scheduled send uses the original conversation and does not create a child.
	stop()
	wake := wakeCommand{Thread: h.thread, Action: "create", ID: uuidClaude(), After: "1s", Message: "continue"}
	f.collabCLI("wake", wake, 200)
	// Restart the same account's App Server before the scheduled delivery.
	restarted := uuidClaude()
	h.exec(`UPDATE mira_node_codex_accounts SET reported=jsonb_build_object('status','running','runtimeId',$2::text)
 WHERE node_account_id=$1`, acct, restarted)
	stopRestarted := f.server.startCollaboration(ctx)
	defer stopRestarted()
	select {
	case got := <-received:
		if got != "[Mira 定时唤醒]\ncontinue" {
			t.Fatal(got)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("wake lost after restart")
	}
	until := time.Now().Add(5 * time.Second)
	for {
		entry := object(f.collabCLI("wake?threadId="+h.thread, nil, 200)["data"].([]any)[0])
		if entry["lastStatus"] == "completed" && entry["nextAt"] == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal(entry)
		}
		time.Sleep(50 * time.Millisecond)
	}
	var rebound bool
	if err := f.server.pool.QueryRow(ctx, `SELECT node_account_id=$2 AND runtime_id=$3
 FROM mira_codex_execution_routes WHERE store_id='personal' AND thread_id=$1`, h.thread, acct, restarted).Scan(&rebound); err != nil || !rebound {
		t.Fatalf("wake did not resume on the restarted runtime: %v", err)
	}
	edges := f.call("GET", collabPrefix+"parents?archived=0", nil)["data"].([]any)
	if len(edges) != 1 || object(edges[0])["threadId"] != h.thread || object(edges[0])["engine"] != "codex" {
		t.Fatal(edges)
	}
}

func TestCollaborationRecoveryAndTemplates(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	host, _, _ := f.reserved()
	target, turn, _ := f.reserved()
	snapshot := promptConfiguration{ThreadID: host, Name: "original", Prompt: "Please keep {{cwd}}", Cwd: "/work"}
	f.call("POST", collabPrefix+"configure", snapshot)
	snapshot.ThreadID = ""
	saved := f.call("POST", collabPrefix+"templates", snapshot)
	saved["prompt"] = "revised"
	f.call("POST", collabPrefix+"templates", saved)
	if status, _ := f.request("POST", collabPrefix+"templates", saved, nil); status != 409 {
		t.Fatalf("stale template %d", status)
	}
	current := f.call("GET", collabPrefix+"templates?threadId="+host, nil)["data"].([]any)[0]
	if object(current)["prompt"] != snapshot.Prompt {
		t.Fatalf("lost snapshot: %v", current)
	}
	if prompt, err := f.server.withPrompt(ctx, host, "base"); err != nil || prompt != "base\n\nPlease keep /work" {
		t.Fatal(prompt, err)
	}
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	unknown, queued := uuidClaude(), uuidClaude()
	for _, req := range []string{turn, unknown, queued} {
		in := collaborationInput{Source: host, Target: target, RequestID: req, Message: "test"}
		f.collabCLI("send", in, 200)
	}
	h.exec("UPDATE mira_collaboration_requests SET status='dispatching' WHERE id IN ($1,$2)", turn, unknown)
	if err := f.server.recoverCollaboration(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(id, status string) {
		t.Helper()
		v, err := f.server.collaborationReceipt(ctx, id, f.nodeID, false)
		if err != nil || v.Status != status || id == turn && v.Turn != turn {
			t.Fatal(v, err)
		}
	}
	check(turn, "running")
	check(unknown, "unknown")
	check(queued, "queued")
	// Sending into a different main conversation carries the root only for this turn.
	self := f.collabCLI("self?sourceId="+target, nil, 200)
	if self["rootId"] != host || self["parentId"] != "" {
		t.Fatal(self)
	}
	f.collabCLI("cancel", collaborationInput{RequestIDs: []string{queued}}, 200)
	check(queued, "cancelled")
	h.exec("UPDATE mira_claude_turns SET status='failed',completed_at=now() WHERE turn_id=$1", turn)
	if err := f.server.processCollaboration(ctx, turn, "running", false); err != nil {
		t.Fatal(err)
	}
	check(turn, "failed")
	f.call("POST", collabPrefix+"control", promptConfiguration{ThreadID: host, Action: "paused"})
	send := collaborationInput{Source: host, Target: target, RequestID: uuidClaude(), Message: "test"}
	f.collabCLI("send", send, 409)
	f.call("POST", collabPrefix+"control", promptConfiguration{ThreadID: host, Action: "active"})
	f.collabCLI("send", send, 200)
	h.exec("DELETE FROM mira_claude_sessions WHERE session_id=$1", host)
	check(send.RequestID, "cancelled")
	var scrubbed bool
	if e := f.server.pool.QueryRow(ctx, `SELECT (prompt='' AND template_body='' AND state='stopped' AND payload IS NULL) FROM mira_collaboration_runs JOIN mira_collaboration_requests USING(root_id) WHERE id=$1`, send.RequestID).Scan(&scrubbed); e != nil || !scrubbed {
		t.Fatal(e, scrubbed)
	}
}

func TestCollaborationOriginalPerSlot(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	if _, err := f.server.pool.Exec(ctx, retireBatchesSQL); err != nil {
		t.Fatal(err)
	}
	host, _, _ := f.reserved()
	a := agentPresetTarget{Engine: "claude", NodeID: f.nodeID}
	// Exercise Claude with a four-byte character straddling the title limit.
	original := &originalTask{Text: "  " + strings.Repeat("文", 33) + "🙂原始课题\n\n保留所有标点。\t\n", Attachments: []originalAttachment{{Path: "/work/原件.txt", Name: "原件.txt", MIME: "text/plain"}}}
	config := promptConfiguration{ThreadID: host, Name: "自动协作", Prompt: collaborationPrompt, Targets: []agentPresetTarget{a, a}, TopicID: uuidClaude(), Topic: original}
	instructions := f.call("POST", collabPrefix+"configure", config)["instructions"].(string)
	for _, needle := range []string{"a1", "a2", "--original " + config.TopicID, "每个 Agent", "独立", "工作目录", "整合"} {
		if !strings.Contains(instructions, needle) {
			t.Fatal("missing host instruction", needle)
		}
	}
	if strings.Contains(instructions, original.Text) || strings.Contains(instructions, "remainingCreates") {
		t.Fatal("unexpected host instruction content")
	}
	turns := f.collabNode()
	stop := f.server.startCollaboration(ctx)
	defer stop()
	invalid := collaborationInput{Source: host, TopicID: config.TopicID, Agent: "claude"}
	f.collabCLI("create", invalid, 400)
	invalid.Agent = "a1"
	invalid.Message = "rewritten"
	f.collabCLI("create", invalid, 400)
	var targets []string
	for i, slot := range []string{"a1", "a2"} {
		in := collaborationInput{Source: host, TopicID: config.TopicID, Agent: slot, Notify: true}
		cwd := "/test"
		if i == 1 {
			cwd = "/work/independent"
			in.Cwd = cwd
		}
		result := f.collabCLI("create", in, 200)
		if result["remainingCreates"] != float64(31-i) {
			t.Fatal(result)
		}
		targets = append(targets, result["targetId"].(string))
		select {
		case started := <-turns:
			attachments, _ := started["attachments"].([]any)
			if started["text"] != original.Text || started["cwd"] != cwd || len(attachments) != 1 || object(attachments[0])["path"] != "/work/原件.txt" || strings.Contains(fmt.Sprint(started["instructions"]), "--original") {
				t.Fatalf("unexpected delivery: %v %v", started["cwd"], started["text"])
			}
		case <-time.After(6 * time.Second):
			t.Fatal("no independent task", result)
		}
		if got := f.collabCLI("create", in, 200); got["requestId"] != result["requestId"] || got["targetId"] != result["targetId"] {
			t.Fatal("not idempotent", got)
		}
	}
	if targets[0] == targets[1] {
		t.Fatal("collapsed duplicate account slots")
	}
	// A lost configure response must not resurrect the consumed original.
	f.call("POST", collabPrefix+"configure", config)
	var clean bool
	if err := f.server.pool.QueryRow(ctx, "SELECT topic IS NULL FROM mira_collaboration_topics WHERE root_id=$1 AND topic_id=$2", host, config.TopicID).Scan(&clean); err != nil || !clean {
		t.Fatal("original still present", err)
	}
	f.collabCLI("create", collaborationInput{Source: targets[0], TopicID: config.TopicID, Agent: "a1"}, 400)
}

func TestCollaborationOverlappingTopics(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	host, _, _ := f.reserved()
	other, _, _ := f.reserved()
	turns := f.collabNode()
	stop := f.server.startCollaboration(ctx)
	defer stop()

	makeTopic := func(label string) promptConfiguration {
		return promptConfiguration{
			ThreadID: host, Name: "自动协作", Prompt: collaborationPrompt, TopicID: uuidClaude(), Cwd: "/work/" + label,
			Targets: []agentPresetTarget{{Engine: "claude", NodeID: f.nodeID, Model: label + "1"}, {Engine: "claude", NodeID: f.nodeID, Model: label + "2"}},
			Topic:   &originalTask{Text: "  课题 " + label + "\n", Attachments: []originalAttachment{{Path: "/work/" + label + ".txt"}}},
		}
	}
	a, b := makeTopic("A"), makeTopic("B")
	configure := func(config promptConfiguration, want int) {
		t.Helper()
		if status, raw := f.request("POST", collabPrefix+"configure", config, nil); status != want {
			t.Fatalf("configure %d: %s", status, raw)
		}
	}
	create := func(c promptConfiguration, slot int, remaining float64) map[string]any {
		t.Helper()
		got := f.collabCLI("create", collaborationInput{Source: host, TopicID: c.TopicID, Agent: fmt.Sprintf("a%d", slot)}, 200)
		if got["topicId"] != c.TopicID || got["remainingCreates"] != remaining {
			t.Fatalf("wrong receipt %v", got)
		}
		select {
		case p := <-turns:
			files, _ := p["attachments"].([]any)
			if p["text"] != c.Topic.Text || p["cwd"] != c.Cwd || p["model"] != c.Targets[slot-1].Model || len(files) != 1 || object(files[0])["path"] != c.Topic.Attachments[0].Path {
				t.Fatalf("incorrect dispatch for %s slot %d: %v", c.TopicID, slot, p)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("missing dispatch", got)
		}
		return got
	}

	preview := a
	preview.ThreadID, preview.Topic = "", nil
	if instructions := f.call("POST", collabPrefix+"render", preview)["instructions"].(string); !strings.Contains(instructions, "--original "+a.TopicID) {
		t.Fatal("startup lacks topic ID")
	}
	preview.ThreadID = host
	configure(preview, 400)
	preview.Topic, preview.TopicID = a.Topic, ""
	configure(preview, 400)
	configure(a, 200)
	changed := a
	changed.Topic = b.Topic
	configure(changed, 409)
	f.collabCLI("create", collaborationInput{Source: other, TopicID: a.TopicID, Agent: "a1"}, 409)
	f.collabCLI("create", collaborationInput{Source: host, TopicID: "latest", Agent: "a1"}, 400)
	first := create(a, 1, 31)
	configure(b, 200)
	configure(a, 409)
	if prompt, err := f.server.withPrompt(ctx, host, ""); err != nil || !strings.Contains(prompt, b.TopicID) || strings.Contains(prompt, a.TopicID) {
		t.Fatal("stale configuration replaced active instructions", err)
	}
	if replay := f.collabCLI("create", collaborationInput{Source: host, TopicID: a.TopicID, Agent: "a1"}, 200); replay["requestId"] != first["requestId"] || replay["targetId"] != first["targetId"] {
		t.Fatal("old create resolved to another topic", replay)
	}
	create(a, 2, 30)
	if next := create(b, 1, 29); next["requestId"] == first["requestId"] || next["targetId"] == first["targetId"] {
		t.Fatal("different topics shared a request", next)
	}
}

func TestCollaborationScrubsOutstandingTopics(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	for _, action := range []string{"stop", "delete"} {
		host := uuidClaude()
		h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$1,$2,'/work')", host, f.nodeID)
		a := agentPresetTarget{Engine: "claude", NodeID: f.nodeID}
		config := promptConfiguration{ThreadID: host, Prompt: collaborationPrompt, Targets: []agentPresetTarget{a, a}, Cwd: "/work"}
		for _, text := range []string{"A", "B"} {
			config.TopicID, config.Topic = uuidClaude(), &originalTask{Text: text}
			f.call("POST", collabPrefix+"configure", config)
		}
		if action == "delete" {
			h.exec("DELETE FROM mira_claude_sessions WHERE session_id=$1", host)
		} else {
			f.call("POST", collabPrefix+"control", promptConfiguration{ThreadID: host, Action: "stopped"})
			if status, _ := f.request("POST", collabPrefix+"configure", config, nil); status != 409 {
				t.Fatal("stale activation resurrected a stopped topic", status)
			}
		}
		var count int
		if err := f.server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_collaboration_topics WHERE root_id=$1 AND topic IS NULL AND targets='[]' AND cwd=''`, host).Scan(&count); err != nil || count != 2 {
			t.Fatal(action, err, count)
		}
	}
}

func TestCollaborationDynamicTargetsAndTemplateCreate(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	h := executionHistoryFixture{t: t, pool: f.server.pool}

	// Register a custom template & preset and two Claude accounts on the node.
	tplID := uuidClaude()
	h.exec("INSERT INTO mira_prompt_templates(id,name,prompt) VALUES($1,'办公动态调研','参与者：{{selected_agents}}，目录：{{cwd}}')", tplID)
	accA, accB := uuidClaude(), uuidClaude()
	h.exec("INSERT INTO mira_claude_accounts(node_account_id,node_id,name,enabled,configured) VALUES($1,$3,'Alpha',true,true),($2,$3,'Beta',true,true)", accA, accB, f.nodeID)
	presetTargets, _ := json.Marshal([]agentPresetTarget{
		{Engine: "claude", NodeID: f.nodeID, NodeAccountID: accA, Model: "opus", Effort: "high"},
		{Engine: "claude", NodeID: f.nodeID, NodeAccountID: accB, Model: "sonnet", Effort: "medium"},
	})
	h.exec("INSERT INTO mira_agent_presets(preset_id,name,targets) VALUES($1,'TwoAgents',$2::jsonb)", uuidClaude(), string(presetTargets))

	// Node CLI can list templates & presets (read-only).
	if st, raw := f.request("GET", collabPrefix+"templates", nil, map[string]string{"Authorization": "Bearer " + f.token, "X-Mira-Client-Type": "cli"}); st != 200 || !strings.Contains(string(raw), "办公动态调研") {
		t.Fatalf("node GET templates failed: %d %s", st, raw)
	}
	if st, raw := f.request("GET", "/v1/agent-presets", nil, map[string]string{"Authorization": "Bearer " + f.token, "X-Mira-Client-Type": "cli"}); st != 200 || !strings.Contains(string(raw), "TwoAgents") {
		t.Fatalf("node GET presets failed: %d %s", st, raw)
	}
	// Node CLI cannot mutate templates.
	if st, _ := f.request("POST", collabPrefix+"templates", promptConfiguration{Name: "Bad", Prompt: "x"}, map[string]string{"Authorization": "Bearer " + f.token, "X-Mira-Client-Type": "cli"}); st != 403 {
		t.Fatalf("node POST templates should be 403, got %d", st)
	}

	// Drive the real dispatch path against the fixture Node.
	f.collabNode()
	stop := f.server.startCollaboration(ctx)
	defer stop()
	// Create a conversation using template + dynamic team via node CLI.
	got := f.collabCLI("create", collaborationInput{
		RequestID: uuidClaude(),
		Agent:     accA,
		Cwd:       "/work",
		Message:   "调研存储架构边界",
		Template:  "办公动态调研",
		Preset:    "TwoAgents",
	}, 200)
	target, _ := got["targetId"].(string)
	if !claudeUUID(target) {
		t.Fatalf("missing created targetId: %v", got)
	}
	prompt1, err := f.server.withPrompt(ctx, target, "")
	if err != nil || !strings.Contains(prompt1, "a1 (claude opus high)") || !strings.Contains(prompt1, "a2 (claude sonnet medium)") {
		t.Fatalf("turn-1 template prompt not bound: %q %v", prompt1, err)
	}

	// Dynamically swap the research team to a single agent [Beta].
	f.collabCLI("targets", collaborationInput{}, 400)
	st, raw := f.request("POST", collabPrefix+"targets", promptConfiguration{ThreadID: target, Team: []string{"Beta"}}, map[string]string{"Authorization": "Bearer " + f.token, "X-Mira-Client-Type": "cli"})
	if st != 200 || !strings.Contains(string(raw), accB) {
		t.Fatalf("update targets failed: %d %s", st, raw)
	}
	prompt2, err := f.server.withPrompt(ctx, target, "")
	if err != nil || !strings.Contains(prompt2, "a1 (claude  )") || strings.Contains(prompt2, "a2 (") {
		t.Fatalf("updated prompt mismatch: %q %v", prompt2, err)
	}
	agents, err := f.server.collaborationAgents(ctx, target)
	if err != nil || len(agents) != 1 || agents[0].NodeAccountID != accB {
		t.Fatalf("updated agents mismatch: %+v %v", agents, err)
	}

	// Clear team -> reverts cleanly to single-agent.
	st, raw = f.request("POST", collabPrefix+"targets", promptConfiguration{ThreadID: target}, map[string]string{"Authorization": "Bearer " + f.token, "X-Mira-Client-Type": "cli"})
	if st != 200 {
		t.Fatalf("clear targets failed: %d %s", st, raw)
	}
	prompt3, err := f.server.withPrompt(ctx, target, "")
	if err != nil || !strings.Contains(prompt3, "单 Agent") {
		t.Fatalf("cleared prompt mismatch: %q %v", prompt3, err)
	}
}
