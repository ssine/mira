package views

import (
	"reflect"
	"testing"
)

func record(recordType string, payload map[string]any) map[string]any {
	return map[string]any{"type": recordType, "payload": payload}
}

func TestTranscriptReasoningContentWithoutSummary(t *testing.T) {
	content := []any{map[string]any{"type": "reasoning_text", "text": "Consider the request."}}
	item := map[string]any{"type": "reasoning", "id": "rs", "summary": []any{}, "content": content}
	trace := ProjectCodexTranscript([]map[string]any{record("response_item", item)}, ProjectionOptions{})
	if len(trace) != 1 || trace[0]["kind"] != "reasoning" || trace[0]["body"] != "Consider the request." {
		t.Fatalf("readable content lost: %#v", trace)
	}
	item["summary"] = []any{map[string]any{"type": "summary_text", "text": "Short summary."}}
	if reasoningText(item) != "Short summary." {
		t.Fatal("summary must take precedence")
	}
	if reasoningText(map[string]any{"summary": []any{}, "encrypted_content": "opaque"}) != "" {
		t.Fatal("opaque content must stay hidden")
	}
	if !reflect.DeepEqual(item["content"], content) {
		t.Fatal("canonical content changed")
	}
}

func TestProjectTranscriptSeparatesImageSnapshot(t *testing.T) {
	dataURL := "data:image/png;base64,iVBORw0KGgo="
	records := []map[string]any{
		record("event_msg", map[string]any{"type": "task_started", "turn_id": "image-turn"}),
		record("response_item", map[string]any{"type": "function_call", "name": "view_image", "call_id": "image-1", "arguments": `{"path":"/tmp/chart.png"}`}),
		record("event_msg", map[string]any{"type": "item_completed", "turn_id": "image-turn", "item": map[string]any{"type": "ImageView", "id": "image-1", "path": "file:///tmp/chart.png"}}),
		record("response_item", map[string]any{"type": "function_call_output", "call_id": "image-1", "output": []any{map[string]any{"type": "input_image", "image_url": dataURL}}}),
	}
	trace := ProjectCodexTranscript(records, ProjectionOptions{Fragments: true})
	if len(trace) != 2 || trace[0]["kind"] != "tool" || trace[0]["title"] != "查看图片" {
		t.Fatalf("unexpected trace: %#v", trace)
	}
	if trace[0]["images"] != nil || trace[1]["kind"] != "image" || trace[1]["sourceItemSeq"] != int64(4) || !reflect.DeepEqual(trace[1]["image"], map[string]any{"url": dataURL}) {
		t.Fatalf("image must belong to its canonical output record: %#v", trace)
	}

	if body := stringValue(trace[0]["body"]); contains(body, "base64") {
		t.Fatalf("image leaked into body")
	}
	tail := ProjectCodexTranscript(records[3:], ProjectionOptions{InitialTurnID: "image-turn", ItemOffset: 3, Fragments: true})
	if len(tail) != 2 || tail[0]["key"] != trace[0]["key"] || tail[1]["key"] != trace[1]["key"] {
		t.Fatalf("tail: %#v", tail)
	}
}

func TestProjectTranscriptMixedFormatsAndDeduplicatesNarrative(t *testing.T) {
	old, resumed := "old", "resumed"
	items := []map[string]any{
		record("event_msg", map[string]any{"type": "task_started", "turn_id": old}),
		record("event_msg", map[string]any{"type": "item_completed", "turn_id": old, "item": map[string]any{"id": "old-user", "type": "UserMessage", "content": []any{map[string]any{"type": "text", "text": "Old request"}}}}),
		record("event_msg", map[string]any{"type": "item_completed", "turn_id": old, "item": map[string]any{"id": "old-agent", "type": "AgentMessage", "content": []any{map[string]any{"type": "text", "text": "Old response"}}}}),
		record("event_msg", map[string]any{"type": "task_started", "turn_id": resumed}),
		record("response_item", map[string]any{"id": "environment", "role": "user", "type": "message", "content": []any{map[string]any{"text": "hidden"}}, "internal_chat_message_metadata_passthrough": map[string]any{"turn_id": resumed, "content_item_kinds": []any{"environment_context"}}}),
		record("response_item", map[string]any{"id": "new-user", "role": "user", "type": "message", "content": []any{map[string]any{"text": "New request"}}, "internal_chat_message_metadata_passthrough": map[string]any{"turn_id": resumed, "content_item_kinds": []any{"user.text"}}}),
		record("event_msg", map[string]any{"type": "user_message", "message": "New request"}),
		record("event_msg", map[string]any{"type": "agent_message", "phase": "final_answer", "message": "New response"}),
		record("response_item", map[string]any{"id": "new-agent", "role": "assistant", "type": "message", "phase": "final_answer", "content": []any{map[string]any{"text": "New response"}}, "internal_chat_message_metadata_passthrough": map[string]any{"turn_id": resumed}}),
	}
	trace := ProjectCodexTranscript(items, ProjectionOptions{})
	bodies := []string{}
	for _, entry := range trace {
		bodies = append(bodies, stringValue(entry["body"]))
	}
	if !reflect.DeepEqual(bodies, []string{"Old request", "Old response", "New request", "New response"}) {
		t.Fatalf("bodies: %#v", bodies)
	}
}

