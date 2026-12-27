package miraserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

type notificationTestSender func(context.Context, string, map[string]any) (any, error)

func (f notificationTestSender) DeliverNotification(c context.Context, n string, p map[string]any) (any, error) {
	return f(c, n, p)
}

func subscribedAndroid(t *testing.T) (*Server, string, func(string, bool, bool) *httptest.ResponseRecorder) {
	t.Helper()
	pool := accountTestDatabase(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	server := &Server{pool: pool, auth: foundation.NewAuthService(pool, foundation.AuthOptions{})}
	if _, err := server.auth.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := foundation.SetAdminPassword(ctx, pool, "admin", "native-notification-test"); err != nil {
		t.Fatal(err)
	}
	login, err := server.auth.Login(ctx, httptest.NewRequest("POST", "/", nil), "admin", "native-notification-test")
	if err != nil {
		t.Fatal(err)
	}
	nodeID, _ := randomUUID()
	exec(`INSERT INTO codex_nodes(node_id,node_key,hostname,platform,architecture,node_mode,node_version,capabilities,codex_installations,approval_status)
 VALUES($1,'test-android','test','android','arm64','android','test','{}','[]','approved')`, nodeID)
	request := func(method string, auth, csrf bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/v1/push/node-subscription?nodeKey=test-android", strings.NewReader(`{"nodeKey":"test-android"}`))
		if auth {
			req.Header.Set("Cookie", strings.Split(login.Cookie, ";")[0])
		}
		if csrf {
			req.Header.Set("X-Mira-Csrf", login.CSRFToken)
		}
		w := httptest.NewRecorder()
		handled, err := server.routeNodeNotifications(ctx, w, req)
		if !handled || err != nil {
			t.Fatalf("route: %t %v", handled, err)
		}
		return w
	}
	if w := request("POST", false, false); w.Code != 401 {
		t.Fatalf("unauthenticated: %d", w.Code)
	}
	if w := request("POST", true, false); w.Code != 403 {
		t.Fatalf("CSRF: %d", w.Code)
	}
	if w := request("POST", true, true); w.Code != 200 {
		t.Fatalf("subscribe: %d %s", w.Code, w.Body)
	}
	return server, nodeID, request
}

func TestNativeNotificationsDurableOptIn(t *testing.T) {
	server, nodeID, request := subscribedAndroid(t)
	pool, ctx := server.pool, context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	uuid := func() string { id, _ := randomUUID(); return id }
	version := int64(0)
	counts := map[string]int{}
	root, child, imported := uuid(), uuid(), uuid()
	record := func(kind, turn string) any {
		return map[string]any{"type": "event_msg", "payload": map[string]any{"type": kind, "turn_id": turn}}
	}
	commit := func(id string, items []any) {
		t.Helper()
		generation := 1
		var states []any
		if counts[id] == 0 {
			generation = 0
			states = []any{map[string]any{"path": []any{"created_threads", id}, "mode": "set", "conflictPolicy": "compareAndSwap", "expected": map[string]any{"exists": false}, "value": map[string]any{"thread_id": id, "title": "Native test"}}}
		}
		body := map[string]any{"expectedVersion": version, "stateChanges": states, "historyChanges": []any{map[string]any{"threadId": id, "mode": "append", "expectedGeneration": generation, "expectedItemCount": counts[id], "items": items}}}
		result, err := CommitDelta(ctx, pool, "personal", body, http.Header{"X-Codex-Operation-Id": []string{uuid()}})
		if err != nil || result.Status != 200 {
			t.Fatalf("commit: %v %+v", err, result)
		}
		version, _ = integer(result.Body["version"])
		counts[id] += len(items)
	}
	count := func(where string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM mira_node_notification_deliveries `+where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	commit(root, []any{record("task_started", "root")})
	commit(child, []any{record("task_started", "child")})
	exec(`UPDATE codex_thread_projections SET parent_thread_id=$2 WHERE thread_id=$1`, child, root)
	commit(imported, []any{record("task_complete", "historical")})
	commit(child, []any{record("task_complete", "child")})
	commit(root, []any{record("turn_aborted", "cancelled")})
	if count("") != 0 {
		t.Fatal("historical, child or cancelled turn notified")
	}
	commit(root, []any{record("task_complete", "root")})
	commit(root, []any{record("task_complete", "root")})
	if count("") != 1 {
		t.Fatal("native-only opt-in did not enqueue exactly once")
	}
	var webCount int
	pool.QueryRow(ctx, `SELECT count(*) FROM mira_push_deliveries`).Scan(&webCount)
	if webCount != 0 {
		t.Fatal("unexpected web push")
	}
	calls := 0
	var first string
	fail := true
	sender := notificationTestSender(func(_ context.Context, target string, p map[string]any) (any, error) {
		calls++
		id := p["deliveryId"].(string)
		if first == "" {
			first = id
		} else if first != id {
			t.Fatal("retry changed notification identity")
		}
		if target != nodeID || p["threadId"] != root {
			t.Fatal("wrong target")
		}
		raw, _ := json.Marshal(p)
		if len(raw) > 4096 || bytes.Contains(raw, []byte("token")) {
			t.Fatal("invalid payload")
		}
		// Neither canonical completion nor disabling should wait on network I/O.
		var unlocked string
		if err := pool.QueryRow(ctx, `SELECT delivery_id FROM mira_node_notification_deliveries LIMIT 1 FOR UPDATE NOWAIT`).Scan(&unlocked); err != nil {
			t.Fatal(err)
		}
		if fail {
			return nil, errors.New("offline")
		}
		return map[string]any{"accepted": true}, nil
	})
	if err := server.processNodeNotificationWith(ctx, sender); err != nil {
		t.Fatal(err)
	}
	if count("WHERE finished") != 0 {
		t.Fatal("offline delivery acknowledged")
	}
	fail = false
	exec(`UPDATE mira_node_notification_deliveries SET next_attempt_at=now()`)
	restarted := &Server{pool: pool}
	if err := restarted.processNodeNotificationWith(ctx, sender); err != nil {
		t.Fatal(err)
	}
	if count("WHERE finished") != 1 || calls != 2 {
		t.Fatal("restart did not acknowledge retry")
	}
	if count("WHERE dismiss_after IS NOT NULL") != 0 {
		t.Fatal("old APK opted into dismissal without advertising support")
	}
	if err := restarted.processNodeNotificationWith(ctx, sender); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal("acknowledged event replayed")
	}
	// Native subscribers use the same v1 compatibility boundary.
	snapshot, err := GetSnapshot(ctx, pool, "personal")
	if err != nil {
		t.Fatal(err)
	}
	state := snapshot["snapshot"].(map[string]any)
	state["histories"].(map[string][]any)[root] = append(state["histories"].(map[string][]any)[root], record("task_complete", "v1"))
	result, err := PutSnapshot(ctx, pool, "personal", map[string]any{"expectedVersion": version, "snapshot": state}, http.Header{"X-Codex-Operation-Id": []string{uuid()}})
	if err != nil || result.Status != 200 {
		t.Fatalf("v1: %v", err)
	}
	if count("") != 2 {
		t.Fatal("v1 append did not enqueue")
	}
	if w := request("DELETE", true, true); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if count("") != 0 {
		t.Fatal("unsubscribe retained queue")
	}
	if w := request("POST", true, true); w.Code != 200 {
		t.Fatal(w.Body)
	}
	for i := 0; i < 135; i++ {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err = enqueuePush(ctx, tx, "codex", "personal", root, 1, fmt.Sprint(i), "bounded", 1); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := count("WHERE NOT finished"); n != 128 {
		t.Fatalf("backlog = %d", n)
	}
	exec(`UPDATE mira_admin_sessions SET revoked_at=now()`)
	if err := restarted.processNodeNotificationWith(ctx, sender); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || count("") != 0 {
		t.Fatal("logout delivered or retained notifications")
	}
}

func TestNativeNotificationReadSync(t *testing.T) {
	server, nodeID, _ := subscribedAndroid(t)
	ctx := context.Background()
	thread, _ := randomUUID()
	f := executionHistoryFixture{t: t, pool: server.pool, store: "personal", thread: thread}
	reply := func(text string) any {
		return map[string]any{"type": "event_msg", "payload": map[string]any{"type": "agent_message", "message": text}}
	}
	read := func(count int64) {
		t.Helper()
		result, err := MarkThreadRead(ctx, f.pool, f.store, thread, map[string]any{"generation": 1, "itemCount": count})
		if err != nil || result.Status != 200 {
			t.Fatalf("read: %+v %v", result, err)
		}
	}
	var posted, dismissed []string
	var offline, loseAck bool
	sender := notificationTestSender(func(_ context.Context, target string, p map[string]any) (any, error) {
		t.Helper()
		id := p["deliveryId"].(string)
		if target != nodeID {
			t.Fatal("wrong node")
		}
		if p["kind"] == "dismiss" {
			if len(p) != 2 {
				t.Fatalf("dismissal should contain only kind and ID: %v", p)
			}
			dismissed = append(dismissed, id)
			if offline {
				return nil, errors.New("offline")
			}
		} else {
			if p["threadId"] != thread {
				t.Fatal("wrong thread")
			}
			posted = append(posted, id)
			if loseAck {
				read(f.count)
				return nil, errors.New("lost after posting")
			}
		}
		return map[string]any{"accepted": true, "dismissible": true}, nil
	})
	tick := func() {
		t.Helper()
		// The worker must not depend on in-process read or delivery state.
		if err := (&Server{pool: f.pool}).processNodeNotificationWith(ctx, sender); err != nil {
			t.Fatal(err)
		}
	}

	// The browser saw the answer before the separate terminal commit.
	f.append("v2", lifecycle("task_started", "early"), reply("already seen"))
	read(f.count)
	f.append("v2", lifecycle("task_complete", "early"))
	tick()
	if len(posted)+len(dismissed) != 0 {
		t.Fatal("read before first attempt reached the phone")
	}

	// Two turns in a single commit have different read boundaries.
	f.append("v2", lifecycle("task_started", "one"), reply("progress"), reply("first"), lifecycle("task_complete", "one"),
		lifecycle("task_started", "two"), reply("second"), lifecycle("turn_complete", "two"))
	idFor := func(turn string) string {
		t.Helper()
		var id string
		if err := f.pool.QueryRow(ctx, `SELECT delivery_id FROM mira_node_notification_deliveries WHERE turn_id=$1`, turn).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	one, two := idFor("one"), idFor("two")
	tick()
	tick()
	if len(posted) != 2 {
		t.Fatalf("posted %v", posted)
	}
	// Age one posted notification past the original delivery window.
	f.exec(`UPDATE mira_node_notification_deliveries
 SET created_at=created_at-interval '2 days',expires_at=expires_at-interval '2 days' WHERE delivery_id=$1`, one)
	var retained bool
	if err := f.pool.QueryRow(ctx, `SELECT title='' AND finished AND expires_at>now() AND expires_at<=created_at+interval '30 days'
 FROM mira_node_notification_deliveries WHERE delivery_id=$1`, one).Scan(&retained); err != nil || !retained {
		t.Fatalf("missing or over-retained dismissal metadata: %v", err)
	}
	read(5) // progress only
	tick()
	if len(dismissed) != 0 {
		t.Fatal("a partial read dismissed the final answer")
	}
	// A different generation must not dismiss either notification.
	f.exec(`UPDATE mira_thread_read_positions SET generation=2,item_count=100`)
	tick()
	if len(dismissed) != 0 {
		t.Fatal("dismissed using a different generation")
	}
	read(6)
	offline = true
	tick()
	tick()
	if len(dismissed) != 1 || dismissed[0] != one {
		t.Fatalf("offline dismissal: %v", dismissed)
	}
	offline = false
	f.exec(`UPDATE mira_node_notification_deliveries SET dismiss_after=now() WHERE delivery_id=$1`, one)
	tick()
	read(5)
	tick()
	if len(dismissed) != 2 || dismissed[1] != one {
		t.Fatalf("retry or stale read: %v", dismissed)
	}
	read(f.count)
	tick()
	tick()
	if len(dismissed) != 3 || dismissed[2] != two || len(posted) != 2 {
		t.Fatalf("posted %v dismissed %v", posted, dismissed)
	}

	// A read during delivery wins even when the posting response is lost.
	f.append("v1", lifecycle("task_started", "race"), reply("racing"), lifecycle("task_complete", "race"))
	loseAck = true
	tick()
	tick()
	tick()
	if len(posted) != 3 || len(dismissed) != 4 || dismissed[3] != posted[2] {
		t.Fatalf("race: posted %v dismissed %v", posted, dismissed)
	}
}

func TestNodeAlertDismiss(t *testing.T) {
	server, _, _ := subscribedAndroid(t)
	ctx := context.Background()
	nodeID, _ := randomUUID()
	credID, _ := randomUUID()
	secret := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	tokenHash, ok := foundation.NodeSecretHash(secret)
	if !ok {
		t.Fatal("failed to hash node secret")
	}
	token := "mira_node_" + credID + "_" + secret
	if _, err := server.pool.Exec(ctx, `INSERT INTO codex_nodes(node_id,node_key,hostname,platform,architecture,node_mode,node_version,capabilities,codex_installations,approval_status,approved_at)
 VALUES($1,'caller-node','caller','linux','amd64','node','test','{}','[]','approved',NOW())`, nodeID); err != nil {
		t.Fatal(err)
	}
	if _, err := server.pool.Exec(ctx, `INSERT INTO mira_node_credentials(credential_id,node_id,secret_hash) VALUES($1::uuid,$2::uuid,$3)`, credID, nodeID, tokenHash); err != nil {
		t.Fatal(err)
	}
	call := func(path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Mira-Client-Type", "cli")
		w := httptest.NewRecorder()
		handled, err := server.routeNodeNotifications(ctx, w, req)
		if !handled || err != nil {
			t.Fatalf("%s: handled=%t err=%v", path, handled, err)
		}
		return w
	}

	// Queue two alerts: deliver the first one, keep the second one pending.
	w1 := call("/v1/notifications/alerts", map[string]any{"title": "Alert 1", "body": "Body 1"})
	w2 := call("/v1/notifications/alerts", map[string]any{"title": "Alert 2", "body": "Body 2"})
	if w1.Code != 202 || w2.Code != 202 {
		t.Fatalf("post alerts: %d %d", w1.Code, w2.Code)
	}
	var r1, r2 struct {
		DeliveryIDs []string `json:"deliveryIds"`
	}
	_ = json.Unmarshal(w1.Body.Bytes(), &r1)
	_ = json.Unmarshal(w2.Body.Bytes(), &r2)

	var posted, dismissed []string
	sender := notificationTestSender(func(_ context.Context, _ string, p map[string]any) (any, error) {
		id, _ := p["deliveryId"].(string)
		if p["kind"] == "dismiss" {
			if len(p) != 3 || p["targetKind"] != "alert" {
				t.Fatalf("wrong alert dismissal: %v", p)
			}
			dismissed = append(dismissed, id)
		} else {
			posted = append(posted, id)
		}
		return map[string]any{"accepted": true, "dismissible": true}, nil
	})
	if err := server.processNodeNotificationWith(ctx, sender); err != nil {
		t.Fatal(err)
	}
	if len(posted) != 1 || posted[0] != r1.DeliveryIDs[0] {
		t.Fatalf("expected only Alert 1 posted, got %v", posted)
	}

	// Dismiss both: Alert 1 should send a dismiss frame; Alert 2 should cancel before posting.
	wd := call("/v1/notifications/alerts/dismiss", map[string]any{"deliveryIds": []string{r1.DeliveryIDs[0], r2.DeliveryIDs[0]}})
	if wd.Code != 200 {
		t.Fatalf("dismiss failed: %d %s", wd.Code, wd.Body.String())
	}
	if err := server.processNodeNotificationWith(ctx, sender); err != nil {
		t.Fatal(err)
	}
	if err := server.processNodeNotificationWith(ctx, sender); err != nil {
		t.Fatal(err)
	}
	if len(posted) != 1 {
		t.Fatalf("cancelled Alert 2 should never be posted, got posted=%v", posted)
	}
	if len(dismissed) != 1 || dismissed[0] != r1.DeliveryIDs[0] {
		t.Fatalf("expected Alert 1 dismissed, got dismissed=%v", dismissed)
	}
}
