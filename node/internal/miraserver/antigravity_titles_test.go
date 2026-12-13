package miraserver

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAntigravityParseTitle(t *testing.T) {
	for input, want := range map[string]string{
		`{"title":" 制定   旅行计划。 "}`:           "制定 旅行计划",
		"\n“整理旅行清单”\n":                       "整理旅行清单",
		"```json\n{\"title\":\"定制行程\"}\n```": "定制行程",
		"```\n整理清单\n```":                     "整理清单",
		strings.Repeat("🙂", 40):              strings.Repeat("🙂", 36),
	} {
		if got := parseAgyTitle(input); got != want {
			t.Errorf("parseAgyTitle(%.100q)=%q, want %q", input, got, want)
		}
	}
	for _, input := range []string{
		"", " \n ", "a\nb", "oops\x00", "null", `{"title":""}`, `{"title":"A","extra":"B"}`,
		`{"title":123}`, `{"title":"unfinished`, `["a"]`, strings.Repeat("x", 8193), "```json\n{}",
	} {
		if got := parseAgyTitle(input); got != "" {
			t.Errorf("accepted malformed title %.100q as %q", input, got)
		}
	}
}

func TestAntigravityBackgroundTitles(t *testing.T) {
	f := newClaudeFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.server.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	account := uuidClaude()
	exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"antigravityRuntimeV1":true,"antigravityTitleV1":true}' WHERE node_id=$1`, f.nodeID)
	exec(`INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type,configured) VALUES($1,$2,'test','api_key',true)`, account, f.nodeID)
	ws := f.collabSocket()
	requests := make(chan map[string]any, 16)
	answers := make(chan string, 16)
	var starts atomic.Int32
	go func() {
		for {
			var b map[string]any
			if ws.ReadJSON(&b) != nil {
				return
			}
			if b["type"] != "request" {
				continue
			}
			params := object(b["params"])
			result := map[string]any{"status": "ready", "runtimeId": "test"}
			switch params["action"] {
			case "start":
				starts.Add(1)
			case "title":
				requests <- params
				select {
				case result["text"] = <-answers:
				case <-ctx.Done():
					return
				}
			}
			if ws.WriteJSON(map[string]any{"type": "response", "requestId": b["requestId"], "ok": true, "result": result}) != nil {
				return
			}
		}
	}()
	receive := func() map[string]any {
		t.Helper()
		select {
		case p := <-requests:
			return p
		case <-time.After(6 * time.Second):
			t.Fatal("no title request")
			return nil
		}
	}
	const path = "/v1/antigravity/sessions"
	const initial = "临时标题"
	create := func(enable bool) string {
		t.Helper()
		body := map[string]any{"requestId": uuidClaude(), "nodeId": f.nodeID, "nodeAccountId": account, "cwd": "/work", "title": initial}
		if enable {
			body["autoTitle"] = true
		}
		id := f.call("POST", path, body)["sessionId"].(string)
		return id
	}
	send := func(id, text string) {
		t.Helper()
		body := map[string]any{"requestId": uuidClaude(), "text": text, "model": "main-model"}
		f.call("POST", path+"/"+id+"/turns", body)
		if f.call("POST", path+"/"+id+"/turns", body)["replayed"] != true {
			t.Fatal("missing replay receipt")
		}
	}
	check := func(id, title, state string) {
		t.Helper()
		row := f.call("GET", path+"/"+id, nil)
		if row["title"] != title || row["autoTitleStatus"] != state {
			t.Fatalf("got title=%v status=%v, want %q/%q", row["title"], row["autoTitleStatus"], title, state)
		}
	}
	run := func() {
		t.Helper()
		if err := f.server.runAgyTitle(ctx); err != nil {
			t.Fatal(err)
		}
	}
	due := func(id string) {
		exec("UPDATE mira_agy_sessions SET auto_title_after=now() WHERE id=$1 AND auto_title_after IS NOT NULL", id)
	}
	legacy := create(false)
	send(legacy, "已有对话")
	check(legacy, initial, "")
	named := create(true)
	f.call("PATCH", path+"/"+named, map[string]any{"title": "自定义"})
	send(named, "保留手动标题")
	check(named, "自定义", "")
	id := create(true)
	check(id, initial, "")
	send(id, "原始问题"+strings.Repeat("旅🙂", 400))
	check(id, initial, "pending")

	// The submission is already complete. Start workers independently and
	// stop during the call, then recover the expired claim without replaying input.
	stop := f.server.startAgyTitles(ctx)
	defer stop()
	first := receive()
	prompt := claudeString(first, "prompt")
	if !strings.Contains(prompt, "原始问题") || !strings.Contains(prompt, `{"title":`) || len(prompt) > 960 || !utf8.ValidString(prompt) || first["model"] != "" || first["account"] != account {
		t.Fatalf("bad first request: %v", first)
	}
	run() // A second consumer must not claim an in-flight request.
	stop()
	answers <- "unacknowledged"
	check(id, initial, "pending")
	due(id)
	answers <- `{"title":`
	run()
	if p := receive(); p["model"] != "" {
		t.Fatal("interrupted attempt consumed retry")
	}
	check(id, initial, "pending")
	run() // Retry has a delay.
	if len(requests) != 0 {
		t.Fatal("retried too early")
	}
	due(id)
	answers <- "整理旅行清单"
	run()
	if p := receive(); p["model"] != "main-model" || p["prompt"] != prompt {
		t.Fatal(p)
	}
	check(id, "整理旅行清单", "")
	exec("UPDATE mira_agy_turns SET status='completed' WHERE session_id=$1", id)
	exec("UPDATE mira_agy_sessions SET active_turn=NULL WHERE id=$1", id)
	send(id, "续聊")
	check(id, "整理旅行清单", "")
	if starts.Load() != 4 {
		t.Fatalf("turn starts=%d, want 4", starts.Load())
	}

	for _, edit := range []map[string]any{{"title": "手动命名"}, {"title": initial}, {"cancelAutoTitle": true}} {
		id = create(true)
		send(id, "保留用户决定")
		done := make(chan error, 1)
		go func() { done <- f.server.runAgyTitle(ctx) }()
		receive()
		f.call("PATCH", path+"/"+id, edit)
		answers <- `{"title":"过期结果"}`
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		want := initial
		if name, ok := edit["title"].(string); ok {
			want = name
		}
		check(id, want, "")
	}
	id = create(true)
	send(id, "模拟无效结果")
	for range 2 {
		answers <- ""
		run()
		receive()
		due(id)
	}
	check(id, initial, "failed")
	run()
	if len(requests) != 0 {
		t.Fatal("retry budget exhausted")
	}
	endpoint := "/v1/antigravity/runtimes/" + f.nodeID + "/title"
	manual := map[string]any{"nodeAccountId": account, "prompt": "最近消息"}
	answers <- "原始内容"
	if f.call("POST", endpoint, manual)["text"] != "原始内容" {
		t.Fatal("legacy response changed")
	}
	manual["normalize"] = true
	answers <- ""
	if code, _ := f.request("POST", endpoint, manual, nil); code != 502 {
		t.Fatalf("bad format status=%d", code)
	}
	answers <- `{"title":"重试成功"}`
	title := f.call("POST", endpoint, manual)["title"]
	f.call("PATCH", path+"/"+id, map[string]any{"title": title, "expectedTitle": initial})
	check(id, "重试成功", "")
}
