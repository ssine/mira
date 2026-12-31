package node

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCollaborationSource(t *testing.T) {
	id := "bbbbbbbb-cccc-4ddd-9eee-000000000000"
	for _, k := range []string{"MIRA_CONVERSATION_ID", "CODEX_SESSION_ID", "CLAUDE_CODE_SESSION_ID"} {
		x, err := collaborationSource(func(key string) string {
			if key == k {
				return id
			}
			return ""
		})
		if err != nil || x != id {
			t.Fatalf("%s: %s %v", k, x, err)
		}
	}
	x, e := collaborationSource(func(k string) string { return "" })
	if x != "" || e != nil {
		t.Fatal(x, e)
	}
	if _, e = collaborationSource(func(k string) string {
		if k == "MIRA_CONVERSATION_ID" {
			return "aaaaaaab-cccc-4ddd-9eee-000000000000"
		}
		return id
	}); e == nil {
		t.Fatal("conflicting identities")
	}
}
func TestCollaborationCLI(t *testing.T) {
	id := "bbbbbbbb-cccc-4ddd-9eee-000000000000"
	t.Setenv("MIRA_CONVERSATION_ID", id)
	t.Setenv("CODEX_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	text := "\n原文。\n\t多行\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data map[string]any
		if r.URL.Path != "/v1/collaboration/create" || json.NewDecoder(r.Body).Decode(&data) != nil || data["sourceId"] != id || data["message"] != text || data["notify"] != true || data["agent"] != "a1" {
			t.Errorf("unexpected request %v", data)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"targetId": id, "status": "running", "remainingCreates": 0})
	}))
	defer server.Close()
	client := &cliClient{identity: &persistedNodeState{ServerURL: server.URL}, http: server.Client()}
	if _, err := client.runCollaboration(context.Background(), []string{"create", "--agent", "a1", "--stdin", "--notify-on-complete"}, strings.NewReader(text)); err != nil {
		t.Fatal(err)
	}
}

func TestCollaborationOriginalCLI(t *testing.T) {
	topic := "aa678901-abcd-4000-9000-0123456789ab"
	id := "bbbbbbbb-cccc-4ddd-9eee-000000000000"
	t.Setenv("MIRA_CONVERSATION_ID", id)
	t.Setenv("CODEX_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		if json.NewDecoder(r.Body).Decode(&b) != nil || b["message"] != "" || b["requestId"] != "" || b["topicId"] != topic || b["sourceId"] != id || b["agent"] != "a2" || b["cwd"] != "/work/b" {
			t.Errorf("bad original delegation %v", b)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"requestId": id, "targetId": id})
	}))
	defer server.Close()
	client := &cliClient{identity: &persistedNodeState{ServerURL: server.URL}, http: server.Client()}
	args := []string{"create", "--agent", "a2", "--original", strings.ToUpper(topic), "--cwd", "/work/b"}
	if _, e := client.runCollaboration(context.Background(), args, strings.NewReader("")); e != nil {
		t.Fatal(e)
	}
	for _, bad := range [][]string{{"--original"}, {"--original", "latest"}, {"--original=", "--message", "x"}} {
		if _, e := client.runCollaboration(context.Background(), append(args[:3:3], bad...), strings.NewReader("")); e == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	for _, other := range [][]string{{"--message", "x"}, {"--stdin"}, {"--request-id", id}, {"--message="}, {"--request-id="}} {
		if _, e := client.runCollaboration(context.Background(), append(args, other...), strings.NewReader("")); e == nil {
			t.Fatalf("accepted %v", other)
		}
	}
}

