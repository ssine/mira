package channel

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
	"github.com/ssine/mira/node/internal/miraserver/nodes"
	"github.com/ssine/mira/node/internal/transport"
)

const (
	testNodeA = "123e4567-e89b-12d3-a456-426614174000"
	testNodeB = "223e4567-e89b-12d3-a456-426614174000"
	testCredA = "323e4567-e89b-12d3-a456-426614174000"
	testCredB = "423e4567-e89b-12d3-a456-426614174000"
)

type fakeDB struct {
	mu                sync.Mutex
	queries           []string
	insertThreadStart bool
}

func (db *fakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	db.mu.Lock()
	db.queries = append(db.queries, query)
	db.mu.Unlock()
	return pgconn.NewCommandTag("UPDATE 1"), nil
}
func (db *fakeDB) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}
func (db *fakeDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	db.mu.Lock()
	db.queries = append(db.queries, query)
	insert := db.insertThreadStart
	db.mu.Unlock()
	if insert && strings.Contains(query, "INSERT INTO mira_appserver_thread_start_requests") {
		return staticRow{values: []any{"523e4567-e89b-12d3-a456-426614174000"}}
	}
	return staticRow{err: pgx.ErrNoRows}
}

type staticRow struct {
	values []any
	err    error
}

func (row staticRow) Scan(destinations ...any) error {
	if row.err != nil {
		return row.err
	}
	if len(destinations) != len(row.values) {
		return errors.New("scan count mismatch")
	}
	for index, destination := range destinations {
		reflect.ValueOf(destination).Elem().Set(reflect.ValueOf(row.values[index]))
	}
	return nil
}

type fakeRegistry struct {
	values   map[string]nodes.Node
	statuses chan any
}

func (registry *fakeRegistry) Get(_ context.Context, nodeID string, _ bool) (*nodes.Node, error) {
	value, ok := registry.values[nodeID]
	if !ok {
		return nil, nil
	}
	return &value, nil
}
func (registry *fakeRegistry) List(context.Context, bool) ([]nodes.Node, error) {
	result := make([]nodes.Node, 0, len(registry.values))
	for _, value := range registry.values {
		result = append(result, value)
	}
	return result, nil
}
func (registry *fakeRegistry) Resolve(_ context.Context, selector string, _ bool) (nodes.Result, error) {
	value, ok := registry.values[selector]
	if !ok {
		return nodes.Result{Status: 404, Body: map[string]any{"error": "not found", "code": "not_found"}}, nil
	}
	return nodes.Result{Status: 200, Body: map[string]any{"node": value}}, nil
}
func (registry *fakeRegistry) SetChannelStatus(_ context.Context, _ string, status any) error {
	if registry.statuses != nil {
		select {
		case registry.statuses <- status:
		default:
		}
	}
	return nil
}

type fakeAuth struct{}

func (fakeAuth) Authenticate(_ context.Context, _ *http.Request, _ string) (*foundation.Principal, error) {
	return nil, nil
}
func (fakeAuth) AuthenticateNodeToken(_ context.Context, token, clientType string) (*foundation.Principal, error) {
	switch token {
	case "token-a":
		return &foundation.Principal{Kind: "node", NodeID: testNodeA, CredentialID: testCredA, SubjectID: testCredA, ClientType: clientType}, nil
	case "token-b":
		return &foundation.Principal{Kind: "node", NodeID: testNodeB, CredentialID: testCredB, SubjectID: testCredB, ClientType: clientType}, nil
	default:
		return nil, nil
	}
}
func (fakeAuth) Permits(principal *foundation.Principal, actorType string) bool {
	return principal != nil && !principal.Revoked && (actorType == "trusted" || actorType == principal.Kind)
}

