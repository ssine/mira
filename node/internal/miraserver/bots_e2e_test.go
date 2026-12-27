package miraserver

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/resourcewire"
)

// Use the shipping entry point, including global flags, enrollment checks,
// JSON envelopes and HTTP errors. The subprocess only knows this fixture.
func TestBotsEndToEnd(t *testing.T) {
	if os.Getenv("MIRA_HISTORY_UPLOAD_TEST_DATABASE_URL") == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	bin := filepath.Join(t.TempDir(), "mira")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../../cmd/mira").CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v %s", err, out)
	}
	t.Run("Office", func(t *testing.T) { newBotScenario(t, bin, "office").office() })
	t.Run("Development", func(t *testing.T) { newBotScenario(t, bin, "dev").development() })
}

type botScenario struct {
	*claudeFixture
	h              executionHistoryFixture
	bin, dir, slug string
	turns, alerts  chan map[string]any
	checks         chan int
	worker         *automationWorker
	now            time.Time
}

func newBotScenario(t *testing.T, bin, slug string) *botScenario {
	f := newClaudeFixture(t)
	f.server.config.Foundation.CodexStoreEndpoint = "https://console.example.test"
	f.server.config.Foundation.PreviewDomain = "preview.example.test"
	s := &botScenario{claudeFixture: f, h: executionHistoryFixture{t: t, pool: f.server.pool}, bin: bin, dir: t.TempDir(), slug: slug,
		turns: make(chan map[string]any, 12), alerts: make(chan map[string]any, 12), checks: make(chan int, 1),
		worker: f.server.automationWorker(), now: time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)}
	s.h.exec(`UPDATE codex_nodes SET capabilities=capabilities||'{"processes":true,"filePreviewV1":true,"portSitesV1":true}' WHERE node_id=$1`, s.nodeID)
	s.h.exec("INSERT INTO mira_push_subscriptions(endpoint,p256dh,auth,session_id) SELECT 'https://example.invalid','test','test',session_id FROM mira_admin_sessions LIMIT 1")
	s.h.exec("INSERT INTO mira_node_notification_subscriptions(node_id,session_id) SELECT $1,session_id FROM mira_admin_sessions LIMIT 1", s.nodeID)
	raw, err := json.Marshal(map[string]any{"version": 1, "nodeId": s.nodeID, "nodeKey": s.nodeID, "serverUrl": f.endpoint, "credentialId": strings.Split(f.token, "_")[2],
		"token": f.token, "enrollment": map[string]any{"status": "approved"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(s.dir, "node.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	ws := f.collabSocket()
	done := make(chan struct{})
	go func() { defer close(done); s.serveNode(ws) }()
	t.Cleanup(func() { ws.Close(); <-done })
	s.cli("", "create", "--slug", slug, "--name", slug, "--engine", "claude", "--node", s.nodeID, "--cwd", "/work", "--context-file", "MEMORY.md")
	return s
}

func (s *botScenario) serveNode(ws *websocket.Conn) {
	for {
		var frame map[string]any
		if ws.ReadJSON(&frame) != nil {
			return
		}
		p := object(frame["params"])
		result := map[string]any{"status": "ready", "runtimeId": "fixture"}
		switch frame["type"] {
		case "file.open":
			if err := s.streamReport(frame["sessionId"].(string), p); err != nil {
				s.t.Errorf("preview stream: %v", err)
			}
			continue
		case "notification.deliver":
			s.alerts <- p
			result = map[string]any{"accepted": true, "dismissible": true}
		case "request":
			switch frame["capability"] {
			case "process":
				if p["action"] != "start" || p["command"] != "/work/check" || p["cwd"] != "/work" {
					s.t.Error("invalid precheck invocation")
				}
				var code int
				select {
				case code = <-s.checks:
				default:
					s.t.Error("extra precheck")
					code = 2
				}
				result = map[string]any{"processId": uuidClaude(), "running": false, "exitCode": code, "output": map[string]any{"cursor": 8, "chunks": []any{
					map[string]any{"stream": "stdout", "text": "delta-42"}, map[string]any{"stream": "stderr", "text": "private-stderr"}}}}
			case "claude":
				if p["action"] == "start" {
					s.turns <- p
				}
			case "file":
				typ := "file"
				if p["path"] == "/work" {
					typ = "directory"
				} else if p["path"] != "/work/report.html" {
					s.t.Errorf("wrong preview stat: %v", p["path"])
				}
				result = map[string]any{"type": typ, "path": p["path"]}
			}
		default:
			continue
		}
		if ws.WriteJSON(map[string]any{"type": "response", "requestId": frame["requestId"], "ok": true, "result": result}) != nil {
			return
		}
	}
}

func (s *botScenario) command(session string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(s.t.Context(), s.bin, append([]string{"--json", "bot"}, args...)...)
	cmd.Dir = s.dir
	cmd.Env = []string{"HOME=" + s.dir, "MIRA_STATE_DIR=" + s.dir, "MIRA_IDENTITY_FILE=" + filepath.Join(s.dir, "node.json"), "CLAUDE_CODE_SESSION_ID=" + session}
	return cmd
}

func (s *botScenario) cli(session string, args ...string) map[string]any {
	s.t.Helper()
	return s.input(session, "", args...)
}

func (s *botScenario) input(session, input string, args ...string) map[string]any {
	s.t.Helper()
	cmd := s.command(session, args...)
	cmd.Stdin = strings.NewReader(input)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		s.t.Fatalf("bot %s: %v %s", args[0], err, stderr.String())
	}
	var response struct {
		SchemaVersion int
		Data          map[string]any
	}
	if err := json.Unmarshal(out.Bytes(), &response); err != nil || response.SchemaVersion != 1 || response.Data == nil {
		s.t.Fatalf("bad CLI envelope for %s: %v", args[0], err)
	}
	return response.Data
}

func (s *botScenario) count(sql string, want int, args ...any) {
	s.t.Helper()
	var n int
	if err := s.server.pool.QueryRow(s.t.Context(), sql, args...).Scan(&n); err != nil || n != want {
		s.t.Fatalf("%s: %v got %d want %d", sql, err, n, want)
	}
}

// Drive production workers one tick at a time. Advancing the initial due
// time avoids sleeping through intervals and doesn't fabricate run receipts.
func (s *botScenario) rule(mode string) string {
	id := s.cli("", "auto", "create", s.slug, "--name", "巡检", "--every", "1m", "--mode", mode, "--precheck", "/work/check", "--precheck-stdout", "--message", "inspect {{precheck_output}}", "--enable")["id"].(string)
	s.h.exec("UPDATE mira_bot_automations SET next_run_at=$1 WHERE id=$2", s.now, id)
	return id
}

func (s *botScenario) due(rule string, exit int, want string) map[string]any {
	s.t.Helper()
	s.checks <- exit
	autoTick(s.claudeFixture, s.worker, s.now)
	s.now = s.now.Add(time.Minute)
	if len(s.checks) != 0 {
		s.t.Fatal("expected scheduled precheck")
	}
	return latestRun(s.claudeFixture, rule, want)
}

func (s *botScenario) unchanged(rule string) {
	s.due(rule, 1, "skipped_precheck")
	for _, table := range []string{"mira_collaboration_requests", "mira_bot_conversations", "mira_claude_turns", "mira_node_notification_deliveries"} {
		s.count("SELECT count(*) FROM "+table, 0)
	}
}

func (s *botScenario) collab() {
	s.t.Helper()
	var wg sync.WaitGroup
	err := s.server.collaborationTick(s.t.Context(), &wg)
	wg.Wait()
	if err != nil {
		s.t.Fatal(err)
	}
}

func (s *botScenario) turn(request, role string) map[string]any {
	s.t.Helper()
	s.collab()
	var turn map[string]any
	select {
	case turn = <-s.turns:
	default:
		var state, reason string
		err := s.server.pool.QueryRow(s.t.Context(), "SELECT status,reason FROM mira_collaboration_requests WHERE id=$1", request).Scan(&state, &reason)
		s.t.Fatal("no model turn for "+role, state, reason, err)
	}
	id := turn["sessionId"].(string)
	self := s.cli(id, "self")
	if turn["turnId"] != request || self["slug"] != s.slug || self["role"] != role || !strings.Contains(fmt.Sprint(turn["instructions"]), "MEMORY.md") {
		s.t.Fatal("incorrect turn binding", self)
	}
	if role == "automation" && !strings.HasPrefix(fmt.Sprint(turn["text"]), "[Mira 用户决策]") {
		text := fmt.Sprint(turn["text"])
		if self["runId"] != request || !strings.Contains(text, "inspect delta-42") || strings.Contains(text, "private-stderr") {
			s.t.Fatal("incorrect automation payload")
		}
	}
	s.count("SELECT count(*) FROM mira_collaboration_requests WHERE id=$1 AND root_id=$2 AND source_id IS NULL AND remaining IS NULL", 1, request, id)
	return turn
}

func (s *botScenario) complete(turn map[string]any, cost float64, reply string) {
	s.t.Helper()
	headers := map[string]string{"Cookie": "", "X-Mira-CSRF": "", "Authorization": "Bearer " + s.token, "X-Mira-Claude-Turn": turn["turnId"].(string), "X-Mira-Claude-Revision": fmt.Sprint(turn["revision"])}
	route := "/v1/claude/sessions/" + turn["sessionId"].(string)
	entry, err := json.Marshal(map[string]any{"type": "assistant", "uuid": uuidClaude(), "message": map[string]any{"role": "assistant", "content": reply}})
	if err != nil {
		s.t.Fatal(err)
	}
	if status, raw := s.request("POST", route+"/entries?operationId="+uuidClaude(), string(entry)+"\n", headers); status != 200 {
		s.t.Fatalf("mirror Claude transcript %d: %s", status, raw)
	}
	status, raw := s.request("POST", route+"/events", map[string]any{"items": []any{
		map[string]any{"eventId": uuidClaude(), "payload": map[string]any{"type": "result", "result": reply, "total_cost_usd": cost}},
		map[string]any{"eventId": uuidClaude(), "payload": map[string]any{"type": "mira_completed"}},
	}}, headers)
	if status != 200 {
		s.t.Fatalf("complete %d: %s", status, raw)
	}
	s.collab()
	autoTick(s.claudeFixture, s.worker, s.now.Add(-time.Second))
}

func (s *botScenario) notification(kind string) map[string]any {
	s.t.Helper()
	if err := s.server.processNodeNotification(s.t.Context()); err != nil {
		s.t.Fatal(err)
	}
	select {
	case data := <-s.alerts:
		if data["kind"] != kind {
			s.t.Fatalf("unexpected notification %v", data["kind"])
		}
		return data
	default:
		s.t.Fatal("no " + kind + " delivery")
		return nil
	}
}

func (s *botScenario) office() {
	s.views()
	rule := s.rule("fresh")
	s.unchanged(rule)
	run := s.due(rule, 0, "queued")
	scan := s.turn(run["id"].(string), "automation")
	source := scan["sessionId"].(string)
	item := s.cli(source, "item", "upsert", "--key", "report-42", "--title", "核对报告")
	itemID := item["id"].(string)
	if item["sourceRunId"] != run["id"] || s.cli(source, "item", "upsert", "--key", "report-42", "--summary", "待核对")["id"] != itemID {
		s.t.Fatal("lost origin or deduplication")
	}
	work := s.cli(source, "item", "work", itemID, "--message", "请核对报告")
	task := s.turn(work["requestId"].(string), "task")
	owner := task["sessionId"].(string)
	if owner == source || s.cli("", "item", "get", itemID)["ownerConversationId"] != owner {
		s.t.Fatal("task is not an independent owner")
	}
	s.complete(scan, 0.1, "NO_REPLY")
	latestRun(s.claudeFixture, rule, "completed")
	if err := pgx.BeginFunc(s.t.Context(), s.server.pool, func(tx pgx.Tx) error {
		return enqueuePush(s.t.Context(), tx, "claude", "", source, 1, run["id"].(string), "巡检完成", 1)
	}); err != nil {
		s.t.Fatal(err)
	}
	s.count("SELECT count(*) FROM mira_node_notification_deliveries", 0)
	s.count("SELECT count(*) FROM mira_push_deliveries", 0)
	card := s.input(owner, "私密草稿\n第二行", "ask", itemID, "--title", "私密选择", "--question", "私密问题", "--option", "yes:采用*", "--option", "no:拒绝", "--badge", "私密标签", "--draft-stdin", "--notify", "push")
	decision := card["id"].(string)
	choice := object(card["choice"])
	if card["replyConversationId"] != owner || choice["mode"] != "single" || choice["recommended"].([]any)[0] != "yes" || object(card["draft"])["editable"] != true || card["badges"].([]any)[0] != "私密标签" {
		s.t.Fatal("bad decision card")
	}
	s.complete(task, 0.25, "等待决定")
	alert := s.notification("alert")
	if alert["level"] != "warning" || alert["url"] != "https://console.example.test/?view=inbox&decision="+decision || strings.Contains(fmt.Sprint(alert), "私密") {
		s.t.Fatal("wrong link or unredacted alert")
	}
	s.cli("", "inbox", "read", "--item", itemID, "--item-revision", fmt.Sprint(s.cli("", "item", "get", itemID)["revision"]), "--decision", decision, "--decision-revision", "1")
	if object(s.cli("", "inbox", "summary", "--bot", "office")["global"])["needsYou"] != float64(1) {
		s.t.Fatal("read resolved decision")
	}
	reply := s.concurrentAnswer(decision)
	dismissed := s.notification("dismiss")
	if dismissed["deliveryId"] != alert["deliveryId"] || dismissed["targetKind"] != "alert" || dismissed["threadId"] != nil {
		s.t.Fatal("wrong dismissal target")
	}
	s.count("SELECT count(*) FROM mira_bot_notification_links WHERE decision_id=$1 AND dismissed", 1, decision)
	s.count("SELECT count(*) FROM mira_collaboration_requests WHERE kind='send' AND target_id=$1", 1, owner)
	next := s.turn(reply["replyRequestId"].(string), "task")
	body, ok := strings.CutPrefix(next["text"].(string), "[Mira 用户决策]\n")
	var payload map[string]any
	if !ok || json.Unmarshal([]byte(body), &payload) != nil || object(payload["answer"])["draft"] != object(reply["answer"])["draft"] || payload["decisionId"] != decision {
		s.t.Fatal("delivered answer differed from accepted answer")
	}
	s.cli(owner, "item", "update", itemID, "--state", "waiting", "--waiting-reason", "外部确认")
	if len(s.cli("", "inbox", "list", "--bucket", "waiting")["data"].([]any)) != 1 {
		s.t.Fatal("missing waiting item")
	}
	s.cli(owner, "item", "done", itemID, "--result", "确认完成")
	s.complete(next, 0.5, "完成")
	item = s.cli("", "item", "get", itemID)
	if item["state"] != "done" || item["needsYou"] != false {
		s.t.Fatal(item)
	}
	ignored := s.cli("", "item", "upsert", "--bot", "office", "--key", "ignore", "--title", "无需跟进")["id"].(string)
	s.cli("", "item", "cancel", ignored, "--reason", "忽略两周")
	s.h.exec("UPDATE mira_bot_items SET closed_at=now()-interval '14 days' + interval '1 hour' WHERE id=$1", ignored)
	skipped := s.cli("", "item", "upsert", "--bot", "office", "--key", "ignore", "--title", "再次发现")
	if skipped["skipped"] != true || skipped["reason"] != "recently_cancelled" || object(skipped["item"])["resultNote"] != "忽略两周" {
		s.t.Fatal(skipped)
	}
	if reopened := s.cli("", "item", "upsert", "--bot", "office", "--key", "ignore", "--reopen"); reopened["id"] != ignored || reopened["closedAt"] != nil {
		s.t.Fatal(reopened)
	}
	s.cli("", "item", "cancel", ignored)
	s.h.exec("UPDATE mira_bot_items SET closed_at=now()-interval '14 days' - interval '1 hour' WHERE id=$1", ignored)
	fresh := s.cli("", "item", "upsert", "--bot", "office", "--key", "ignore", "--title", "超过两周")
	if fresh["skipped"] == true || fresh["id"] == ignored || fresh["state"] != "planned" {
		s.t.Fatal("suppression outlived its window", fresh)
	}
}

func (s *botScenario) concurrentAnswer(id string) map[string]any {
	const cliDraft = "  CLI 编辑\n第二行\n"
	const webDraft = "  网页编辑\n第二行\n"
	cmd := s.command("", "decision", "answer", id, "--option", "yes", "--draft", cliDraft)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	// Hold the parent row until both requests have entered the write path.
	ctx := s.t.Context()
	tx, err := s.server.pool.Begin(ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT id FROM mira_bot_items WHERE id=(SELECT item_id FROM mira_bot_decisions WHERE id=$1) FOR UPDATE", id); err != nil {
		s.t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"requestId": uuidClaude(), "selected": []string{"yes"}, "draft": webDraft})
	req := httptest.NewRequestWithContext(ctx, "POST", s.endpoint+"/v1/bots/decisions/"+id+"/answer", bytes.NewReader(data))
	req.Header.Set("Cookie", s.cookie)
	req.Header.Set("X-Mira-CSRF", s.csrf)
	req.Header.Set("Content-Type", "application/json")
	web := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.server.ServeHTTP(web, req)
	}()
	var blocked int
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		err = s.server.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%mira_bot_items%'`).Scan(&blocked)
		if err != nil || blocked >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e := tx.Commit(ctx); e != nil {
		s.t.Fatal(e)
	}
	<-done
	webStatus := web.Code
	cliErr := cmd.Wait()
	if err != nil || blocked < 2 {
		s.t.Fatal("answers did not contend", blocked, err)
	}
	d := s.cli("", "decision", "get", id)
	answer := object(d["answer"])
	switch webStatus {
	case 200:
		var response struct {
			Error struct {
				HTTPStatus int
				Current    map[string]any
			}
		}
		if cliErr == nil || json.Unmarshal(stderr.Bytes(), &response) != nil || response.Error.HTTPStatus != 409 || response.Error.Current["status"] != "answered" || answer["draft"] != webDraft || d["answerSource"] != "admin_web" {
			s.t.Fatal("invalid Web winner or missing CLI conflict")
		}
	case 409:
		var conflict struct{ Current map[string]any }
		if cliErr != nil || answer["draft"] != cliDraft || d["answerSource"] != "cli" || json.Unmarshal(web.Body.Bytes(), &conflict) != nil || conflict.Current["status"] != "answered" {
			s.t.Fatal("invalid CLI winner", cliErr)
		}
	default:
		s.t.Fatal("unexpected answer status", webStatus)
	}
	return d
}