func TestCollaborationTemplateAndTeamCLI(t *testing.T) {
	id := "bbbbbbbb-cccc-4ddd-9eee-000000000000"
	t.Setenv("MIRA_CONVERSATION_ID", "")
	t.Setenv("CODEX_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")

	var lastPath string
	var lastBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		lastBody = nil
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
		}
		switch r.URL.Path {
		case "/v1/collaboration/create":
			_ = json.NewEncoder(w).Encode(map[string]any{"requestId": id, "targetId": id, "status": "running"})
		case "/v1/collaboration/targets":
			_ = json.NewEncoder(w).Encode(map[string]any{"rootId": id, "targets": []any{}, "agents": []any{}})
		case "/v1/collaboration/templates", "/v1/agent-presets":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client := &cliClient{identity: &persistedNodeState{ServerURL: server.URL}, http: server.Client()}

	if _, err := client.runCollaboration(context.Background(), []string{
		"create", "--agent", "codex", "--cwd", "/work",
		"--template", "办公协作调研", "--team", "codex,claude", "--message", "调研课题",
	}, strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	if lastPath != "/v1/collaboration/create" || lastBody["template"] != "办公协作调研" {
		t.Fatalf("unexpected create payload: %s %v", lastPath, lastBody)
	}
	team, _ := lastBody["team"].([]any)
	if len(team) != 2 || team[0] != "codex" || team[1] != "claude" {
		t.Fatalf("unexpected team: %v", lastBody["team"])
	}

	if _, err := client.runCollaboration(context.Background(), []string{
		"team", id, "--agents", "a,b", "--agents", "c",
	}, strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	if lastPath != "/v1/collaboration/targets" || lastBody["threadId"] != id {
		t.Fatalf("unexpected team payload: %s %v", lastPath, lastBody)
	}
	if agents, _ := lastBody["team"].([]any); len(agents) != 3 {
		t.Fatalf("unexpected team agents: %v", lastBody["team"])
	}

	if _, err := client.runCollaboration(context.Background(), []string{"team", id, "--clear"}, strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	if _, hasTeam := lastBody["team"]; hasTeam {
		t.Fatalf("clear should omit team: %v", lastBody)
	}

	if _, err := client.runCollaboration(context.Background(), []string{"templates"}, strings.NewReader("")); err != nil || lastPath != "/v1/collaboration/templates" {
		t.Fatalf("templates failed: %s %v", lastPath, err)
	}
	if _, err := client.runCollaboration(context.Background(), []string{"presets"}, strings.NewReader("")); err != nil || lastPath != "/v1/agent-presets" {
		t.Fatalf("presets failed: %s %v", lastPath, err)
	}
}

func TestCollaborationSteerCLI(t *testing.T) {
	source, target := "bbbbbbbb-cccc-4ddd-9eee-000000000000", "aaaaaaaa-cccc-4ddd-9eee-000000000000"
	t.Setenv("MIRA_CONVERSATION_ID", source)
	t.Setenv("CODEX_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	const msg = "  保留已有工作\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&b) != nil || b["targetId"] != target || b["sourceId"] != source || b["message"] != msg {
			t.Errorf("unexpected request %v", b)
		}
		switch r.URL.Path {
		case collaborationPath + "steer":
			if b["requestId"] != source || b["notify"] != true {
				t.Errorf("lost request options %v", b)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "steer", "status": "running", "turnId": "active"})
		case collaborationPath + "send":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "queued"})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client := &cliClient{identity: &persistedNodeState{ServerURL: server.URL}, http: server.Client()}
	run := func(args ...string) (map[string]any, error) {
		out, err := client.runCollaboration(t.Context(), args, strings.NewReader(msg))
		data, _ := out.(map[string]any)
		return data, err
	}
	if got, err := run("send", target, "--steer", "--stdin", "--request-id", source, "--notify-on-complete"); err != nil || got["turnId"] != "active" {
		t.Fatal(got, err)
	}
	if got, err := run("send", target, "--message", msg); err != nil || got["status"] != "queued" {
		t.Fatal(got, err)
	}
	if _, err := run("create", "--agent", "a1", "--steer", "--stdin"); err == nil {
		t.Fatal("create accepted --steer")
	}
}
