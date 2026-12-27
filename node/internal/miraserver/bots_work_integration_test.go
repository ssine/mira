package miraserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func botPost(f *claudeFixture, path string, in map[string]any) map[string]any {
	f.t.Helper()
	in["requestId"] = uuidClaude()
	return botCLI(f, "POST", path, in, 200)
}

func botPatch(f *claudeFixture, id string, in map[string]any) map[string]any {
	f.t.Helper()
	in["requestId"] = uuidClaude()
	return botCLI(f, "PATCH", "/items/"+id, in, 200)
}

func TestBotItemUpsertAndWork(t *testing.T) {
	f := newClaudeFixture(t)
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	bot := botCLI(f, "POST", "", botInput(f), 200)
	in := map[string]any{"externalKey": "plan", "title": "delivery", "summary": "first", "tags": []string{"dev"}, "doneMeans": "confirmation"}
	item := botPost(f, "/office/items/upsert", in)
	id := item["id"].(string)
	again := botPost(f, "/items/upsert", map[string]any{"botId": bot["id"], "externalKey": "plan", "summary": "second"})
	if again["id"] != id || again["summary"] != "second" || again["revision"] != float64(2) || again["doneMeans"] != "confirmation" {
		t.Fatal(again)
	}
	botCLI(f, "PATCH", "/items/"+id, map[string]any{"requestId": uuidClaude(), "expectedRevision": 1, "state": "done"}, 409)
	botPatch(f, id, map[string]any{"state": "cancelled"})
	skip := botPost(f, "/office/items/upsert", in)
	if skip["reason"] != "recently_cancelled" || skip["skipped"] != true || object(skip["item"])["id"] != id {
		t.Fatal(skip)
	}
	in["reopen"] = true
	opened := botPost(f, "/office/items/upsert", in)
	if opened["id"] != id || opened["closedAt"] != nil || opened["state"] != "planned" {
		t.Fatal(opened)
	}
	listed := botCLI(f, "GET", "/office/items?state=open", nil, 200)["data"].([]any)
	if len(listed) != 1 {
		t.Fatal(listed)
	}
	path := "/items/" + id + "/work"
	first := botPost(f, path, map[string]any{"message": "follow up"})
	request, thread := first["requestId"].(string), uuidClaude()
	botCLI(f, "POST", path, map[string]any{"requestId": uuidClaude()}, 409)
	h.exec("UPDATE mira_collaboration_requests SET status='dispatching' WHERE id=$1", request)
	h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$2,$3,'/work')", thread, request, f.nodeID)
	if err := f.server.recoverCollaboration(context.Background()); err != nil {
		t.Fatal(err)
	}
	self := botCLI(f, "GET", "/self?sourceId="+thread, nil, 200)
	if self["role"] != "task" || self["itemId"] != id {
		t.Fatal(self)
	}
	detail := botCLI(f, "GET", "/items/"+id, nil, 200)
	if detail["ownerConversationId"] != thread || detail["state"] != "working" {
		t.Fatal(detail)
	}
	second := botPost(f, path, map[string]any{"message": "more"})
	if second["kind"] != "send" || second["targetId"] != thread {
		t.Fatal(second)
	}
	inferred := botPost(f, "/items/upsert", map[string]any{"sourceConversationId": thread, "title": "auto"})
	if inferred["botId"] != bot["id"] {
		t.Fatal(inferred)
	}
	h.exec("UPDATE mira_claude_sessions SET archived=true WHERE session_id=$1", thread)
	if next := botPost(f, path, map[string]any{}); next["kind"] != "create" || next["sourceId"] != nil {
		t.Fatal(next)
	}
	botPatch(f, id, map[string]any{"state": "cancelled"})
	h.exec("UPDATE mira_bot_items SET closed_at=now()-interval '15 days' WHERE id=$1", id)
	delete(in, "reopen")
	if fresh := botPost(f, "/office/items/upsert", in); fresh["id"] == id || fresh["skipped"] == true {
		t.Fatal(fresh)
	}
}

