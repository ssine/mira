package miraserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/ssine/mira/node/internal/miraserver/coldstore"
	serverviews "github.com/ssine/mira/node/internal/miraserver/views"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ssine/mira/node/internal/clauderuntime"
	serverchannel "github.com/ssine/mira/node/internal/miraserver/channel"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
	"github.com/ssine/mira/node/internal/miraserver/nodes"
)

type claudeFixture struct {
	server                                   *Server
	endpoint, nodeID, token, cookie, csrf    string
	t                                        *testing.T
	failMirror, dropNextMirror, replayedLost atomic.Bool
	lostOperation                            atomic.Value
	storageUnavailableUntil                  atomic.Int64
	holdEvents                               atomic.Bool
	holdLoads                                atomic.Bool
	loadsWaiting                             atomic.Int32
}

func newClaudeFixture(t *testing.T) *claudeFixture {
	t.Helper()
	pool := accountTestDatabase(t)
	ctx := context.Background()
	auth := foundation.NewAuthService(pool, foundation.AuthOptions{})
	if _, err := auth.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	registry := nodes.New(pool, nodes.Options{})
	broker, err := serverchannel.New(serverchannel.Options{Database: pool, Nodes: registry, Auth: auth})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	s := &Server{pool: pool, auth: auth, nodes: registry, channel: broker, config: Config{Logger: log.Default(), Foundation: foundation.Config{MaxBodyBytes: foundation.DefaultMaxBodyBytes}}}
	nodeID, _ := randomUUID()
	credentialID, _ := randomUUID()
	secret := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	hash, _ := foundation.NodeSecretHash(secret)
	token := "mira_node_" + credentialID + "_" + secret
	if _, err = pool.Exec(ctx, `INSERT INTO codex_nodes(node_id,node_key,hostname,platform,architecture,node_mode,node_version,capabilities,codex_installations,approval_status,approved_at,last_seen_at) VALUES($1::uuid,$1::text,'claude-test','linux','amd64','linux','test','{"claudeRuntimeV1":true,"claudeAccountsV1":true,"claudeSessionCacheV1":true,"claudeSessionCacheStatusV1":true,"files":true}','[]','approved',NOW(),NOW())`, nodeID); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO mira_node_credentials(credential_id,node_id,secret_hash) VALUES($1,$2,$3)`, credentialID, nodeID, hash); err != nil {
		t.Fatal(err)
	}
	if _, err = foundation.SetAdminPassword(ctx, pool, "admin", "claude-fixture-password"); err != nil {
		t.Fatal(err)
	}
	login, err := auth.Login(ctx, httptest.NewRequest("POST", "/", nil), "admin", "claude-fixture-password")
	if err != nil {
		t.Fatal(err)
	}
	f := &claudeFixture{server: s, nodeID: nodeID, token: token, cookie: strings.SplitN(login.Cookie, ";", 2)[0], csrf: login.CSRFToken, t: t}
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Optional interactive preview serves current source assets without rerunning
		// native model calls for each layout adjustment. Normal tests use embedded assets.
		if os.Getenv("MIRA_CLAUDE_PREVIEW_FILE") != "" && r.Method == "GET" {
			switch r.URL.Path {
			case "/", "/app.js", "/claude.js", "/styles.css":
				name := r.URL.Path
				if name == "/" {
					name = "/index.html"
				}
				w.Header().Set("Cache-Control", "no-cache")
				http.ServeFile(w, r, filepath.Join("../../../server/public", name[1:]))
				return
			}
		}
		if r.Method == "POST" && (strings.HasSuffix(r.URL.Path, "/entries") || strings.HasSuffix(r.URL.Path, "/events")) {
			if time.Now().UnixMilli() < f.storageUnavailableUntil.Load() || (strings.HasSuffix(r.URL.Path, "/events") && f.holdEvents.Load()) {
				w.WriteHeader(503)
				return
			}
		}
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/entries") {
			if f.failMirror.Load() {
				w.WriteHeader(400) // Permanent rejection must not consume the transient retry budget.
				return
			}
			operation := r.URL.Query().Get("operationId")
			if f.lostOperation.Load() == operation {
				f.replayedLost.Store(true)
			}
			if f.dropNextMirror.CompareAndSwap(true, false) {
				recorder := httptest.NewRecorder()
				s.ServeHTTP(recorder, r)
				if recorder.Code == 200 {
					f.lostOperation.Store(operation)
					w.WriteHeader(503)
					return
				}
				w.WriteHeader(recorder.Code)
				_, _ = w.Write(recorder.Body.Bytes())
				return
			}
		}
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/entries") && f.holdLoads.Load() {
			f.loadsWaiting.Add(1)
			defer f.loadsWaiting.Add(-1)
			for f.holdLoads.Load() {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(10 * time.Millisecond):
				}
			}
		}
		s.ServeHTTP(w, r)
	}))
	f.endpoint = httpServer.URL
	t.Cleanup(httpServer.Close)
	return f
}
func (f *claudeFixture) request(method, path string, body any, headers map[string]string) (int, []byte) {
	f.t.Helper()
	var data []byte
	switch b := body.(type) {
	case string:
		data = []byte(b)
	case nil:
	default:
		data, _ = json.Marshal(body)
	}
	r, _ := http.NewRequest(method, f.endpoint+path, strings.NewReader(string(data)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Cookie", f.cookie)
	r.Header.Set("X-Mira-CSRF", f.csrf)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	response, err := http.DefaultClient.Do(r)
	if err != nil {
		f.t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	return response.StatusCode, raw
}
func (f *claudeFixture) call(method, path string, body any) map[string]any {
	f.t.Helper()
	status, raw := f.request(method, path, body, nil)
	if status != 200 {
		f.t.Fatalf("%s %s: %d %s", method, path, status, raw)
	}
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		f.t.Fatal(err)
	}
	return result
}
func uuidClaude() string { id, _ := randomUUID(); return id }
func (f *claudeFixture) reserved() (string, string, map[string]string) {
	f.t.Helper()
	id, turn := uuidClaude(), uuidClaude()
	_, err := f.server.pool.Exec(context.Background(), `INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd,active_turn) VALUES($1,$1,$2,'/test',$3)`, id, f.nodeID, turn)
	if err != nil {
		f.t.Fatal(err)
	}
	_, err = f.server.pool.Exec(context.Background(), `INSERT INTO mira_claude_turns(turn_id,session_id,node_id,revision,request) VALUES($1,$2,$3,1,'{}')`, turn, id, f.nodeID)
	if err != nil {
		f.t.Fatal(err)
	}
	return id, turn, map[string]string{"Authorization": "Bearer " + f.token, "X-Mira-Claude-Turn": turn, "X-Mira-Claude-Revision": "1"}
}
func TestClaudeHistoryAcknowledgement(t *testing.T) {
	f := newClaudeFixture(t)
	id, _, headers := f.reserved()
	route := "/v1/claude/sessions/" + id
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.server.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(required bool) {
		t.Helper()
		for _, s := range []map[string]any{f.call("GET", route, nil),
			f.call("GET", route+"/events", nil)["session"].(map[string]any),
			f.call("GET", "/v1/claude/conversations/"+id, nil)} {
			if s["persistence"] != "incomplete" || s["historyAcknowledgementRequired"] != required {
				t.Fatalf("history acknowledgement projection: %#v", s)
			}
		}
	}
	event := func(payload map[string]any) {
		t.Helper()
		status, raw := f.request("POST", route+"/events", map[string]any{"eventId": uuidClaude(), "payload": payload}, headers)
		if status != 200 {
			t.Fatalf("event: %d %s", status, raw)
		}
	}
	reserve := func(revision int, ack bool) string {
		t.Helper()
		turn := uuidClaude()
		exec(`INSERT INTO mira_claude_turns(turn_id,session_id,node_id,revision,request) VALUES($1,$2,$3,$4,$5::json)`, turn, id, f.nodeID, revision, fmt.Sprintf(`{"continueAcknowledgedHistory":%t}`, ack))
		exec(`UPDATE mira_claude_sessions SET active_turn=$2,revision=$3 WHERE session_id=$1`, id, turn, revision)
		headers["X-Mira-Claude-Turn"], headers["X-Mira-Claude-Revision"] = turn, fmt.Sprint(revision)
		return turn
	}
	// Legacy data: the acknowledgement predates this projection. No backfill or
	// fabricated "saved" state should be needed when the page is first reloaded.
	event(map[string]any{"type": "system", "subtype": "mirror_error"})
	check(true)
	reserve(2, true)
	check(false)
	// Tool output quoting a degraded record is conversation content, not a gap.
	event(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "content": `{"degraded": true}`}}}, "nested": map[string]any{"degraded": true}})
	event(map[string]any{"type": "mira_completed"})
	check(false)
	reserve(3, false)
	event(map[string]any{"type": "mira_completed", "failed": true})
	check(false) // A model error alone is not a new history gap.
	reserve(4, false)
	event(map[string]any{"type": "mira_completed", "degraded": true})
	check(true)
	reserve(5, true)
	check(false)
	event(map[string]any{"type": "system", "subtype": "mirror_error"})
	check(true) // Acknowledgement cannot cover failures in its own turn.
	turn := reserve(6, true)
	check(false)
	exec(`UPDATE mira_claude_turns SET error='Runtime ended without an acknowledged completion',status='failed',completed_at=now() WHERE turn_id=$1`, turn)
	exec(`UPDATE mira_claude_sessions SET active_turn=NULL WHERE session_id=$1`, id)
	check(true) // Reconciliation has no mirror_error event.
	// The projection must stay index-backed: a whole-table regex scan of raw
	// events made every incomplete session read take seconds.
	exec(`ANALYZE mira_claude_events`)
	tx, err := f.server.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec2 := func(sql string) {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec2(`SET LOCAL enable_seqscan=off`)
	var plan strings.Builder
	rows, err := tx.Query(ctx, `EXPLAIN SELECT `+claudeHistoryAcknowledgement+` FROM mira_claude_sessions WHERE session_id=$1`, id)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var line string
		if err = rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if rows.Err() != nil || !strings.Contains(plan.String(), "mira_claude_events_history_gap") {
		t.Fatalf("acknowledgement projection does not use the gap index:\n%s", plan.String())
	}
}

func TestClaudeRootEventScope(t *testing.T) {
	f := newClaudeFixture(t)
	id, _, headers := f.reserved()
	route := "/v1/claude/sessions/" + id
	event := func(payload map[string]any) {
		t.Helper()
		status, raw := f.request("POST", route+"/events", map[string]any{"eventId": uuidClaude(), "payload": payload}, headers)
		if status != 200 {
			t.Fatalf("event: %d %s", status, raw)
		}
	}
	event(map[string]any{"type": "mira_user", "text": "hi"})
	// A subagent burst larger than one scan bound, inserted directly for speed.
	if _, err := f.server.pool.Exec(context.Background(), `INSERT INTO mira_claude_events(event_id,session_id,turn_id,event_type,payload)
  SELECT gen_random_uuid(),$1,$2,CASE WHEN i%2=0 THEN 'assistant' ELSE 'system' END,
    CASE WHEN i%2=0 THEN '{"type":"assistant","parent_tool_use_id":"toolu_child","message":{"id":"child"}}' ELSE '{"type":"system","subtype":"thinking_tokens"}' END::json
  FROM generate_series(1,$3::int) i`, id, headers["X-Mira-Claude-Turn"], claudeRootScanLimit*2+100); err != nil {
		t.Fatal(err)
	}
	event(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{"id": "root"}})
	types := func(page map[string]any) []string {
		var out []string
		for _, row := range page["data"].([]any) {
			out = append(out, row.(map[string]any)["payload"].(map[string]any)["type"].(string))
		}
		return out
	}
	// Latest page: the root reply is returned and the omitted burst is skipped.
	// An empty page still advances "earliest" so the client can continue.
	before, seen := 0.0, []string{}
	for pages := 0; ; pages++ {
		page := f.call("GET", fmt.Sprintf("%s/events?view=transcript&before=%v&scope=root", route, before), nil)
		seen = append(types(page), seen...)
		if pages == 0 && (len(seen) != 1 || seen[0] != "assistant" || page["more"] != true) {
			t.Fatalf("latest root page: %v more=%v", seen, page["more"])
		}
		if page["more"] != true {
			break
		}
		before = page["earliest"].(float64)
		if pages > 10 || before == 0 {
			t.Fatalf("root history did not converge: %v", page["earliest"])
		}
	}
	if len(seen) != 2 || seen[0] != "mira_user" {
		t.Fatalf("root history rows: %v", seen)
	}
	// Forward polling advances past omitted rows, reporting more until caught up.
	cursor, polls := 0.0, 0
	seen = nil
	for {
		poll := f.call("GET", fmt.Sprintf("%s/events?after=%v&scope=root", route, cursor), nil)
		seen = append(seen, types(poll)...)
		cursor = poll["cursor"].(float64)
		polls++
		if poll["more"] != true {
			break
		}
		if polls > 10 {
			t.Fatal("root poll did not converge")
		}
	}
	if len(seen) != 2 || seen[0] != "mira_user" || seen[1] != "assistant" {
		t.Fatalf("root poll rows: %v", seen)
	}
	// Unscoped reads keep the raw stream and report a precise continuation flag.
	raw := f.call("GET", route+"/events?after=0", nil)
	if len(raw["data"].([]any)) != 200 || raw["more"] != true {
		t.Fatalf("raw page: %d more=%v", len(raw["data"].([]any)), raw["more"])
	}
}

func TestClaudeCompletionWithCodexPushSubscription(t *testing.T) {
	f := newClaudeFixture(t)
	f.call("GET", "/v1/push/config", nil)
	f.call("POST", "/v1/push/subscription", testPushSubscription(t))
	id, _, headers := f.reserved()
	route := "/v1/claude/sessions/" + id
	status, raw := f.request("POST", route+"/entries?operationId="+uuidClaude(), "{\"type\":\"user\",\"uuid\":\""+uuidClaude()+"\"}\n", headers)
	if status != 200 {
		t.Fatalf("append: %d %s", status, raw)
	}
	body := map[string]any{"eventId": uuidClaude(), "payload": map[string]any{"type": "mira_completed"}}
	for range 2 {
		status, raw = f.request("POST", route+"/events", body, headers)
		if status != 200 {
			t.Fatalf("completion with push subscription: %d %s", status, raw)
		}
	}
	s := f.call("GET", route, nil)
	if s["activeTurn"] != nil || s["persistence"] != "saved" {
		t.Fatalf("completion did not commit: %#v", s)
	}
	var deliveries int
	if err := f.server.pool.QueryRow(context.Background(), `SELECT count(*) FROM mira_push_deliveries`).Scan(&deliveries); err != nil || deliveries != 0 {
		t.Fatalf("Claude entered the Codex-only notification queue: %d %v", deliveries, err)
	}
}

func TestClaudeNativeStorage(t *testing.T) {
	f := newClaudeFixture(t)
	id, _, headers := f.reserved()
	route := "/v1/claude/sessions/" + id
	operation := uuidClaude()
	entryUUID := uuidClaude()
	batch := `{"type":"user","uuid":"` + entryUUID + `","unknown":{"text":"nul\u0000你好"}}` + "\n" + `{"type":"metadata","future":42}` + "\n"
	for range 2 {
		status, raw := f.request("POST", route+"/entries?operationId="+operation, batch, headers)
		if status != 200 {
			t.Fatalf("append: %d %s", status, raw)
		}
	}
	status, raw := f.request("GET", route+"/entries", nil, headers)
	if status != 200 || string(raw) != batch {
		t.Fatalf("round trip: %d %s", status, raw)
	}
	first := strings.Split(batch, "\n")[0]
	digest := sha256.Sum256([]byte(first))
	prefix := hex.EncodeToString(digest[:])
	for _, check := range []struct{ query, want, start string }{
		{"cache=1&after=0", batch, "0"},
		{"cache=1&after=1&prefix=" + prefix, strings.Split(batch, "\n")[1] + "\n", "1"},
		{"cache=1&after=1&prefix=stale", batch, "0"},
		{"cache=1&after=3", batch, "0"},
	} {
		req, _ := http.NewRequest("GET", f.endpoint+route+"/entries?"+check.query, nil)
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || string(data) != check.want || res.Header.Get("X-Mira-Claude-Cache-Version") != "1" || res.Header.Get("X-Mira-Claude-Cache-Start") != check.start || res.Header.Get("X-Mira-Claude-Cache-End") != "2" || len(res.Header.Get("X-Mira-Claude-Cache-Prefix")) != 64 {
			t.Fatalf("cache wire %s: %d %v %s", check.query, res.StatusCode, res.Header, data)
		}
	}
	status, _ = f.request("GET", route+"/entries?cache=1&after=-1", nil, headers)
	if status != 400 {
		t.Fatalf("negative cache cursor: %d", status)
	}
	staleHeaders := map[string]string{"Authorization": headers["Authorization"], "X-Mira-Claude-Turn": headers["X-Mira-Claude-Turn"], "X-Mira-Claude-Revision": "2"}
	status, _ = f.request("GET", route+"/entries?cache=1&after=1&prefix="+prefix, nil, staleHeaders)
	if status != 409 {
		t.Fatalf("stale cache reader: %d", status)
	}
	status, _ = f.request("POST", route+"/entries?operationId="+operation, batch+"{}\n", headers)
	if status != 409 {
		t.Fatalf("changed replay: %d", status)
	}
	status, _ = f.request("POST", route+"/entries?operationId="+operation+"&subpath=subagents/test", batch, headers)
	if status != 409 {
		t.Fatalf("different subpath replay: %d", status)
	}
	status, _ = f.request("POST", route+"/entries?operationId="+uuidClaude()+"&subpath=../escape", batch, headers)
	if status != 400 {
		t.Fatalf("subpath traversal: %d", status)
	}
	status, raw = f.request("POST", route+"/entries?operationId="+uuidClaude()+"&subpath=subagents/test", batch, headers)
	if status != 200 {
		t.Fatalf("child: %d %s", status, raw)
	}
	status, raw = f.request("GET", route+"/subkeys", nil, headers)
	if status != 200 || !strings.Contains(string(raw), "subagents/test") {
		t.Fatalf("subkeys: %d %s", status, raw)
	}
	for _, e := range []any{map[string]any{"type": "system", "subtype": "mirror_error"}, map[string]any{"type": "mira_completed"}} {
		status, raw = f.request("POST", route+"/events", map[string]any{"eventId": uuidClaude(), "payload": e}, headers)
		if status != 200 {
			t.Fatalf("event: %d %s", status, raw)
		}
	}
	nulEventID := uuidClaude()
	eventBody := map[string]any{"eventId": nulEventID, "payload": map[string]any{"type": "future_event", "unknown": "nul\x00value"}}
	status, raw = f.request("POST", route+"/events", eventBody, headers)
	if status != 200 {
		t.Fatalf("NUL event: %d %s", status, raw)
	}
	timeline := f.call("GET", route+"/events?view=transcript", nil)
	if len(timeline["data"].([]any)) != 3 {
		t.Fatal("native event projection discarded a record")
	}
	eventBody["payload"] = map[string]any{"type": "changed"}
	status, _ = f.request("POST", route+"/events", eventBody, headers)
	if status != 409 {
		t.Fatalf("changed event replay: %d", status)
	}
	status, _ = f.request("POST", "/v1/nodes/"+f.nodeID+"/invoke", map[string]any{"capability": "claude", "params": map[string]any{"action": "start"}}, nil)
	if status != 400 {
		t.Fatalf("private runtime control exposed as a device tool: %d", status)
	}
	s := f.call("GET", route, nil)
	if s["persistence"] != "incomplete" || s["activeTurn"] != nil {
		t.Fatalf("degradation lost: %#v", s)
	}
	headers["X-Mira-Claude-Revision"] = "2"
	status, _ = f.request("GET", route+"/entries", nil, headers)
	if status != 409 {
		t.Fatalf("stale owner: %d", status)
	}
	status, _ = f.request("POST", "/v1/claude/sessions", map[string]any{}, map[string]string{"X-Mira-CSRF": ""})
	if status != 403 {
		t.Fatalf("csrf: %d", status)
	}
}

// A steer is recorded by the worker before it is queued, so a retried request
// replays the stored verdict after the turn ends instead of starting a new turn.
func TestClaudeSteerRoute(t *testing.T) {
	f := newClaudeFixture(t)
	id, turn, headers := f.reserved()
	route := "/v1/claude/sessions/" + id
	steer := func(body map[string]any) (int, string) {
		t.Helper()
		status, raw := f.request("POST", route+"/steer", body, nil)
		var value map[string]any
		_ = json.Unmarshal(raw, &value)
		code, _ := value["code"].(string)
		if status == 200 && value["accepted"] != true {
			t.Fatalf("unaccepted success: %s", raw)
		}
		return status, code
	}
	record := func(eventID string, payload map[string]any) {
		t.Helper()
		status, raw := f.request("POST", route+"/events", map[string]any{"eventId": eventID, "payload": payload}, headers)
		if status != 200 {
			t.Fatalf("event %v: %d %s", payload["type"], status, raw)
		}
	}
	if status, _ := steer(map[string]any{"requestId": uuidClaude(), "expectedTurnId": turn, "text": " "}); status != 400 {
		t.Fatalf("blank steer: %d", status)
	}
	if status, code := steer(map[string]any{"requestId": uuidClaude(), "expectedTurnId": uuidClaude(), "text": "late"}); status != 409 || code != "turn_not_steerable" {
		t.Fatalf("steer into another turn: %d %s", status, code)
	}
	if status, code := steer(map[string]any{"requestId": uuidClaude(), "expectedTurnId": turn, "text": "old node"}); status != 409 || code != "steer_unsupported" {
		t.Fatalf("steer without node support: %d %s", status, code)
	}
	accepted, rejected := uuidClaude(), uuidClaude()
	record(accepted, map[string]any{"type": "mira_steer", "steerId": accepted, "text": "accepted"})
	record(rejected, map[string]any{"type": "mira_steer", "steerId": rejected, "text": "rejected"})
	record(uuidClaude(), map[string]any{"type": "mira_steer_rejected", "steerId": rejected})
	if status, code := steer(map[string]any{"requestId": rejected, "expectedTurnId": turn, "text": "rejected"}); status != 409 || code != "execution_unknown" {
		t.Fatalf("rejected steer replay while running: %d %s", status, code)
	}
	record(uuidClaude(), map[string]any{"type": "mira_completed"})
	if status, _ := steer(map[string]any{"requestId": accepted, "expectedTurnId": turn, "text": "accepted"}); status != 200 {
		t.Fatalf("accepted steer replay after completion: %d", status)
	}
	if status, code := steer(map[string]any{"requestId": rejected, "expectedTurnId": turn, "text": "rejected"}); status != 409 || code != "turn_not_steerable" {
		t.Fatalf("rejected steer replay after completion: %d %s", status, code)
	}
	if status, code := steer(map[string]any{"requestId": uuidClaude(), "expectedTurnId": turn, "text": "after"}); status != 409 || code != "turn_not_steerable" {
		t.Fatalf("new steer after completion: %d %s", status, code)
	}
	other, _, _ := f.reserved()
	if status, _ := f.request("POST", "/v1/claude/sessions/"+other+"/steer", map[string]any{"requestId": accepted, "expectedTurnId": turn, "text": "accepted"}, nil); status == 200 {
		t.Fatal("steer replay crossed sessions")
	}
}

func TestClaudeSteerRejectedExecutionState(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	if _, err := f.server.pool.Exec(ctx, `UPDATE codex_nodes SET capabilities=capabilities||'{"claudeSteerV1":true,"claudeExecutionStatusV1":true}' WHERE node_id=$1`, f.nodeID); err != nil {
		t.Fatal(err)
	}
	var state atomic.Value
	state.Store("unknown")
	var steers, probes atomic.Int32
	dialer := websocket.Dialer{Subprotocols: []string{"mira-node-v1", "auth." + base64.RawURLEncoding.EncodeToString([]byte(f.token))}}
	ws, _, err := dialer.Dial("ws"+strings.TrimPrefix(f.endpoint, "http")+"/v1/nodes/"+f.nodeID+"/connect", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	go func() {
		for {
			var b map[string]any
			if ws.ReadJSON(&b) != nil {
				return
			}
			if b["type"] != "request" {
				continue
			}
			p := b["params"].(map[string]any)
			var result map[string]any
			switch p["action"] {
			case "steer":
				steers.Add(1)
				result = map[string]any{"accepted": false, "reason": "turn_finishing"}
			case "reconcile":
				probes.Add(1)
				result = map[string]any{"state": state.Load(), "turnId": p["turnId"], "expectedRuntimeId": p["runtimeId"], "runtimeId": "owner", "proof": "turn_fenced"}
			default:
				t.Errorf("unexpected action: %v", p["action"])
			}
			if ws.WriteJSON(map[string]any{"type": "response", "requestId": b["requestId"], "ok": true, "result": result}) != nil {
				return
			}
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !f.server.channel.IsConnected(f.nodeID) {
		if time.Now().After(deadline) {
			t.Fatal("Node did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, execution := range []string{"unknown", "running", "stopped"} {
		t.Run(execution, func(t *testing.T) {
			state.Store(execution)
			target, headers := reserveClaudeExecution(t, f)
			route := "/v1/claude/sessions/" + target.session
			// A previously cached observation must not authorize fallback.
			f.server.rememberClaudeExecution(target, "running", "")
			request := map[string]any{"requestId": uuidClaude(), "expectedTurnId": target.turn, "text": "follow up"}
			want := "turn_not_steerable"
			if execution == "unknown" {
				want = "execution_unknown"
			}
			check := func(path string) {
				t.Helper()
				status, body := f.request("POST", route+path, request, nil)
				var value map[string]any
				_ = json.Unmarshal(body, &value)
				if status != 409 || value["code"] != want {
					t.Fatalf("%s: %d %s", path, status, body)
				}
				if strings.Contains(string(body), "已结束") || strings.Contains(string(body), "升级") {
					t.Fatalf("misleading response for an upgraded Node: %s", body)
				}
			}
			beforeSteers, beforeProbes := steers.Load(), probes.Load()
			check("/steer")
			if steers.Load() != beforeSteers+1 || probes.Load() != beforeProbes+1 {
				t.Fatal("rejected steer did not probe the owning execution")
			}
			if execution == "unknown" {
				check("/reconcile")
				// A durable rejected verdict must probe again without resending input.
				steerID := request["requestId"]
				for _, e := range []map[string]any{{"type": "mira_steer", "steerId": steerID}, {"type": "mira_steer_rejected", "steerId": steerID}} {
					eventID := steerID
					if e["type"] == "mira_steer_rejected" {
						eventID = uuidClaude()
					}
					if status, body := f.request("POST", route+"/events", map[string]any{"eventId": eventID, "payload": e}, headers); status != 200 {
						t.Fatalf("record: %d %s", status, body)
					}
				}
				check("/steer")
				if steers.Load() != beforeSteers+1 || probes.Load() != beforeProbes+3 {
					t.Fatal("replayed rejection resent input or skipped state validation")
				}
			}
			s := f.call("GET", route, nil)
			if (s["activeTurn"] == nil) != (execution == "stopped") {
				t.Fatalf("reservation: %v", s)
			}
			if execution == "stopped" && s["historyAcknowledgementRequired"] != true {
				t.Fatal("recovery must retain the history acknowledgement requirement")
			}
		})
	}
}

func TestClaudeManagedNativeCLI(t *testing.T) {
	if os.Getenv("MIRA_CLAUDE_NATIVE_TEST") != "1" && os.Getenv("MIRA_CLAUDE_SDK_TEST") != "1" {
		t.Skip("set MIRA_CLAUDE_NATIVE_TEST=1 for real native Claude subprocess validation")
	}
	f := newClaudeFixture(t)
	ctx := context.Background()
	workspace := t.TempDir()
	configDir := filepath.Join(t.TempDir(), "claude")
	t.Setenv("MIRA_NODE_CLAUDE_CONFIG_DIR", configDir)
	t.Setenv("ANTHROPIC_API_KEY", "disposable-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1")
	t.Setenv("ENABLE_TOOL_SEARCH", "false")
	// The model listens on loopback. Inheriting a host proxy can hold its TCP
	// request open even after the native CLI has acknowledged an interrupt.
	t.Setenv("NO_PROXY", "localhost,127.0.0.1,::1")
	t.Setenv("no_proxy", "localhost,127.0.0.1,::1")
	var requests atomic.Int32
	var modelAuth atomic.Value
	var systemPrompt atomic.Value
	var imageSeen, attachmentPathSeen atomic.Bool
	var attachmentPath atomic.Value
	var resumed atomic.Bool
	var hold atomic.Bool
	var modelCancelled atomic.Bool
	var steerHold, steerTool, steerSeen atomic.Bool
	steerHeld, steerRelease := make(chan struct{}, 1), make(chan struct{}, 1)
	var ask atomic.Bool
	var child atomic.Bool
	var background, backgroundPhase, backgroundDone atomic.Bool
	var backgroundAPIError, recoveryHold, recoverySteerSeen atomic.Bool
	var backgroundErrorsSent atomic.Int32
	var bashPhase, bashStart, bashSteerSeen atomic.Bool
	bashRelease := filepath.Join(workspace, "release-background-bash")
	recoveryHeld, recoveryRelease := make(chan struct{}, 1), make(chan struct{}, 1)
	backgroundStarted := make(chan struct{}, 1)
	backgroundRelease := make(chan struct{})
	var releaseBackground sync.Once
	defer releaseBackground.Do(func() { close(backgroundRelease) })
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		if !strings.HasSuffix(r.URL.Path, "/messages") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{}`)
			return
		}
		requests.Add(1)
		modelAuth.Store(r.Header.Get("x-api-key"))
		if system, _ := json.Marshal(b["system"]); strings.Contains(string(system), "You are running in Mira on a trusted execution Node.") {
			systemPrompt.Store(string(system))
		}
		if tools, _ := json.Marshal(b["tools"]); strings.Contains(string(tools), "home_nodes") {
			t.Errorf("Claude must not receive home_nodes MCP tools: %s", string(tools))
		}
		bytes, _ := json.Marshal(b["messages"])
		if strings.Contains(string(bytes), `"type":"image"`) {
			imageSeen.Store(true)
		}
		if path, _ := attachmentPath.Load().(string); path != "" && strings.Contains(string(bytes), path) {
			attachmentPathSeen.Store(true)
		}
		if strings.Contains(string(bytes), "CLAUDE_MIRA_SAVED_MARKER") {
			resumed.Store(true)
		}
		if strings.Contains(string(bytes), "STEER_ADDED_MARKER") {
			steerSeen.Store(true)
		}
		if strings.Contains(string(bytes), "STEER_AFTER_ERROR_MARKER") {
			recoverySteerSeen.Store(true)
		}
		if hold.Load() {
			<-r.Context().Done()
			modelCancelled.Store(true)
			return
		}
		if steerHold.CompareAndSwap(true, false) {
			steerHeld <- struct{}{}
			select {
			case <-steerRelease:
			case <-r.Context().Done():
				return
			}
		}
		block := map[string]any{"type": "text", "text": "CLAUDE_MIRA_SAVED_MARKER"}
		stop := "end_turn"
		if !strings.Contains(string(bytes), "tool_result") {
			block = map[string]any{"type": "tool_use", "id": "tool_" + uuidClaude(), "name": "Bash", "input": map[string]any{"command": "printf mira-cli-ok", "description": "Check shell execution"}}
			stop = "tool_use"
		}
		if ask.CompareAndSwap(true, false) {
			block = map[string]any{"type": "tool_use", "id": "tool_" + uuidClaude(), "name": "AskUserQuestion", "input": map[string]any{"questions": []any{map[string]any{"header": "Validation", "question": "Choose one option", "multiSelect": false, "options": []any{map[string]any{"label": "First", "description": "First choice"}, map[string]any{"label": "Second", "description": "Second choice"}}}}}}
			stop = "tool_use"
		}
		if child.CompareAndSwap(true, false) {
			block = map[string]any{"type": "tool_use", "id": "tool_" + uuidClaude(), "name": "Agent", "input": map[string]any{"description": "Native child validation", "prompt": "Reply CHILD_NATIVE_TEST", "subagent_type": "general-purpose"}}
			stop = "tool_use"
		}
		if strings.Contains(string(bytes), "CHILD_NATIVE_TEST") && !strings.Contains(string(bytes), "CLAUDE_MIRA_SAVED_MARKER") {
			block = map[string]any{"type": "text", "text": "CHILD_NATIVE_TEST"}
			stop = "end_turn"
		}
		if steerTool.CompareAndSwap(true, false) {
			block = map[string]any{"type": "tool_use", "id": "tool_" + uuidClaude(), "name": "Bash", "input": map[string]any{"command": "printf mira-steer-ok", "description": "Check tool boundary steer"}}
			stop = "tool_use"
		}
		if backgroundPhase.Load() {
			isChild := false
			for _, raw := range b["messages"].([]any) {
				message := raw.(map[string]any)
				if message["role"] != "user" {
					continue
				}
				switch content := message["content"].(type) {
				case string:
					isChild = isChild || strings.Contains(content, "BACKGROUND_CHILD_REQUEST")
				case []any:
					for _, raw := range content {
						entry := raw.(map[string]any)
						if text, _ := entry["text"].(string); entry["type"] == "text" && strings.Contains(text, "BACKGROUND_CHILD_REQUEST") {
							isChild = true
						}
					}
				}
			}
			text := "BACKGROUND_PARENT_WAIT"
			if isChild {
				select {
				case backgroundStarted <- struct{}{}:
				default:
				}
				select {
				case <-backgroundRelease:
				case <-r.Context().Done():
					return
				}
				backgroundDone.Store(true)
				text = "BACKGROUND_CHILD_FINAL"
			} else if !background.Load() && backgroundAPIError.CompareAndSwap(true, false) {
				// Match the production ordering: the task completes and queues its
				// notification before this foreground request returns an API error.
				deadline := time.Now().Add(10 * time.Second)
				for {
					var notified bool
					_ = f.server.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_claude_events e
 JOIN mira_claude_sessions s ON s.active_turn=e.turn_id WHERE e.event_type='system'
 AND e.payload->>'subtype'='task_notification' AND e.payload->>'status'='completed')`).Scan(&notified)
					if notified {
						break
					}
					if time.Now().After(deadline) || r.Context().Err() != nil {
						t.Error("background notification did not precede the API error")
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
				w.Header().Set("Content-Type", "application/json")
				backgroundErrorsSent.Add(1)
				w.WriteHeader(400) // Same native error-result path without minutes of 429 backoff.
				fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"BACKGROUND_API_ERROR"}}`)
				return
			} else if backgroundDone.Load() {
				if recoveryHold.CompareAndSwap(true, false) {
					recoveryHeld <- struct{}{}
					select {
					case <-recoveryRelease:
					case <-r.Context().Done():
						return
					}
				}
				text = "BACKGROUND_PARENT_FINAL"
			}
			block = map[string]any{"type": "text", "text": text}
			stop = "end_turn"
		}
		if background.CompareAndSwap(true, false) {
			block = map[string]any{"type": "tool_use", "id": "tool_" + uuidClaude(), "name": "Agent", "input": map[string]any{"description": "Delayed background validation", "prompt": "BACKGROUND_CHILD_REQUEST: reply with the final marker", "subagent_type": "general-purpose", "run_in_background": true}}
			stop = "tool_use"
		}
		if bashPhase.Load() {
			text := "BACKGROUND_BASH_WAIT"
			if strings.Contains(string(bytes), "BACKGROUND_BASH_STEER") {
				bashSteerSeen.Store(true)
			}
			if _, err := os.Stat(bashRelease); err == nil {
				text = "BACKGROUND_BASH_FINAL"
			}
			block = map[string]any{"type": "text", "text": text}
			stop = "end_turn"
			if bashStart.CompareAndSwap(true, false) {
				block = map[string]any{"type": "tool_use", "id": "tool_" + uuidClaude(), "name": "Bash", "input": map[string]any{
					"command":     fmt.Sprintf("until test -f %q; do sleep 0.05; done; echo BACKGROUND_BASH_DONE", bashRelease),
					"description": "Wait for background Bash release", "run_in_background": true,
				}}
				stop = "tool_use"
			}
		}
		usage := map[string]any{"input_tokens": 10, "output_tokens": 4}
		message := map[string]any{"id": "msg_" + uuidClaude(), "type": "message", "role": "assistant", "model": b["model"], "content": []any{block}, "stop_reason": stop, "stop_sequence": nil, "usage": usage}
		if b["stream"] != true {
			_ = json.NewEncoder(w).Encode(message)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(e map[string]any) {
			raw, _ := json.Marshal(e)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], raw)
		}
		message["content"] = []any{}
		message["stop_reason"] = nil
		emit(map[string]any{"type": "message_start", "message": message})
		initial := map[string]any{"type": "text", "text": ""}
		delta := map[string]any{"type": "text_delta", "text": block["text"]}
		if block["type"] == "tool_use" {
			initial = map[string]any{"type": "tool_use", "id": block["id"], "name": block["name"], "input": map[string]any{}}
			data, _ := json.Marshal(block["input"])
			delta = map[string]any{"type": "input_json_delta", "partial_json": string(data)}
		}
		emit(map[string]any{"type": "content_block_start", "index": 0, "content_block": initial})
		emit(map[string]any{"type": "content_block_delta", "index": 0, "delta": delta})
		emit(map[string]any{"type": "content_block_stop", "index": 0})
		emit(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 4}})
		emit(map[string]any{"type": "message_stop"})
	}))
	defer model.Close()
	t.Setenv("ANTHROPIC_BASE_URL", model.URL)
	runtimeRoot := t.TempDir()
	manager := clauderuntime.New(runtimeRoot)
	defer manager.Close()
	dialer := websocket.Dialer{Subprotocols: []string{"mira-node-v1", "auth." + base64.RawURLEncoding.EncodeToString([]byte(f.token))}}
	ws, _, err := dialer.Dial("ws"+strings.TrimPrefix(f.endpoint, "http")+"/v1/nodes/"+f.nodeID+"/connect", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	var writes sync.Mutex
	go func() {
		for {
			var b map[string]any
			if ws.ReadJSON(&b) != nil {
				return
			}
			if b["type"] != "request" {
				continue
			}
			go func(b map[string]any) {
				params, _ := b["params"].(map[string]any)
				var value any
				var err error
				if b["capability"] == "file" {
					// The Server reads Node instruction files through the bounded file capability.
					var data []byte
					if data, err = os.ReadFile(params["path"].(string)); err == nil {
						value = map[string]any{"content": base64.StdEncoding.EncodeToString(data), "encoding": "base64", "bytesRead": len(data), "eof": true}
					}
				} else {
					params["endpoint"] = f.endpoint
					params["credential"] = f.token
					value, err = manager.Call(params)
				}
				reply := map[string]any{"type": "response", "requestId": b["requestId"], "ok": err == nil, "result": value}
				if err != nil {
					reply["error"] = map[string]any{"message": err.Error()}
				}
				writes.Lock()
				_ = ws.WriteJSON(reply)
				writes.Unlock()
			}(b)
		}
	}()
	wait := func(name string, timeout time.Duration, check func() bool) {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if check() {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("timeout: %s", name)
	}
	wait("channel", 5*time.Second, func() bool { return f.server.channel.IsConnected(f.nodeID) })
	cacheRoute := "/v1/claude/runtimes/" + f.nodeID
	settings := f.call("POST", cacheRoute+"/cache-status", map[string]any{})
	if settings["maxBytes"] != float64(4*1024*1024*1024) {
		t.Fatalf("cache default: %v", settings)
	}
	settings = f.call("POST", cacheRoute+"/cache-configure", map[string]any{"maxBytes": 1024 * 1024})
	if settings["maxBytes"] != float64(1024*1024) {
		t.Fatalf("cache configure: %v", settings)
	}
	for _, invalid := range []any{-1, 0.5, "4", nil} {
		code, _ := f.request("POST", cacheRoute+"/cache-configure", map[string]any{"maxBytes": invalid}, nil)
		if code != 400 {
			t.Fatalf("invalid cache limit %v: %d", invalid, code)
		}
	}
	f.call("POST", "/v1/claude/runtimes/"+f.nodeID+"/prepare", map[string]any{})
	wait("runtime preparation", 3*time.Minute, func() bool {
		s := f.call("POST", "/v1/claude/runtimes/"+f.nodeID+"/status", map[string]any{})
		if s["status"] == "error" {
			t.Fatalf("prepare: %#v", s)
		}
		return s["status"] == "ready"
	})
	description := f.call("POST", "/v1/claude/runtimes/"+f.nodeID+"/describe", map[string]any{})
	if len(description["models"].([]any)) == 0 {
		t.Fatal("empty native model catalog")
	}
	instructions := filepath.Join(t.TempDir(), "instructions.md")
	if err = os.WriteFile(instructions, []byte("SHARED_NODE_INSTRUCTION_MARKER"), 0600); err != nil {
		t.Fatal(err)
	}
	f.call("PUT", "/v1/nodes/"+f.nodeID+"/desired-app-server", map[string]any{"running": false, "developerInstructionsFile": instructions})
	created := f.call("POST", "/v1/claude/sessions", map[string]any{"requestId": uuidClaude(), "nodeId": f.nodeID, "cwd": workspace, "title": "SDK test"})
	id := created["sessionId"].(string)
	route := "/v1/claude/sessions/" + id
	imagePath := filepath.Join(workspace, "attachment.png")
	imageData, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aV1sAAAAASUVORK5CYII=")
	if err = os.WriteFile(imagePath, imageData, 0600); err != nil {
		t.Fatal(err)
	}
	attachmentPath.Store(imagePath)
	var nextAttachments any = []any{map[string]any{"path": imagePath, "mime": "image/png", "name": "attachment.png"}}
	runTurn := func(text string) string {
		b := map[string]any{"requestId": uuidClaude(), "text": text, "model": "claude-sonnet-4-6", "attachments": nextAttachments}
		nextAttachments = nil
		f.call("POST", route+"/turns", b)
		f.call("POST", route+"/turns", b)
		return b["requestId"].(string)
	}
	completed := func() bool {
		s := f.call("GET", route, nil)
		if s["activeTurn"] != nil {
			return false
		}
		events := f.call("GET", route+"/events", nil)
		for _, raw := range events["data"].([]any) {
			e := raw.(map[string]any)["payload"].(map[string]any)
			if e["type"] == "mira_error" {
				t.Fatalf("SDK: %#v", e)
			}
		}
		if s["persistence"] != "saved" {
			t.Fatalf("not saved: %#v", s)
		}
		return true
	}
	f.dropNextMirror.Store(true)
	f.storageUnavailableUntil.Store(time.Now().Add(12 * time.Second).UnixMilli())
	runTurn("Use the Mira status tool and reply with the marker.")
	wait("first SDK turn", 60*time.Second, completed)
	var count int
	if err = f.server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_claude_entries WHERE session_id=$1`, id).Scan(&count); err != nil || count == 0 {
		t.Fatalf("no raw entries: %v %d", err, count)
	}
	if imageSeen.Load() || !attachmentPathSeen.Load() {
		t.Fatalf("attachment must reach the model as its absolute path, not an inline image: image=%v path=%v", imageSeen.Load(), attachmentPathSeen.Load())
	}
	if !f.replayedLost.Load() {
		t.Fatal("SDK did not retry the exact committed mirror operation")
	}
	if requests.Load() != 2 {
		t.Fatalf("duplicate execution or no tool: %d", requests.Load())
	}
	if system, _ := systemPrompt.Load().(string); !strings.Contains(system, "SHARED_NODE_INSTRUCTION_MARKER") {
		t.Fatalf("Claude system prompt omitted the shared Developer instructions file: %s", system)
	} else if !strings.Contains(system, "from the file \\\""+instructions+"\\\"") {
		t.Fatalf("Claude system prompt must name the Developer instructions file so relative paths resolve: %s", system)
	} else if mira := strings.Index(system, strings.SplitN(claudeMiraInstructions, "\n", 2)[0]); mira < 0 || mira > strings.Index(system, "SHARED_NODE_INSTRUCTION_MARKER") {
		t.Fatalf("Claude system prompt must describe Mira before the Developer instructions: %s", system)
	} else if !strings.Contains(system, "in the language of the user's latest message") || strings.Contains(system, "every several tool calls") {
		t.Fatalf("Claude system prompt must require the user's language and set no reporting cadence: %s", system)
	}
	if err = os.RemoveAll(configDir); err != nil {
		t.Fatal(err)
	}
	runTurn("What marker was saved?")
	wait("resume without local history", 60*time.Second, completed)
	settings = f.call("POST", cacheRoute+"/cache-status", map[string]any{})
	if settings["usedBytes"].(float64) <= 0 || settings["entries"].(float64) <= 0 {
		t.Fatalf("native resume did not populate the disposable cache: %v", settings)
	}
	if cache := f.call("GET", route+"/cache", nil); cache["state"] != "loaded" {
		t.Fatalf("sidebar cache state after resume: %v", cache)
	}
	if code, _ := f.request("GET", route+"/cache?subpath=../escape", nil, nil); code != 400 {
		t.Fatalf("invalid cache subpath: %d", code)
	}

	if !resumed.Load() {
		t.Fatal("native resume lost previous messages")
	}

	// A reply is unread until acknowledged with the Codex read contract; the
	// position never passes recorded history and never moves backwards.
	conversation := f.call("GET", "/v1/claude/conversations/"+id, nil)
	readState := conversation["readState"].(map[string]any)
	if readState["unread"] != true || readState["latestItemSeq"].(float64) <= readState["readItemCount"].(float64) {
		t.Fatalf("assistant reply is not unread: %#v", readState)
	}
	itemCount := conversation["itemCount"].(float64)
	if status, _ := f.request("POST", route+"/read", map[string]any{"generation": 1, "itemCount": itemCount + 1000}, nil); status != 409 {
		t.Fatalf("future read position accepted: %d", status)
	}
	read := f.call("POST", route+"/read", map[string]any{"generation": 1, "itemCount": itemCount})
	if read["unread"] != false || read["readItemCount"] != itemCount {
		t.Fatalf("read position not saved: %#v", read)
	}
	if read = f.call("POST", route+"/read", map[string]any{"generation": 1, "itemCount": 1}); read["readItemCount"] != itemCount {
		t.Fatalf("read position moved backwards: %#v", read)
	}
	if listed := f.call("GET", "/v1/claude/conversations/"+id, nil)["readState"].(map[string]any); listed["unread"] != false {
		t.Fatalf("conversation still unread: %#v", listed)
	}

	ask.Store(true)
	runTurn("Ask me a question.")
	questionID := ""
	wait("question", 30*time.Second, func() bool {
		events := f.call("GET", route+"/events", nil)
		for _, raw := range events["data"].([]any) {
			e := raw.(map[string]any)["payload"].(map[string]any)
			if e["type"] == "mira_question" {
				questionID = e["questionId"].(string)
				return true
			}
		}
		return false
	})
	f.call("POST", route+"/answer", map[string]any{"questionId": questionID, "answers": map[string]any{"Choose one option": "First"}})
	wait("question answer", 30*time.Second, completed)
	child.Store(true)
	runTurn("Run a native subagent.")
	wait("native subagent", 60*time.Second, completed)
	children := f.call("GET", route+"/children", nil)
	if len(children["data"].([]any)) == 0 {
		t.Fatal("native subagent transcript was not mirrored")
	}

	// A result can be an interim parent reply while research is still running.
	// The input stream must stay open so its notification can wake the parent.
	backgroundPhase.Store(true)
	background.Store(true)
	backgroundTurn := runTurn("Run a delayed background agent, then synthesize its findings.")
	wait("background request", 30*time.Second, func() bool {
		select {
		case <-backgroundStarted:
			return true
		default:
			return false
		}
	})
	wait("interim parent result", 30*time.Second, func() bool {
		var count int
		_ = f.server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_claude_events WHERE turn_id=$1 AND event_type='result'`, backgroundTurn).Scan(&count)
		return count > 0
	})
	if f.call("GET", route, nil)["activeTurn"] == nil {
		t.Fatal("background work was marked complete at the interim parent result")
	}
	releaseBackground.Do(func() { close(backgroundRelease) })
	wait("parent synthesis after background task", 45*time.Second, completed)
	var final string
	if err = f.server.pool.QueryRow(ctx, `SELECT payload->>'result' FROM mira_claude_events WHERE turn_id=$1 AND event_type='result' ORDER BY seq DESC LIMIT 1`, backgroundTurn).Scan(&final); err != nil || final != "BACKGROUND_PARENT_FINAL" {
		t.Fatalf("background result did not reach the parent: %q %v", final, err)
	}
	backgroundPhase.Store(false)

	// A message added while Claude runs joins the running turn: at the next tool
	// boundary, or as another response when it arrives during the final answer.
	// The turn completes only after the model has read it.
	if _, err = f.server.pool.Exec(ctx, `UPDATE codex_nodes SET capabilities=capabilities||'{"claudeSteerV1":true}' WHERE node_id=$1`, f.nodeID); err != nil {
		t.Fatal(err)
	}
	// Native foreground idle can precede the end of a background Bash command.
	// Keep accepting messages during that idle period, then consume the task's
	// notification and final response before releasing the Mira turn.
	bashPhase.Store(true)
	bashStart.Store(true)
	bashTurn := runTurn("Start a background Bash command and wait for its completion.")
	wait("foreground idle with background Bash", 30*time.Second, func() bool {
		var idle bool
		_ = f.server.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_claude_events
 WHERE turn_id=$1 AND event_type='system' AND payload->>'subtype'='session_state_changed'
 AND payload->>'state'='idle')`, bashTurn).Scan(&idle)
		return idle
	})
	if f.call("GET", route, nil)["activeTurn"] != bashTurn {
		t.Fatal("foreground idle released the turn while background Bash was still running")
	}
	bashSteer := map[string]any{"requestId": uuidClaude(), "expectedTurnId": bashTurn, "text": "BACKGROUND_BASH_STEER"}
	f.call("POST", route+"/steer", bashSteer)
	f.call("POST", route+"/steer", bashSteer)
	wait("message consumed while background Bash waits", 30*time.Second, bashSteerSeen.Load)
	if err = os.WriteFile(bashRelease, nil, 0600); err != nil {
		t.Fatal(err)
	}
	wait("background Bash continuation", 45*time.Second, completed)
	var bashSteers int
	if err = f.server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_claude_events WHERE turn_id=$1 AND event_type='mira_steer'`, bashTurn).Scan(&bashSteers); err != nil || bashSteers != 1 {
		t.Fatalf("retried background steer was not deduplicated: %d %v", bashSteers, err)
	}
	if err = f.server.pool.QueryRow(ctx, `SELECT payload->>'result' FROM mira_claude_events WHERE turn_id=$1 AND event_type='result' ORDER BY seq DESC LIMIT 1`, bashTurn).Scan(&final); err != nil || final != "BACKGROUND_BASH_FINAL" {
		t.Fatalf("background Bash continuation was lost: %q %v", final, err)
	}
	bashPhase.Store(false)

	for _, tool := range []bool{true, false} {
		steerSeen.Store(false)
		steerTool.Store(tool)
		steerHold.Store(true)
		steerTurn := runTurn("Answer while I add a note.")
		select {
		case <-steerHeld:
		case <-time.After(30 * time.Second):
			t.Fatal("timeout: held answer")
		}
		steerBody := map[string]any{"requestId": uuidClaude(), "expectedTurnId": steerTurn, "text": "STEER_ADDED_MARKER"}
		f.call("POST", route+"/steer", steerBody)
		steerRelease <- struct{}{}
		wait("steered turn", 60*time.Second, completed)
		if !steerSeen.Load() {
			t.Fatalf("the added message did not reach the model (tool boundary: %v)", tool)
		}
		var steerStarted int
		if err = f.server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_claude_events WHERE turn_id=$1 AND event_type='command_lifecycle' AND payload->>'command_uuid'=$2 AND payload->>'state'='started'`, steerTurn, steerBody["requestId"]).Scan(&steerStarted); err != nil || steerStarted != 1 {
			t.Fatalf("steer lifecycle was not recorded: %d %v", steerStarted, err)
		}
		if f.call("POST", route+"/steer", steerBody)["replayed"] != true {
			t.Fatal("a retried steer did not replay its recorded verdict")
		}
	}

	// An error result can precede the parent's already queued background wakeup.
	// Keep stdin usable, consume a newly added message, and report the recovered
	// final response as successful instead of retaining the intermediate error.
	backgroundDone.Store(false)
	backgroundPhase.Store(true)
	background.Store(true)
	backgroundAPIError.Store(true)
	recoveryHold.Store(true)
	recoveryTurn := runTurn("Recover from an API error after background work completes.")
	select {
	case <-recoveryHeld:
	case <-time.After(30 * time.Second):
		t.Fatal("timeout: background continuation after the API error")
	}
	// The pinned SDK can absorb the foreground API failure when a background
	// continuation is already queued, without emitting an intermediate error
	// result. Verify the injected failure and the still-live turn, then require
	// the queued input and successful final response below.
	wait("foreground API failure injected", 5*time.Second, func() bool {
		return backgroundErrorsSent.Load() == 1
	})
	if f.call("GET", route, nil)["activeTurn"] != recoveryTurn {
		t.Fatal("API failure released the turn before its background continuation")
	}
	f.call("POST", route+"/steer", map[string]any{"requestId": uuidClaude(), "expectedTurnId": recoveryTurn, "text": "STEER_AFTER_ERROR_MARKER"})
	recoveryRelease <- struct{}{}
	wait("recovered background turn", 45*time.Second, completed)
	if !recoverySteerSeen.Load() {
		t.Fatal("the message added after the API error did not reach the model")
	}
	var recoveryStatus string
	if err = f.server.pool.QueryRow(ctx, `SELECT status FROM mira_claude_turns WHERE turn_id=$1`, recoveryTurn).Scan(&recoveryStatus); err != nil || recoveryStatus != "completed" {
		t.Fatalf("recovered turn retained its intermediate failure: %s %v", recoveryStatus, err)
	}
	backgroundPhase.Store(false)

	// A second approved Node uses a fresh SDK cache/config directory. Server ownership
	// moves only after completion, and the old writer remains fenced out.
	secondNode, credentialID := uuidClaude(), uuidClaude()
	secret := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	hash, _ := foundation.NodeSecretHash(secret)
	secondToken := "mira_node_" + credentialID + "_" + secret
	_, err = f.server.pool.Exec(ctx, `INSERT INTO codex_nodes(node_id,node_key,hostname,platform,architecture,node_mode,node_version,capabilities,codex_installations,approval_status,approved_at,last_seen_at) VALUES($1::uuid,$1::text,'claude-second','linux','amd64','linux','test','{"claudeRuntimeV1":true,"files":true}','[]','approved',now(),now())`, secondNode)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.server.pool.Exec(ctx, `INSERT INTO mira_node_credentials(credential_id,node_id,secret_hash) VALUES($1,$2,$3)`, credentialID, secondNode, hash)
	if err != nil {
		t.Fatal(err)
	}
	secondManager := clauderuntime.New(t.TempDir())
	defer secondManager.Close()
	secondDialer := websocket.Dialer{Subprotocols: []string{"mira-node-v1", "auth." + base64.RawURLEncoding.EncodeToString([]byte(secondToken))}}
	secondWS, _, err := secondDialer.Dial("ws"+strings.TrimPrefix(f.endpoint, "http")+"/v1/nodes/"+secondNode+"/connect", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer secondWS.Close()
	go func() {
		for {
			var b map[string]any
			if secondWS.ReadJSON(&b) != nil {
				return
			}
			if b["type"] != "request" {
				continue
			}
			params := b["params"].(map[string]any)
			params["endpoint"] = f.endpoint
			params["credential"] = secondToken
			value, err := secondManager.Call(params)
			reply := map[string]any{"type": "response", "requestId": b["requestId"], "ok": err == nil, "result": value}
			if err != nil {
				reply["error"] = map[string]any{"message": err.Error()}
			}
			_ = secondWS.WriteJSON(reply)
		}
	}()
	wait("second channel", 5*time.Second, func() bool { return f.server.channel.IsConnected(secondNode) })
	f.call("POST", "/v1/claude/runtimes/"+secondNode+"/prepare", map[string]any{})
	wait("second runtime", 3*time.Minute, func() bool {
		return f.call("POST", "/v1/claude/runtimes/"+secondNode+"/status", map[string]any{})["status"] == "ready"
	})
	t.Setenv("MIRA_NODE_CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "second-config"))
	resumed.Store(false)
	f.call("POST", route+"/turns", map[string]any{"requestId": uuidClaude(), "text": "Continue the same native session on the second Node.", "nodeId": secondNode, "model": "claude-sonnet-4-6", "cwd": t.TempDir()})
	wait("cross-Node resume", 60*time.Second, completed)
	if !resumed.Load() || f.call("GET", route, nil)["nodeId"] != secondNode {
		t.Fatal("cross-Node resume lost history or ownership")
	}
	status, _ := f.request("GET", route+"/entries", nil, map[string]string{"Authorization": "Bearer " + f.token, "X-Mira-Claude-Turn": uuidClaude(), "X-Mira-Claude-Revision": "1"})
	if status != 409 {
		t.Fatalf("old Node not fenced: %d", status)
	}
	// Cancelling while native resume loads its transcript can cancel the first
	// input before any result exists. The SDK then reports idle, but its input
	// writer waits for a first result forever unless the query is closed.
	f.holdLoads.Store(true)
	beforeEarlyInterrupt := requests.Load()
	earlyTurn := runTurn("Cancel this prompt before native resume finishes.")
	wait("held native transcript load", 5*time.Second, func() bool { return f.loadsWaiting.Load() > 0 })
	f.call("POST", route+"/interrupt", map[string]any{})
	wait("early interrupt recorded", 5*time.Second, func() bool {
		var recorded bool
		_ = f.server.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_claude_events WHERE turn_id=$1 AND event_type='mira_interrupt_requested')`, earlyTurn).Scan(&recorded)
		return recorded
	})
	f.holdLoads.Store(false)
	wait("interrupt before first result", 15*time.Second, func() bool { return f.call("GET", route, nil)["activeTurn"] == nil })
	var earlyStatus string
	var earlyResults int
	if err = f.server.pool.QueryRow(ctx, `SELECT status,(SELECT count(*) FROM mira_claude_events WHERE turn_id=$1 AND event_type='result') FROM mira_claude_turns WHERE turn_id=$1`, earlyTurn).Scan(&earlyStatus, &earlyResults); err != nil || earlyStatus != "interrupted" || earlyResults > 1 || requests.Load() != beforeEarlyInterrupt {
		t.Fatalf("early interruption: status=%s results=%d modelRequests=%d err=%v", earlyStatus, earlyResults, requests.Load()-beforeEarlyInterrupt, err)
	}

	hold.Store(true)
	before := requests.Load()
	turn := runTurn("Wait while I interrupt.")
	wait("model request", 30*time.Second, func() bool { return requests.Load() > before })
	f.holdEvents.Store(true)
	f.call("POST", route+"/interrupt", map[string]any{})
	wait("interrupt while storage is unavailable", 5*time.Second, modelCancelled.Load)
	if f.call("GET", route, nil)["activeTurn"] == nil {
		t.Fatal("turn completed before pending storage writes drained")
	}
	f.holdEvents.Store(false)
	wait("interrupt and flush", 30*time.Second, func() bool { return f.call("GET", route, nil)["activeTurn"] == nil })
	// The accepted turn must remain idempotent after its process has exited.
	var turnState string
	err = f.server.pool.QueryRow(ctx, `SELECT status FROM mira_claude_turns WHERE turn_id=$1`, turn).Scan(&turnState)
	if err != nil || turnState == "running" {
		t.Fatalf("interrupt state: %s %v", turnState, err)
	}

	hold.Store(false)
	f.failMirror.Store(true)
	degradedTurn := runTurn("Complete even when the transcript mirror fails.")
	wait("degraded mirror", 45*time.Second, func() bool { return f.call("GET", route, nil)["activeTurn"] == nil })
	if f.call("GET", route, nil)["persistence"] != "incomplete" {
		t.Fatal("native mirror_error did not persist degraded status")
	}
	f.failMirror.Store(false)
	status, _ = f.request("POST", route+"/turns", map[string]any{"requestId": uuidClaude(), "text": "Must not silently resume"}, nil)
	if status != 409 {
		t.Fatalf("incomplete resume should require acknowledged-history choice: %d", status)
	}
	f.call("POST", route+"/turns", map[string]any{"requestId": uuidClaude(), "text": "Continue with the saved history.", "continueAcknowledgedHistory": true})
	wait("acknowledged continuation", 60*time.Second, func() bool { return f.call("GET", route, nil)["activeTurn"] == nil })
	if state := f.call("GET", route, nil); state["persistence"] != "incomplete" || state["historyAcknowledgementRequired"] != false {
		t.Fatalf("old gap remained actionable or was erased: %#v", state)
	}
	runTurn("Continue again without repeating acknowledgement.")
	wait("later continuation", 60*time.Second, func() bool { return f.call("GET", route, nil)["activeTurn"] == nil })
	f.failMirror.Store(true)
	degradedTurn = runTurn("A new mirror failure requires new acknowledgement.")
	wait("new mirror failure", 45*time.Second, func() bool { return f.call("GET", route, nil)["activeTurn"] == nil })
	f.failMirror.Store(false)
	status, _ = f.request("POST", route+"/turns", map[string]any{"requestId": uuidClaude(), "text": "Must acknowledge the new gap"}, nil)
	if status != 409 || f.call("GET", route, nil)["historyAcknowledgementRequired"] != true {
		t.Fatalf("new history gap bypassed acknowledgement: %d", status)
	}

	// A fresh manager has no memory of the old process; do not mistake its empty
	// process map for proof that a turn from another instance has stopped.
	_, err = f.server.pool.Exec(ctx, `UPDATE mira_claude_turns SET runtime_id='previous-instance' WHERE turn_id=$1`, degradedTurn)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.server.pool.Exec(ctx, `UPDATE mira_claude_sessions SET active_turn=$2 WHERE session_id=$1`, id, degradedTurn)
	if err != nil {
		t.Fatal(err)
	}
	status, _ = f.request("POST", route+"/reconcile", map[string]any{}, nil)
	if status != 409 {
		t.Fatalf("restarted runtime asserted absence: %d", status)
	}
	if f.call("GET", route, nil)["activeTurn"] == nil {
		t.Fatal("unknown old turn was silently released")
	}
	_, err = f.server.pool.Exec(ctx, `UPDATE mira_claude_sessions SET active_turn=NULL WHERE session_id=$1`, id)
	if err != nil {
		t.Fatal(err)
	}
	// Shared account management keeps API credentials local and persists an
	// explicit per-session account binding, including an idle account switch.
	accountIDs := []string{}
	for _, name := range []string{"Messages A", "Messages B"} {
		account := f.call("POST", "/v1/claude/accounts", map[string]any{"nodeId": f.nodeID, "name": name})
		accountID := account["nodeAccountId"].(string)
		accountIDs = append(accountIDs, accountID)
		f.call("POST", "/v1/claude/accounts/"+accountID+"/configure", map[string]any{"provider": map[string]any{"id": "anthropic", "baseUrl": model.URL, "model": "claude-sonnet-4-6"}, "apiKey": "private-test-" + accountID})
	}
	managed := f.call("POST", "/v1/claude/sessions", map[string]any{"requestId": uuidClaude(), "nodeId": f.nodeID, "cwd": workspace, "nodeAccountId": accountIDs[0]})
	managedRoute := "/v1/claude/sessions/" + managed["sessionId"].(string)
	for index, accountID := range accountIDs {
		resumed.Store(false)
		f.call("POST", managedRoute+"/turns", map[string]any{"requestId": uuidClaude(), "text": "Remember the marker and use the Mira status tool.", "nodeAccountId": accountID})
		wait("managed account turn", 60*time.Second, func() bool { return f.call("GET", managedRoute, nil)["activeTurn"] == nil })
		state := f.call("GET", managedRoute, nil)
		if state["nodeAccountId"] != accountID || state["persistence"] != "saved" || modelAuth.Load() != "private-test-"+accountID {
			t.Fatalf("account routing/binding failed: %#v", state)
		}
		if index == 1 && !resumed.Load() {
			t.Fatal("account switch lost native context")
		}
	}
	public := f.call("GET", "/v1/nodes/"+f.nodeID, nil)
	encoded, _ := json.Marshal(public)
	if strings.Contains(string(encoded), "private-test-") {
		t.Fatal("credential appeared in public account metadata")
	}
	if len(public["claudeAccounts"].([]any)) != 2 {
		t.Fatal("managed accounts missing from shared Node account view")
	}
	f.call("PATCH", "/v1/claude/accounts/"+accountIDs[1], map[string]any{"enabled": false})
	status, _ = f.request("POST", managedRoute+"/turns", map[string]any{"requestId": uuidClaude(), "text": "Disabled account must not run"}, nil)
	if status != 409 || f.call("GET", managedRoute, nil)["activeTurn"] != nil {
		t.Fatal("disabled account reserved a turn")
	}
	status, _ = f.request("POST", "/v1/claude/sessions", map[string]any{"requestId": uuidClaude(), "nodeId": secondNode, "cwd": workspace, "nodeAccountId": accountIDs[0]}, nil)
	if status != 409 {
		t.Fatal("account accepted on a different Node")
	}
	f.call("PATCH", "/v1/claude/accounts/"+accountIDs[1], map[string]any{"enabled": true})
	// Simulate a Node update while the model is still responding and Server
	// cannot acknowledge completion. A new manager uses the old manager's
	// reaped-worker receipt; no browser action or repeated model call is needed.
	recoverySession := f.call("POST", "/v1/claude/sessions", map[string]any{"requestId": uuidClaude(), "nodeId": f.nodeID, "cwd": workspace})["sessionId"].(string)
	recoveryRoute := "/v1/claude/sessions/" + recoverySession
	hold.Store(true)
	modelCancelled.Store(false)
	beforeRecovery := requests.Load()
	shutdownTurn := uuidClaude()
	f.call("POST", recoveryRoute+"/turns", map[string]any{"requestId": shutdownTurn, "text": "Hold this request during Node shutdown.", "model": "claude-sonnet-4-6"})
	wait("model before Node shutdown", 30*time.Second, func() bool { return requests.Load() > beforeRecovery })
	f.holdEvents.Store(true)
	manager.Close()
	f.holdEvents.Store(false)
	wait("native model stopped on shutdown", 5*time.Second, modelCancelled.Load)
	if state := f.call("GET", recoveryRoute, nil); state["activeTurn"] != shutdownTurn {
		t.Fatalf("expected lost completion before reconciliation: %v", state)
	}
	newManager := clauderuntime.New(runtimeRoot)
	defer newManager.Close()
	if _, err = f.server.pool.Exec(ctx, `UPDATE codex_nodes SET capabilities=capabilities||'{"claudeExecutionStatusV1":true}' WHERE node_id=$1`, f.nodeID); err != nil {
		t.Fatal(err)
	}
	invoker := claudeExecutionInvoker{online: true, call: newManager.Call}
	if _, err = f.server.reconcileClaudeExecutionPage(ctx, invoker, ""); err != nil {
		t.Fatal(err)
	}
	state := f.call("GET", recoveryRoute, nil)
	if state["activeTurn"] != nil || state["persistence"] != "incomplete" {
		t.Fatalf("shutdown receipt did not release reservation: %v", state)
	}
	if requests.Load() != beforeRecovery+1 {
		t.Fatal("reconciliation repeated model work")
	}
	hold.Store(false)
	if preview := os.Getenv("MIRA_CLAUDE_PREVIEW_FILE"); preview != "" {
		hold.Store(false)
		if err := os.WriteFile(preview, []byte(f.endpoint), 0600); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(15 * time.Minute)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(preview); os.IsNotExist(err) {
				break
			}
			time.Sleep(time.Second)
		}
	}

}

