package views

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

func timedRecord(second int, recordType string, payload map[string]any) map[string]any {
	return map[string]any{"type": recordType, "payload": payload,
		"timestamp": time.Date(2026, 11, 1, 0, 0, second, 0, time.UTC).Format(time.RFC3339Nano)}
}

// One turn: a 10 s request, a 30 s tool, a 10 s request. A second turn stays open.
func rateTurnRecords() []map[string]any {
	first := usageRecord(usage(1000, 0, 400), usage(1000, 0, 400), "turn")
	first["timestamp"] = "2026-11-01T00:00:40Z"
	second := usageRecord(usage(2500, 1000, 1000), usage(1500, 1000, 600), "turn")
	second["timestamp"] = "2026-11-01T00:00:50Z"
	context := contextRecord("gpt-6-sol", "turn")
	context["timestamp"] = "2026-11-01T00:00:00Z"
	return []map[string]any{
		timedRecord(0, "event_msg", map[string]any{"type": "task_started", "turn_id": "turn"}),
		context,
		timedRecord(10, "response_item", map[string]any{"type": "function_call", "name": "exec_command", "call_id": "call", "arguments": "{}"}),
		timedRecord(40, "response_item", map[string]any{"type": "function_call_output", "call_id": "call", "output": "done"}),
		first,
		second,
		timedRecord(50, "event_msg", map[string]any{"type": "task_complete", "turn_id": "turn"}),
		timedRecord(60, "event_msg", map[string]any{"type": "task_started", "turn_id": "open"}),
		timedRecord(70, "response_item", map[string]any{"type": "function_call", "name": "exec_command", "call_id": "pending", "arguments": "{}"}),
	}
}

func TestActiveMillisSubtractsOverlappingIntervalsOnce(t *testing.T) {
	for _, test := range []struct {
		intervals [][2]int64
		want      int64
	}{
		{nil, 100},
		{[][2]int64{{10, 40}}, 70},
		{[][2]int64{{30, 60}, {10, 40}, {35, 45}}, 50},
		{[][2]int64{{-20, 10}, {90, 300}}, 80},
		{[][2]int64{{0, 100}}, 0},
	} {
		if got := activeMillis(0, 100, test.intervals); got != test.want {
			t.Fatalf("activeMillis(%v)=%d, want %d", test.intervals, got, test.want)
		}
	}
}

func TestCodexTurnActiveMillisExcludesToolTimeAndOpenTurns(t *testing.T) {
	records := []outlineRecord{}
	for index, record := range rateTurnRecords() {
		records = append(records, outlineRecord{sequence: int64(index + 1), record: record})
	}
	active := codexTurnActiveMillis(records)
	if len(active) != 1 || active["turn"] != 20000 {
		t.Fatalf("unexpected active time: %#v", active)
	}
}

func TestCostProjectionSumsTurnOutputTokens(t *testing.T) {
	state := NewCostProjection(false, nil)
	for _, record := range rateTurnRecords() {
		ApplyCostRecord(state, record, "")
	}
	if turn := state.turns["turn"]; turn == nil || turn.outputTokens != 1000 || state.outputTokens != 1000 {
		t.Fatalf("unexpected output tokens: %#v", state.turns["turn"])
	}
	// An unpriced model still reports how much it produced.
	unknown := NewCostProjection(false, nil)
	ApplyCostRecord(unknown, contextRecord("unlisted-model", "turn"), "")
	ApplyCostRecord(unknown, usageRecord(usage(10, 0, 7), usage(10, 0, 7), "turn"), "")
	if unknown.turns["turn"].outputTokens != 7 || unknown.turns["turn"].unpriced != 1 {
		t.Fatalf("unpriced output tokens: %#v", unknown.turns["turn"])
	}
}

func TestPostgresTurnCostsCarryOutputRate(t *testing.T) {
	endpoint := os.Getenv("MIRA_VIEWS_TEST_DATABASE_URL")
	if endpoint == "" {
		t.Skip("set MIRA_VIEWS_TEST_DATABASE_URL")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := foundation.InitializeDatabase(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := "turn-rate-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, table := range []string{"mira_conversation_records", "mira_conversation_messages", "mira_conversation_index_state",
			"codex_thread_events", "codex_thread_projections", "codex_store_events", "codex_store_heads"} {
			exec("DELETE FROM "+table+" WHERE store_id=$1", store)
		}
	})
	const operation = "5f0b7c1e-2a3d-4e55-9c1b-7d1f0a6e4b21"
	records := rateTurnRecords()
	exec(`INSERT INTO codex_store_heads(store_id,version,history_floor) VALUES($1,1,0)`, store)
	exec(`INSERT INTO codex_store_events(store_id,operation_id,event_seq,previous_event_seq,result_version,appended_item_count)
 VALUES($1,$2,1,0,1,$3)`, store, operation, len(records))
	exec(`INSERT INTO codex_thread_projections(store_id,thread_id,active_generation,item_count,state,through_event_seq)
 VALUES($1,'thread',1,$2,'{}',1)`, store, len(records))
	for index, item := range records {
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO codex_thread_events(store_id,thread_id,generation,item_seq,event_format_version,payload,payload_sha256,operation_id)
 VALUES($1,'thread',1,$2,1,$3::json,'fixture',$4)`, store, index+1, string(raw), operation)
	}
	service := New(pool)
	thread := Thread{ThreadID: "thread", Generation: 1, ItemCount: int64(len(records))}
	turns, err := service.GetTurnCosts(ctx, store, thread, []string{"turn", "open"})
	if err != nil {
		t.Fatal(err)
	}
	rate, _ := turns["turn"]["outputRate"].(map[string]any)
	if rate["outputTokens"] != int64(1000) || rate["activeMs"] != int64(20000) {
		t.Fatalf("finished turn rate: %#v", turns["turn"])
	}
	if _, present := turns["open"]["outputRate"]; present {
		t.Fatalf("an unfinished turn reported a rate: %#v", turns["open"])
	}
}
