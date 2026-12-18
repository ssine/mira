package node

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConversationWakeCLI(t *testing.T) {
	const id = "bbbbbbbb-cccc-4ddd-9eee-000000000000"
	const wake = "bbbbbbbb-cccc-4ddd-9eee-000000000001"
	t.Setenv("MIRA_CONVERSATION_ID", id)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CODEX_SESSION_ID", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/collaboration/wake" {
			t.Errorf("bad path %s", r.URL.Path)
		}
		if r.Method == "GET" {
			if r.URL.Query().Get("threadId") != id {
				t.Error("wrong target")
			}
		} else {
			var data map[string]string
			if json.NewDecoder(r.Body).Decode(&data) != nil || data["threadId"] != id || data["id"] != wake {
				t.Errorf("bad wake %v", data)
			}
			if data["action"] == "create" && (data["message"] != "hello\n" || data["every"] != "2h" || data["after"] != "10m") {
				t.Errorf("bad wake %v", data)
			}
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()
	c := &cliClient{identity: &persistedNodeState{ServerURL: server.URL}, http: server.Client()}
	for _, args := range [][]string{{"--list"}, {"--after", "10m", "--every", "2h", "--request-id", wake, "--stdin"}, {"--pause", wake}, {"--resume", wake}, {"--now", wake}, {"--cancel", wake}} {
		if _, err := c.runCollaboration(context.Background(), append([]string{"wake"}, args...), strings.NewReader("hello\n")); err != nil {
			t.Fatal(args, err)
		}
	}
	for _, args := range [][]string{{}, {"--list", "--now", wake}, {"--after", "1m", "--at", "2030-01-01T00:00:00Z"}, {"--cancel", "bad"}, {"--pause", wake, "--after", "3m"}, {"--list", "--message", "x"}} {
		if _, err := c.runCollaboration(context.Background(), append([]string{"wake"}, args...), strings.NewReader("")); err == nil {
			t.Fatal("invalid flags accepted", args)
		}
	}
}