func TestBotInboxAndRecord(t *testing.T) {
	f := newClaudeFixture(t)
	botCLI(f, "POST", "", botInput(f), 200)
	for _, state := range []string{"suggested", "waiting", "working", "planned", "done"} {
		botPost(f, "/office/items/upsert", map[string]any{"state": state, "title": state})
	}
	botPost(f, "/items/upsert", map[string]any{"title": "later", "snoozeUntil": time.Now().Add(2 * time.Hour).Format(time.RFC3339)})
	ask := map[string]any{"title": "ask", "resolveMode": "record", "notifyLevel": "push"}
	d := botPost(f, "/decisions", ask)
	id := d["itemId"].(string)
	ask["itemId"] = id
	ask["requestId"] = uuidClaude()
	conflict := botCLI(f, "POST", "/decisions", ask, 409)
	if object(conflict["current"])["id"] != d["id"] {
		t.Fatal(conflict)
	}
	ask["supersede"] = true
	next := botPost(f, "/items/"+id+"/decisions", ask)
	if old := botCLI(f, "GET", "/decisions/"+d["id"].(string), nil, 200); old["status"] != "superseded" {
		t.Fatal(old)
	}
	summary := f.call("GET", "/v1/inbox/summary", nil)
	g := object(summary["global"])
	for key, want := range map[string]int{"needsYou": 1, "suggested": 1, "working": 2, "waiting": 1, "snoozed": 1, "closedRecent": 1, "unreadItems": 7} {
		if g[key] != float64(want) {
			t.Fatal(summary)
		}
	}
	if len(summary["byBot"].([]any)) != 2 {
		t.Fatal(summary)
	}
	for bucket, want := range map[string]int{"needs_you": 1, "suggested": 1, "active": 2, "waiting": 1, "snoozed": 1, "closed": 1, "all": 7} {
		if rows := f.call("GET", "/v1/inbox?bucket="+bucket, nil)["data"].([]any); len(rows) != want {
			t.Fatal(bucket, rows)
		}
	}
	page := f.call("GET", "/v1/inbox?bucket=all&bot=office&limit=2", nil)
	if len(page["data"].([]any)) != 2 || page["nextCursor"] == "" {
		t.Fatal(page)
	}
	page2 := f.call("GET", "/v1/inbox?bucket=all&bot=office&cursor="+url.QueryEscape(page["nextCursor"].(string)), nil)
	if len(page2["data"].([]any)) != 3 {
		t.Fatal(page2)
	}
	item := botCLI(f, "GET", "/items/"+id, nil, 200)
	if item["needsYou"] != true || len(item["decisionHistory"].([]any)) != 2 {
		t.Fatal(item)
	}
	read := map[string]any{"itemId": id, "itemRevision": item["revision"], "decisionId": next["id"], "decisionRevision": next["revision"], "requestId": uuidClaude()}
	f.call("POST", "/v1/inbox/read", read)
	read["requestId"], read["itemRevision"] = uuidClaude(), 1
	if result := f.call("POST", "/v1/inbox/read", read); result["itemReadRevision"] != item["revision"] {
		t.Fatal(result)
	}
	entry := object(f.call("GET", "/v1/inbox?bot=unbound", nil)["data"].([]any)[0])
	if entry["needsYou"] != true || entry["unread"] != false || object(entry["openDecision"])["status"] != "open" {
		t.Fatal(entry)
	}
	a := botPost(f, "/decisions/"+next["id"].(string)+"/answer", map[string]any{"closeItem": "done"})
	if a["replyRequestId"] != "" || a["answerSource"] != "cli" || a["readRevision"] != a["revision"] {
		t.Fatal(a)
	}
	if done := botCLI(f, "GET", "/items/"+id, nil, 200); done["state"] != "done" || done["needsYou"] != false {
		t.Fatal(done)
	}
	var n int
	if err := f.server.pool.QueryRow(context.Background(), "SELECT count(*) FROM mira_collaboration_requests").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestBotDecisionConcurrentAnswer(t *testing.T) {
	f := newClaudeFixture(t)
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	thread := uuidClaude()
	h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$1,$2,'/work')", thread, f.nodeID)
	d := botPost(f, "/decisions", map[string]any{"title": "ordinary", "sourceConversationId": thread, "choice": map[string]any{"mode": "single", "options": []decisionOption{{ID: "yes", Label: "go"}, {ID: "no", Label: "stop"}}}, "draft": decisionDraft{Text: "draft", Editable: true}})
	if d["botId"] != "" || d["replyConversationId"] != thread {
		t.Fatal(d)
	}
	summary := object(botCLI(f, "GET", "/items?state=needs_you&bot=unbound", nil, 200)["data"].([]any)[0])
	if card := object(summary["openDecision"]); card["id"] != d["id"] || card["draft"] != nil || card["choice"] != nil {
		t.Fatal(summary)
	}
	inbox := object(f.call("GET", "/v1/inbox?bot=unbound", nil)["data"].([]any)[0])
	if card := object(inbox["openDecision"]); card["draft"] == nil || card["choice"] == nil {
		t.Fatal(inbox)
	}
	path := "/decisions/" + d["id"].(string) + "/answer"
	for _, ids := range [][]string{{"bad"}, {"yes", "no"}, {}} {
		botCLI(f, "POST", path, map[string]any{"requestId": uuidClaude(), "selected": ids}, 400)
	}
	type result struct {
		web    bool
		status int
		data   map[string]any
		input  map[string]any
	}
	done := make(chan result, 2)
	for _, web := range []bool{true, false} {
		go func() {
			in := map[string]any{"requestId": uuidClaude(), "selected": []string{"yes"}, "draft": "  final\n", "comment": "now", "expectedRevision": 1}
			raw, _ := json.Marshal(in)
			r := httptest.NewRequest("POST", "/v1/bots"+path, strings.NewReader(string(raw)))
			if web {
				r.Header.Set("Cookie", f.cookie)
				r.Header.Set("X-Mira-CSRF", f.csrf)
			} else {
				r.Header.Set("Authorization", "Bearer "+f.token)
				r.Header.Set("X-Mira-Client-Type", "cli")
			}
			w := httptest.NewRecorder()
			f.server.ServeHTTP(w, r)
			var v map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &v)
			done <- result{web, w.Code, v, in}
		}()
	}
	a, b := <-done, <-done
	if b.status == 200 {
		a, b = b, a
	}
	if a.status != 200 || b.status != 409 || object(b.data["current"])["status"] != "answered" {
		t.Fatal(a, b)
	}
	if a.data["deliveryStatus"] != "queued" || a.data["replyRequestId"] != a.input["requestId"] {
		t.Fatal(a)
	}
	var replay map[string]any
	if a.web {
		replay = f.call("POST", "/v1/bots"+path, a.input)
		if replay["answerSource"] != "admin_web" {
			t.Fatal(replay)
		}
	} else {
		replay = botCLI(f, "POST", path, a.input, 200)
	}
	if replay["replyRequestId"] != a.input["requestId"] {
		t.Fatal(replay)
	}
	var n int
	var text string
	if err := f.server.pool.QueryRow(context.Background(), `SELECT count(*),max(payload->>'text') FROM mira_collaboration_requests WHERE target_id=$1 AND kind='send'`, thread).Scan(&n, &text); err != nil || n != 1 || !strings.HasPrefix(text, "[Mira 用户决策]\n") || !strings.Contains(text, `"draft":"  final\n"`) {
		t.Fatal(n, text, err)
	}
	h.exec("UPDATE mira_collaboration_requests SET status='completed' WHERE id=$1", replay["replyRequestId"])
	if v := botCLI(f, "GET", "/decisions?status=answered", nil, 200); object(v["data"].([]any)[0])["deliveryStatus"] != "completed" {
		t.Fatal(v)
	}
}

