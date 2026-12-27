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
