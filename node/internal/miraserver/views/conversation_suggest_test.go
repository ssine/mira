package views

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

func TestSuggestTokens(t *testing.T) {
	tokens := suggestTokens("Mira 的侧边栏 layout_v2. x test- 好", 0)
	for _, want := range []string{"mira", "layout_v2", "test", "的侧", "侧边", "边栏"} {
		if !suggestHas(tokens, suggestHash(want)) {
			t.Errorf("missing token %q", want)
		}
	}
	// One-character words and lone Han characters carry no signal on their own.
	for _, unwanted := range []string{"x", "好", "layout_v2.", "test-", "的"} {
		if suggestHas(tokens, suggestHash(unwanted)) {
			t.Errorf("unexpected token %q", unwanted)
		}
	}
	if got := len(suggestTokens("aa bb cc dd ee", 3)); got != 3 {
		t.Errorf("token limit kept %d tokens", got)
	}
}

func TestSuggestRank(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	document := func(id, title, body string, age time.Duration) suggestDocument {
		return suggestDocumentFrom("codex", id, title, "node", "/work/"+id, now.Add(-age), body, "")
	}
	documents := []suggestDocument{
		document("projector", "检查坚果投影仪的 ADB 连接", "看看投影仪能不能连上", time.Hour),
		document("projector-body", "家里设备排查", "投影仪的 ADB 端口没有开", 2*time.Hour),
		document("mira", "Mira 侧边栏布局", "手机上的布局不对", 3*time.Hour),
		document("one-term", "投影幕布怎么选", "", 4*time.Hour),
	}
	for index := 0; index < 20; index++ {
		documents = append(documents, document(fmt.Sprintf("filler-%02d", index), "帮我看看这个问题", "帮我看看", time.Duration(index+5)*time.Hour))
	}
	corpus := newSuggestCorpus(documents, now)
	results := corpus.rank("投影仪的 ADB 又连不上了，帮我看看")
	if len(results) != suggestResults {
		t.Fatalf("got %d results, want the %d best", len(results), suggestResults)
	}
	if results[0].ThreadID != "projector" || results[1].ThreadID != "projector-body" {
		t.Fatalf("title matches must lead: %s, %s", results[0].ThreadID, results[1].ThreadID)
	}
	if results[0].Score <= results[1].Score || results[0].Cwd != "/work/projector" || results[0].Engine != "codex" || results[0].UpdatedAt == nil {
		t.Fatalf("unexpected best result: %+v", results[0])
	}
	// Among equal scores the most recently active conversation comes first.
	if results[3].ThreadID != "filler-00" && results[2].ThreadID != "filler-00" {
		t.Fatalf("recency does not break ties: %+v", results[2:4])
	}
	if got := corpus.rank("完全无关的 zzqq 内容"); len(got) != 0 {
		t.Fatalf("unknown terms matched %d conversations", len(got))
	}
	// A draft with a single known term may match on that term alone.
	if got := corpus.rank("幕布"); len(got) != 1 || got[0].ThreadID != "one-term" {
		t.Fatalf("single-term draft: %+v", got)
	}
	// With several known terms, sharing just one of them is not enough.
	for _, result := range corpus.rank("幕布 侧边栏布局") {
		if result.ThreadID == "one-term" {
			t.Fatal("a conversation sharing one term of many was offered")
		}
	}
}