func TestBotDecisionDispatchAndAlerts(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	f.server.config.Foundation.CodexStoreEndpoint = "https://console.example.org/"
	h.exec("INSERT INTO mira_node_notification_subscriptions(node_id,session_id) SELECT $1,session_id FROM mira_admin_sessions LIMIT 1", f.nodeID)
	botCLI(f, "POST", "", botInput(f), 200)
	thread, alternate := uuidClaude(), uuidClaude()
	for _, id := range []string{thread, alternate} {
		h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$1,$2,'/work')", id, f.nodeID)
	}
	ask := map[string]any{"botId": "office", "sourceConversationId": thread, "title": "SECRET title", "context": "SECRET text", "draft": decisionDraft{Text: "SECRET draft", Editable: true}, "notifyLevel": "push"}
	d := botPost(f, "/decisions", ask)
	id := d["id"].(string)
	var link, delivery string
	if err := f.server.pool.QueryRow(ctx, `SELECT delivery_id::text,url FROM mira_node_notification_deliveries WHERE kind='alert' AND level='warning'`).Scan(&delivery, &link); err != nil || link != "https://console.example.org/?view=inbox&decision="+id {
		t.Fatal(link, err)
	}
	// Simulate the interval after an alert was sent but before the ACK.
	h.exec("UPDATE mira_node_notification_deliveries SET next_attempt_at=now()+interval '30 seconds'")
	h.exec("UPDATE mira_claude_sessions SET archived=true WHERE session_id=$1", thread)
	a := botPost(f, "/decisions/"+id+"/answer", map[string]any{"comment": "SECRET comment"})
	if a["deliveryUnavailable"] != true || a["status"] != "answered" || a["replyRequestId"] != "" {
		t.Fatal(a)
	}
	var ok bool
	if err := f.server.pool.QueryRow(ctx, `SELECT l.dismissed AND d.finished AND d.dismiss_after IS NOT NULL FROM mira_bot_notification_links l JOIN mira_node_notification_deliveries d USING(delivery_id) WHERE decision_id=$1`, id).Scan(&ok); err != nil || !ok {
		t.Fatal(ok, err)
	}
	var dismissed string
	err := f.server.processNodeNotificationWith(ctx, notificationTestSender(func(_ context.Context, _ string, p map[string]any) (any, error) {
		if p["kind"] == "dismiss" && p["targetKind"] == "alert" {
			dismissed = fmt.Sprint(p["deliveryId"])
		}
		return map[string]any{"accepted": true}, nil
	}))
	if err != nil || dismissed != delivery {
		t.Fatal(dismissed, err)
	}
	path := "/decisions/" + id + "/dispatch"
	res := botPost(f, path, map[string]any{"replyConversationId": alternate})
	if res["deliveryStatus"] != "queued" || res["replyConversationId"] != alternate {
		t.Fatal(res)
	}
	botCLI(f, "POST", path, map[string]any{"requestId": uuidClaude()}, 409)
	h.exec("UPDATE mira_collaboration_requests SET status='failed' WHERE id=$1", res["replyRequestId"])
	retry := botPost(f, path, map[string]any{"newSide": true})
	if retry["deliveryStatus"] != "queued" || retry["replyRequestId"] == res["replyRequestId"] {
		t.Fatal(retry)
	}
	side := uuidClaude()
	h.exec("UPDATE mira_collaboration_requests SET status='dispatching' WHERE id=$1", retry["replyRequestId"])
	h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$2,$3,'/work')", side, retry["replyRequestId"], f.nodeID)
	if err := f.server.recoverCollaboration(ctx); err != nil {
		t.Fatal(err)
	}
	if bound := botCLI(f, "GET", "/decisions/"+id, nil, 200); bound["replyConversationId"] != side || bound["deliveryStatus"] != "unknown" {
		t.Fatal(bound)
	}
	botCLI(f, "POST", path, map[string]any{"requestId": uuidClaude(), "newSide": true}, 409)
	delete(ask, "sourceConversationId")
	ask["resolveMode"] = "record"
	ask["itemId"] = d["itemId"]
	withdraw := botPost(f, "/decisions", ask)
	botPost(f, "/decisions/"+withdraw["id"].(string)+"/withdraw", map[string]any{})
	old := botPost(f, "/decisions", ask)
	ask["supersede"] = true
	fresh := botPost(f, "/decisions", ask)
	botPatch(f, d["itemId"].(string), map[string]any{"state": "cancelled"})
	for _, decision := range []map[string]any{withdraw, old, fresh} {
		if err := f.server.pool.QueryRow(ctx, `SELECT l.dismissed AND d.finished FROM mira_bot_notification_links l JOIN mira_node_notification_deliveries d USING(delivery_id) WHERE decision_id=$1`, decision["id"]).Scan(&ok); err != nil || !ok {
			t.Fatal(decision, err)
		}
	}
	if err := f.server.pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM mira_node_notification_deliveries d WHERE d::text LIKE '%SECRET%') AND NOT EXISTS(SELECT FROM mira_audit_events a WHERE a::text LIKE '%SECRET%')`).Scan(&ok); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if v := botCLI(f, "GET", "/decisions/"+fresh["id"].(string), nil, 200); v["status"] != "withdrawn" {
		t.Fatal(v)
	}
}

func TestBotItemFirstTurnAndOwnerRace(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	botCLI(f, "POST", "", botInput(f), 200)
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	other := uuidClaude()
	h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$1,$2,'/work')", other, f.nodeID)
	turns := f.collabNode()
	owners := map[string]string{}
	for _, name := range []string{"automatic", "manual"} {
		i := botPost(f, "/office/items/upsert", map[string]any{"title": name})
		id := i["id"].(string)
		work := botPost(f, "/items/"+id+"/work", map[string]any{})
		if work["sourceId"] != nil || work["kind"] != "create" {
			t.Fatal(work)
		}
		owners[id] = ""
		if name == "manual" {
			botPatch(f, id, map[string]any{"ownerConversationId": other})
			owners[id] = other
		}
	}
	stop := f.server.startCollaboration(ctx)
	defer stop()
	for len(owners) > 0 {
		select {
		case turn := <-turns:
			thread := turn["sessionId"].(string)
			self := botCLI(f, "GET", "/self?sourceId="+thread, nil, 200)
			id := self["itemId"].(string)
			want, ok := owners[id]
			if !ok || self["role"] != "task" {
				t.Fatal(self)
			}
			if want == "" {
				want = thread
			}
			if item := botCLI(f, "GET", "/items/"+id, nil, 200); item["ownerConversationId"] != want || item["updatedSource"] != "cli" {
				t.Fatal(item)
			}
			delete(owners, id)
		case <-time.After(8 * time.Second):
			t.Fatal("missing task turns", owners)
		}
	}
}

func TestBotDecisionValidationAndWithdrawal(t *testing.T) {
	f := newClaudeFixture(t)
	h := executionHistoryFixture{t: t, pool: f.server.pool}
	other, foreign := uuidClaude(), uuidClaude()
	h.exec(`INSERT INTO codex_nodes(node_id,node_key,hostname,platform,architecture,node_mode,node_version,capabilities,codex_installations,approval_status,approved_at,last_seen_at)
        VALUES($1::uuid,$1::text,'other','linux','amd64','linux','test','{}','[]','approved',now(),now())`, other)
	h.exec("INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd) VALUES($1,$1,$2,'/work')", foreign, other)
	for _, path := range []string{"/items/upsert", "/decisions"} {
		botCLI(f, "POST", path, map[string]any{"requestId": uuidClaude(), "sourceConversationId": foreign, "title": "wrong Node"}, 403)
	}
	for _, bad := range []map[string]any{{"summary": "a\x00b"}, {"tags": []string{" "}}, {"references": []any{map[string]any{"url": "not a URL"}}}} {
		bad["title"], bad["requestId"] = "bad", uuidClaude()
		botCLI(f, "POST", "/items/upsert", bad, 400)
	}
	i := botPost(f, "/items/upsert", map[string]any{"title": "first", "botId": nil, "references": []any{map[string]any{"url": "https://example.org", "label": "old"}}})
	item := i["id"].(string)
	i = botPatch(f, item, map[string]any{"references": []any{map[string]any{"url": "https://example.org/new"}}})
	if object(i["references"].([]any)[0])["label"] != nil {
		t.Fatal(i)
	}
	in := map[string]any{
		"itemId": item, "title": "multiple", "resolveMode": "record", "allowComment": false,
		"choice": decisionChoice{Mode: "multiple", Options: []decisionOption{{ID: "a", Label: "one"}, {ID: "b", Label: "two"}}, Recommended: []string{"a", "b"}},
		"draft":  decisionDraft{Text: "keep", Editable: false},
	}
	d := botPost(f, "/decisions", in)
	path := "/decisions/" + d["id"].(string)
	for _, answer := range []map[string]any{
		{"selected": []string{"a", "a"}}, {"selected": []string{"a"}, "draft": "edit"}, {"selected": []string{"b"}, "comment": "note"}, {"closeItem": "done"},
	} {
		answer["requestId"] = uuidClaude()
		botCLI(f, "POST", path+"/answer", answer, 400)
	}
	read := map[string]any{"requestId": uuidClaude(), "itemId": item, "itemRevision": i["revision"], "decisionId": d["id"], "decisionRevision": 99}
	if status, _ := f.request("POST", "/v1/inbox/read", read, nil); status != 409 {
		t.Fatal(status)
	}
	if status, _ := f.request("POST", "/v1/inbox/read", read, map[string]string{"X-Mira-CSRF": ""}); status != 403 {
		t.Fatal(status)
	}
	if status, _ := f.request("GET", "/v1/inbox", nil, map[string]string{"Cookie": ""}); status != 401 {
		t.Fatal(status)
	}
	if itemRead := botCLI(f, "GET", "/items/"+item, nil, 200)["readRevision"]; itemRead != float64(0) {
		t.Fatal(itemRead)
	}
	if got := botPost(f, path+"/withdraw", map[string]any{}); got["status"] != "withdrawn" {
		t.Fatal(got)
	}
	botCLI(f, "POST", path+"/answer", map[string]any{"requestId": uuidClaude()}, 409)
	d = botPost(f, "/decisions", in)
	path = "/decisions/" + d["id"].(string)
	a := botPost(f, path+"/answer", map[string]any{"selected": []string{"a", "b"}})
	if object(a["answer"])["draft"] != "keep" || len(object(a["answer"])["selected"].([]any)) != 2 {
		t.Fatal(a)
	}
	botCLI(f, "POST", path+"/dispatch", map[string]any{"requestId": uuidClaude(), "newSide": true}, 409)
}

func TestBotItemConcurrentUpsert(t *testing.T) {
	f := newClaudeFixture(t)
	botCLI(f, "POST", "", botInput(f), 200)
	type result struct {
		status int
		id     string
	}
	ch := make(chan result, 4)
	for j := 0; j < cap(ch); j++ {
		go func() {
			raw, _ := json.Marshal(map[string]any{"requestId": uuidClaude(), "externalKey": "daily", "title": "daily"})
			r := httptest.NewRequest("POST", "/v1/bots/office/items/upsert", strings.NewReader(string(raw)))
			r.Header.Set("Cookie", f.cookie)
			r.Header.Set("X-Mira-CSRF", f.csrf)
			w := httptest.NewRecorder()
			f.server.ServeHTTP(w, r)
			var i botItem
			_ = json.Unmarshal(w.Body.Bytes(), &i)
			ch <- result{w.Code, i.ID}
		}()
	}
	var id string
	for j := 0; j < cap(ch); j++ {
		res := <-ch
		if res.status != 200 || res.id == "" || id != "" && res.id != id {
			t.Errorf("unexpected upsert %+v, id %s", res, id)
		}
		id = res.id
	}
}