func TestTranscriptUsesRolloutTurnForResponseItems(t *testing.T) {
	metadata := map[string]any{"turn_id": "provider"}
	message := func(body string) map[string]any {
		return record("response_item", map[string]any{"type": "message", "role": "assistant", "phase": "commentary",
			"content": []any{map[string]any{"type": "output_text", "text": body}}, "internal_chat_message_metadata_passthrough": metadata})
	}
	items := []map[string]any{
		record("event_msg", map[string]any{"type": "task_started", "turn_id": "first"}),
		record("event_msg", map[string]any{"type": "agent_message", "phase": "commentary", "message": "Checking"}),
		message("Checking"),
		record("response_item", map[string]any{"type": "function_call", "name": "read", "call_id": "call", "arguments": "input", "internal_chat_message_metadata_passthrough": metadata}),
		record("response_item", map[string]any{"type": "function_call_output", "call_id": "call", "output": "result"}),
		message("Summary"),
		record("compacted", map[string]any{"message": "Summary"}),
		record("event_msg", map[string]any{"type": "task_complete", "turn_id": "first", "duration_ms": 1000}),
		record("turn_context", map[string]any{"turn_id": "second", "cwd": "/second"}),
		message("Checking"),
		record("event_msg", map[string]any{"type": "agent_message", "phase": "commentary", "message": "Checking"}),
	}
	trace := assertOutlineEquivalent(t, items, nil)
	if len(trace) != 5 || trace[0]["key"] != "history-2-agent" || trace[0]["turnId"] != "first" ||
		trace[4]["turnId"] != "second" || trace[4]["body"] != "Checking" || object(trace[4]["sourceContext"])["cwd"] != "/second" {
		t.Fatalf("expected one copy of the message per turn: %#v", trace)
	}
	if trace[1]["key"] != "history-tool-first-call" || object(trace[1]["toolFragment"])["hasOutput"] != true {
		t.Fatalf("call and output must share one tool: %#v", trace[1])
	}
	if trace[2]["turnId"] != trace[3]["turnId"] || trace[2]["turnElapsedMs"] != float64(1000) {
		t.Fatalf("summary must share the compaction turn and its timing: %#v", trace[2:4])
	}
	page := ProjectCodexTranscript(items[1:5], ProjectionOptions{InitialTurnID: "first", ItemOffset: 1, Fragments: true})
	if len(page) != 2 || page[0]["key"] != trace[0]["key"] || page[1]["key"] != trace[1]["key"] || object(page[1]["toolFragment"])["output"] != "result" {
		t.Fatalf("page lost its enclosing turn: %#v", page)
	}
	if fallback := ProjectCodexTranscript(items[2:3], ProjectionOptions{}); len(fallback) != 1 || fallback[0]["turnId"] != "provider" || metadata["turn_id"] != "provider" {
		t.Fatal("standalone response must retain the original passthrough ID")
	}
	explicit := record("event_msg", map[string]any{"type": "agent_message", "turn_id": "first", "message": "Late message"})
	if got := ProjectCodexTranscript([]map[string]any{explicit}, ProjectionOptions{InitialTurnID: "second"}); len(got) != 1 || got[0]["turnId"] != "first" {
		t.Fatalf("explicit event ID must take priority over page context: %#v", got)
	}
}

func TestProjectTranscriptTimingAndErrors(t *testing.T) {
	turnID := "turn"
	items := []map[string]any{
		{"timestamp": "2026-09-05T10:00:00.000Z", "type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": turnID}},
		{"timestamp": "2026-09-05T10:00:00.120Z", "type": "event_msg", "payload": map[string]any{"type": "user_message", "turn_id": turnID, "message": "Start"}},
		{"timestamp": "2026-09-05T10:00:06.250Z", "type": "event_msg", "payload": map[string]any{"type": "agent_message", "turn_id": turnID, "message": "Finished"}},
		{"timestamp": "2026-09-05T10:00:06.400Z", "type": "event_msg", "payload": map[string]any{"type": "task_complete", "turn_id": turnID}},
	}
	trace := ProjectCodexTranscript(items, ProjectionOptions{})
	if trace[0]["completedAt"] != "2026-09-05T10:00:00.120Z" || trace[0]["elapsedMs"] != int64(120) || trace[1]["turnElapsedMs"] != int64(6400) {
		t.Fatalf("timing: %#v", trace)
	}
	errorItems := []map[string]any{{"timestamp": "2026-09-05T11:00:00.000Z", "type": "event_msg", "payload": map[string]any{"type": "task_started", "turn_id": turnID}}, {"timestamp": "2026-09-05T11:00:00.400Z", "type": "event_msg", "payload": map[string]any{"type": "task_complete", "turn_id": turnID, "error": map[string]any{"message": `{"error":{"message":"Upgrade Codex"}}`}}}}
	errors := ProjectCodexTranscript(errorItems, ProjectionOptions{})
	if len(errors) != 1 || errors[0]["kind"] != "error" || errors[0]["body"] != "Upgrade Codex" {
		t.Fatalf("error: %#v", errors)
	}
}