func TestSuggestConversationsPostgres(t *testing.T) {
	databaseURL := os.Getenv("MIRA_VIEWS_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set MIRA_VIEWS_TEST_DATABASE_URL to run the conversation suggestion integration test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := foundation.InitializeDatabase(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	suffix := time.Now().UnixNano() % 1_000_000_000_000
	store := fmt.Sprintf("suggest-%d", suffix)
	marker := fmt.Sprintf("zq%d", suffix) // keeps other suites' rows out of every result
	nodeID := fmt.Sprintf("50000000-0000-4000-8000-%012d", suffix)
	session := func(index int) string { return fmt.Sprintf("5%d000000-0000-4000-8000-%012d", index, suffix) }
	t.Cleanup(func() {
		background := context.Background()
		for _, id := range []string{session(1), session(2)} {
			_, _ = pool.Exec(background, `DELETE FROM mira_conversation_messages WHERE engine='claude' AND thread_id=$1`, id)
			_, _ = pool.Exec(background, `DELETE FROM mira_claude_sessions WHERE session_id=$1`, id)
		}
		for _, table := range []string{"mira_conversation_messages", "mira_thread_actions", "mira_codex_thread_runtimes", "codex_store_state_entries", "codex_thread_projections", "codex_store_heads"} {
			if _, err := pool.Exec(background, "DELETE FROM "+table+" WHERE store_id=$1", store); err != nil {
				t.Errorf("cleanup %s: %v", table, err)
			}
		}
		_, _ = pool.Exec(background, `DELETE FROM codex_nodes WHERE node_id=$1`, nodeID)
	})
	exec(`INSERT INTO codex_store_heads(store_id,version,history_floor) VALUES($1,0,0)`, store)
	exec(`INSERT INTO codex_nodes(node_id,node_key,hostname,platform,architecture,node_mode,node_version,capabilities,codex_installations)
	  VALUES($1::uuid,$1::text,'suggest-test','linux','amd64','linux','test','{}','[]')`, nodeID)
	thread := func(id, title, cwd string, parent *string, updated time.Time) {
		t.Helper()
		exec(`INSERT INTO codex_thread_projections(store_id,thread_id,active_generation,item_count,title,cwd,parent_thread_id,state,through_event_seq)
		  VALUES($1,$2,2,0,$3,$4,$5,jsonb_build_object('metadata',jsonb_build_object('updated_at',$6::text)),1)`, store, id, title, cwd, parent, updated.Format(time.RFC3339))
		exec(`INSERT INTO mira_codex_thread_runtimes(store_id,thread_id,node_id) VALUES($1,$2,$3)`, store, id, nodeID)
	}
	message := func(engine, storeID, id string, generation, seq int, role, body string) {
		t.Helper()
		exec(`INSERT INTO mira_conversation_messages(engine,store_id,thread_id,generation,item_seq,role,body) VALUES($1,$2,$3,$4,$5,$6,$7)`, engine, storeID, id, generation, seq, role, body)
	}
	base := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	root := "projector"
	thread("projector", "检查坚果投影仪 "+marker, "/home/u/default", nil, base.Add(3*time.Hour))
	thread("renamed", "未命名", "/repo/mira", nil, base.Add(2*time.Hour))
	thread("child", "投影仪 子任务 "+marker, "/home/u/default", &root, base.Add(4*time.Hour))
	thread("archived", "投影仪 旧记录 "+marker, "/home/u/old", nil, base.Add(5*time.Hour))
	exec(`INSERT INTO codex_store_state_entries(store_id,field,is_root,entry_key,value) VALUES($1,'names',false,'renamed',to_jsonb($2::text))`, store, "侧边栏布局 "+marker)
	exec(`INSERT INTO mira_thread_actions(store_id,thread_id,action,operation_id,generation) VALUES($1,'archived','archive',gen_random_uuid(),2)`, store)
	// Long enough to be stored compressed, so its prefix is read from a slice.
	message("codex", store, "projector", 2, 1, "user", "投影仪的 ADB 连不上了"+strings.Repeat("，再试一次", 4000))
	message("codex", store, "projector", 2, 2, "assistant", "侧边栏布局 "+marker)
	message("codex", store, "projector", 1, 1, "user", "侧边栏布局 上一代历史 "+marker)
	message("codex", store, "renamed", 2, 1, "user", "手机上的侧边栏不对")
	exec(`INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd,title,updated_at) VALUES($1,gen_random_uuid(),$2,'/repo/tv',$3,$4)`,
		session(1), nodeID, "电视固件 "+marker, base.Add(time.Hour))
	exec(`INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd,title,archived,updated_at) VALUES($1,gen_random_uuid(),$2,'/repo/tv',$3,true,$4)`,
		session(2), nodeID, "投影仪 已归档 "+marker, base.Add(6*time.Hour))
	message("claude", "", session(1), 1, 1, "user", "给投影仪升级固件")

	service := New(pool)
	clock := base.Add(24 * time.Hour)
	service.now = func() time.Time { return clock }
	suggest := func(query string) []SuggestedConversation {
		t.Helper()
		result, err := service.SuggestConversations(ctx, store, query)
		if err != nil {
			t.Fatal(err)
		}
		return result.Body["results"].([]SuggestedConversation)
	}
	results := suggest("投影仪 " + marker)
	if len(results) != 2 {
		t.Fatalf("want the Codex root and the Claude session, got %+v", results)
	}
	if got := results[0]; got.Engine != "codex" || got.ThreadID != "projector" || got.NodeID != nodeID || got.Cwd != "/home/u/default" || got.UpdatedAt == nil {
		t.Fatalf("unexpected Codex suggestion: %+v", got)
	}
	if got := results[1]; got.Engine != "claude" || got.ThreadID != session(1) || got.NodeID != nodeID || got.Cwd != "/repo/tv" {
		t.Fatalf("unexpected Claude suggestion: %+v", got)
	}
	// A renamed conversation is matched by its current name, and only user
	// messages of the active generation are read.
	if results := suggest("侧边栏布局 " + marker); len(results) != 1 || results[0].ThreadID != "renamed" || results[0].Title != "侧边栏布局 "+marker {
		t.Fatalf("unexpected rename result: %+v", results)
	}
	if results := suggest("   "); len(results) != 0 {
		t.Fatalf("an empty draft returned %+v", results)
	}
	// The corpus is reused until it expires, then picks up new conversations.
	thread("later", "投影仪 新对话 "+marker, "/repo/new", nil, base.Add(7*time.Hour))
	service.InvalidateThreadDirectory(store)
	if results := suggest("投影仪 " + marker); len(results) != 2 {
		t.Fatalf("the cached corpus changed early: %+v", results)
	}
	clock = clock.Add(suggestCorpusTTL)
	if results := suggest("投影仪 " + marker); len(results) != 3 || results[0].ThreadID != "later" && results[1].ThreadID != "later" {
		t.Fatalf("the expired corpus was not rebuilt: %+v", results)
	}
	if _, err := service.SuggestConversations(ctx, "bad store", "x"); err == nil {
		t.Fatal("an invalid store was accepted")
	}
}
