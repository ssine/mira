package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBotCLI(t *testing.T) {
	const id = "aa678901-abcd-4000-9000-0123456789ab"
	const account = "cc678901-abcd-4000-9000-0123456789ab"
	sessions := []string{"CODEX_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "MIRA_CONVERSATION_ID"}
	for _, v := range sessions {
		t.Setenv(v, "")
	}
	if help, ok := cliHelpText([]string{"bot", "chat"}); !ok || !strings.Contains(help, "--new-home") {
		t.Fatal(help)
	}
	for topic, hint := range map[string]string{"agent presets": "mira agent presets", "template list": "mira template list", "bot view": "view open", "bot auto": "--skip-precheck"} {
		if help, ok := cliHelpText(strings.Fields(topic)); !ok || !strings.Contains(help, hint) {
			t.Fatalf("missing %s in %s help", hint, topic)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Mira-Client-Type") != "cli" {
			t.Error("missing CLI marker")
		}
		switch r.URL.Path {
		case "/v1/collaboration/agents":
			fmt.Fprintf(w, `{"data":[{"id":"a1","name":"test","nodeId":"%s","nodeAccountId":"%s","engine":"claude"},{"id":"a2","engine":"claude","nodeId":"%s"}]}`, id, account, id)
		case "/v1/nodes/resolve":
			fmt.Fprintf(w, `{"node":{"nodeId":"%s"}}`, id)
		default:
			var input map[string]any
			if r.Method != "GET" {
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Error(err)
				}
				if !conversationIDPattern.MatchString(fmt.Sprint(input["requestId"])) {
					t.Error("missing idempotency key")
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"method": r.Method, "path": r.URL.RequestURI(), "input": input})
		}
	}))
	defer server.Close()
	c := &cliClient{identity: &persistedNodeState{ServerURL: server.URL}, http: server.Client()}
	send := func(args, input, method, path string) map[string]any {
		t.Helper()
		result, err := c.runBot(context.Background(), strings.Fields(args), strings.NewReader(input))
		if err != nil {
			t.Fatal(args, err)
		}
		v := result.(map[string]any)
		if v["method"] != method || v["path"] != "/v1/bots"+path {
			t.Fatal(args, v)
		}
		resultBody, _ := v["input"].(map[string]any)
		return resultBody
	}
	for _, key := range sessions {
		t.Setenv(key, id)
		send("self", "", "GET", "/self?sourceId="+id)
		t.Setenv(key, "")
	}
	send("list --include-archived", "", "GET", "?includeArchived=1")
	send("get office", "", "GET", "/office")
	send("conversations office --include-quiet --limit 10", "", "GET", "/office/conversations?includeQuiet=1&limit=10")
	v := send("create --agent a1 --slug office --name Office --cwd /work --context-file SOUL.md --context-file MEMORY.md --instructions test --model m --effort high --fast --template demo --preset team --request-id "+id, "", "POST", "")
	target := v["defaultAgent"].(map[string]any)
	if target["nodeAccountId"] != account || target["model"] != "m" || target["fast"] != true || len(v["contextFiles"].([]any)) != 2 || v["requestId"] != id || v["presetId"] != "team" {
		t.Fatal(v)
	}
	raw := `{"slug":"office","name":"Office","cwd":"/work","defaultAgent":{"engine":"claude","nodeId":"` + id + `"}}`
	send("create --stdin", raw, "POST", "")
	file := filepath.Join(t.TempDir(), "bot.json")
	if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	send("create --file "+file, "", "POST", "")
	v = send("update office --engine codex --account "+account+" --node fixture --expected-revision 4 --pinned=false --sort-order 9 --clear-context-files --description desc", "", "PATCH", "/office")
	if v["expectedRevision"] != float64(4) || v["pinned"] != false || v["sortOrder"] != float64(9) || len(v["contextFiles"].([]any)) != 0 || v["defaultAgent"].(map[string]any)["nodeId"] != id {
		t.Fatal(v)
	}
	for action, status := range map[string]string{"pause": "paused", "resume": "active", "archive": "archived", "unarchive": "paused"} {
		if v := send(action+" office", "", "PATCH", "/office"); v["status"] != status {
			t.Fatal(v)
		}
	}
	t.Setenv("MIRA_CONVERSATION_ID", id)
	v = send("chat office --new-home --stdin --notify-on-complete", "  原始任务\n", "POST", "/office/conversations")
	if v["sourceId"] != id || v["notify"] != true || v["role"] != "home" || v["newHome"] != true || v["message"] != "  原始任务\n" {
		t.Fatal(v)
	}
	for _, role := range []string{"side", "task", "home"} {
		if v := send("chat office --"+role+" --message test", "", "POST", "/office/conversations"); v["role"] != role {
			t.Fatal(v)
		}
	}
	t.Setenv("MIRA_CONVERSATION_ID", "")
	send("auto list", "", "GET", "/automations")
	send("auto list --bot office", "", "GET", "/office/automations")
	path := "/automations/" + id
	send("auto get "+id, "", "GET", path)
	v = send("auto create office --name check --every 10m --mode reuse --precheck /check --precheck-arg=--test --precheck-cwd /work --precheck-stdout --precheck-timeout 15 --missed skip --max-failures 2 --max-runs-per-day 10 --agent a1 --template t --preset "+id+" --stdin", "  x\n", "POST", "/office/automations")
	pc := v["precheck"].(map[string]any)
	if v["enabled"] != false || v["prompt"] != "  x\n" || v["periodSeconds"] != float64(600) || pc["args"].([]any)[0] != "--test" || pc["passStdout"] != true || pc["timeoutSeconds"] != float64(15) || v["agentOverride"].(map[string]any)["nodeAccountId"] != account {
		t.Fatal(v)
	}
	v = send("auto create office --name once --at 2027-05-10T09:00:00+08:00 --file "+file+" --enable", "", "POST", "/office/automations")
	if v["prompt"] != raw || v["triggerKind"] != "once" || v["enabled"] != true {
		t.Fatal(v)
	}
	v = send("auto update "+id+" --manual --expected-revision 4 --clear-precheck --clear-agent --disabled", "", "PATCH", path)
	if pc, ok := v["precheck"]; !ok || pc != nil || v["triggerKind"] != "manual" || v["enabled"] != false {
		t.Fatal(v)
	}
	send("auto pause "+id, "", "PATCH", path)
	send("auto resume "+id, "", "PATCH", path)
	send("auto delete "+id, "", "DELETE", path)
	send("auto run "+id, "", "POST", path+"/run")
	if v = send("auto rerun "+id+" --skip-precheck", "", "POST", "/runs/"+id+"/rerun"); v["skipPrecheck"] != true {
		t.Fatal(v)
	}
	send("auto runs "+id+" --limit 4", "", "GET", path+"/runs?limit=4")
	send("runs office --limit 8 --cursor test", "", "GET", "/office/runs?cursor=test&limit=8")
	send("stats office --days 14", "", "GET", "/office/stats?days=14")
	for _, key := range sessions {
		t.Setenv(key, id)
		if v = send("auto noop --detail clean", "", "POST", "/automations/noop"); v["sourceConversationId"] != id || v["detail"] != "clean" {
			t.Fatal(v)
		}
		t.Setenv(key, "")
	}
	for _, arg := range []string{"auto noop", "auto create office --name x --message y --every 59s", "auto update " + id + " --name x", "auto run bad", "stats office --days 0", "auto create office --name x --message y --manual --enable --disabled", "auto create office --name xx --at 2026-01-01 --stdin", "auto create office --name xx --manual --every 1m --stdin", "auto create office --name x --manual --precheck-arg arg --message t"} {
		if _, e := c.runBot(context.Background(), strings.Fields(arg), strings.NewReader("test")); e == nil {
			t.Error(arg)
		}
	}
	send("view list office", "", "GET", "/office/views")
	for kind, flags := range map[string]string{"file": "--node fixture --path /work/a.html", "site": "--site " + id, "url": "--url https://example.org"} {
		if v = send("view add office --name Portal "+flags, "", "POST", "/office/views"); v["kind"] != kind {
			t.Fatal(v)
		}
	}
	send("view replace office --expected-revision 2 --stdin", `{"views":[]}`, "PUT", "/office/views")
	send("view remove office "+id, "", "DELETE", "/office/views")
	for _, arg := range []string{"self", "get", "list other", "conversations office --limit 0", "create --stdin", "create --agent claude", "update office --name a", "pause office --request-id abc", "chat office --stdin --message x", "chat office --side --home --message x", "chat office --message x --notify-on-complete", "view remove office not-uuid", "view replace office --stdin"} {
		if _, err := c.runBot(context.Background(), strings.Fields(arg), strings.NewReader("bad")); err == nil {
			t.Errorf("accepted %s", arg)
		}
	}
	t.Setenv("CODEX_SESSION_ID", id)
	t.Setenv("MIRA_CONVERSATION_ID", account)
	if _, err := c.runBot(context.Background(), []string{"self"}, strings.NewReader("")); err == nil {
		t.Fatal("accepted conflicting sessions")
	}
}