func TestProtocolTokenNeverUsesQueryCredential(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "http://mira.test/connect?token=token-a", nil)
	request.Header.Set("Sec-WebSocket-Protocol", "mira-node-v1")
	if _, ok := ProtocolToken(request); ok {
		t.Fatal("query credential was accepted")
	}
	request.Header.Set("Sec-WebSocket-Protocol", "mira-node-v1, auth."+base64.RawURLEncoding.EncodeToString([]byte("token-a")))
	if token, ok := ProtocolToken(request); !ok || token != "token-a" {
		t.Fatalf("ProtocolToken() = %q, %v", token, ok)
	}
}

func TestNodeUpgradeRejectsQueryCredentialBeforeAuth(t *testing.T) {
	channel := newTestChannel(t)
	request := httptest.NewRequest(http.MethodGet, "/v1/nodes/"+testNodeA+"/connect?credential=token-a", nil)
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Sec-WebSocket-Version", "13")
	request.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	request.Header.Set("Sec-WebSocket-Protocol", "mira-node-v1")
	response := httptest.NewRecorder()
	channel.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", response.Code)
	}
}

func TestBrowserWebSocketOriginMustMatchPublicRequest(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "http://mira.example.test/v1/nodes/"+testNodeA+"/app-server", nil)
	request.Host = "mira.example.test"
	request.Header.Set("Origin", "http://attacker.example.test")
	if sameBrowserOrigin(request, false) {
		t.Fatal("accepted a cross-origin browser websocket")
	}
	request.Header.Set("Origin", "http://mira.example.test")
	if !sameBrowserOrigin(request, false) {
		t.Fatal("rejected the direct same-origin browser websocket")
	}
	request.Header.Set("Origin", "https://mira.example.test")
	request.Header.Set("X-Forwarded-Proto", "https")
	if !sameBrowserOrigin(request, true) {
		t.Fatal("rejected the proxied same-origin browser websocket")
	}
	request.Header.Del("Origin")
	if sameBrowserOrigin(request, true) {
		t.Fatal("accepted a cookie websocket without Origin")
	}
}

func TestHandlesOnlyOwnedWebSocketPaths(t *testing.T) {
	channel := newTestChannel(t)
	for _, path := range []string{
		"/v1/nodes/" + testNodeA + "/connect",
		"/v1/nodes/" + testNodeA + "/app-server",
		"/v1/ssh/sessions/623e4567-e89b-12d3-a456-426614174000/source",
	} {
		if !channel.Handles(httptest.NewRequest(http.MethodGet, path, nil)) {
			t.Fatalf("Handles(%q) = false", path)
		}
	}
	for _, path := range []string{"/healthz", "/v1/nodes/" + testNodeA, "/v1/ssh/sessions/not-a-uuid/source"} {
		if channel.Handles(httptest.NewRequest(http.MethodGet, path, nil)) {
			t.Fatalf("Handles(%q) = true", path)
		}
	}
}

func TestCanonicalJSONMatchesJavaScriptOrdering(t *testing.T) {
	value := map[string]any{"b": float64(1), "a": map[string]any{"\ue000": float64(1), "𝄞": float64(2), "html": "<tag>"}}
	canonical, err := canonicalJSON(value)
	if err != nil {
		t.Fatal(err)
	}
	const expected = `{"a":{"html":"<tag>","𝄞":2,"":1},"b":1}`
	if canonical != expected {
		t.Fatalf("canonical JSON = %s, want %s", canonical, expected)
	}
	digest, err := requestDigest(value)
	if err != nil || digest != "b0f188cb37dd4b31169242fc61fb141ad06f226798f77929f7a79868e787934b" {
		t.Fatalf("JavaScript-compatible digest = %q, %v", digest, err)
	}
	if _, err := decodeObject([]byte(`{} {}`)); err == nil {
		t.Fatal("multiple JSON values were accepted")
	}
}