func (s *botScenario) development() {
	rule := s.rule("reuse")
	s.unchanged(rule)
	anomaly := s.due(rule, 0, "queued")
	turn := s.turn(anomaly["id"].(string), "automation")
	session := turn["sessionId"].(string)
	ticket := s.cli(session, "item", "upsert", "--key", "build-42", "--title", "构建异常", "--state", "working")["id"].(string)
	card := s.cli(session, "ask", ticket, "--title", "是否复查构建？", "--option", "yes:复查*", "--option", "no:跳过", "--notify", "push")
	s.complete(turn, 0.25, "等待决定")
	alert := s.notification("alert")
	decision := s.cli("", "decision", "answer", card["id"].(string), "--option", "yes")
	if s.notification("dismiss")["deliveryId"] != alert["deliveryId"] {
		s.t.Fatal("wrong alert")
	}
	follow := s.turn(decision["replyRequestId"].(string), "automation")
	if !strings.HasPrefix(follow["text"].(string), "[Mira 用户决策]") {
		s.t.Fatal("missing remediation request")
	}
	s.cli(session, "item", "update", ticket, "--state", "waiting", "--waiting-reason", "等待下次巡检")
	s.complete(follow, 0.5, "已安排复查")
	var failed map[string]any
	for n := 1; n <= 3; n++ {
		failed = s.due(rule, 2, "precheck_failed")
		a := s.cli("", "auto", "get", rule)
		if a["consecutiveFailures"] != float64(n) || a["enabled"] != (n < 3) || n == 3 && a["pausedReason"] != "consecutive_failures" {
			s.t.Fatal("circuit breaker", a)
		}
	}
	autoTick(s.claudeFixture, s.worker, s.now)
	s.count("SELECT count(*) FROM mira_collaboration_requests", 2)
	reminder := s.notification("alert")
	rows := s.cli("", "decision", "list", "--bot", s.slug, "--status", "open")["data"].([]any)
	if len(rows) != 1 || object(rows[0])["resolveMode"] != "record" {
		s.t.Fatal("expected one record card")
	}
	ack := s.cli("", "decision", "answer", object(rows[0])["id"].(string), "--close", "done")
	if ack["replyRequestId"] != "" || s.notification("dismiss")["deliveryId"] != reminder["deliveryId"] {
		s.t.Fatal("record must silently close")
	}
	s.count("SELECT count(*) FROM mira_collaboration_requests", 2)
	s.cli("", "auto", "resume", rule)
	retry := s.cli("", "auto", "rerun", failed["id"].(string))
	if retry["scheduledFor"] != failed["scheduledFor"] {
		s.t.Fatal("rerun lost schedule")
	}
	s.checks <- 0
	autoTick(s.claudeFixture, s.worker, s.now)
	recovery := s.turn(retry["id"].(string), "automation")
	original, err := time.Parse(time.RFC3339Nano, failed["scheduledFor"].(string))
	if err != nil || recovery["sessionId"] != session || !strings.Contains(recovery["text"].(string), "scheduled_for="+original.UTC().Format(time.RFC3339Nano)) {
		s.t.Fatal("wrong sticky conversation or original time")
	}
	s.cli(session, "item", "done", ticket, "--result", "构建正常")
	s.complete(recovery, 0.75, "NO_REPLY")
	latestRun(s.claudeFixture, rule, "completed")
	stats := s.cli("", "stats", s.slug, "--days", "7")
	for key, want := range map[string]int{"triggers": 6, "scheduled": 5, "skipped": 1, "skippedPrecheck": 1, "modelRuns": 2, "failures": 3, "newItems": 2, "decisions": 2, "completedItems": 2, "needsYou": 0} {
		if stats[key] != float64(want) {
			s.t.Fatalf("wrong %s: %v", key, stats)
		}
	}
	cost := object(stats["cost"])
	if cost["usd"] != 0.75 || object(cost["byEngine"])["claude"] != 0.75 || cost["sessions"] != float64(1) || cost["covered"] != float64(1) {
		s.t.Fatal(cost)
	}
	// A later empty run must not hide earlier work in the same sticky thread.
	quiet := s.cli("", "auto", "run", rule)
	s.checks <- 0
	autoTick(s.claudeFixture, s.worker, s.now)
	last := s.turn(quiet["id"].(string), "automation")
	if noop := s.cli(session, "auto", "noop", "--detail", "无变化"); noop["runId"] != quiet["id"] || noop["noop"] != true {
		s.t.Fatal("noop was not attributed to the current turn")
	}
	s.complete(last, 1, "无变化")
	latestRun(s.claudeFixture, rule, "quiet")
	if len(s.cli("", "conversations", s.slug)["data"].([]any)) != 1 {
		s.t.Fatal("quiet continuation hid a reuse conversation")
	}
}

