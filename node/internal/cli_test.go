package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCLIHelpIsLocalAndSuccessful(t *testing.T) {
	t.Setenv("MIRA_IDENTITY_FILE", t.TempDir()+"/missing-identity.json")
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"--help"}, []string{"Usage:", "screen", "site"}},
		{[]string{"help", "nodes"}, []string{"Usage:", "--summary", "--capability"}},
		{[]string{"nodes", "list", "--help"}, []string{"Usage:", "--online"}},
		{[]string{"file", "--help"}, []string{"Usage:", "--stdin", "--execution-context", "--user-session-id"}},
		{[]string{"process", "--help"}, []string{"Usage:", "--execution-context", "--user-session-id", "run"}},
		{[]string{"pty", "--help"}, []string{"Usage:", "--stdin", "--session-id"}},
		{[]string{"screen", "--help"}, []string{"Usage:", "--stdin", "--screenshot", "--after-ms", "localPath"}},
		{[]string{"site", "--help"}, []string{"Usage:", "--expected-revision"}},
		{[]string{"conversation", "--help"}, []string{"Usage:", "Antigravity"}},
		{[]string{"ssh", "--help"}, []string{"Usage:"}},
	}
	for _, tc := range cases {
		var stdout, stderr bytes.Buffer
		if exit := RunCLI(context.Background(), tc.args, nil, &stdout, &stderr); exit != 0 {
			t.Fatalf("RunCLI(%q) exit = %d, stderr = %q", tc.args, exit, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("RunCLI(%q) unexpected stderr = %q", tc.args, stderr.String())
		}
		for _, want := range tc.want {
			if !strings.Contains(stdout.String(), want) {
				t.Fatalf("RunCLI(%q) stdout missing %q:\n%s", tc.args, want, stdout.String())
			}
		}
	}
}