func TestDeveloperCLIInstructionInjection(t *testing.T) {
	target := &nodes.Node{Platform: "linux", ReportedAppServer: map[string]any{"miraCliPath": "/opt/mira/mira"}}
	old := "before\n\n" + miraCLIInstructionsBegin + "\nold\n" + miraCLIInstructionsEnd + "\nafter"
	merged, ok := mergeDeveloperInstructions(old, miraCLIInstructions(target))
	if !ok || strings.Count(merged, miraCLIInstructionsBegin) != 1 || !strings.Contains(merged, "before\n\nafter") || !strings.Contains(merged, "/opt/mira/mira") {
		t.Fatalf("unexpected merged instructions: %q", merged)
	}
	for _, expected := range []string{
		"<command> --help",
		"nodes list --summary",
		"--execution-context",
		"--user-session-id",
		"without a total size limit",
		"screen:",
		"localPath",
		"pty write supports --stdin",
		"conversation read <uuid>",
		"- bot: manage Bots",
		"'/opt/mira/mira' bot --help",
		"automations, items and the decision inbox",
	} {
		if !strings.Contains(merged, expected) {
			t.Fatalf("CLI instructions missing %q: %s", expected, merged)
		}
	}
	if strings.Contains(merged, "home_nodes") {
		t.Fatalf("CLI instructions must not mention removed home_nodes tools: %s", merged)
	}
}

func TestCapabilityValidationBounds(t *testing.T) {
	valid := map[string]any{"action": "resize", "sessionId": "s", "rows": json.Number("24"), "cols": json.Number("80")}
	if _, err := validateCapabilityParams("pty", valid); err != nil {
		t.Fatal(err)
	}
	if _, err := validateCapabilityParams("pty", map[string]any{"action": "resize", "rows": 24}); err == nil {
		t.Fatal("resize without cols accepted")
	}
	if _, err := validateCapabilityParams("file", map[string]any{"action": "read", "path": "a\x00b"}); err == nil {
		t.Fatal("NUL path accepted")
	}
	if _, err := validateCapabilityParams("process", map[string]any{"action": "start", "executionContext": "user", "userSessionId": json.Number("7")}); err != nil {
		t.Fatalf("valid Windows user execution context rejected: %v", err)
	}
	if _, err := validateCapabilityParams("process", map[string]any{"action": "start", "executionContext": "administrator"}); err == nil {
		t.Fatal("unknown execution context accepted")
	}
	if _, err := validateCapabilityParams("process", map[string]any{"action": "poll", "executionContext": "system"}); err == nil {
		t.Fatal("process poll accepted an execution context")
	}
	probe := func(paths any, extra map[string]any) error {
		params := map[string]any{"action": "probe", "paths": paths}
		for name, value := range extra {
			params[name] = value
		}
		_, err := validateCapabilityParams("file", params)
		return err
	}
	if err := probe([]any{"~/notes.md", "src/app.js"}, map[string]any{"cwd": "/work", "executionContext": "user"}); err != nil {
		t.Fatal(err)
	}
	if err := probe([]string{"a.txt"}, nil); err != nil {
		t.Fatal(err)
	}
	oversized := make([]any, maxProbePaths+1)
	for index := range oversized {
		oversized[index] = "a"
	}
	for name, paths := range map[string]any{
		"missing": nil, "empty": []any{}, "oversized": oversized, "non-string": []any{7},
		"empty entry": []any{""}, "NUL": []any{"a\x00b"}, "long entry": []any{strings.Repeat("a", maxProbePathUnits+1)},
	} {
		if probe(paths, nil) == nil {
			t.Fatalf("probe accepted %s paths", name)
		}
	}
	if _, err := validateCapabilityParams("file", map[string]any{"action": "stat", "path": "/a", "paths": []any{"b"}}); err == nil {
		t.Fatal("paths accepted outside probe")
	}
	if _, err := validateCapabilityParams("file", map[string]any{"action": "reveal"}); err == nil {
		t.Fatal("reveal accepted without a path")
	}
	if _, err := validateCapabilityParams("file", map[string]any{"action": "roots", "executionContext": "system", "userSessionId": json.Number("7")}); err == nil {
		t.Fatal("system execution context accepted a user session ID")
	}
}

