package miraserver

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
)

func TestValidateAgentPreset(t *testing.T) {
	nodeID := uuid.NewString()
	acct1, acct2 := uuid.NewString(), uuid.NewString()

	name, targets, err := validateAgentPreset("  三引擎主力  ", []agentPresetTarget{
		{Engine: "codex", NodeID: nodeID, NodeAccountID: acct1, Model: "gpt-6.2-astra", Effort: "high", Fast: true},
		{Engine: "claude", NodeID: nodeID, NodeAccountID: "claude-default", Model: "opus", Effort: "high"},
		{Engine: "antigravity", NodeID: nodeID, NodeAccountID: acct2, Model: "gemini-4-neon", Effort: "xhigh"},
	})
	if err != nil {
		t.Fatalf("valid preset rejected: %v", err)
	}
	if name != "三引擎主力" || len(targets) != 3 || !targets[0].Fast {
		t.Fatalf("unexpected cleaned preset: %q %#v", name, targets)
	}

	for _, tc := range []struct {
		name    string
		title   string
		targets []agentPresetTarget
	}{
		{name: "empty name", title: "   ", targets: []agentPresetTarget{{Engine: "codex"}, {Engine: "claude"}}},
		{name: "control char in name", title: "bad\nname", targets: []agentPresetTarget{{Engine: "codex"}, {Engine: "claude"}}},
		{name: "single target rejected", title: "solo", targets: []agentPresetTarget{{Engine: "codex"}}},
		{name: "bad engine", title: "bad", targets: []agentPresetTarget{{Engine: "codex"}, {Engine: "unknown"}}},
		{name: "bad node id", title: "bad", targets: []agentPresetTarget{{Engine: "codex", NodeID: "bad"}, {Engine: "claude"}}},
		{name: "bad account id", title: "bad", targets: []agentPresetTarget{{Engine: "codex", NodeAccountID: "bad"}, {Engine: "claude"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := validateAgentPreset(tc.title, tc.targets)
			var httpErr *HTTPError
			if !errors.As(err, &httpErr) || httpErr.Status != 400 {
				t.Fatalf("got err=%v, want HTTP 400", err)
			}
		})
	}
}

//go:embed foundation/pending/drop_conversation_batches.sql
var retireBatchesSQL string

func TestTemplateAgentPresetsIntegration(t *testing.T) {
	f := newClaudeFixture(t)
	// The previous Server still needs this table during the rollback window.
	// Exercise all supported operations after its planned removal as well.
	id, _, _ := f.reserved()
	ctx := context.Background()
	if _, err := f.server.pool.Exec(ctx, `INSERT INTO mira_conversation_batches(batch_id,engine,thread_id) VALUES(gen_random_uuid(),'claude',$1)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.server.pool.Exec(ctx, retireBatchesSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := f.server.conversationEndpoint(ctx, id); err != nil {
		t.Fatal("retiring membership removed conversation", err)
	}
	for _, method := range []string{"GET", "POST"} {
		if code, _ := f.request(method, "/v1/conversation-batches", map[string]any{}, nil); code != 404 {
			t.Fatalf("retired route %s: %d", method, code)
		}
	}
	csrfStatus, _ := f.request("POST", "/v1/agent-presets", map[string]any{}, map[string]string{"X-Mira-CSRF": ""})
	if csrfStatus != 403 {
		t.Fatalf("unguarded presets %d", csrfStatus)
	}

	createStatus, createRaw := f.request("POST", "/v1/agent-presets", map[string]any{
		"name": "三引擎旗舰",
		"targets": []map[string]any{
			{"engine": "codex", "nodeAccountId": "", "model": "gpt-6.2-astra", "effort": "high"},
			{"engine": "claude", "nodeAccountId": "claude-default", "model": "opus", "effort": "high", "fast": true},
		},
	}, nil)
	if createStatus != 201 {
		t.Fatalf("expected 201 creating preset, got %d %s", createStatus, createRaw)
	}
	var created map[string]any
	if err := json.Unmarshal(createRaw, &created); err != nil {
		t.Fatal(err)
	}
	presetID, _ := created["presetId"].(string)
	if !claudeUUID(presetID) {
		t.Fatalf("expected UUID presetId, got %#v", created)
	}
	listed := f.call("GET", "/v1/agent-presets", nil)
	if len(listed["data"].([]any)) != 1 {
		t.Fatalf("expected 1 preset, got %#v", listed)
	}
	deleted := f.call("DELETE", "/v1/agent-presets/"+presetID, nil)
	if deleted["deleted"] != true {
		t.Fatalf("expected deleted=true, got %#v", deleted)
	}
	listedAfter := f.call("GET", "/v1/agent-presets", nil)
	if len(listedAfter["data"].([]any)) != 0 {
		t.Fatalf("expected 0 presets after delete, got %#v", listedAfter)
	}
}