func TestCLIScreenAndPTYStdinEnhancements(t *testing.T) {
	pngBytes, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
	pngB64 := base64.StdEncoding.EncodeToString(pngBytes)

	var mu sync.Mutex
	var calls []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/nodes/resolve" {
			_ = json.NewEncoder(w).Encode(map[string]any{"node": map[string]any{
				"nodeId": "android-1", "hostname": "pixel-9", "nodeKey": "phone",
			}})
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/nodes/android-1/invoke" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Capability string         `json:"capability"`
			Params     map[string]any `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		calls = append(calls, map[string]any{"capability": req.Capability, "params": req.Params})
		mu.Unlock()
		switch req.Capability {
		case "screen":
			if req.Params["action"] == "screenshot" {
				_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{
					"mimeType": "image/png", "width": 1, "height": 1, "content": pngB64,
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"ok": true, "action": req.Params["action"]}})
		case "pty":
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"ok": true, "written": len(selectorValue(req.Params, "input"))}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := &cliClient{
		options:  cliOptions{Timeout: 5 * time.Second},
		identity: &persistedNodeState{ServerURL: server.URL, Token: "test-only-token"},
		http:     server.Client(),
	}

	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TEMP", tmp)
	t.Setenv("TMP", tmp)

	// 1. screenshot without --output writes an auto-cleaned temp PNG and returns localPath.
	autoDir := filepath.Join(tmp, "mira-screens")
	if err := os.MkdirAll(autoDir, 0700); err != nil {
		t.Fatal(err)
	}
	staleFile := filepath.Join(autoDir, "stale.png")
	if err := os.WriteFile(staleFile, pngBytes, 0600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(staleFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	res, err := client.runScreen(context.Background(), []string{"screenshot", "--node", "phone"}, nil)
	if err != nil {
		t.Fatalf("auto screenshot failed: %v", err)
	}
	view := res.(map[string]any)
	localPath := selectorValue(view, "localPath")
	if !strings.HasPrefix(localPath, autoDir) || !strings.HasSuffix(localPath, ".png") || view["autoOutput"] != true || view["content"] != nil {
		t.Fatalf("unexpected auto screenshot response: %#v", view)
	}
	gotBytes, err := os.ReadFile(localPath)
	if err != nil || !bytes.Equal(gotBytes, pngBytes) {
		t.Fatalf("auto screenshot content mismatch: %v", err)
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatalf("expected stale screenshot to be pruned, stat err = %v", err)
	}

	// 2. screenshot with explicit --output writes to the requested path without autoOutput.
	explicitPath := filepath.Join(tmp, "explicit.png")
	res, err = client.runScreen(context.Background(), []string{"screenshot", "--node", "phone", "--output", explicitPath}, nil)
	if err != nil {
		t.Fatalf("explicit screenshot failed: %v", err)
	}
	view = res.(map[string]any)
	if selectorValue(view, "localPath") != explicitPath || view["autoOutput"] != nil {
		t.Fatalf("unexpected explicit screenshot response: %#v", view)
	}

	// 3. tap --screenshot --after-ms performs tap followed by screenshot in one command.
	res, err = client.runScreen(context.Background(), []string{"tap", "--node", "phone", "--x", "120", "--y", "340", "--screenshot", "--after-ms", "1"}, nil)
	if err != nil {
		t.Fatalf("tap --screenshot failed: %v", err)
	}
	view = res.(map[string]any)
	shot, _ := view["screenshot"].(map[string]any)
	if shot == nil || !strings.HasSuffix(selectorValue(shot, "localPath"), ".png") {
		t.Fatalf("expected attached screenshot result, got %#v", view)
	}

	// 4. screen text --stdin sends exact UTF-8 text without shell escaping issues.
	textPayload := "你好 'Mira' \"line1\"\nline2"
	if _, err := client.runScreen(context.Background(), []string{"text", "--node", "phone", "--stdin"}, strings.NewReader(textPayload)); err != nil {
		t.Fatalf("screen text --stdin failed: %v", err)
	}
	mu.Lock()
	lastScreen := calls[len(calls)-1]["params"].(map[string]any)
	mu.Unlock()
	if lastScreen["action"] != "text" || lastScreen["text"] != textPayload {
		t.Fatalf("unexpected screen text params: %#v", lastScreen)
	}

	// 5. Validation errors for invalid screen flags.
	for _, bad := range []struct {
		args  []string
		stdin string
	}{
		{[]string{"text", "--node", "phone", "--text", "a", "--stdin"}, "b"},
		{[]string{"text", "--node", "phone", "--stdin"}, ""},
		{[]string{"text", "--node", "phone", "--stdin"}, strings.Repeat("a", maxScreenTextBytes+1)},
		{[]string{"text", "--node", "phone", "--stdin"}, string([]byte{0xff, 0xfe})},
		{[]string{"display", "--node", "phone", "--screenshot"}, ""},
		{[]string{"tap", "--node", "phone", "--x", "1", "--y", "2", "--after-ms", "50"}, ""},
		{[]string{"tap", "--node", "phone", "--x", "1", "--y", "2", "--screenshot", "--after-ms", "40000"}, ""},
		{[]string{"tap", "--node", "phone", "--x", "1", "--y", "2", "--output", explicitPath}, ""},
		{[]string{"tap", "--node", "phone", "--stdin"}, "x"},
	} {
		if _, err := client.runScreen(context.Background(), bad.args, strings.NewReader(bad.stdin)); err == nil {
			t.Fatalf("expected error for screen args %q", bad.args)
		}
	}

	// 6. pty write --stdin sends exact multi-line UTF-8 payload.
	ptyPayload := "echo 'ok'\nexit\n"
	if _, err := client.runPTY(context.Background(), []string{"write", "--node", "phone", "--session-id", "s1", "--stdin"}, strings.NewReader(ptyPayload)); err != nil {
		t.Fatalf("pty write --stdin failed: %v", err)
	}
	mu.Lock()
	lastPTY := calls[len(calls)-1]["params"].(map[string]any)
	mu.Unlock()
	if lastPTY["action"] != "write" || lastPTY["sessionId"] != "s1" || lastPTY["input"] != ptyPayload {
		t.Fatalf("unexpected pty write params: %#v", lastPTY)
	}
	for _, bad := range [][]string{
		{"write", "--node", "phone", "--session-id", "s1", "--input", "a", "--stdin"},
		{"write", "--node", "phone", "--session-id", "s1"},
		{"poll", "--node", "phone", "--session-id", "s1", "--stdin"},
	} {
		if _, err := client.runPTY(context.Background(), bad, strings.NewReader("hi")); err == nil {
			t.Fatalf("expected error for pty args %q", bad)
		}
	}
}

func TestPruneAutoScreenshotsRespectsCountLimit(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for i := 0; i < 5; i++ {
		path := filepath.Join(dir, time.Unix(int64(1700000000+i), 0).UTC().Format("20060102-150405")+".png")
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		ts := now.Add(time.Duration(i-10) * time.Minute)
		if err := os.Chtimes(path, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	pruneAutoScreenshots(dir, now, 3, time.Hour)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 remaining screenshots, got %d", len(entries))
	}
}

func TestNodeSummaryAndAliasMatching(t *testing.T) {
	node := map[string]any{
		"nodeId": "id", "nodeKey": "key", "hostname": "host", "displayName": "软路由",
		"aliases": []any{"软路由", "OpenWrt"}, "labels": map[string]any{"role": "router"},
		"status": "online", "platform": "linux", "architecture": "amd64", "nodeMode": "linux",
		"capabilities":      map[string]any{"files": true, "screen": false, "ssh": true},
		"reportedAppServer": map[string]any{"status": "running"}, "machineStatus": map[string]any{"large": true},
	}
	if !nodeHasAlias(node, "openwrt") {
		t.Fatal("alias matching should be case-insensitive")
	}
	summary := summarizeNode(node)
	if _, ok := summary["machineStatus"]; ok {
		t.Fatal("summary retained detailed machine status")
	}
	capabilities := summary["capabilities"].(map[string]any)
	if capabilities["ssh"] != true || capabilities["files"] != true || capabilities["screen"] != nil {
		t.Fatalf("unexpected summary capabilities: %#v", capabilities)
	}
}