type recordingInvoker struct {
	calls []map[string]any
}

func (invoker *recordingInvoker) IsConnected(string) bool { return true }
func (invoker *recordingInvoker) Invoke(_ context.Context, _ string, _ string, params map[string]any, _ time.Duration) (any, error) {
	invoker.calls = append(invoker.calls, params)
	return map[string]any{"ok": true}, nil
}

func TestConsoleFileActionsRequireAdministratorAndNodeSupport(t *testing.T) {
	registry := &fakeRegistry{values: map[string]nodes.Node{
		testNodeA: {NodeID: testNodeA, Capabilities: map[string]any{"files": true, "fileProbeV1": true, "desktopRevealV1": true}},
		testNodeB: {NodeID: testNodeB, Capabilities: map[string]any{"files": true}},
	}}
	invoker := &recordingInvoker{}
	service := NewCapabilityService(registry, invoker, nil)
	admin := &foundation.Principal{Kind: "admin"}
	agent := &foundation.Principal{Kind: "node", NodeID: testNodeA}
	probe := map[string]any{"action": "probe", "paths": []any{"~/a.md"}, "cwd": "/work"}
	reveal := map[string]any{"action": "reveal", "path": "/work/a.md"}
	for name, params := range map[string]map[string]any{"probe": probe, "reveal": reveal} {
		// An Agent tool call carries a Node identity; these never reach a Node.
		if _, err := service.Invoke(context.Background(), agent, testNodeA, "file", params, InvokeContext{}); errorCode(err) != "actor_forbidden" {
			t.Fatalf("%s from an Agent: %v", name, err)
		}
		if _, err := service.CallTool(context.Background(), agent, "file", map[string]any{"nodeId": testNodeA, "action": name, "path": "/work/a.md", "paths": []any{"a"}}, InvokeContext{}); err == nil {
			t.Fatalf("%s reached a Node through the Agent tool", name)
		}
		if _, err := service.Invoke(context.Background(), admin, testNodeB, "file", params, InvokeContext{}); errorCode(err) != "capability_unavailable" {
			t.Fatalf("%s on an older Node: %v", name, err)
		}
		if len(invoker.calls) != 0 {
			t.Fatalf("%s was forwarded: %v", name, invoker.calls)
		}
		if _, err := service.Invoke(context.Background(), admin, testNodeA, "file", params, InvokeContext{}); err != nil {
			t.Fatal(name, err)
		}
		if len(invoker.calls) != 1 || invoker.calls[0]["action"] != name {
			t.Fatalf("%s forwarded as %v", name, invoker.calls)
		}
		invoker.calls = nil
	}
}

func TestValidSSHKey(t *testing.T) {
	raw := make([]byte, 51)
	binary.BigEndian.PutUint32(raw[:4], 11)
	copy(raw[4:15], "ssh-ed25519")
	binary.BigEndian.PutUint32(raw[15:19], 32)
	for index := 19; index < len(raw); index++ {
		raw[index] = byte(index)
	}
	key := "ssh-ed25519 " + base64.StdEncoding.EncodeToString(raw)
	if !ValidSSHKey(key) {
		t.Fatal("valid canonical key rejected")
	}
	if ValidSSHKey(key + " comment") {
		t.Fatal("comment-bearing key accepted")
	}
}

func TestInvokeTimeoutAndDisconnectCleanup(t *testing.T) {
	channel := newTestChannel(t)
	server := httptest.NewServer(channel)
	defer server.Close()
	defer channel.Close()
	node := dial(t, server.URL, "/v1/nodes/"+testNodeA+"/connect", "mira-node-v1", "token-a")
	defer node.Close()
	waitConnected(t, channel, testNodeA)
	result := make(chan error, 1)
	go func() {
		_, err := channel.Invoke(context.Background(), testNodeA, "status", map[string]any{}, 30*time.Millisecond)
		result <- err
	}()
	if _, _, err := node.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; errorCode(err) != "capability_timeout" {
		t.Fatalf("timeout error = %#v", err)
	}
	channel.mu.Lock()
	count := len(channel.pending)
	channel.mu.Unlock()
	if count != 0 {
		t.Fatalf("pending after timeout = %d", count)
	}

	go func() {
		_, err := channel.Invoke(context.Background(), testNodeA, "status", map[string]any{}, time.Second)
		result <- err
	}()
	if _, _, err := node.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	_ = node.Close()
	if err := <-result; errorCode(err) != "node_offline" {
		t.Fatalf("disconnect error = %#v", err)
	}
}