func (s *botScenario) views() {
	site := uuidClaude()
	s.h.exec("INSERT INTO mira_port_sites(site_id,node_id,name,port) VALUES($1,$2,'report',8080)", site, s.nodeID)
	s.cli("", "view", "add", s.slug, "--name", "报告", "--node", s.nodeID, "--path", "/work/report.html")
	s.cli("", "view", "add", s.slug, "--name", "仪表盘", "--site", site, "--path", "/dash/?team=a#today")
	s.cli("", "view", "add", s.slug, "--name", "外链", "--url", "https://docs.example.test/intro")
	list := s.cli("", "view", "list", s.slug)
	entries := list["data"].([]any)
	if len(entries) != 3 {
		s.t.Fatal(list)
	}
	open := func(i int, extra ...string) *url.URL {
		result := s.cli("", append([]string{"view", "open", s.slug, object(entries[i])["id"].(string)}, extra...)...)
		u, err := url.Parse(result["url"].(string))
		if err != nil {
			s.t.Fatal(err)
		}
		return u
	}
	if u := open(1); u.Hostname() != "p-report.preview.example.test" || u.RequestURI() != "/dash/?team=a" || u.Fragment != "today" {
		s.t.Fatal(u)
	}
	if u := open(2); u.String() != "https://docs.example.test/intro" {
		s.t.Fatal(u)
	}
	u := open(0, "--website")
	if u.Scheme+"://"+u.Host != s.endpoint || u.Path != "/files.html" || u.Query().Get("view") != "site" || u.Query().Get("nodeId") != s.nodeID || u.Query().Get("path") != "/work/report.html" || u.Fragment != "" {
		s.t.Fatal("wrong file launcher")
	}
	s.preview(u)
	entries[0], entries[2] = entries[2], entries[0]
	object(entries[0])["name"] = "新名称"
	raw, _ := json.Marshal(map[string]any{"views": entries})
	saved := s.input("", string(raw), "view", "replace", s.slug, "--expected-revision", fmt.Sprint(list["revision"]), "--stdin")
	s.cli("", "view", "remove", s.slug, object(entries[1])["id"].(string), "--expected-revision", fmt.Sprint(saved["revision"]))
	remaining := s.cli("", "view", "list", s.slug)["data"].([]any)
	if len(remaining) != 2 || object(remaining[0])["name"] != "新名称" || object(remaining[1])["kind"] != "file" {
		s.t.Fatal(remaining)
	}
}