func TestBotWorkCLI(t *testing.T) {
	const item = "aa678901-abcd-4000-9000-0123456789ab"
	const decision = "bc678901-abcd-4000-9000-0123456789ab"
	const source = "cc678901-abcd-4000-9000-0123456789ab"
	const items, decisions = "/v1/bots/items", "/v1/bots/decisions"
	for _, key := range []string{"MIRA_CONVERSATION_ID", "CLAUDE_CODE_SESSION_ID", "CODEX_SESSION_ID"} {
		t.Setenv(key, "")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{}
		if r.Method != "GET" {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !conversationIDPattern.MatchString(fmt.Sprint(body["requestId"])) {
				t.Errorf("invalid request %v: %v", body, err)
			}
		}
		body["route"] = r.Method + " " + r.URL.RequestURI()
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer server.Close()
	c := &cliClient{identity: &persistedNodeState{ServerURL: server.URL}, http: server.Client()}
	send := func(args, stdin, route string) map[string]any {
		t.Helper()
		result, err := c.runBot(context.Background(), strings.Fields(args), strings.NewReader(stdin))
		if err != nil {
			t.Fatal(args, err)
		}
		body := result.(map[string]any)
		if body["route"] != route {
			t.Fatal(args, body)
		}
		return body
	}
	send("item list --state open --bot office --limit 4 --cursor page", "", "GET "+items+"?bot=office&cursor=page&limit=4&state=open")
	send("item get "+item, "", "GET "+items+"/"+item)
	t.Setenv("CLAUDE_CODE_SESSION_ID", source)
	v := send("item upsert --title 周报 --bot office --key report --suppress-days 3 --reopen --priority 2 --tag a --tag b --ref https://example.org --request-id "+decision, "", "POST "+items+"/upsert")
	if v["sourceConversationId"] != source || v["externalKey"] != "report" || v["suppressDays"] != float64(3) || v["reopen"] != true || v["requestId"] != decision || len(v["tags"].([]any)) != 2 || v["priority"] != float64(2) {
		t.Fatal(v)
	}
	v = send("item update "+item+" --stdin --expected-revision 2 --state waiting --waiting-reason approval", `{"summary":"new","snoozeUntil":null}`, "PATCH "+items+"/"+item)
	if v["expectedRevision"] != float64(2) || v["summary"] != "new" || v["waitingReason"] != "approval" || v["sourceConversationId"] != nil {
		t.Fatal(v)
	}
	for cmd, state := range map[string]string{"done": "done", "cancel": "cancelled", "reopen": "planned"} {
		v = send("item "+cmd+" "+item, "", "PATCH "+items+"/"+item)
		if v["state"] != state {
			t.Fatal(v)
		}
	}
	const text = "  保留换行\n"
	if v = send("item work "+item+" --stdin", text, "POST "+items+"/"+item+"/work"); v["message"] != text {
		t.Fatal(v)
	}
	v = send("ask "+item+" --bot office --title 报告 --question 选择 --option a:选项一* --option b:选项二 --multi --draft-stdin --draft-label 备注 --badge 加急 --ref https://example.org --record --notify push --supersede --allow-comment=false", text, "POST "+items+"/"+item+"/decisions")
	choice, draft := v["choice"].(map[string]any), v["draft"].(map[string]any)
	if v["sourceConversationId"] != source || v["resolveMode"] != "record" || v["allowComment"] != false || v["notifyLevel"] != "push" || v["supersede"] != true || choice["mode"] != "multiple" || choice["recommended"].([]any)[0] != "a" || draft["text"] != text || draft["editable"] != true || draft["label"] != "备注" || len(v["badges"].([]any)) != 1 || len(v["references"].([]any)) != 1 {
		t.Fatal(v)
	}
	file := filepath.Join(t.TempDir(), "ask.json")
	if err := os.WriteFile(file, []byte(`{"title":"test","decisionKey":"key","draft":{"text":"old","editable":false}}`), 0600); err != nil {
		t.Fatal(err)
	}
	v = send("ask --file "+file+" --draft-stdin", text, "POST "+decisions)
	if d := v["draft"].(map[string]any); d["editable"] != false || d["text"] != text || v["decisionKey"] != "key" {
		t.Fatal(v)
	}
	v = send("ask --stdin", `{"title":"test","resolveMode":"record"}`, "POST "+decisions)
	if v["title"] != "test" || v["sourceConversationId"] != source {
		t.Fatal(v)
	}
	send("decision list --status open --item "+item, "", "GET "+decisions+"?itemId="+item+"&status=open")
	path := decisions + "/" + decision
	send("decision get "+decision, "", "GET "+path)
	v = send("decision answer "+decision+" --draft-stdin --option a --option b --comment 通过 --close done", text, "POST "+path+"/answer")
	if v["draft"] != text || v["comment"] != "通过" || v["closeItem"] != "done" || len(v["selected"].([]any)) != 2 {
		t.Fatal(v)
	}
	v = send("decision answer "+decision+" --stdin --reply-conversation "+source, `{"draft":"确认"}`, "POST "+path+"/answer")
	if v["replyConversationId"] != source || v["draft"] != "确认" {
		t.Fatal(v)
	}
	send("decision withdraw "+decision, "", "POST "+path+"/withdraw")
	if v = send("decision dispatch "+decision+" --new-side", "", "POST "+path+"/dispatch"); v["newSide"] != true {
		t.Fatal(v)
	}
	send("inbox list --bot unbound --bucket needs_you", "", "GET /v1/inbox?bot=unbound&bucket=needs_you")
	send("inbox summary", "", "GET /v1/inbox/summary")
	v = send("inbox read --item "+item+" --item-revision 3 --decision "+decision+" --decision-revision 2", "", "POST /v1/inbox/read")
	if v["itemId"] != item || v["decisionId"] != decision || v["itemRevision"] != float64(3) || v["decisionRevision"] != float64(2) {
		t.Fatal(v)
	}
	for _, bad := range []string{
		"item", "item get bad", "item cancel " + item + " --reason x --result y", "item list --limit 101", "item work " + item + " --message text --stdin", "item update " + item + " --expected-revision -1",
		"ask --option a:x --option a:y", "ask --multi", "ask --option a:x* --option b:y*", "ask --ref javascript:alert", "ask --record --reply-conversation " + source,
		"ask --draft x --draft-stdin", "ask --draft-stdin --stdin", "ask --source-conversation " + item, "ask --stdin", "ask --request-id bad",
		"decision dispatch " + decision + " --new-side --reply-conversation " + source, "decision answer " + decision + " --close open", "inbox read", "inbox list --state working",
	} {
		if _, err := c.runBot(context.Background(), strings.Fields(bad), strings.NewReader("invalid")); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	t.Setenv("CODEX_SESSION_ID", item)
	if _, err := c.runBot(context.Background(), []string{"item", "upsert", "--title", "test"}, strings.NewReader("")); err == nil {
		t.Fatal("accepted conflicting sessions")
	}
}

func TestBotCLIConflictIncludesCurrentDecision(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"code":"decision_conflict","error":"already answered","current":{"status":"answered","revision":2}}`)
	}))
	defer server.Close()
	c := &cliClient{identity: &persistedNodeState{ServerURL: server.URL}, http: server.Client()}
	_, err := c.runBot(context.Background(), []string{"decision", "answer", "aa678901-abcd-4000-9000-0123456789ab"}, strings.NewReader(""))
	if err == nil {
		t.Fatal("expected conflict")
	}
	var out strings.Builder
	printCLIError(&out, cliOptions{JSON: true}, err)
	var envelope struct {
		Error struct{ Current struct{ Status string } }
	}
	if err := json.Unmarshal([]byte(out.String()), &envelope); err != nil || envelope.Error.Current.Status != "answered" {
		t.Fatal(out.String(), err)
	}
}

func TestBotViewOpen(t *testing.T) {
	const id = "aa678901-abcd-4000-9000-0123456789ab"
	for _, tc := range []struct{ kind, path, addr, flags, want string }{
		{"file", "/work/a + b?#.html", "", "--website", "/files.html?nodeId=" + id + "&path=%2Fwork%2Fa+%2B+b%3F%23.html&view=site"},
		{"site", "/reports/?team=a#today", "", "", "https://p-report.example.test/reports/?team=a#today"},
		{"url", "", "https://example.test/docs", "", "https://example.test/docs"},
		{"site", "//other.example.test", "", "", ""},
		{"site", "/\\other.example.test", "", "", ""},
		{"url", "", "https://example.test", "--website", ""},
		{"url", "", "javascript:alert(1)", "", ""},
	} {
		t.Run(tc.kind+tc.path+tc.flags, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("unexpected write")
				}
				switch r.URL.Path {
				case "/v1/bots/office/views":
					v := map[string]string{"id": id, "name": "test", "kind": tc.kind, "path": tc.path, "url": tc.addr, "nodeId": id, "siteId": id}
					json.NewEncoder(w).Encode(map[string]any{"data": []any{v}})
				case "/v1/sites/" + id:
					fmt.Fprint(w, `{"url":"https://p-report.example.test"}`)
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
				}
			}))
			defer server.Close()
			c := &cliClient{identity: &persistedNodeState{ServerURL: server.URL}, http: server.Client()}
			got, err := c.runBot(t.Context(), strings.Fields("view open office "+id+" "+tc.flags), strings.NewReader(""))
			if tc.want == "" {
				if err == nil {
					t.Error("accepted invalid view")
				}
				return
			}
			want := tc.want
			if tc.kind == "file" {
				want = server.URL + want
			}
			if err != nil || got.(map[string]any)["url"] != want {
				t.Fatalf("got %v, %v want %s", got, err, want)
			}
		})
	}
}