func TestAppServerProxyInjectsPolicyAndTools(t *testing.T) {
	channel := newTestChannel(t)
	server := httptest.NewServer(channel)
	defer server.Close()
	defer channel.Close()
	node := dial(t, server.URL, "/v1/nodes/"+testNodeA+"/connect", "mira-node-v1", "token-a")
	defer node.Close()
	waitConnected(t, channel, testNodeA)
	client := dial(t, server.URL, "/v1/nodes/"+testNodeA+"/app-server?storeId=personal", "mira-client-v1", "token-b")
	defer client.Close()
	_, openPayload, err := node.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	open, _ := decodeObject(openPayload)
	if open["type"] != "appserver.open" {
		t.Fatalf("open = %#v", open)
	}
	if err := client.WriteJSON(map[string]any{"id": 0, "method": "initialize", "params": map[string]any{
		"clientInfo": map[string]any{"name": "mira_web", "title": "Mira Web", "version": "1"},
	}}); err != nil {
		t.Fatal(err)
	}
	_, forwardedPayload, err := node.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	forwarded, _ := decodeObject(forwardedPayload)
	appPayload, _ := forwarded["payload"].(string)
	rpc, err := decodeObject([]byte(appPayload))
	if err != nil {
		t.Fatal(err)
	}
	params := rpc["params"].(map[string]any)
	info := params["clientInfo"].(map[string]any)
	capabilities := params["capabilities"].(map[string]any)
	if info["name"] != "codex-tui" || info["version"] != "0.177.4" || capabilities["requiredHumanApproval"] != true {
		t.Fatalf("initialize identity = %#v capabilities = %#v", info, capabilities)
	}
	if err := client.WriteJSON(map[string]any{"id": 1, "method": "thread/start", "params": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	_, forwardedPayload, err = node.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	forwarded, _ = decodeObject(forwardedPayload)
	appPayload, _ = forwarded["payload"].(string)
	rpc, err = decodeObject([]byte(appPayload))
	if err != nil {
		t.Fatal(err)
	}
	params = rpc["params"].(map[string]any)
	if params["approvalPolicy"] != "never" || params["sandbox"] != "danger-full-access" {
		t.Fatalf("policy not injected: %#v", params)
	}
	if _, injected := params["dynamicTools"]; injected {
		t.Fatalf("dynamicTools must not be auto-injected: %#v", params["dynamicTools"])
	}
	if err := client.WriteJSON(map[string]any{"id": 2, "method": "thread/start", "params": map[string]any{"permissions": ":read-only"}}); err != nil {
		t.Fatal(err)
	}
	if _, forwardedPayload, err = node.ReadMessage(); err != nil {
		t.Fatal(err)
	}
	forwarded, _ = decodeObject(forwardedPayload)
	appPayload, _ = forwarded["payload"].(string)
	rpc, err = decodeObject([]byte(appPayload))
	if err != nil {
		t.Fatal(err)
	}
	params = rpc["params"].(map[string]any)
	if params["approvalPolicy"] != "never" || params["permissions"] != ":read-only" {
		t.Fatalf("permission profile not preserved: %#v", params)
	}
	if _, injected := params["sandbox"]; injected {
		t.Fatalf("sandbox must not override permissions: %#v", params["sandbox"])
	}
}

func TestNormalizeProxyClientInfo(t *testing.T) {
	for _, helper := range []string{"mira_web_account", "mira_web_models", "mira_web_interrupt"} {
		params := map[string]any{"clientInfo": map[string]any{"name": helper, "version": "1"}}
		if !normalizeProxyClientInfo(params, "0.170.0") {
			t.Fatalf("%s was not recognized as a Mira client", helper)
		}
		info := params["clientInfo"].(map[string]any)
		if info["name"] != "codex_app_server_daemon" || info["version"] != "1" {
			t.Fatalf("%s normalized to %#v", helper, info)
		}
	}
	for _, session := range []string{"mira_web", "mira_web_fork", "mira_web_title", "mira_input_recovery"} {
		params := map[string]any{"clientInfo": map[string]any{"name": session, "version": "1"}}
		if !normalizeProxyClientInfo(params, "0.170.0") {
			t.Fatalf("%s was not recognized as a Mira session client", session)
		}
		info := params["clientInfo"].(map[string]any)
		if info["name"] != "codex-tui" || info["version"] != "0.170.0" || info["title"] != nil {
			t.Fatalf("%s normalized to %#v", session, info)
		}
	}
	external := map[string]any{"clientInfo": map[string]any{"name": "custom_test_client", "version": "2"}}
	if normalizeProxyClientInfo(external, "0.170.0") {
		t.Fatal("external client was reported as a Mira client")
	}
	if external["clientInfo"].(map[string]any)["name"] != "custom_test_client" {
		t.Fatalf("non-Mira clientInfo was unexpectedly rewritten: %#v", external)
	}
}

func TestCodexClientVersionStripsCommandPrefix(t *testing.T) {
	node := &nodes.Node{ReportedAppServer: map[string]any{"codexVersion": "codex-cli 0.170.0"}}
	if got := codexClientVersion(node); got != "0.170.0" {
		t.Fatalf("codexClientVersion = %q", got)
	}
	if got := codexClientVersion(&nodes.Node{}); got != "0.177.4" {
		t.Fatalf("empty version fallback = %q", got)
	}
	if got := codexClientVersion(nil); got != "0.177.4" {
		t.Fatalf("nil node fallback = %q", got)
	}
}

func TestSSHSourceTargetBinaryRelay(t *testing.T) {
	channel := newTestChannel(t)
	server := httptest.NewServer(channel)
	defer server.Close()
	defer channel.Close()
	sessionID := "623e4567-e89b-12d3-a456-426614174000"
	session := &sshSession{id: sessionID, sourceNodeID: testNodeA, targetNodeID: testNodeB,
		sourceCredentialID: testCredA, targetCredentialID: testCredB,
		principal: &foundation.Principal{Kind: "node", NodeID: testNodeA, CredentialID: testCredA},
		claimed:   map[string]bool{}, sockets: map[string]*socket{}, ready: make(chan struct{}), done: make(chan struct{})}
	session.timer = time.AfterFunc(time.Minute, func() {})
	channel.ssh.mu.Lock()
	channel.ssh.sessions[sessionID] = session
	channel.ssh.mu.Unlock()
	source := dial(t, server.URL, "/v1/ssh/sessions/"+sessionID+"/source", "mira-ssh-v1", "token-a")
	defer source.Close()
	target := dial(t, server.URL, "/v1/ssh/sessions/"+sessionID+"/target", "mira-ssh-v1", "token-b")
	defer target.Close()
	payload := []byte{0, 1, 2, 3, 255}
	if err := source.WriteMessage(websocket.BinaryMessage, payload); err != nil {
		t.Fatal(err)
	}
	kind, received, err := target.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if kind != websocket.BinaryMessage || !reflect.DeepEqual(received, payload) {
		t.Fatalf("relay = %d %v", kind, received)
	}
	if err := target.WriteMessage(websocket.TextMessage, []byte("not binary")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for channel.ssh.SessionCount(testNodeA) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if channel.ssh.SessionCount(testNodeA) != 0 {
		t.Fatal("text frame did not close SSH session")
	}
}

func TestThreadStartReservationUsesDurableLedger(t *testing.T) {
	db := &fakeDB{insertThreadStart: true}
	channel := newTestChannelWithDB(t, db)
	proxy := &proxy{storeID: "personal", actorKey: "node:" + testCredA, targetNodeID: testNodeA,
		idempotentThreadStarts: map[string]string{}, boundThreadIDs: map[string]bool{}, ephemeralThreadIDs: map[string]bool{}}
	message := map[string]any{"id": json.Number("7"), "method": "thread/start", "params": map[string]any{
		"miraRequestId": "523e4567-e89b-12d3-a456-426614174000", "cwd": "/work",
	}}
	handled, err := channel.reserveThreadStart(context.Background(), proxy, message)
	if err != nil || handled {
		t.Fatalf("reserve = %v, %v", handled, err)
	}
	if _, exists := message["params"].(map[string]any)["miraRequestId"]; exists {
		t.Fatal("Mira-only request ID forwarded")
	}
	if len(proxy.idempotentThreadStarts) != 1 || len(channel.threadStarts) != 1 {
		t.Fatal("reservation was not tracked")
	}
	digest, err := requestDigest(message["params"])
	if err != nil || digest != "8d7a52b127ad55322882587715fc1eac7c6087d4d6f7b1be6a7bb329f1572516" {
		t.Fatalf("released thread/start digest = %q, %v", digest, err)
	}
}

func newTestChannel(t *testing.T) *Channel { return newTestChannelWithDB(t, &fakeDB{}) }
func newTestChannelWithDB(t *testing.T, db *fakeDB) *Channel {
	t.Helper()
	registry := &fakeRegistry{values: map[string]nodes.Node{
		testNodeA: {NodeID: testNodeA, Platform: "linux", Capabilities: map[string]any{"appServer": true, "files": true}, DesiredAppServer: map[string]any{}, ReportedAppServer: map[string]any{}, MachineStatus: map[string]any{}},
		testNodeB: {NodeID: testNodeB, Platform: "linux", Capabilities: map[string]any{"appServer": true}, DesiredAppServer: map[string]any{}, ReportedAppServer: map[string]any{}, MachineStatus: map[string]any{}},
	}}
	value, err := New(Options{Database: db, Nodes: registry, Auth: fakeAuth{}, Audit: func(context.Context, foundation.AuditEvent) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func dial(t *testing.T, serverURL, path, protocol, token string) *websocket.Conn {
	t.Helper()
	parsed, _ := url.Parse(serverURL)
	scheme := "ws"
	if parsed.Scheme == "https" {
		scheme = "wss"
	}
	endpoint := scheme + "://" + parsed.Host + path
	protocols := []string{protocol}
	if token != "" {
		protocols = append(protocols, "auth."+base64.RawURLEncoding.EncodeToString([]byte(token)))
	}
	dialer := websocket.Dialer{Subprotocols: protocols}
	connection, response, err := dialer.Dial(endpoint, nil)
	if err != nil {
		if response != nil {
			t.Fatalf("dial %s: %v (status %d)", path, err, response.StatusCode)
		}
		t.Fatalf("dial %s: %v", path, err)
	}
	if connection.Subprotocol() != protocol {
		t.Fatalf("subprotocol = %q", connection.Subprotocol())
	}
	return connection
}

func waitConnected(t *testing.T, channel *Channel, nodeID string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for !channel.IsConnected(nodeID) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !channel.IsConnected(nodeID) {
		t.Fatal("Node did not connect")
	}
}

func TestNativeCompletionUsesPrivateFrameAndOwnedAcknowledgement(t *testing.T) {
	channel := newTestChannel(t)
	server := httptest.NewServer(channel)
	defer server.Close()
	defer channel.Close()
	node := dial(t, server.URL, "/v1/nodes/"+testNodeA+"/connect", "mira-node-v1", "token-a")
	defer node.Close()
	waitConnected(t, channel, testNodeA)
	done := make(chan error, 1)
	go func() {
		value, err := channel.DeliverNotification(context.Background(), testNodeA, map[string]any{"deliveryId": "test"})
		if err == nil && value.(map[string]any)["accepted"] != true {
			err = fmt.Errorf("missing native acknowledgement")
		}
		done <- err
	}()
	var frame map[string]any
	if err := node.ReadJSON(&frame); err != nil {
		t.Fatal(err)
	}
	if frame["type"] != "notification.deliver" || frame["capability"] != "" {
		t.Fatalf("unexpected frame: %#v", frame)
	}
	response := map[string]any{"type": "response", "requestId": frame["requestId"], "ok": true, "result": map[string]any{"accepted": true}}
	if err := channel.handleNodeMessage(testNodeB, nil, response); err != nil {
		t.Fatal(err)
	}
	channel.mu.Lock()
	pending := len(channel.pending)
	channel.mu.Unlock()
	if pending != 1 {
		t.Fatal("another Node acknowledged the notification")
	}
	if err := node.WriteJSON(response); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestHTTPSNodeAndAppServerPreserveNativeProtocol(t *testing.T) {
	channel := newTestChannel(t)
	defer channel.Close()
	server := httptest.NewServer(channel)
	defer server.Close()
	connect := func(path, protocol, token string) transport.Conn {
		dialer := websocket.Dialer{Subprotocols: []string{protocol, "auth." + base64.RawURLEncoding.EncodeToString([]byte(token))}}
		conn, _, err := transport.Dial(context.Background(), &dialer, "ws"+strings.TrimPrefix(server.URL, "http")+path, nil, "https")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	node := connect("/v1/nodes/"+testNodeA+"/connect", "mira-node-v1", "token-a")
	waitConnected(t, channel, testNodeA)
	client := connect("/v1/nodes/"+testNodeA+"/app-server?storeId=personal", "mira-client-v1", "token-b")
	var opened map[string]any
	if err := node.ReadJSON(&opened); err != nil {
		t.Fatal(err)
	}
	if opened["type"] != "appserver.open" {
		t.Fatal(opened)
	}
	if err := client.WriteJSON(map[string]any{"id": 1, "method": "thread/start", "params": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	var forwarded map[string]any
	if err := node.ReadJSON(&forwarded); err != nil {
		t.Fatal(err)
	}
	rpc, err := decodeObject([]byte(forwarded["payload"].(string)))
	if err != nil {
		t.Fatal(err)
	}
	params := rpc["params"].(map[string]any)
	if params["approvalPolicy"] != "never" || params["sandbox"] != "danger-full-access" || params["dynamicTools"] != nil {
		t.Fatal(params)
	}
}

func TestReviewAndCompactionUseExecutionGates(t *testing.T) {
	for _, method := range []string{"review/start", "thread/compact/start"} {
		if !isTurnStartMethod(method) || !methodUsesExistingThread(method) {
			t.Fatalf("%s skipped execution or deletion checks", method)
		}
	}
	p := &proxy{}
	entered := map[string]any{"turnId": "review", "item": map[string]any{"type": "enteredReviewMode"}}
	p.projectReviewStart("item/started", "thread", entered)
	turn := map[string]any{"id": "delegate", "futureField": "kept"}
	params := map[string]any{"turn": turn}
	if p.projectReviewStart("turn/started", "other", params) || !p.projectReviewStart("turn/started", "thread", params) ||
		turn["id"] != "review" || turn["futureField"] != "kept" {
		t.Fatal("review start was not associated with its outer turn")
	}
	turn["id"] = "next"
	if p.projectReviewStart("turn/started", "thread", params) || turn["id"] != "next" {
		t.Fatal("review escaped its turn")
	}
	p.projectReviewStart("item/started", "thread", entered)
	p.projectReviewStart("turn/completed", "thread", params)
	if p.projectReviewStart("turn/started", "thread", params) {
		t.Fatal("interrupted review leaked")
	}
}