// Frozen Claude records read back through every storage and view route with
// the exact canonical bytes, including the native cache prefix protocol.
func TestClaudeColdHistoryRoutes(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	id, turn, headers := f.reserved()
	route := "/v1/claude/sessions/" + id
	big := "工具输出 " + randomText(t, 48<<10)
	user := map[string]any{"type": "user", "uuid": uuidClaude(), "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "content": big + "\u0000"}}}}
	for _, e := range []map[string]any{
		{"type": "mira_user", "text": "读文件"},
		user,
		{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{"id": "m1", "role": "assistant", "content": []any{map[string]any{"type": "text", "text": "好了"}}}},
	} {
		if status, raw := f.request("POST", route+"/events", map[string]any{"eventId": uuidClaude(), "payload": e}, headers); status != 200 {
			t.Fatalf("event: %d %s", status, raw)
		}
	}
	entry, _ := json.Marshal(user)
	batch := string(entry) + "\n" + `{"type":"assistant","uuid":"` + uuidClaude() + `","message":{"content":[]}}` + "\n"
	if status, raw := f.request("POST", route+"/entries?operationId="+uuidClaude(), batch, headers); status != 200 {
		t.Fatalf("entries: %d %s", status, raw)
	}
	read := func() map[string]string {
		result := map[string]string{}
		for _, query := range []string{"/events?after=0", "/events?view=transcript", "/events?view=transcript&scope=root"} {
			page := f.call("GET", route+query, nil)
			delete(page, "session")
			raw, _ := json.Marshal(page)
			result[query] = string(raw)
		}
		for _, query := range []string{"/entries", "/entries?cache=1&after=0"} {
			status, raw := f.request("GET", route+query, nil, headers)
			if status != 200 {
				t.Fatalf("%s: %d", query, status)
			}
			result[query] = string(raw)
		}
		first := strings.Split(batch, "\n")[0]
		digest := sha256.Sum256([]byte(first))
		req, _ := http.NewRequest("GET", f.endpoint+route+"/entries?cache=1&after=1&prefix="+hex.EncodeToString(digest[:]), nil)
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(res.Body)
		res.Body.Close()
		result["cache-suffix"] = res.Header.Get("X-Mira-Claude-Cache-Start") + "|" + res.Header.Get("X-Mira-Claude-Cache-Prefix") + "|" + string(data)
		return result
	}
	before := read()
	if !strings.HasPrefix(before["cache-suffix"], "1|") {
		t.Fatalf("cache prefix not accepted before freezing: %.80s", before["cache-suffix"])
	}

	// Idle the session, index it, then freeze.
	for _, sql := range []string{
		`UPDATE mira_claude_sessions SET active_turn=NULL,updated_at=now()-interval '40 days' WHERE session_id=$1`,
		`UPDATE mira_claude_turns SET status='completed',created_at=now()-interval '40 days',completed_at=now()-interval '40 days' WHERE session_id=$1`,
	} {
		if _, err := f.server.pool.Exec(ctx, sql, id); err != nil {
			t.Fatal(err)
		}
	}
	views := serverviews.New(f.server.pool)
	if err := views.IndexClaudeTranscript(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	objects := &coldTestObjects{objects: map[string][]byte{}}
	store, err := coldstore.New(objects, coldstore.Options{CacheDir: t.TempDir(), CacheBytes: 64 << 20})
	if err != nil {
		t.Fatal(err)
	}
	coldstore.SetDefault(store)
	defer coldstore.SetDefault(nil)
	stats, err := coldstore.NewFreezer(f.server.pool, objects, coldstore.FreezerOptions{
		FreezeAfter: 24 * time.Hour, MinBytes: 4 << 10, ClaudeIndexVersion: serverviews.ConversationIndexVersion,
	}).FreezeClaudePass(ctx, 10)
	if err != nil || stats.Rows != 2 || objects.count() != 1 {
		t.Fatalf("freeze: %+v %v objects=%d (event and entry share one body)", stats, err, objects.count())
	}
	// Resume the session so the native storage routes accept the turn again.
	for _, sql := range []string{
		`UPDATE mira_claude_sessions SET active_turn=$2 WHERE session_id=$1`,
		`UPDATE mira_claude_turns SET status='running' WHERE turn_id=$2 AND session_id=$1`,
	} {
		if _, err := f.server.pool.Exec(ctx, sql, id, turn); err != nil {
			t.Fatal(err)
		}
	}
	after := read()
	for name, value := range before {
		if after[name] != value {
			t.Fatalf("%s differs after freezing:\n%.300s\n%.300s", name, value, after[name])
		}
	}
	// Without the bucket, reads fail explicitly instead of returning placeholders.
	coldstore.SetDefault(nil)
	if status, raw := f.request("GET", route+"/entries", nil, headers); status == 200 {
		t.Fatalf("entries without a bucket: %d %.80s", status, raw)
	}
}

func TestClaudeTurnFork(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.server.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	acctID := uuidClaude()
	srcID, reqCreate := uuidClaude(), uuidClaude()
	turn1, turn2 := uuidClaude(), uuidClaude()
	u1, a1, u2, a2 := uuidClaude(), uuidClaude(), uuidClaude(), uuidClaude()
	now := time.Now().UTC().Truncate(time.Second)

	exec(`INSERT INTO mira_claude_accounts(node_account_id,node_id,name,enabled,configured) VALUES($1,$2,'ForkAcct',true,true)`, acctID, f.nodeID)
	exec(`INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd,title,model,node_account_id,revision,persistence)
 VALUES($1,$2,$3,'/work','Claude Origin','claude-sonnet-4-6',$4,2,'saved')`, srcID, reqCreate, f.nodeID, acctID)
	exec(`INSERT INTO mira_claude_transcripts(session_id,subpath,thread_id,source_kind,next_seq) VALUES($1,'',$1,'claude_session',7)`, srcID)
	// Also add a subagent transcript on the source session; ordinary forks must NOT clone it.
	subThreadID := uuidClaude()
	exec(`INSERT INTO mira_claude_transcripts(session_id,subpath,thread_id,source_kind,next_seq) VALUES($1,'subagents/agent-1.jsonl',$2,'claude_subagent',2)`, srcID, subThreadID)
	exec(`INSERT INTO mira_claude_entries(session_id,subpath,seq,entry_uuid,payload) VALUES($1,'subagents/agent-1.jsonl',1,$2,'{"type":"assistant"}'::json)`, srcID, uuidClaude())

	entries := []struct {
		seq  int
		uuid any
		raw  string
	}{
		{1, u1, fmt.Sprintf(`{"type":"user","uuid":"%s","sessionId":"%s","message":{"role":"user","content":"Remember 42"}}`, u1, srcID)},
		{2, a1, fmt.Sprintf(`{"type":"assistant","uuid":"%s","parentUuid":"%s","sessionId":"%s","message":{"role":"assistant","content":[{"type":"text","text":"Noted 42"}]}}`, a1, u1, srcID)},
		{3, nil, fmt.Sprintf(`{"type":"cost-state","sessionId":"%s","totalCostUSD":0.10}`, srcID)},
		{4, u2, fmt.Sprintf(`{"type":"user","uuid":"%s","parentUuid":"%s","sessionId":"%s","message":{"role":"user","content":"Remember 99"}}`, u2, a1, srcID)},
		{5, a2, fmt.Sprintf(`{"type":"assistant","uuid":"%s","parentUuid":"%s","sessionId":"%s","message":{"role":"assistant","content":[{"type":"text","text":"Noted 99"}]}}`, a2, u2, srcID)},
		{6, nil, fmt.Sprintf(`{"type":"cost-state","sessionId":"%s","totalCostUSD":0.25}`, srcID)},
	}
	for _, e := range entries {
		exec(`INSERT INTO mira_claude_entries(session_id,subpath,seq,entry_uuid,payload) VALUES($1,'',$2,$3,$4::json)`, srcID, e.seq, e.uuid, e.raw)
	}

	exec(`INSERT INTO mira_claude_turns(turn_id,session_id,node_id,revision,request,status,created_at,completed_at,node_account_id,account_name)
 VALUES($1,$2,$3,1,'{}','completed',$4,$4,$5,'ForkAcct')`, turn1, srcID, f.nodeID, now.Add(-2*time.Minute), acctID)
	exec(`INSERT INTO mira_claude_turns(turn_id,session_id,node_id,revision,request,status,created_at,completed_at,node_account_id,account_name)
 VALUES($1,$2,$3,2,'{}','completed',$4,$4,$5,'ForkAcct')`, turn2, srcID, f.nodeID, now.Add(-1*time.Minute), acctID)

	addEvent := func(turnID, eventType, payload string) {
		exec(`INSERT INTO mira_claude_events(event_id,session_id,turn_id,event_type,payload) VALUES($1,$2,$3,$4,$5::json)`, uuidClaude(), srcID, turnID, eventType, payload)
	}
	addEvent(turn1, "mira_user", `{"type":"mira_user","text":"Remember 42"}`)
	addEvent(turn1, "assistant", fmt.Sprintf(`{"type":"assistant","uuid":"%s","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"Noted 42"}]}}`, a1))
	addEvent(turn1, "result", `{"type":"result","total_cost_usd":0.10,"modelUsage":{"claude-sonnet-4-6":{"inputTokens":1000,"outputTokens":100,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}`)
	addEvent(turn1, "mira_completed", `{"type":"mira_completed"}`)

	addEvent(turn2, "mira_user", `{"type":"mira_user","text":"Remember 99"}`)
	addEvent(turn2, "assistant", fmt.Sprintf(`{"type":"assistant","uuid":"%s","parent_tool_use_id":null,"message":{"role":"assistant","content":[{"type":"text","text":"Noted 99"}]}}`, a2))
	addEvent(turn2, "result", `{"type":"result","total_cost_usd":0.25,"modelUsage":{"claude-sonnet-4-6":{"inputTokens":2500,"outputTokens":250,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}`)
	addEvent(turn2, "mira_completed", `{"type":"mira_completed"}`)

	// Reject incomplete session.
	incID := uuidClaude()
	exec(`INSERT INTO mira_claude_sessions(session_id,request_id,node_id,cwd,title,persistence) VALUES($1,$2,$3,'/work','Broken','incomplete')`, incID, uuidClaude(), f.nodeID)
	if st, raw := f.request("POST", "/v1/claude/sessions/"+incID+"/fork", map[string]any{"requestId": uuidClaude()}, nil); st != 409 {
		t.Fatalf("incomplete session should conflict: %d %s", st, raw)
	}

	// Fork at Turn 1; check idempotency and parameter conflict.
	reqID := uuidClaude()
	res := f.call("POST", "/v1/claude/sessions/"+srcID+"/fork", map[string]any{"requestId": reqID, "lastTurnId": turn1})
	forkID := res["sessionId"].(string)
	if !claudeUUID(forkID) || forkID == srcID {
		t.Fatalf("unexpected fork sessionId: %q", forkID)
	}
	replay := f.call("POST", "/v1/claude/sessions/"+srcID+"/fork", map[string]any{"requestId": reqID, "lastTurnId": turn1})
	if replay["sessionId"] != forkID {
		t.Fatalf("idempotent replay mismatch: %v vs %s", replay, forkID)
	}
	if st, raw := f.request("POST", "/v1/claude/sessions/"+srcID+"/fork", map[string]any{"requestId": reqID, "lastTurnId": turn2}, nil); st != 409 {
		t.Fatalf("conflict expected on changed lastTurnId: %d %s", st, raw)
	}

	conv := f.call("GET", "/v1/claude/conversations/"+forkID, nil)
	if conv["title"] != "Claude Origin (1)" || conv["persistence"] != "saved" ||
		conv["forkedFromSessionId"] != srcID || conv["forkedFromTurnId"] != turn1 {
		t.Fatalf("unexpected fork conversation summary: %+v", conv)
	}
	if conv["subagentCount"].(float64) != 0 {
		t.Fatalf("fork should not clone subagent transcripts: %+v", conv["subagentCount"])
	}
	if conv["readState"].(map[string]any)["unread"] != false {
		t.Fatalf("fork should start read: %+v", conv["readState"])
	}
	costEst := conv["costEstimate"].(map[string]any)
	usageSummary := conv["tokenUsageSummary"].(map[string]any)
	if costEst["amount"] != nil || costEst["scope"] != "fork" || usageSummary["scope"] != "fork" {
		t.Fatalf("inherited turn must not count in fork spend: cost=%+v usage=%+v", costEst, usageSummary)
	}

	// Verify native transcript entries: only Turn 1 (u1, a1), rewritten sessionId, NO cost-state!
	rows, err := f.server.pool.Query(ctx, `SELECT seq,entry_uuid,payload FROM mira_claude_entries WHERE session_id=$1 AND subpath='' ORDER BY seq`, forkID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	gotUUIDs := []string{}
	for rows.Next() {
		var seq int64
		var entryUUID *string
		var raw []byte
		if err := rows.Scan(&seq, &entryUUID, &raw); err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if doc["type"] == "cost-state" {
			t.Fatalf("cost-state entry must be stripped on fork: %s", raw)
		}
		if doc["sessionId"] != forkID {
			t.Fatalf("entry sessionId not rewritten to %s: %s", forkID, raw)
		}
		if entryUUID != nil {
			gotUUIDs = append(gotUUIDs, *entryUUID)
		}
	}
	rows.Close()
	if len(gotUUIDs) != 2 || gotUUIDs[0] != u1 || gotUUIDs[1] != a1 {
		t.Fatalf("expected entries [%s %s], got %v", u1, a1, gotUUIDs)
	}

	// Verify account cost-history did NOT double-count the inherited turn ($0.25 from src only).
	acctHistory := f.call("GET", "/v1/claude/accounts/cost-history?name=ForkAcct&range=24h&timezone=UTC", nil)
	beforeAmt := acctHistory["estimate"].(map[string]any)["amount"].(float64)
	if beforeAmt < 0.249 || beforeAmt > 0.251 {
		t.Fatalf("expected account cost 0.25 before post-fork turn, got %v", beforeAmt)
	}

	// Simulate a new post-fork Turn 3 (revision=2, inherited=false) with fresh SDK cost $0.07.
	postTurn := uuidClaude()
	exec(`INSERT INTO mira_claude_turns(turn_id,session_id,node_id,revision,request,status,created_at,completed_at,node_account_id,account_name)
 VALUES($1,$2,$3,2,'{}','completed',$4,$4,$5,'ForkAcct')`, postTurn, forkID, f.nodeID, now, acctID)
	exec(`INSERT INTO mira_claude_events(event_id,session_id,turn_id,event_type,payload)
 VALUES($1,$2,$3,'result','{"type":"result","total_cost_usd":0.07,"modelUsage":{"claude-sonnet-4-6":{"inputTokens":700,"outputTokens":70,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}'::json)`, uuidClaude(), forkID, postTurn)

	convAfter := f.call("GET", "/v1/claude/conversations/"+forkID, nil)
	afterCost := convAfter["costEstimate"].(map[string]any)
	if afterCost["status"] != "complete" || afterCost["scope"] != "fork" || afterCost["amount"].(float64) < 0.069 || afterCost["amount"].(float64) > 0.071 {
		t.Fatalf("expected post-fork cost 0.07 complete fork scope, got %+v", afterCost)
	}
	acctAfter := f.call("GET", "/v1/claude/accounts/cost-history?name=ForkAcct&range=24h&timezone=UTC", nil)
	totalAmt := acctAfter["estimate"].(map[string]any)["amount"].(float64)
	if totalAmt < 0.319 || totalAmt > 0.321 {
		t.Fatalf("expected combined account cost 0.32, got %v", totalAmt)
	}

	// Whole-conversation fork (omitting lastTurnId) keeps Turn 1 + Turn 2 entries (4 entries, cost-state stripped) and titles "Claude Origin (2)".
	whole := f.call("POST", "/v1/claude/sessions/"+srcID+"/fork", map[string]any{"requestId": uuidClaude()})
	wholeID := whole["sessionId"].(string)
	wholeConv := f.call("GET", "/v1/claude/conversations/"+wholeID, nil)
	if wholeConv["title"] != "Claude Origin (2)" || wholeConv["forkedFromTurnId"] != turn2 {
		t.Fatalf("unexpected whole Claude fork: %+v", wholeConv)
	}
	var entryCount int
	if err := f.server.pool.QueryRow(ctx, `SELECT count(*) FROM mira_claude_entries WHERE session_id=$1 AND subpath=''`, wholeID).Scan(&entryCount); err != nil || entryCount != 4 {
		t.Fatalf("expected 4 entries (cost-state stripped), got %d (err=%v)", entryCount, err)
	}
}
