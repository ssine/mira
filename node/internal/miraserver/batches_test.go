package miraserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
)

func TestValidateBatchUpsert(t *testing.T) {
	batchID := uuid.NewString()
	t1, t2 := uuid.NewString(), uuid.NewString()

	id, members, err := validateBatchUpsert(" "+batchID+" ", []batchMemberInput{
		{Engine: "Codex", ThreadID: t1, SlotIndex: 0},
		{Engine: "claude", ThreadID: t2, SlotIndex: 1},
		{Engine: "codex", ThreadID: t1, SlotIndex: 0}, // duplicate in same request deduplicated
	})
	if err != nil {
		t.Fatalf("valid batch rejected: %v", err)
	}
	if id != batchID || len(members) != 2 || members[0].Engine != "codex" || members[1].Engine != "claude" {
		t.Fatalf("unexpected cleaned batch: id=%q members=%#v", id, members)
	}

	for _, tc := range []struct {
		name    string
		batchID string
		members []batchMemberInput
	}{
		{name: "invalid batch uuid", batchID: "not-a-uuid", members: []batchMemberInput{{Engine: "codex", ThreadID: t1}}},
		{name: "empty members", batchID: batchID, members: nil},
		{name: "bad engine", batchID: batchID, members: []batchMemberInput{{Engine: "other", ThreadID: t1}}},
		{name: "bad thread uuid", batchID: batchID, members: []batchMemberInput{{Engine: "codex", ThreadID: "abc"}}},
		{name: "negative slot", batchID: batchID, members: []batchMemberInput{{Engine: "codex", ThreadID: t1, SlotIndex: -1}}},
		{name: "huge slot", batchID: batchID, members: []batchMemberInput{{Engine: "codex", ThreadID: t1, SlotIndex: 64}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := validateBatchUpsert(tc.batchID, tc.members)
			var httpErr *HTTPError
			if !errors.As(err, &httpErr) || httpErr.Status != 400 {
				t.Fatalf("got err=%v, want HTTP 400", err)
			}
		})
	}
}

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

func TestConversationBatchesAndPresetsIntegration(t *testing.T) {
	f := newClaudeFixture(t)
	batchID := uuid.NewString()
	codexID := uuid.NewString()
	claudeID := uuid.NewString()
	agyID := uuid.NewString()

	// Incremental registration (as concurrent engines finish creating conversations)
	res1 := f.call("POST", "/v1/conversation-batches", map[string]any{
		"batchId": batchID,
		"members": []map[string]any{
			{"engine": "codex", "threadId": codexID, "slotIndex": 0},
			{"engine": "claude", "threadId": claudeID, "slotIndex": 1},
		},
	})
	if res1["batchId"] != batchID {
		t.Fatalf("unexpected batchId: %#v", res1)
	}
	res2 := f.call("POST", "/v1/conversation-batches", map[string]any{
		"batchId": batchID,
		"members": []map[string]any{
			{"engine": "antigravity", "threadId": agyID, "slotIndex": 2},
			{"engine": "codex", "threadId": codexID, "slotIndex": 0}, // idempotent repeat
		},
	})
	members, _ := res2["members"].([]any)
	if len(members) != 3 {
		t.Fatalf("expected 3 members, got %#v", members)
	}

	// Conflict when binding an existing conversation into a different batch
	conflictStatus, _ := f.request("POST", "/v1/conversation-batches", map[string]any{
		"batchId": uuid.NewString(),
		"members": []map[string]any{{"engine": "codex", "threadId": codexID, "slotIndex": 0}},
	}, nil)
	if conflictStatus != 409 {
		t.Fatalf("expected 409 conflict, got %d", conflictStatus)
	}

	// CSRF protection enforced on mutations
	csrfStatus, _ := f.request("POST", "/v1/conversation-batches", map[string]any{
		"batchId": uuid.NewString(),
		"members": []map[string]any{{"engine": "codex", "threadId": uuid.NewString(), "slotIndex": 0}},
	}, map[string]string{"X-Mira-CSRF": ""})
	if csrfStatus != 403 {
		t.Fatalf("expected 403 without CSRF, got %d", csrfStatus)
	}

	// Lookup by threadId returns the full batch in slot order
	lookup := f.call("GET", "/v1/conversation-batches?threadId="+claudeID, nil)
	data, _ := lookup["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected 1 batch in lookup, got %#v", lookup)
	}
	gotBatch := data[0].(map[string]any)
	gotMembers := gotBatch["members"].([]any)
	if len(gotMembers) != 3 || gotMembers[0].(map[string]any)["threadId"] != codexID || gotMembers[2].(map[string]any)["threadId"] != agyID {
		t.Fatalf("unexpected member ordering: %#v", gotMembers)
	}

	// Deleted Codex thread is excluded automatically from batch reads
	if _, err := f.server.pool.Exec(context.Background(), `INSERT INTO mira_thread_actions(store_id,thread_id,action,operation_id,generation) VALUES('personal',$1,'delete',$2::uuid,1)`, codexID, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	afterDelete := f.call("GET", "/v1/conversation-batches/"+batchID, nil)
	if len(afterDelete["members"].([]any)) != 2 {
		t.Fatalf("deleted codex thread should be excluded, got %#v", afterDelete["members"])
	}

	// Agent presets CRUD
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