func (s *botScenario) preview(link *url.URL) {
	req := map[string]any{"nodeId": link.Query().Get("nodeId"), "root": "/work", "entry": "report.html"}
	status, raw := s.request("POST", "/v1/file-previews", req, nil)
	var grant struct{ ID, URL string }
	if status != 201 || json.Unmarshal(raw, &grant) != nil {
		s.t.Fatal("could not issue preview", status)
	}
	u, err := url.Parse(grant.URL)
	if err != nil || u.Fragment == "" {
		s.t.Fatal("no bootstrap grant")
	}
	origin := u.Scheme + "://" + u.Host
	visit := func(method, path string, body io.Reader, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, origin+path, body)
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.server.ServeHTTP(w, r)
		return w
	}
	if visit("GET", u.Path, nil, nil).Code != 200 || visit("GET", "/report.html", nil, nil).Code != 403 {
		s.t.Fatal("unexpected anonymous preview access")
	}
	claim := func() *httptest.ResponseRecorder {
		data, _ := json.Marshal(map[string]string{"grant": u.Fragment})
		return visit("POST", "/__mira_preview/claim", bytes.NewReader(data), nil)
	}
	accepted := claim()
	cookies := accepted.Result().Cookies()
	if accepted.Code != 200 || len(cookies) != 1 || claim().Code != 403 {
		s.t.Fatal("grant is not single-use")
	}
	report := visit("GET", "/report.html", nil, cookies[0])
	if report.Code != 200 || !strings.Contains(report.Body.String(), "office-report") {
		s.t.Fatal("missing report", report.Code)
	}
	s.call("DELETE", "/v1/file-previews/"+grant.ID, nil)
	if visit("GET", "/report.html", nil, cookies[0]).Code == 200 {
		s.t.Fatal("revoked preview remained accessible")
	}
}

func (s *botScenario) streamReport(id string, params map[string]any) error {
	if params["path"] != "/work/report.html" || params["root"] != "/work" {
		return fmt.Errorf("wrong report root or entry")
	}
	dialer := websocket.Dialer{Subprotocols: []string{resourcewire.Protocol, "auth." + base64.RawURLEncoding.EncodeToString([]byte(s.token))}}
	stream, _, err := dialer.Dial("ws"+strings.TrimPrefix(s.endpoint, "http")+"/v1/file-streams/"+id, nil)
	if err != nil {
		return err
	}
	defer stream.Close()
	if err = stream.WriteJSON(resourcewire.Response{Status: 200, Headers: http.Header{"Content-Type": {"text/html"}}}); err != nil {
		return err
	}
	if err = stream.WriteMessage(websocket.BinaryMessage, []byte("<h1>office-report</h1>")); err != nil {
		return err
	}
	return stream.WriteJSON(map[string]bool{"done": true})
}
