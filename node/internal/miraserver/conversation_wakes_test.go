package miraserver

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestConversationWakeTiming(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	for _, c := range []wakeCommand{{}, {At: "2026-01-02T12:00:00"}, {At: "2026-01-02T11:00:00+08:00"}, {After: "-1m"}, {After: "1.5s"}, {Every: "2s"}, {At: "2026-01-02T12:00:00+08:00", After: "1h"}} {
		if _, _, err := c.schedule(now); err == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
	for _, c := range []wakeCommand{{After: "60m"}, {At: "2026-01-02T12:00:00+08:00"}, {Every: "1h"}} {
		next, _, err := c.schedule(now)
		if err != nil || next.Sub(now) != time.Hour {
			t.Fatal(c, next, err)
		}
	}
}

func TestConversationWakeLifecycle(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	thread := uuidClaude()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.server.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$1,$2,'/work')", thread, f.nodeID)
	list := func() []any { return f.collabCLI("wake?threadId="+thread, nil, 200)["data"].([]any) }
	c := wakeCommand{Thread: thread, Action: "create", ID: uuidClaude(), After: "2h", Every: "6h", Message: "检查进度"}
	a := f.collabCLI("wake", c, 200)
	b := f.call("POST", collabPrefix+"wake", c)
	if a["nextAt"] != b["nextAt"] || len(list()) != 1 {
		t.Fatal(a, b)
	}
	conflict := c
	conflict.Message = "changed"
	f.collabCLI("wake", conflict, 409)
	ctrl := func(op string) map[string]any {
		return f.collabCLI("wake", wakeCommand{Thread: thread, ID: c.ID, Action: op}, 200)
	}
	tick := func() {
		t.Helper()
		if err := f.server.queueDueWakes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ctrl("pause")
	exec("UPDATE mira_conversation_wakes SET next_at=now()-interval '7 days' WHERE id=$1", c.ID)
	tick()
	if object(list()[0])["requestId"] != nil {
		t.Fatal(list())
	}
	ctrl("resume")
	ctrl("now")
	tick()
	// No connection yet. Offline or overdue schedules produce one receipt.
	first := object(list()[0])
	if first["lastStatus"] != "queued" || first["nextAt"] != nil {
		t.Fatal(first)
	}
	tick()
	if object(list()[0])["requestId"] != first["requestId"] {
		t.Fatal(list())
	}
	ctrl("pause")
	if object(list()[0])["requestId"] != nil {
		t.Fatal(list())
	}
	ctrl("resume")
	ctrl("now")
	tick()
	// Pause raced an attempt that has just discovered the Node was offline.
	retry := object(list()[0])["requestId"].(string)
	exec("UPDATE mira_collaboration_requests SET status='dispatching' WHERE id=$1", retry)
	ctrl("pause")
	if err := f.server.retryCollaboration(ctx, retry); err != nil {
		t.Fatal(err)
	}
	if current := object(list()[0]); current["requestId"] != nil || current["paused"] != true || current["nextAt"] == nil {
		t.Fatal(current)
	}
	ctrl("resume")
	ctrl("now")
	errs := make(chan error, 4)
	for range 4 {
		go func() { errs <- f.server.queueDueWakes(ctx) }()
	}
	for range 4 {
		if e := <-errs; e != nil {
			t.Fatal(e)
		}
	}
	var count int
	if err := f.server.pool.QueryRow(ctx, "SELECT count(*) FROM mira_collaboration_requests WHERE target_id=$1 AND status='queued'", thread).Scan(&count); err != nil || count != 1 {
		t.Fatal(err, count)
	}
	active := object(list()[0])
	exec("UPDATE mira_collaboration_requests SET status='completed',payload=NULL,updated_at=now() WHERE id=$1", active["requestId"])
	after := object(list()[0])
	tm, err := time.Parse(time.RFC3339Nano, after["nextAt"].(string))
	if err != nil || time.Until(tm) < 359*time.Minute || time.Until(tm) > 361*time.Minute {
		t.Fatal(after, err)
	}
	ctrl("now")
	tick()
	exec("UPDATE mira_collaboration_requests SET status='dispatching' WHERE id=$1", object(list()[0])["requestId"])
	if err := f.server.recoverCollaboration(ctx); err != nil {
		t.Fatal(err)
	}
	unknown := object(list()[0])
	if unknown["paused"] != true || unknown["lastStatus"] != "unknown" {
		t.Fatal(unknown)
	}
	ctrl("cancel")
	ctrl("cancel")
	if len(list()) != 0 {
		t.Fatal(list())
	}
	if r := f.collabCLI("wake", c, 200); r["cancelled"] != true || r["message"] != "" {
		t.Fatal(r)
	}
	c.ID = uuidClaude()
	c.Every = ""
	c.Message = strings.Repeat("x", 4097)
	f.collabCLI("wake", c, 400)
	c.Message = "one-time"
	f.collabCLI("wake", c, 200)
	ctrl("now")
	tick()
	exec("UPDATE mira_claude_sessions SET archived=true WHERE session_id=$1", thread)
	exec("UPDATE mira_claude_sessions SET archived=false WHERE session_id=$1", thread)
	if len(list()) != 0 {
		t.Fatal(list())
	}
	if err := f.server.pool.QueryRow(ctx, "SELECT count(*) FROM mira_collaboration_requests WHERE target_id=$1 AND payload IS NOT NULL", thread).Scan(&count); err != nil || count != 0 {
		t.Fatal(err, count)
	}
}