func TestPaginateTranscript(t *testing.T) {
	trace := make([]map[string]any, 125)
	for index := range trace {
		trace[index] = map[string]any{"key": index}
	}
	page := PaginateCodexTranscript(trace, nil, 60)
	items := page["trace"].([]map[string]any)
	if items[0]["key"] != 65 || page["nextCursor"] != "65" || page["totalTraceItems"] != 125 {
		t.Fatalf("page: %#v", page)
	}
}

func TestProjectTranscriptCompactionTokens(t *testing.T) {
	usage := func(input, total int) map[string]any {
		return record("event_msg", map[string]any{"type": "token_count", "info": map[string]any{"last_token_usage": map[string]any{"input_tokens": input, "total_tokens": total}, "model_context_window": 258400}})
	}
	items := []map[string]any{
		record("event_msg", map[string]any{"type": "task_started", "turn_id": "turn"}),
		usage(222357, 226776),
		record("compacted", map[string]any{"message": "summary"}),
		record("turn_context", map[string]any{"turn_id": "turn"}),
		usage(0, 18609),
		record("compacted", map[string]any{"message": "", "latest_token_usage_record": map[string]any{"usage": map[string]any{"input_tokens": 1234567}}}),
	}
	trace := ProjectCodexTranscript(items, ProjectionOptions{})
	if len(trace) != 2 || trace[0]["body"] != "较早的上下文已压缩（222,357 → 18,609 tokens）。" {
		t.Fatalf("compaction must show its token change: %#v", trace)
	}
	if trace[1]["body"] != "较早的上下文已压缩（压缩前 1,234,567 tokens）。" {
		t.Fatalf("a compaction without its estimate keeps the recorded size: %#v", trace[1])
	}
	if body := ProjectCodexTranscript(items[2:3], ProjectionOptions{})[0]["body"]; body != "较早的上下文已压缩。" {
		t.Fatalf("unknown token counts keep the plain notice: %#v", body)
	}
}

func TestProjectTranscriptCompactionSummary(t *testing.T) {
	summary := "Handoff instructions\n# 压缩摘要\n\n已完成检查，接下来修改页面。"
	items := []map[string]any{
		record("event_msg", map[string]any{"type": "task_started", "turn_id": "turn"}),
		record("compacted", map[string]any{"message": summary}),
		record("compacted", map[string]any{"message": "", "replacement_history": []any{map[string]any{"type": "compaction", "encrypted_content": "opaque"}}}),
		record("event_msg", map[string]any{"type": "item_completed", "item": map[string]any{"type": "contextCompaction", "id": "legacy"}}),
	}
	trace := ProjectCodexTranscript(items, ProjectionOptions{})
	if len(trace) != 3 || trace[0]["compactionSummary"] != summary || trace[0]["body"] != "较早的上下文已压缩。" {
		t.Fatalf("plaintext summary must be separate from the notice: %#v", trace)
	}
	for _, item := range trace[1:] {
		if item["kind"] != "compaction" || item["compactionSummary"] != nil {
			t.Fatalf("summary-free compaction must remain a notice: %#v", item)
		}
	}
	tail := ProjectCodexTranscript(items[1:2], ProjectionOptions{InitialTurnID: "turn", ItemOffset: 1, Fragments: true})
	if !reflect.DeepEqual(tail[0], trace[0]) {
		t.Fatalf("a raw page boundary must retain the summary: %#v", tail)
	}
	if object(items[1]["payload"])["message"] != summary {
		t.Fatal("projection modified canonical history")
	}
}

func contains(value, part string) bool {
	for index := 0; index+len(part) <= len(value); index++ {
		if value[index:index+len(part)] == part {
			return true
		}
	}
	return false
}

func TestFileContextUsesGeneratingTurnCwd(t *testing.T) {
	records := []map[string]any{
		record("turn_context", map[string]any{"turn_id": "a", "cwd": "/original"}),
		record("event_msg", map[string]any{"type": "agent_message", "message": "[file](a.md)"}),
		record("turn_context", map[string]any{"turn_id": "b", "cwd": "/changed"}),
		record("event_msg", map[string]any{"type": "agent_message", "message": "[file](a.md)"}),
	}
	trace := ProjectCodexTranscript(records, ProjectionOptions{})
	if len(trace) != 2 || object(trace[0]["sourceContext"])["cwd"] != "/original" || object(trace[1]["sourceContext"])["cwd"] != "/changed" {
		t.Fatal(trace)
	}
	tail := ProjectCodexTranscript(records[1:2], ProjectionOptions{InitialTurnID: "a", InitialCwd: "/original", Fragments: true})
	if len(tail) != 1 || object(tail[0]["sourceContext"])["cwd"] != "/original" {
		t.Fatal(tail)
	}
}
