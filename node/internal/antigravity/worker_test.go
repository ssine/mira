//go:build !android

package antigravity

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testNativeID = "00000000-0000-4000-8000-000000000001"
const testPNG1x1B64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

func TestMain(m *testing.M) {
	if fixture := os.Getenv("TEST_AGY_FIXTURE"); fixture != "" {
		runTestFixture(fixture, os.Args[1:])
		return
	}
	os.Exit(m.Run())
}

func runTestFixture(name string, args []string) {
	switch name {
	case "permission":
		fixturePermission()
	case "media":
		fixtureMedia()
	case "usage":
		fixtureUsage(args)
	case "title":
		fixtureTitle()
	case "compact":
		fixtureCompact()
	case "fork":
		fixtureFork()
	case "google-turn":
		fixtureGoogleTurn()
	case "subagent":
		fixtureSubagent()
	case "catalog":
		fixtureCatalog()
	default:
		fmt.Fprintf(os.Stderr, "unknown TEST_AGY_FIXTURE: %s\n", name)
		os.Exit(2)
	}
	os.Exit(0)
}

func fixtureSend(v map[string]any) {
	v["jsonrpc"] = "2.0"
	raw, err := json.Marshal(v)
	if err != nil {
		os.Exit(2)
	}
	_, _ = os.Stdout.Write(append(raw, '\n'))
}

func fixtureVarint(n uint64) []byte {
	var b []byte
	for {
		x := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			x |= 0x80
		}
		b = append(b, x)
		if n == 0 {
			return b
		}
	}
}

func fixtureVField(num uint64, v uint64) []byte {
	out := fixtureVarint((num << 3) | 0)
	return append(out, fixtureVarint(v)...)
}

func fixtureBField(num uint64, data []byte) []byte {
	out := fixtureVarint((num << 3) | 2)
	out = append(out, fixtureVarint(uint64(len(data)))...)
	return append(out, data...)
}

func fixtureNativeDir() string {
	gemini := filepath.Join(os.Getenv("HOME"), ".gemini")
	if i := slices.Index(os.Args, "--gemini-dir"); i != -1 {
		gemini = os.Args[i+1]
	}
	// Fail before a missing or incorrect flag could write into the tester's profile.
	if filepath.Join(filepath.Dir(gemini), "config") != os.Getenv("XDG_CONFIG_HOME") {
		os.Exit(2)
	}
	return filepath.Join(gemini, "antigravity-cli")
}

func fixturePermission() {
	native := filepath.Join(fixtureNativeDir(), "conversations")
	var requests [][]map[string]any
	if err := json.Unmarshal([]byte(os.Getenv("FIXTURE_PERMISSIONS")), &requests); err != nil {
		os.Exit(2)
	}
	next := 100
	var promptID any
	index := 0
	requestPermission := func() {
		next++
		fixtureSend(map[string]any{
			"id":     next,
			"method": "session/request_permission",
			"params": map[string]any{
				"sessionId": testNativeID,
				"toolCall":  map[string]any{"toolCallId": fmt.Sprintf("tool-%d", index), "title": "Read project files"},
				"options":   requests[index],
			},
		})
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 4*1024*1024)
	for scanner.Scan() {
		var m map[string]any
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		method, _ := m["method"].(string)
		switch method {
		case "initialize":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"version": "1.5.25"}}})
		case "authenticate":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{}})
		case "session/new", "session/load":
			_ = os.MkdirAll(native, 0o700)
			db, err := sql.Open("sqlite", filepath.Join(native, testNativeID+".db"))
			if err != nil {
				os.Exit(2)
			}
			_, _ = db.Exec("CREATE TABLE IF NOT EXISTS fixture (value TEXT)")
			_ = db.Close()
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": method}},
			}})
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"sessionId": testNativeID}})
		case "session/prompt":
			promptID = m["id"]
			requestPermission()
		case "session/cancel":
			fixtureSend(map[string]any{"id": promptID, "result": map[string]any{"stopReason": "cancelled"}})
		default:
			idVal, _ := m["id"].(float64)
			if int(idVal) != next {
				fmt.Fprintln(os.Stderr, "Unexpected ACP response")
				os.Exit(2)
			}
			result, _ := m["result"].(map[string]any)
			if index < len(requests) {
				outcome, _ := result["outcome"].(map[string]any)
				if outcome == nil || outcome["outcome"] != "selected" {
					continue
				}
				fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
					"sessionId": testNativeID,
					"update": map[string]any{
						"sessionUpdate": "tool_call_update",
						"toolCallId":    fmt.Sprintf("tool-%d", index),
						"status":        "completed",
						"rawOutput":     outcome["optionId"],
					},
				}})
				index++
				if index < len(requests) {
					requestPermission()
					continue
				}
				next++
				fixtureSend(map[string]any{
					"id":     next,
					"method": "elicitation/create",
					"params": map[string]any{
						"message": "Which layout should we use?",
						"requestedSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"layout": map[string]any{"type": "string", "enum": []string{"Metro", "Classic"}},
							},
							"required": []string{"layout"},
						},
					},
				})
				continue
			}
			content, _ := result["content"].(map[string]any)
			if result["action"] != "accept" || content == nil || content["layout"] != "Metro" {
				fmt.Fprintln(os.Stderr, "Question answer was lost")
				os.Exit(2)
			}
			fixtureSend(map[string]any{"id": promptID, "result": map[string]any{"stopReason": "end_turn"}})
		}
	}
}

func fixtureMedia() {
	root := fixtureNativeDir()
	dbFile := filepath.Join(root, "conversations", testNativeID+".db")
	mediaDir := filepath.Join(root, "brain", testNativeID, ".system_generated", "logs", "media")
	png, _ := base64.StdEncoding.DecodeString(testPNG1x1B64)
	makeMeta := func(callID string) []byte { return fixtureBField(4, fixtureBField(1, []byte(callID))) }
	makePayload := func(mime string, data []byte) []byte {
		inner := append(fixtureBField(1, []byte(mime)), fixtureBField(2, data)...)
		return fixtureBField(140, fixtureBField(2, fixtureBField(4, inner)))
	}
	var db *sql.DB
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var m map[string]any
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		switch m["method"] {
		case "initialize":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"version": "1.5.25"}}})
		case "authenticate":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{}})
		case "session/new":
			_ = os.MkdirAll(filepath.Dir(dbFile), 0o700)
			_ = os.MkdirAll(mediaDir, 0o700)
			var err error
			db, err = sql.Open("sqlite", dbFile)
			if err != nil {
				os.Exit(2)
			}
			_, _ = db.Exec("CREATE TABLE steps (idx INTEGER PRIMARY KEY, status INTEGER, metadata BLOB, step_payload BLOB)")
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{
				"sessionId": testNativeID,
				"models":    map[string]any{"currentModelId": "gemini-4-neon-xhigh"},
			}})
		case "session/prompt":
			_, _ = db.Exec("INSERT INTO steps(idx, status, metadata, step_payload) VALUES(?,?,?,?)", 1, 2, makeMeta("call_slow"), []byte{})
			_, _ = db.Exec("INSERT INTO steps(idx, status, metadata, step_payload) VALUES(?,?,?,?)", 2, 3, makeMeta("call_fast"), makePayload("image/png", png))
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update": map[string]any{
					"sessionUpdate": "tool_call_update", "toolCallId": "call_fast", "status": "completed",
					"rawOutput": "Showing binary file of type image/png",
					"content":   []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "Showing binary file of type image/png"}}},
				},
			}})
			_ = os.WriteFile(filepath.Join(mediaDir, "step_1_media_0.png"), png, 0o600)
			_, _ = db.Exec("UPDATE steps SET status=3 WHERE idx=1")
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update": map[string]any{
					"sessionUpdate": "tool_call_update", "toolCallId": "call_slow", "status": "completed",
					"rawOutput": "Showing binary file of type image/png",
					"content":   []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "Showing binary file of type image/png"}}},
				},
			}})
			_ = db.Close()
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{
				"stopReason": "end_turn",
				"usage":      map[string]any{"inputTokens": 1200, "cachedReadTokens": 3400, "outputTokens": 560, "thoughtTokens": 200, "totalTokens": 5160},
			}})
		}
	}
}

func fixtureUsage(args []string) {
	if os.Getenv("AGY_CLI_DISABLE_AUTO_UPDATE") != "true" || strings.Join(args, " ") != "usage --json" {
		os.Exit(1)
	}
	fmt.Println(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`)
}

func fixtureTitle() {
	chosen := map[string]string{}
	var promptID any
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var m map[string]any
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		switch m["method"] {
		case "initialize":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"version": "1.5.25"}}})
		case "authenticate":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{}})
		case "session/new":
			raw, err := os.ReadFile(filepath.Join(fixtureNativeDir(), "settings.json"))
			if err != nil {
				os.Exit(2)
			}
			var settings struct {
				Permissions struct {
					Deny []string `json:"deny"`
				} `json:"permissions"`
			}
			if json.Unmarshal(raw, &settings) != nil || !slices.Contains(settings.Permissions.Deny, "command(*)") {
				fmt.Fprintln(os.Stderr, "title settings missing deny rules")
				os.Exit(2)
			}
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{
				"sessionId": testNativeID,
				"configOptions": []any{
					map[string]any{
						"id": "model", "category": "model", "currentValue": "gemini-4-neon",
						"options": []any{
							map[string]any{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
							map[string]any{"value": "gemini-3.6-flash", "name": "Gemini 3.6 Flash"},
						},
					},
					map[string]any{
						"id": "thought_level", "category": "thought_level", "currentValue": "high",
						"options": []any{
							map[string]any{"value": "low", "name": "Low"},
							map[string]any{"value": "high", "name": "High"},
						},
					},
				},
			}})
		case "session/set_config_option":
			params, _ := m["params"].(map[string]any)
			chosen[str(params, "configId")] = str(params, "value")
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{}})
		case "session/prompt":
			promptID = m["id"]
			if os.Getenv("FIXTURE_TOOL") == "1" {
				fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
					"sessionId": testNativeID,
					"update":    map[string]any{"sessionUpdate": "tool_call", "toolCallId": "t1", "title": "Run command"},
				}})
				continue
			}
			text, _ := json.Marshal(map[string]string{"title": chosen["model"] + "/" + chosen["thought_level"]})
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": string(text)}},
			}})
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"stopReason": "end_turn"}})
		case "session/cancel":
			fixtureSend(map[string]any{"id": promptID, "result": map[string]any{"stopReason": "cancelled"}})
		}
	}
}

func fixtureCompact() {
	dbFile := filepath.Join(fixtureNativeDir(), "conversations", testNativeID+".db")
	makeUsageMeta := func(input, output, cached uint64) []byte {
		inner := append(fixtureVField(2, input), fixtureVField(3, output)...)
		inner = append(inner, fixtureVField(5, cached)...)
		return fixtureBField(9, inner)
	}
	makeCheckpointPayload := func(checkpointIdx uint64, summary string) []byte {
		var inner []byte
		if checkpointIdx > 0 {
			inner = append(inner, fixtureVField(1, checkpointIdx)...)
		}
		inner = append(inner, fixtureBField(5, []byte(summary))...)
		return fixtureBField(30, inner)
	}
	var db *sql.DB
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var m map[string]any
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		switch m["method"] {
		case "initialize":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"version": "1.5.25"}}})
		case "authenticate":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{}})
		case "session/new":
			_ = os.MkdirAll(filepath.Dir(dbFile), 0o700)
			var err error
			db, err = sql.Open("sqlite", dbFile)
			if err != nil {
				os.Exit(2)
			}
			_, _ = db.Exec("CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER NOT NULL, status INTEGER NOT NULL, metadata BLOB, step_payload BLOB)")
			_, _ = db.Exec("INSERT INTO steps VALUES(?,?,?,?,?)", 1, 23, 3, makeUsageMeta(50000, 100, 0), makeCheckpointPayload(0, "Old turn summary"))
			_, _ = db.Exec("INSERT INTO steps VALUES(?,?,?,?,?)", 2, 15, 3, makeUsageMeta(180000, 400, 20000), []byte{})
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"sessionId": testNativeID}})
		case "session/prompt":
			_, _ = db.Exec("INSERT INTO steps VALUES(?,?,?,?,?)", 3, 23, 3, makeUsageMeta(201000, 300, 0), makeCheckpointPayload(1, "Summary: kept OAuth findings."))
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update":    map[string]any{"sessionUpdate": "usage_update", "used": 201300, "size": 1048576},
			}})
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Continuing after compaction."}},
			}})
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update":    map[string]any{"sessionUpdate": "usage_update", "used": 14200, "size": 1048576},
			}})
			_ = db.Close()
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{
				"stopReason": "end_turn",
				"usage":      map[string]any{"inputTokens": 14000, "outputTokens": 200, "totalTokens": 14200},
			}})
		}
	}
}

func fixtureFork() {
	oldID := os.Getenv("FIXTURE_OLD_ID")
	newID := os.Getenv("FIXTURE_NEW_ID")
	root := fixtureNativeDir()
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var m map[string]any
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		switch m["method"] {
		case "initialize":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"version": "1.5.25"}}})
		case "authenticate":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{}})
		case "session/load":
			fixtureSend(map[string]any{"id": m["id"], "error": map[string]any{"code": -1, "message": "must use session/fork, not session/load"}})
		case "session/fork":
			params, _ := m["params"].(map[string]any)
			if str(params, "sessionId") != oldID {
				fixtureSend(map[string]any{"id": m["id"], "error": map[string]any{"code": -1, "message": "unexpected base sessionId"}})
				continue
			}
			src, err := os.ReadFile(filepath.Join(root, "conversations", oldID+".db"))
			if err != nil {
				os.Exit(2)
			}
			if err := os.WriteFile(filepath.Join(root, "conversations", newID+".db"), src, 0o600); err != nil {
				os.Exit(2)
			}
			_ = os.MkdirAll(filepath.Join(root, "brain", newID, "scratch"), 0o700)
			_ = os.WriteFile(filepath.Join(root, "brain", newID, "fork.md"), []byte("fork-artifact"), 0o600)
			_ = os.Symlink("./fork.md", filepath.Join(root, "brain", newID, "scratch", "link.md"))
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"sessionId": newID}})
		case "session/prompt":
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": newID,
				"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Fork reply"}},
			}})
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"stopReason": "end_turn"}})
		}
	}
}

func fixtureGoogleTurn() {
	root := fixtureNativeDir()
	native := filepath.Join(root, "conversations")
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var m map[string]any
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		switch m["method"] {
		case "initialize":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"version": "1.5.25"}}})
		case "session/new":
			_ = os.MkdirAll(native, 0o700)
			db, err := sql.Open("sqlite", filepath.Join(native, testNativeID+".db"))
			if err != nil {
				os.Exit(2)
			}
			_, _ = db.Exec("CREATE TABLE IF NOT EXISTS fixture (value TEXT)")
			_ = db.Close()
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"sessionId": testNativeID}})
		case "session/prompt":
			// Verify the OAuth token was copied into native dir and simulate a token refresh.
			tokPath := filepath.Join(root, tokenFile)
			if _, err := os.ReadFile(tokPath); err != nil {
				fixtureSend(map[string]any{"id": m["id"], "error": map[string]any{"code": -1, "message": "missing oauth token"}})
				continue
			}
			refreshed := map[string]any{
				"token": map[string]any{
					"access_token":  "refreshed-access",
					"refresh_token": "refreshed-rt",
					"expiry":        time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
				},
			}
			b, _ := json.Marshal(refreshed)
			_ = os.WriteFile(tokPath, b, 0o600)
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Google ok"}},
			}})
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"stopReason": "end_turn"}})
		}
	}
}

func fixtureSubagent() {
	root := fixtureNativeDir()
	childID := os.Getenv("FIXTURE_CHILD_ID")
	parentDBPath := filepath.Join(root, "conversations", testNativeID+".db")
	childDBPath := filepath.Join(root, "conversations", childID+".db")
	childLogDir := filepath.Join(root, "brain", childID, ".system_generated", "logs")

	makeToolMeta := func(callID, toolName, argsJSON string) []byte {
		inner := append(fixtureBField(1, []byte(callID)), fixtureBField(2, []byte(toolName))...)
		if argsJSON != "" {
			inner = append(inner, fixtureBField(3, []byte(argsJSON))...)
		}
		return fixtureBField(4, inner)
	}
	makeInvokePayload := func(role, typeName, spawnedID string) []byte {
		kv1 := append(fixtureBField(1, []byte("Role")), fixtureBField(2, []byte(role))...)
		kv2 := append(fixtureBField(1, []byte("TypeName")), fixtureBField(2, []byte(typeName))...)
		outText := fmt.Sprintf("Created the following subagent:\n{\n  \"conversationId\":  \"%s\"\n}", spawnedID)
		res := fixtureBField(2, fixtureBField(1, []byte(outText)))
		inner := append(fixtureBField(1, kv1), fixtureBField(1, kv2)...)
		inner = append(inner, res...)
		return fixtureBField(140, inner)
	}

	var parentDB *sql.DB
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var m map[string]any
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		switch m["method"] {
		case "initialize":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"version": "1.5.25"}}})
		case "authenticate":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{}})
		case "session/new":
			_ = os.MkdirAll(filepath.Dir(parentDBPath), 0o700)
			var err error
			parentDB, err = sql.Open("sqlite", sqliteFileURI(parentDBPath, "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"))
			if err != nil {
				fmt.Fprintln(os.Stderr, "open parentDB:", err)
				os.Exit(2)
			}
			if _, err := parentDB.Exec("CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER, status INTEGER, metadata BLOB, step_payload BLOB)"); err != nil {
				fmt.Fprintln(os.Stderr, "create parentDB:", err)
				os.Exit(2)
			}
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"sessionId": testNativeID}})
		case "session/prompt":
			// 1. Parent runs invoke_subagent
			invokeArgs := `{"Prompt":"Audit batch 1","Role":"Batch 1 Auditor","TypeName":"perf_auditor"}`
			_, _ = parentDB.Exec("INSERT INTO steps VALUES(?,?,?,?,?)", 1, 132, 3, makeToolMeta("call_invoke_1", "invoke_subagent", invokeArgs), makeInvokePayload("Batch 1 Auditor", "perf_auditor", childID))
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update": map[string]any{
					"sessionUpdate": "tool_call", "toolCallId": "call_invoke_1", "title": "Run invoke_subagent",
					"rawInput": invokeArgs, "status": "in_progress",
				},
			}})
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update": map[string]any{
					"sessionUpdate": "tool_call_update", "toolCallId": "call_invoke_1", "status": "completed",
				},
			}})

			// 2. Child creates its own DB and transcript.jsonl, and leaks its run_command onto parent ACP stream!
			childDB, err := sql.Open("sqlite", sqliteFileURI(childDBPath, "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"))
			if err != nil {
				fmt.Fprintln(os.Stderr, "open childDB:", err)
				os.Exit(2)
			}
			if _, err := childDB.Exec("CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER, status INTEGER, metadata BLOB, step_payload BLOB)"); err != nil {
				fmt.Fprintln(os.Stderr, "create childDB:", err)
				os.Exit(2)
			}
			if _, err := childDB.Exec("INSERT INTO steps VALUES(?,?,?,?,?)", 2, 132, 3, makeToolMeta("call_child_cmd", "run_command", `{"CommandLine":"echo hi"}`), []byte{}); err != nil {
				fmt.Fprintln(os.Stderr, "insert childDB:", err)
				os.Exit(2)
			}
			_ = childDB.Close()

			_ = os.MkdirAll(childLogDir, 0o700)
			transcript := strings.Join([]string{
				fmt.Sprintf(`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-08T18:50:00Z","content":"The following is a <SYSTEM_MESSAGE>\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-08T18:50:00Z sender=%s content=Audit batch 1\n</SYSTEM_MESSAGE>"}`, testNativeID),
				`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T18:50:01Z","model":"gemini-4-neon-xhigh","input_tokens":1000,"cache_read_tokens":500,"output_tokens":120,"thinking":"Inspecting batch 1","content":"Starting batch 1","tool_calls":[{"name":"run_command","args":{"CommandLine":"echo hi","toolSummary":"Echo hi"}}]}`,
				`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-08T18:50:02Z","content":"Command exited with code 0.\nhi"}`,
				`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-08T18:50:03Z","model":"gemini-4-neon-xhigh","input_tokens":400,"cache_read_tokens":1200,"output_tokens":80,"content":"Batch 1 audit complete."}`,
			}, "\n") + "\n"
			_ = os.WriteFile(filepath.Join(childLogDir, "transcript.jsonl"), []byte(transcript), 0o600)

			// Leaked child tool_call + tool_call_update on parent ACP stream (both unprefixed and <childId>:<callId> namespaced, including nested invoke_subagent): must all be filtered!
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update": map[string]any{
					"sessionUpdate": "tool_call", "toolCallId": "call_child_cmd", "title": "echo hi", "status": "in_progress",
				},
			}})
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update": map[string]any{
					"sessionUpdate": "tool_call_update", "toolCallId": "call_child_cmd", "status": "completed", "rawOutput": "hi",
				},
			}})
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update": map[string]any{
					"sessionUpdate": "tool_call", "toolCallId": childID + ":call_child_prefixed", "title": "echo hi2", "status": "pending",
				},
			}})
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update": map[string]any{
					"sessionUpdate": "tool_call", "toolCallId": childID + ":call_child_nested_invoke", "title": "Run invoke_subagent", "status": "in_progress",
				},
			}})

			// 3. Parent executes its own tool call: must NOT be filtered!
			_, _ = parentDB.Exec("INSERT INTO steps VALUES(?,?,?,?,?)", 2, 132, 3, makeToolMeta("call_parent_ok", "read_file", `{"Path":"/tmp/a"}`), []byte{})
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update": map[string]any{
					"sessionUpdate": "tool_call", "toolCallId": "call_parent_ok", "title": "Read /tmp/a", "status": "completed",
				},
			}})
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update": map[string]any{
					"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Merged subagent findings."},
				},
			}})
			_ = parentDB.Close()
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"stopReason": "end_turn"}})
		}
	}
}

func testSelfBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return exe
}

func runWorkerInProcess(t *testing.T, spec map[string]any) (*io.PipeWriter, *bytes.Buffer, <-chan error) {
	t.Helper()
	inR, inW := io.Pipe()
	var outBuf bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- RunWorker(context.Background(), inR, &outBuf)
	}()
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inW.Write(append(raw, '\n')); err != nil {
		t.Fatal(err)
	}
	return inW, &outBuf, done
}

func runPermissionScenario(t *testing.T, rejectPermission bool, options [][]map[string]any) ([]map[string]any, map[string]any, map[string][]byte, map[string]any) {
	t.Helper()
	optsJSON, err := json.Marshal(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_AGY_FIXTURE", "permission")
	t.Setenv("FIXTURE_PERMISSIONS", string(optsJSON))

	dir := t.TempDir()
	var mu sync.Mutex
	var events []map[string]any
	parts := map[string][]byte{}
	var finish map[string]any
	var question map[string]any
	requestBeforeApproval := false
	asked := make(chan map[string]any, 1)
	var askedOnce sync.Once
	notifyAsked := func(q map[string]any) {
		askedOnce.Do(func() { asked <- q })
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_, suffix, _ := strings.Cut(r.URL.Path, "/storage/turn/")
		var body any = map[string]any{}
		switch {
		case suffix == "base":
			body = nil
		case strings.HasPrefix(suffix, "events/"):
			var ev map[string]any
			_ = json.Unmarshal(raw, &ev)
			if rejectPermission && str(ev, "type") == "permission" {
				w.WriteHeader(http.StatusConflict)
				return
			}
			mu.Lock()
			events = append(events, ev)
			if str(ev, "type") == "question" {
				question = ev
				notifyAsked(ev)
			}
			if upd, _ := ev["update"].(map[string]any); upd != nil && str(upd, "sessionUpdate") == "tool_call_update" {
				tcID := str(upd, "toolCallId")
				approved := false
				for _, prev := range events {
					if str(prev, "type") == "permission" {
						if p, _ := prev["params"].(map[string]any); p != nil {
							if tc, _ := p["toolCall"].(map[string]any); tc != nil && str(tc, "toolCallId") == tcID {
								approved = true
								break
							}
						}
					}
				}
				if !approved {
					requestBeforeApproval = true
				}
			}
			mu.Unlock()
		case strings.HasPrefix(suffix, "parts/"):
			mu.Lock()
			parts[suffix] = append([]byte(nil), raw...)
			mu.Unlock()
		case suffix == "finish":
			mu.Lock()
			_ = json.Unmarshal(raw, &finish)
			mu.Unlock()
			notifyAsked(nil)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()

	inW, _, done := runWorkerInProcess(t, map[string]any{
		"action":     "start",
		"dir":        dir,
		"cwd":        dir,
		"binary":     testSelfBinary(t),
		"turn":       "turn",
		"endpoint":   srv.URL,
		"credential": "fixture-only",
		"config":     map[string]any{"authType": "api_key", "apiKey": "fixture-only"},
		"text":       "Review the portal",
	})

	select {
	case q := <-asked:
		if q != nil {
			if str(q, "method") != "elicitation/create" {
				t.Fatalf("only user questions should require input, got %q", str(q, "method"))
			}
			mu.Lock()
			qCount := 0
			var permIDs, toolOutputs []string
			for _, ev := range events {
				if str(ev, "type") == "question" {
					qCount++
				}
				if str(ev, "type") == "permission" {
					res, _ := ev["result"].(map[string]any)
					out, _ := res["outcome"].(map[string]any)
					permIDs = append(permIDs, str(out, "optionId"))
				}
				if upd, _ := ev["update"].(map[string]any); upd != nil && str(upd, "sessionUpdate") == "tool_call_update" {
					toolOutputs = append(toolOutputs, str(upd, "rawOutput"))
				}
			}
			mu.Unlock()
			if qCount != 1 {
				t.Fatalf("expected 1 question event, got %d", qCount)
			}
			if !slices.Equal(permIDs, []string{"once", "once", "always"}) {
				t.Fatalf("unexpected permission optionIds: %v", permIDs)
			}
			if !slices.Equal(toolOutputs, []string{"once", "once", "always"}) {
				t.Fatalf("unexpected tool outputs: %v", toolOutputs)
			}
			select {
			case err := <-done:
				t.Fatalf("worker exited before receiving answer: %v", err)
			default:
			}
			ans, _ := json.Marshal(map[string]any{
				"id": "answer", "control": "answer", "questionId": q["questionId"],
				"answers": map[string]any{"layout": "Metro"},
			})
			if _, err := inW.Write(append(ans, '\n')); err != nil {
				t.Fatal(err)
			}
		}
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for question or finish")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("worker error: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for worker completion")
	}
	_ = inW.Close()

	mu.Lock()
	defer mu.Unlock()
	if requestBeforeApproval {
		t.Fatal("must persist permission before running the tool")
	}
	return events, finish, parts, question
}

func TestWorkerAutoPermitsToolsAndWaitsForElicitation(t *testing.T) {
	defaultPerms := [][]map[string]any{
		{{"kind": "reject_once", "optionId": "deny"}, {"kind": "allow_once", "optionId": "once"}},
		{{"kind": "allow_always", "optionId": "always"}, {"kind": "allow_once", "optionId": "once"}},
		{{"kind": "reject_always", "optionId": "deny"}, {"kind": "allow_always", "optionId": "always"}},
	}
	events, finish, parts, question := runPermissionScenario(t, false, defaultPerms)
	if question == nil {
		t.Fatal("expected elicitation question")
	}
	if str(finish, "error") != "" {
		t.Fatalf("unexpected finish error: %v", finish)
	}
	if str(finish, "nativeId") != testNativeID {
		t.Fatalf("expected nativeId %q, got %v", testNativeID, finish["nativeId"])
	}
	if interrupted, ok := finish["interrupted"].(bool); !ok || interrupted {
		t.Fatalf("expected interrupted=false, got %#v", finish["interrupted"])
	}
	if len(parts) == 0 {
		t.Fatal("normal checkpoint saving must complete")
	}
	foundAnswer := false
	for _, ev := range events {
		if str(ev, "type") == "answer" {
			ans, _ := ev["answers"].(map[string]any)
			if str(ans, "layout") == "Metro" {
				foundAnswer = true
			}
		}
	}
	if !foundAnswer {
		t.Fatal("expected persisted answer event with layout=Metro")
	}
}

func TestWorkerAbortsWhenPermissionPersistenceFails(t *testing.T) {
	defaultPerms := [][]map[string]any{
		{{"kind": "reject_once", "optionId": "deny"}, {"kind": "allow_once", "optionId": "once"}},
	}
	events, finish, _, question := runPermissionScenario(t, true, defaultPerms)
	if question != nil {
		t.Fatalf("unexpected question when permission failed: %v", question)
	}
	if !strings.Contains(str(finish, "error"), "Mira storage rejected events") {
		t.Fatalf("expected storage rejection error, got %v", finish)
	}
	for _, ev := range events {
		if upd, _ := ev["update"].(map[string]any); upd != nil && str(upd, "sessionUpdate") == "tool_call_update" {
			t.Fatal("tool must not execute when permission persistence fails")
		}
	}
}

func TestWorkerFailsExplicitlyOnUnsupportedPermission(t *testing.T) {
	events, finish, _, _ := runPermissionScenario(t, false, [][]map[string]any{
		{{"kind": "reject_once", "optionId": "deny"}},
	})
	if !strings.Contains(str(finish, "error"), "no allow option") {
		t.Fatalf("expected no allow option error, got %v", finish)
	}
	for _, ev := range events {
		if str(ev, "type") == "question" {
			t.Fatal("unsupported permission must not fall back to question")
		}
	}
}

func TestGoogleLoginSyncSharedRefreshAndFencing(t *testing.T) {
	root := t.TempDir()
	profile := filepath.Join(root, "profile")
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	for _, d := range []string{profile, first, second} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeTok := func(dir, access, refresh string, expires time.Time) {
		t.Helper()
		tok := map[string]any{
			"access_token": access,
			"expiry":       expires.UTC().Format(time.RFC3339Nano),
		}
		if refresh != "" {
			tok["refresh_token"] = refresh
		}
		b, err := json.Marshal(map[string]any{
			"token":       tok,
			"auth_method": "consumer",
			"nativeField": 7,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, tokenFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readTok := func(dir string) map[string]any {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, tokenFile))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}

	now := time.Now()
	writeTok(profile, "old", "old-refresh", now.Add(-time.Second))
	a, err := newGoogleLoginSync(profile, first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := newGoogleLoginSync(profile, second)
	if err != nil {
		_ = a.Close()
		t.Fatal(err)
	}
	defer func() {
		_ = a.Close()
		_ = b.Close()
	}()

	var refreshes atomic.Int32
	var wg sync.WaitGroup
	for _, pair := range []struct {
		sync *googleLoginSync
		dir  string
	}{{a, first}, {b, second}} {
		wg.Add(1)
		go func(g *googleLoginSync, d string) {
			defer wg.Done()
			_, err := g.RefreshExpired(context.Background(), func() (any, error) {
				refreshes.Add(1)
				time.Sleep(40 * time.Millisecond)
				writeTok(d, "new", "rotated", now.Add(time.Hour))
				return nil, nil
			})
			if err != nil {
				t.Errorf("RefreshExpired: %v", err)
			}
		}(pair.sync, pair.dir)
	}
	wg.Wait()
	if refreshes.Load() != 1 {
		t.Fatalf("expected 1 shared refresh, got %d", refreshes.Load())
	}

	writeTok(second, "late", "old-refresh", now.Add(2*time.Hour))
	if err := b.Sync(); err != nil {
		t.Fatal(err)
	}
	profDoc := readTok(profile)
	if str(profDoc["token"].(map[string]any), "access_token") != "new" {
		t.Fatalf("obsolete refresh overwrote profile: %v", profDoc)
	}
	if str(readTok(second)["token"].(map[string]any), "refresh_token") != "rotated" {
		t.Fatalf("expected rotated refresh_token in second dir")
	}
	if profDoc["nativeField"].(float64) != 7 {
		t.Fatalf("unknown nativeField was not preserved: %v", profDoc)
	}

	writeTok(first, "access-only", "", now.Add(3*time.Hour))
	if err := a.Sync(); err != nil {
		t.Fatal(err)
	}
	if str(readTok(profile)["token"].(map[string]any), "access_token") != "access-only" {
		t.Fatalf("access-only renewal not published")
	}
	if str(readTok(first)["token"].(map[string]any), "refresh_token") != "rotated" {
		t.Fatalf("access-only renewal lost refresh_token")
	}

	_ = a.Close()
	_ = b.Close()
	if err := os.WriteFile(filepath.Join(profile, tokenFile), []byte("{private-fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = newGoogleLoginSync(profile, first)
	if err == nil || err.Error() != "Invalid Antigravity Google login" {
		t.Fatalf("expected exact sanitized error, got %v", err)
	}
}

func TestWorkerRemovesTemporaryOAuthTokenOnExit(t *testing.T) {
	t.Setenv("TEST_AGY_FIXTURE", "google-turn")
	root := t.TempDir()
	profile := filepath.Join(root, "profile")
	cacheDir := filepath.Join(root, "session-cache")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	initialTok, _ := json.Marshal(map[string]any{
		"token": map[string]any{
			"access_token":  "initial-access",
			"refresh_token": "initial-rt",
			"expiry":        time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		},
	})
	if err := os.WriteFile(filepath.Join(profile, tokenFile), initialTok, 0o600); err != nil {
		t.Fatal(err)
	}

	var finish map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_, suffix, _ := strings.Cut(r.URL.Path, "/storage/turn/")
		var body any = map[string]any{}
		if suffix == "base" {
			body = nil
		}
		if suffix == "finish" {
			_ = json.Unmarshal(raw, &finish)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()

	inW, _, done := runWorkerInProcess(t, map[string]any{
		"action":       "start",
		"dir":          cacheDir,
		"cwd":          root,
		"profile":      profile,
		"binary":       testSelfBinary(t),
		"session":      "11111111-1111-4111-8111-111111111111",
		"turn":         "turn",
		"cacheEnabled": true,
		"endpoint":     srv.URL,
		"credential":   "fixture-only",
		"config":       map[string]any{"authType": "google", "loggedIn": true},
		"text":         "Hello Google",
	})
	if err := <-done; err != nil {
		t.Fatalf("worker failed: %v", err)
	}
	_ = inW.Close()

	if str(finish, "error") != "" {
		t.Fatalf("unexpected finish error: %v", finish)
	}
	// Refreshed token must be synced back to profile...
	profRaw, err := os.ReadFile(filepath.Join(profile, tokenFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(profRaw), "refreshed-access") {
		t.Fatalf("expected refreshed token synced back to profile, got %s", profRaw)
	}
	// ...and temporary token copy in persistent cacheDir must be removed!
	tempToken := filepath.Join(cacheDir, "home", ".gemini", "antigravity-cli", tokenFile)
	if _, err := os.Stat(tempToken); !os.IsNotExist(err) {
		t.Fatalf("temporary OAuth token copy must be removed from cacheDir on exit, stat err=%v", err)
	}
}

func TestWorkerExtractsNativeMediaModelAndUsageAcrossParallelSteps(t *testing.T) {
	t.Setenv("TEST_AGY_FIXTURE", "media")
	dir := t.TempDir()
	var events []map[string]any
	var finish map[string]any
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_, suffix, _ := strings.Cut(r.URL.Path, "/storage/turn/")
		var body any = map[string]any{}
		if suffix == "base" {
			body = nil
		}
		if strings.HasPrefix(suffix, "events/") {
			var ev map[string]any
			_ = json.Unmarshal(raw, &ev)
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}
		if suffix == "finish" {
			mu.Lock()
			_ = json.Unmarshal(raw, &finish)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()

	inW, _, done := runWorkerInProcess(t, map[string]any{
		"action":     "start",
		"dir":        dir,
		"cwd":        dir,
		"binary":     testSelfBinary(t),
		"turn":       "turn",
		"endpoint":   srv.URL,
		"credential": "fixture-only",
		"config":     map[string]any{"authType": "api_key", "apiKey": "fixture-only"},
		"text":       "Check screenshots",
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_ = inW.Close()

	if str(finish, "error") != "" {
		t.Fatalf("unexpected finish error: %v", finish)
	}
	findImage := func(toolCallID string) string {
		for _, ev := range events {
			upd, _ := ev["update"].(map[string]any)
			if upd == nil || str(upd, "toolCallId") != toolCallID {
				continue
			}
			content, _ := upd["content"].([]any)
			for _, item := range content {
				m, _ := item.(map[string]any)
				inner, _ := m["content"].(map[string]any)
				if inner != nil && str(inner, "type") == "image" {
					return str(inner, "data")
				}
			}
		}
		return ""
	}
	if got := findImage("call_fast"); got != testPNG1x1B64 {
		t.Fatalf("call_fast image mismatch: %q", got)
	}
	if got := findImage("call_slow"); got != testPNG1x1B64 {
		t.Fatalf("call_slow fallback image mismatch: %q", got)
	}
	var resultEv map[string]any
	for _, ev := range events {
		if str(ev, "type") == "result" {
			resultEv = ev
		}
	}
	if resultEv == nil || str(resultEv, "model") != "gemini-4-neon-xhigh" {
		t.Fatalf("expected model gemini-4-neon-xhigh, got %v", resultEv)
	}
	resObj, _ := resultEv["result"].(map[string]any)
	usageObj, _ := resObj["usage"].(map[string]any)
	if usageObj["outputTokens"].(float64) != 560 {
		t.Fatalf("expected outputTokens=560, got %v", usageObj)
	}
}

func TestWorkerUsageDisablesAutoUpdate(t *testing.T) {
	t.Setenv("TEST_AGY_FIXTURE", "usage")
	t.Setenv("AGY_CLI_DISABLE_AUTO_UPDATE", "false")
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	tok, _ := json.Marshal(map[string]any{
		"token": map[string]any{
			"access_token": "fixture",
			"expiry":       time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		},
	})
	if err := os.WriteFile(filepath.Join(profile, tokenFile), tok, 0o600); err != nil {
		t.Fatal(err)
	}

	inW, outBuf, done := runWorkerInProcess(t, map[string]any{
		"action":  "usage",
		"dir":     dir,
		"profile": profile,
		"binary":  testSelfBinary(t),
		"config":  map[string]any{"authType": "google"},
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_ = inW.Close()

	var got map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(outBuf.Bytes()), &got); err != nil {
		t.Fatalf("invalid usage output %q: %v", outBuf.String(), err)
	}
	if str(got, "kind") != "usage" || got["available"] != false {
		t.Fatalf("unexpected usage output: %v", got)
	}
	if wins, _ := got["windows"].([]any); len(wins) != 0 {
		t.Fatalf("expected empty windows, got %v", wins)
	}
}

func TestParsePlanUsage(t *testing.T) {
	raw := []byte(`{
		"status": "SUCCESS",
		"command": {
			"name": "usage",
			"data": {
				"groups": [
					{"name": "Gemini Models", "buckets": [
						{"id": "gemini-weekly", "window": "weekly", "name": "Weekly", "remaining_fraction": 0, "reset_time": "2026-12-13T12:00:00Z", "ignored": "private-fixture"}
					]},
					{"name": "Claude and GPT models", "buckets": [
						{"id": "3p-weekly", "window": "weekly", "name": "Weekly", "remaining_fraction": 1, "reset_time": "1970-01-01T00:00:00Z", "ignored": "private-fixture"},
						{"id": "new", "window": "weekly", "name": "Weekly", "reset_time": null, "ignored": "private-fixture"}
					]}
				]
			}
		}
	}`)
	usage, err := parsePlanUsage(raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(usage)
	if strings.Contains(string(encoded), "private-fixture") {
		t.Fatalf("private field leaked into parsed usage: %s", encoded)
	}
	if !usage.Available || len(usage.Windows) != 3 {
		t.Fatalf("unexpected windows: %+v", usage)
	}
	if usage.Windows[0].Remaining == nil || *usage.Windows[0].Remaining != 0 {
		t.Fatalf("expected 0 remaining, got %+v", usage.Windows[0])
	}
	wantReset, _ := time.Parse(time.RFC3339, "2026-12-13T12:00:00Z")
	if usage.Windows[0].ResetsAt == nil || *usage.Windows[0].ResetsAt != wantReset.UnixMilli() {
		t.Fatalf("unexpected resetsAt: %+v", usage.Windows[0].ResetsAt)
	}
	if usage.Windows[1].Remaining == nil || *usage.Windows[1].Remaining != 100 || usage.Windows[1].ResetsAt != nil {
		t.Fatalf("epoch-0 reset time must become nil and 1.0 -> 100: %+v", usage.Windows[1])
	}
	if usage.Windows[2].Remaining != nil || usage.Windows[2].ResetsAt != nil {
		t.Fatalf("missing fraction/reset must remain nil: %+v", usage.Windows[2])
	}
}

func TestWorkerTitlePicksFastModelAndRejectsTools(t *testing.T) {
	t.Setenv("TEST_AGY_FIXTURE", "title")
	runTitle := func(toolFlag string) map[string]any {
		t.Setenv("FIXTURE_TOOL", toolFlag)
		work := t.TempDir()
		inW, outBuf, done := runWorkerInProcess(t, map[string]any{
			"action": "title",
			"dir":    work,
			"binary": testSelfBinary(t),
			"prompt": "Generate title",
			"config": map[string]any{"authType": "api_key", "apiKey": "fixture-only"},
		})
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		_ = inW.Close()
		var got map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(outBuf.Bytes()), &got); err != nil {
			t.Fatalf("bad title output %q: %v", outBuf.String(), err)
		}
		return got
	}

	ok := runTitle("")
	if str(ok, "kind") != "title" || str(ok, "text") != `{"title":"gemini-3.6-flash/low"}` {
		t.Fatalf("unexpected title result: %v", ok)
	}
	rejected := runTitle("1")
	if str(rejected, "kind") != "title" || !strings.Contains(str(rejected, "error"), "tool or approval") {
		t.Fatalf("expected tool rejection error, got %v", rejected)
	}
}

func TestWorkerCapturesCompactionCheckpoints(t *testing.T) {
	t.Setenv("TEST_AGY_FIXTURE", "compact")
	dir := t.TempDir()
	var events []map[string]any
	var finish map[string]any
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_, suffix, _ := strings.Cut(r.URL.Path, "/storage/turn/")
		var body any = map[string]any{}
		if suffix == "base" {
			body = nil
		}
		if strings.HasPrefix(suffix, "events/") {
			var ev map[string]any
			_ = json.Unmarshal(raw, &ev)
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}
		if suffix == "finish" {
			mu.Lock()
			_ = json.Unmarshal(raw, &finish)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()

	inW, _, done := runWorkerInProcess(t, map[string]any{
		"action":     "start",
		"dir":        dir,
		"cwd":        dir,
		"binary":     testSelfBinary(t),
		"turn":       "turn",
		"endpoint":   srv.URL,
		"credential": "fixture-only",
		"config":     map[string]any{"authType": "api_key", "apiKey": "fixture-only"},
		"text":       "Continue work",
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_ = inW.Close()

	if str(finish, "error") != "" {
		t.Fatalf("unexpected finish error: %v", finish)
	}
	var compactions []map[string]any
	for _, ev := range events {
		if str(ev, "type") == "compaction" {
			compactions = append(compactions, ev)
		}
	}
	if len(compactions) != 1 {
		t.Fatalf("must skip pre-existing checkpoint and emit only new one, got %v", compactions)
	}
	if int(compactions[0]["stepIdx"].(float64)) != 3 ||
		str(compactions[0], "trigger") != "auto" ||
		int(compactions[0]["preTokens"].(float64)) != 200400 ||
		str(compactions[0], "summary") != "Summary: kept OAuth findings." {
		t.Fatalf("unexpected compaction event: %v", compactions[0])
	}
}

func TestWorkerForksCheckpointAndPrunesBaseFiles(t *testing.T) {
	oldNativeID := "11111111-1111-4111-8111-111111111111"
	newNativeID := "22222222-2222-4222-8222-222222222222"
	t.Setenv("TEST_AGY_FIXTURE", "fork")
	t.Setenv("FIXTURE_OLD_ID", oldNativeID)
	t.Setenv("FIXTURE_NEW_ID", newNativeID)

	dir := t.TempDir()
	seedRoot := filepath.Join(dir, "seed")
	for _, p := range []string{
		filepath.Join(seedRoot, "conversations"),
		filepath.Join(seedRoot, "annotations"),
		filepath.Join(seedRoot, "brain", oldNativeID, "scratch", "node_modules", ".bin"),
	} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	seedDB, err := sql.Open("sqlite", filepath.Join(seedRoot, "conversations", oldNativeID+".db"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = seedDB.Exec("CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER NOT NULL, status INTEGER NOT NULL, metadata BLOB, step_payload BLOB)")
	_ = seedDB.Close()
	_ = os.WriteFile(filepath.Join(seedRoot, "annotations", oldNativeID+".pbtxt"), []byte("old-note"), 0o600)
	_ = os.WriteFile(filepath.Join(seedRoot, "brain", oldNativeID, "artifact.md"), []byte("old-artifact"), 0o600)
	_ = os.Symlink("../pkg/cli.js", filepath.Join(seedRoot, "brain", oldNativeID, "scratch", "node_modules", ".bin", "cli"))

	var baseParts [][]byte
	seedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		baseParts = append(baseParts, raw)
		w.WriteHeader(http.StatusOK)
	}))
	defer seedSrv.Close()
	seedStore, err := newAgyStoreClient(seedSrv.URL, "fixture", "seed")
	if err != nil {
		t.Fatal(err)
	}
	baseMeta, err := saveCheckpoint(context.Background(), seedStore, seedRoot, dir, oldNativeID, "1.5.25", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if baseMeta.Format != agyFormatZstdV2 {
		t.Fatalf("expected zstd-v2, got %q", baseMeta.Format)
	}
	baseMeta.Fork = true

	uploadedParts := map[int][]byte{}
	var finish map[string]any
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_, suffix, _ := strings.Cut(r.URL.Path, "/storage/turn/")
		switch {
		case suffix == "base":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(baseMeta)
			return
		case strings.HasPrefix(suffix, "base/"):
			ord, _ := strconv.Atoi(strings.TrimPrefix(suffix, "base/"))
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(baseParts[ord])
			return
		case strings.HasPrefix(suffix, "parts/"):
			ord, _ := strconv.Atoi(strings.TrimPrefix(suffix, "parts/"))
			mu.Lock()
			uploadedParts[ord] = append([]byte(nil), raw...)
			mu.Unlock()
		case suffix == "finish":
			mu.Lock()
			_ = json.Unmarshal(raw, &finish)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	workDir := t.TempDir()
	inW, _, done := runWorkerInProcess(t, map[string]any{
		"action":     "start",
		"dir":        workDir,
		"cwd":        workDir,
		"binary":     testSelfBinary(t),
		"turn":       "turn",
		"endpoint":   srv.URL,
		"credential": "fixture-only",
		"config":     map[string]any{"authType": "api_key", "apiKey": "fixture-only"},
		"text":       "Continue on fork",
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_ = inW.Close()

	if str(finish, "error") != "" {
		t.Fatalf("unexpected finish error: %v", finish)
	}
	if str(finish, "nativeId") != newNativeID || str(finish, "format") != agyFormatZstdV2 {
		t.Fatalf("unexpected fork finish: %v", finish)
	}
	var wire bytes.Buffer
	for i := 0; i < len(uploadedParts); i++ {
		wire.Write(uploadedParts[i])
	}
	packed, err := decompressKeyframe(wire.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(packed, []byte("conversations/"+newNativeID+".db")) {
		t.Fatal("must include forked native DB")
	}
	if bytes.Contains(packed, []byte("conversations/"+oldNativeID+".db")) {
		t.Fatal("must prune pre-fork base DB")
	}
	if bytes.Contains(packed, []byte("annotations/"+oldNativeID+".pbtxt")) {
		t.Fatal("must prune pre-fork annotations")
	}
	if bytes.Contains(packed, []byte("brain/")) {
		t.Fatal("must never pack brain directory into checkpoint")
	}
}

func TestDeltaCodecRoundtripAndCorruption(t *testing.T) {
	var baseBuf bytes.Buffer
	for i := 0; i < 4000; i++ {
		fmt.Fprintf(&baseBuf, "step_%d_payload_%d\n", i, (i*131)%997)
	}
	base := baseBuf.Bytes()
	var targetBuf bytes.Buffer
	targetBuf.WriteString("HDR_UPDATED_")
	targetBuf.Write(base[12:15000])
	targetBuf.WriteString("MID_INSERTED_DATA")
	targetBuf.Write(base[15020:])
	targetBuf.WriteString("\nNEW_APPENDED_TURN_STEPS_987654321")
	target := targetBuf.Bytes()

	delta, err := encodeDelta(base, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(delta) >= len(target)/4 {
		t.Fatalf("expected compact delta, got %d vs %d", len(delta), len(target))
	}
	restored, err := decodeDelta(base, delta)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored, target) {
		t.Fatal("decoded delta bytes do not match target")
	}
	if _, err := decodeDelta(base[1:], delta); err == nil || !strings.Contains(strings.ToLower(err.Error()), "base length mismatch") {
		t.Fatalf("expected base length mismatch error, got %v", err)
	}
	if _, err := decodeDelta(base, []byte("not-zstd")); err == nil {
		t.Fatal("expected error for corrupt zstd delta")
	}
}

func TestStorageDeltaChainLocalCacheDirtyRecoveryLegacyAndSymlink(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	nativeID := "33333333-3333-4333-8333-333333333333"
	turn1 := "aaaaaaaa-1111-4111-8111-111111111111"
	turn2 := "bbbbbbbb-2222-4222-8222-222222222222"
	turn3 := "cccccccc-3333-4333-8333-333333333333"

	type storedTurn struct {
		meta  agyCheckpointMeta
		parts map[int][]byte
	}
	turns := map[string]*storedTurn{}
	var downloads atomic.Int32
	var curBaseTurn string
	var staged map[int][]byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		// Path format: /v1/antigravity/storage/<turn>/<op...>
		_, after, _ := strings.Cut(r.URL.Path, "/v1/antigravity/storage/")
		_, suffix, _ := strings.Cut(after, "/")
		switch {
		case r.Method == http.MethodPut && strings.HasPrefix(suffix, "parts/"):
			ord, _ := strconv.Atoi(strings.TrimPrefix(suffix, "parts/"))
			staged[ord] = append([]byte(nil), raw...)
			w.WriteHeader(http.StatusOK)
			return
		case suffix == "base":
			w.Header().Set("Content-Type", "application/json")
			if curBaseTurn == "" {
				_, _ = w.Write([]byte("null"))
				return
			}
			var chain []agyChainLink
			for cur := curBaseTurn; cur != ""; {
				rec := turns[cur]
				chain = append(chain, agyChainLink{
					TurnID:        cur,
					Format:        rec.meta.Format,
					Count:         rec.meta.Count,
					Bytes:         rec.meta.Bytes,
					Hash:          rec.meta.Hash,
					ContentSHA256: rec.meta.ContentSHA256,
				})
				cur = rec.meta.DeltaBaseTurn
			}
			slices.Reverse(chain)
			head := turns[curBaseTurn].meta
			head.TurnID = curBaseTurn
			head.Fork = false
			head.Chain = chain
			_ = json.NewEncoder(w).Encode(head)
			return
		case strings.HasPrefix(suffix, "chain/"):
			downloads.Add(1)
			fields := strings.Split(suffix, "/")
			ord, _ := strconv.Atoi(fields[2])
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(turns[fields[1]].parts[ord])
			return
		case strings.HasPrefix(suffix, "base/"):
			downloads.Add(1)
			ord, _ := strconv.Atoi(strings.TrimPrefix(suffix, "base/"))
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(turns[curBaseTurn].parts[ord])
			return
		default:
			http.Error(w, "unexpected "+suffix, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	makeStore := func(turnID, baseTurnID string) *agyStoreClient {
		curBaseTurn = baseTurnID
		staged = map[int][]byte{}
		s, err := newAgyStoreClient(srv.URL, "fixture", turnID)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Turn 1: DB + annotation + brain file + brain symlink.
	cacheDir := filepath.Join(root, "sess-cache")
	native1 := filepath.Join(cacheDir, "home", ".gemini", "antigravity-cli")
	for _, p := range []string{
		filepath.Join(native1, "conversations"),
		filepath.Join(native1, "annotations"),
		filepath.Join(native1, "brain", nativeID, "scratch"),
	} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	db1, err := sql.Open("sqlite", filepath.Join(native1, "conversations", nativeID+".db"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = db1.Exec("CREATE TABLE steps (idx INTEGER PRIMARY KEY, body TEXT)")
	for i := 0; i < 60; i++ {
		_, _ = db1.Exec("INSERT INTO steps VALUES (?, ?)", i, fmt.Sprintf("turn1-row-%d-%s", i, strings.Repeat("x", 500)))
	}
	_ = db1.Close()
	_ = os.WriteFile(filepath.Join(native1, "annotations", nativeID+".pbtxt"), []byte("ann-v1"), 0o600)
	_ = os.WriteFile(filepath.Join(native1, "brain", nativeID, "scratch", "keep.txt"), []byte("local-brain-preserved"), 0o600)
	_ = os.Symlink("./keep.txt", filepath.Join(native1, "brain", nativeID, "scratch", "link.txt"))

	s1 := makeStore(turn1, "")
	m1, err := saveCheckpoint(ctx, s1, native1, cacheDir, nativeID, "1.5.25", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m1.Format != agyFormatZstdV2 {
		t.Fatalf("expected zstd-v2, got %q", m1.Format)
	}
	turns[turn1] = &storedTurn{meta: m1, parts: staged}
	if err := writeCacheMetaFile(cacheDir, sessionCacheMeta{
		Version: 1, SessionID: "sess", TurnID: turn1, NativeID: nativeID, RuntimeVersion: "1.5.25",
		Format: m1.Format, ManifestHash: m1.Hash, ContentSHA256: m1.ContentSHA256,
	}); err != nil {
		t.Fatal(err)
	}

	// Turn 2 on SAME cacheDir: 0-download cache hit preserving brain/keep.txt, saves delta-v2.
	downloads.Store(0)
	s2 := makeStore(turn2, turn1)
	base2, err := restoreCheckpoint(ctx, s2, native1, "1.5.25", cacheDir, true)
	if err != nil {
		t.Fatal(err)
	}
	if !base2.CacheHit || downloads.Load() != 0 {
		t.Fatalf("expected 0-download cache hit, got hit=%v downloads=%d", base2.CacheHit, downloads.Load())
	}
	if _, _, ok := readSessionMeta(cacheDir); ok {
		t.Fatal("cache-meta must be cleared before turn starts")
	}
	if got, err := os.ReadFile(filepath.Join(native1, "brain", nativeID, "scratch", "keep.txt")); err != nil || string(got) != "local-brain-preserved" {
		t.Fatalf("brain file not preserved: %q (%v)", got, err)
	}

	db2, err := sql.Open("sqlite", filepath.Join(native1, "conversations", nativeID+".db"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = db2.Exec("INSERT INTO steps VALUES (?, ?)", 60, "turn2-new-step-secret-999")
	_ = db2.Close()
	m2, err := saveCheckpoint(ctx, s2, native1, cacheDir, nativeID, "1.5.25", false, base2)
	if err != nil {
		t.Fatal(err)
	}
	if m2.Format != agyFormatDeltaV2 || m2.DeltaBaseTurn != turn1 || m2.Bytes >= m1.Bytes {
		t.Fatalf("expected compact delta-v2 based on turn1, got %+v (m1=%d)", m2, m1.Bytes)
	}
	turns[turn2] = &storedTurn{meta: m2, parts: staged}
	if err := writeCacheMetaFile(cacheDir, sessionCacheMeta{
		Version: 1, SessionID: "sess", TurnID: turn2, NativeID: nativeID, RuntimeVersion: "1.5.25",
		Format: m2.Format, ManifestHash: m2.Hash, ContentSHA256: m2.ContentSHA256,
	}); err != nil {
		t.Fatal(err)
	}

	// Turn 3 on cold empty dir: replays chain [turn1, turn2].
	downloads.Store(0)
	coldDir := filepath.Join(root, "cold-restore")
	nativeCold := filepath.Join(coldDir, "home", ".gemini", "antigravity-cli")
	_ = os.MkdirAll(nativeCold, 0o700)
	s3 := makeStore(turn3, turn2)
	base3, err := restoreCheckpoint(ctx, s3, nativeCold, "1.5.25", coldDir, true)
	if err != nil {
		t.Fatal(err)
	}
	if base3.CacheHit || downloads.Load() != 2 {
		t.Fatalf("expected cold restore with 2 downloads, got hit=%v downloads=%d", base3.CacheHit, downloads.Load())
	}
	dbCold, err := sql.Open("sqlite", filepath.Join(nativeCold, "conversations", nativeID+".db"))
	if err != nil {
		t.Fatal(err)
	}
	var body60 string
	if err := dbCold.QueryRow("SELECT body FROM steps WHERE idx = 60").Scan(&body60); err != nil || body60 != "turn2-new-step-secret-999" {
		t.Fatalf("unexpected cold restored row60: %q (%v)", body60, err)
	}
	_ = dbCold.Close()

	// Dirty local cache: tamper DB while cache-meta still claims turn2 -> rejects & restores cleanly.
	dbTamper, _ := sql.Open("sqlite", filepath.Join(native1, "conversations", nativeID+".db"))
	_, _ = dbTamper.Exec("INSERT INTO steps VALUES (?, ?)", 999, "corrupt-uncommitted-turn")
	_ = dbTamper.Close()
	downloads.Store(0)
	baseDirty, err := restoreCheckpoint(ctx, makeStore(turn3, turn2), native1, "1.5.25", cacheDir, true)
	if err != nil {
		t.Fatal(err)
	}
	if baseDirty.CacheHit || downloads.Load() != 2 {
		t.Fatalf("expected dirty cache rebuild, got hit=%v downloads=%d", baseDirty.CacheHit, downloads.Load())
	}
	dbClean, _ := sql.Open("sqlite", filepath.Join(native1, "conversations", nativeID+".db"))
	var cnt999 int
	_ = dbClean.QueryRow("SELECT count(*) FROM steps WHERE idx = 999").Scan(&cnt999)
	if cnt999 != 0 {
		t.Fatal("dirty row 999 survived rebuild")
	}
	body60 = ""
	_ = dbClean.QueryRow("SELECT body FROM steps WHERE idx = 60").Scan(&body60)
	_ = dbClean.Close()
	if body60 != "turn2-new-step-secret-999" {
		t.Fatalf("expected clean row 60, got %q", body60)
	}

	// Legacy raw-v1 restore (including brain/ entry) still succeeds and next save upgrades to zstd-v2.
	rawDBBytes, err := os.ReadFile(filepath.Join(nativeCold, "conversations", nativeID+".db"))
	if err != nil {
		t.Fatal(err)
	}
	rawBrainBytes := []byte("legacy-brain-artifact")
	var rawStream bytes.Buffer
	hdr1, _ := json.Marshal([]any{"conversations/" + nativeID + ".db", len(rawDBBytes)})
	rawStream.Write(hdr1)
	rawStream.WriteByte('\n')
	rawStream.Write(rawDBBytes)
	hdr2, _ := json.Marshal([]any{"brain/" + nativeID + "/old.md", len(rawBrainBytes)})
	rawStream.Write(hdr2)
	rawStream.WriteByte('\n')
	rawStream.Write(rawBrainBytes)
	rawBytes := rawStream.Bytes()
	rawManifest := sha256Hex([]byte(sha256Hex(rawBytes) + "\n"))
	legacyTurn := "dddddddd-4444-4444-8444-444444444444"
	turns[legacyTurn] = &storedTurn{
		meta: agyCheckpointMeta{
			NativeID: nativeID, Version: "1.5.25", Count: 1, Bytes: int64(len(rawBytes)),
			Hash: rawManifest, Format: agyFormatRawV1,
		},
		parts: map[int][]byte{0: rawBytes},
	}
	legacyDir := filepath.Join(root, "legacy-restore")
	legacyNative := filepath.Join(legacyDir, "home", ".gemini", "antigravity-cli")
	_ = os.MkdirAll(legacyNative, 0o700)
	baseLegacy, err := restoreCheckpoint(ctx, makeStore("eeeeeeee-5555-4555-8555-555555555555", legacyTurn), legacyNative, "1.5.25", legacyDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if baseLegacy.Format != agyFormatRawV1 {
		t.Fatalf("expected raw-v1 base format, got %q", baseLegacy.Format)
	}
	if got, err := os.ReadFile(filepath.Join(legacyNative, "brain", nativeID, "old.md")); err != nil || string(got) != "legacy-brain-artifact" {
		t.Fatalf("legacy brain file not restored: %q (%v)", got, err)
	}
	upgraded, err := saveCheckpoint(ctx, makeStore("eeeeeeee-5555-4555-8555-555555555555", legacyTurn), legacyNative, legacyDir, nativeID, "1.5.25", false, baseLegacy)
	if err != nil {
		t.Fatal(err)
	}
	if upgraded.Format != agyFormatZstdV2 {
		t.Fatalf("expected raw-v1 upgrade to zstd-v2, got %q", upgraded.Format)
	}

	// Symlink directly under conversations/ must still be rejected.
	badDir := filepath.Join(root, "bad-symlink")
	_ = os.MkdirAll(filepath.Join(badDir, "conversations"), 0o700)
	_ = os.Symlink("/etc/hosts", filepath.Join(badDir, "conversations", nativeID+".db"))
	if _, err := saveCheckpoint(ctx, makeStore(turn1, ""), badDir, root, nativeID, "1.5.25", false, nil); err == nil || !strings.Contains(err.Error(), "Unexpected symlink in native conversation") {
		t.Fatalf("expected symlink rejection error, got %v", err)
	}
}

func TestWorkerMirrorsSubagentsFiltersChildToolsAndEnrichesInvoke(t *testing.T) {
	sessionID := "99999999-1111-4111-8111-111111111111"
	childID := "3ac66349-b188-47bb-bbce-caa62fbab5fa"
	t.Setenv("TEST_AGY_FIXTURE", "subagent")
	t.Setenv("FIXTURE_CHILD_ID", childID)

	dir := t.TempDir()
	var mu sync.Mutex
	var events []map[string]any
	var subBatches []subagentSyncBatch
	var uploadedParts [][]byte
	var finish map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_, suffix, _ := strings.Cut(r.URL.Path, "/storage/turn/")
		var body any = map[string]any{}
		switch {
		case suffix == "base":
			body = nil
		case strings.HasPrefix(suffix, "events/"):
			var ev map[string]any
			_ = json.Unmarshal(raw, &ev)
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		case suffix == "subagents":
			var batch subagentSyncBatch
			_ = json.Unmarshal(raw, &batch)
			mu.Lock()
			subBatches = append(subBatches, batch)
			mu.Unlock()
			body = map[string]any{"ok": true}
		case strings.HasPrefix(suffix, "parts/"):
			mu.Lock()
			uploadedParts = append(uploadedParts, append([]byte(nil), raw...))
			mu.Unlock()
		case suffix == "finish":
			mu.Lock()
			_ = json.Unmarshal(raw, &finish)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()

	inW, _, done := runWorkerInProcess(t, map[string]any{
		"action":     "start",
		"dir":        dir,
		"cwd":        dir,
		"binary":     testSelfBinary(t),
		"session":    sessionID,
		"turn":       "turn",
		"endpoint":   srv.URL,
		"credential": "fixture-only",
		"config":     map[string]any{"authType": "api_key", "apiKey": "fixture-only"},
		"text":       "Run subagent",
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_ = inW.Close()

	if str(finish, "error") != "" {
		t.Fatalf("unexpected finish error: %v", finish)
	}

	var sawParentTool bool
	var leakedChild []string
	var invokeUpdate map[string]any
	for _, ev := range events {
		upd, _ := ev["update"].(map[string]any)
		if upd == nil {
			continue
		}
		tcID := str(upd, "toolCallId")
		if tcID == "call_child_cmd" || tcID == childID+":call_child_prefixed" || tcID == childID+":call_child_nested_invoke" {
			leakedChild = append(leakedChild, tcID)
		}
		if tcID == "call_parent_ok" {
			sawParentTool = true
		}
		if tcID == "call_invoke_1" && str(upd, "sessionUpdate") == "tool_call_update" {
			invokeUpdate = upd
		}
	}
	if len(leakedChild) > 0 {
		t.Fatalf("leaked child subagent tool_call must be filtered from parent events: leaked=%v invoke=%#v batches=%d", leakedChild, invokeUpdate, len(subBatches))
	}
	if !sawParentTool {
		t.Fatal("parent's own tool_call must be preserved")
	}
	wantThreadID := subagentThreadID(sessionID, childID)
	if invokeUpdate == nil ||
		str(invokeUpdate, "subagentNativeId") != childID ||
		str(invokeUpdate, "subagentThreadId") != wantThreadID ||
		str(invokeUpdate, "subagentRole") != "Batch 1 Auditor" ||
		str(invokeUpdate, "subagentTypeName") != "perf_auditor" {
		t.Fatalf("invoke_subagent update was not enriched properly: %#v", invokeUpdate)
	}

	seenSteps := map[int64]bool{}
	var gotRole, gotType, gotModel, gotParent string
	for _, batch := range subBatches {
		if batch.RootNativeID != testNativeID {
			t.Fatalf("unexpected rootNativeId: %q", batch.RootNativeID)
		}
		for _, sub := range batch.Subagents {
			if sub.NativeID != childID {
				continue
			}
			if sub.Role != "" {
				gotRole = sub.Role
			}
			if sub.TypeName != "" {
				gotType = sub.TypeName
			}
			if sub.Model != "" {
				gotModel = sub.Model
			}
			if sub.ParentNativeID != "" {
				gotParent = sub.ParentNativeID
			}
			for _, ev := range sub.Events {
				seenSteps[ev.StepIndex] = true
			}
		}
	}
	if gotRole != "Batch 1 Auditor" || gotType != "perf_auditor" || gotModel != "gemini-4-neon-xhigh" || gotParent != testNativeID {
		t.Fatalf("unexpected mirrored subagent metadata: role=%q type=%q model=%q parent=%q", gotRole, gotType, gotModel, gotParent)
	}
	for _, idx := range []int64{0, 1, 2, 3} {
		if !seenSteps[idx] {
			t.Fatalf("missing mirrored subagent step %d (seen=%v)", idx, seenSteps)
		}
	}

	// Confirm checkpoint packed conversations/*.db without brain/.
	packed, err := decompressKeyframe(bytes.Join(uploadedParts, nil))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(packed, []byte("conversations/"+childID+".db")) {
		t.Fatal("checkpoint should retain child native SQLite DB")
	}
	if bytes.Contains(packed, []byte("brain/")) {
		t.Fatal("checkpoint must never include brain/")
	}
}

func TestLocalGoogleProfileSeesAtomicRotation(t *testing.T) {
	root := t.TempDir()
	profile := filepath.Join(root, "account")
	native := filepath.Join(root, "home", ".gemini", "antigravity-cli")
	if err := os.MkdirAll(profile, 0700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ensureNativeProfile(native, profile); err != nil {
			t.Fatal(err)
		}
	}
	for _, token := range []string{"first", "second"} {
		if err := atomicReplaceFile(filepath.Join(profile, tokenFile), []byte(token)); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(native, tokenFile))
		if err != nil || string(raw) != token {
			t.Fatal("launcher missed token replacement", err)
		}
	}
	other := filepath.Join(root, "other")
	if err := os.Mkdir(other, 0700); err != nil {
		t.Fatal(err)
	}
	if err := ensureNativeProfile(native, other); err == nil {
		t.Fatal("accepted a different account's token directory")
	}
}

func fixtureCatalog() {
	effortsFor := map[string][]string{
		"gemini-4-neon":                {"low", "medium", "high", "xhigh"},
		"gemini-4-carbon":              {"low", "medium", "high"},
		"gemini-pro-orchestrator-neon": nil,
		"claude-opus-5-5":              {"low", "medium", "high"},
	}
	modelOptions := []any{
		map[string]any{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
		map[string]any{"value": "gemini-4-carbon", "name": "Gemini 4 Carbon"},
		map[string]any{"value": "gemini-pro-orchestrator-neon", "name": "Orchestrator (Neon)"},
		map[string]any{"value": "claude-opus-5-5", "name": "Claude Opus 5.5"},
	}
	availableModels := []any{
		map[string]any{"modelId": "gemini-4-neon-high", "name": "Gemini 4 Neon (High)"},
		map[string]any{"modelId": "gemini-4-neon-xhigh", "name": "Gemini 4 Neon (XHigh)"},
		map[string]any{"modelId": "gemini-4-neon-medium", "name": "Gemini 4 Neon (Medium)"},
		map[string]any{"modelId": "gemini-4-neon-low", "name": "Gemini 4 Neon (Low)"},
		map[string]any{"modelId": "gemini-4-carbon-medium", "name": "Gemini 4 Carbon (Medium)"},
		map[string]any{"modelId": "gemini-4-carbon-high", "name": "Gemini 4 Carbon (High)"},
		map[string]any{"modelId": "gemini-4-carbon-low", "name": "Gemini 4 Carbon (Low)"},
		map[string]any{"modelId": "gemini-pro-orchestrator-neon", "name": "Orchestrator (Neon)"},
		map[string]any{"modelId": "claude-opus-5-5-low", "name": "Claude Opus 5.5 (Low)"},
		map[string]any{"modelId": "claude-opus-5-5-medium", "name": "Claude Opus 5.5 (Medium)"},
		map[string]any{"modelId": "claude-opus-5-5-high", "name": "Claude Opus 5.5 (High)"},
	}
	currentModel := "gemini-4-neon"
	currentEffort := "high"
	buildConfig := func() []any {
		opts := []any{
			map[string]any{"id": "model", "category": "model", "currentValue": currentModel, "options": modelOptions},
		}
		if levels := effortsFor[currentModel]; len(levels) > 0 {
			if !slices.Contains(levels, currentEffort) {
				currentEffort = "high"
			}
			eo := make([]any, 0, len(levels))
			for _, lv := range levels {
				eo = append(eo, map[string]any{"value": lv, "name": lv})
			}
			opts = append(opts, map[string]any{"id": "thought_level", "category": "thought_level", "currentValue": currentEffort, "options": eo})
		}
		return opts
	}
	omitSetConfigOptions := os.Getenv("FIXTURE_EMPTY_SET_CONFIG") == "1"
	native := filepath.Join(fixtureNativeDir(), "conversations")
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var m map[string]any
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		switch m["method"] {
		case "initialize":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"version": "1.5.25"}}})
		case "authenticate":
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{}})
		case "session/new":
			_ = os.MkdirAll(native, 0o700)
			if db, err := sql.Open("sqlite", filepath.Join(native, testNativeID+".db")); err == nil {
				_, _ = db.Exec("CREATE TABLE IF NOT EXISTS fixture (value TEXT)")
				_ = db.Close()
			}
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update":    map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": []any{map[string]any{"name": "fixture"}}},
			}})
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{
				"sessionId": testNativeID,
				"models": map[string]any{
					"currentModelId":  "gemini-4-neon-high",
					"availableModels": availableModels,
				},
				"configOptions": buildConfig(),
			}})
		case "session/set_config_option":
			params, _ := m["params"].(map[string]any)
			cid, val := str(params, "configId"), str(params, "value")
			if cid == "model" {
				if _, ok := effortsFor[val]; !ok {
					fixtureSend(map[string]any{"id": m["id"], "error": map[string]any{"code": -32602, "message": "Unknown model " + val}})
					continue
				}
				currentModel = val
				if omitSetConfigOptions {
					fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{}})
				} else {
					fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"configOptions": buildConfig()}})
				}
			} else if cid == "thought_level" {
				levels := effortsFor[currentModel]
				if len(levels) == 0 || !slices.Contains(levels, val) {
					fixtureSend(map[string]any{"id": m["id"], "error": map[string]any{"code": -32602, "message": fmt.Sprintf("Thinking level %q is not offered for model %q", val, currentModel)}})
					continue
				}
				currentEffort = val
				fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"configOptions": buildConfig()}})
			}
		case "session/prompt":
			eff := ""
			if len(effortsFor[currentModel]) > 0 {
				eff = currentEffort
			}
			fixtureSend(map[string]any{"method": "session/update", "params": map[string]any{
				"sessionId": testNativeID,
				"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": currentModel + "|" + eff}},
			}})
			fixtureSend(map[string]any{"id": m["id"], "result": map[string]any{"stopReason": "end_turn"}})
		}
	}
}

func TestDescribeModelsAndEffortLevels(t *testing.T) {
	for _, tc := range []struct {
		name           string
		emptySetConfig bool
		wantDefaults   map[string]string
	}{
		{
			name: "dynamic configOptions from set_config_option",
			wantDefaults: map[string]string{
				"gemini-4-neon":                "high",
				"gemini-4-carbon":              "high",
				"gemini-pro-orchestrator-neon": "",
				"claude-opus-5-5":              "high",
			},
		},
		{
			name:           "fallback to availableModels variants when set_config_option returns empty",
			emptySetConfig: true,
			wantDefaults: map[string]string{
				"gemini-4-neon":                "high",
				"gemini-4-carbon":              "",
				"gemini-pro-orchestrator-neon": "",
				"claude-opus-5-5":              "",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TEST_AGY_FIXTURE", "catalog")
			if tc.emptySetConfig {
				t.Setenv("FIXTURE_EMPTY_SET_CONFIG", "1")
			} else {
				t.Setenv("FIXTURE_EMPTY_SET_CONFIG", "")
			}
			dir := t.TempDir()
			inW, outBuf, done := runWorkerInProcess(t, map[string]any{
				"action": "describe",
				"dir":    dir,
				"cwd":    dir,
				"binary": testSelfBinary(t),
				"config": map[string]any{"authType": "api_key", "apiKey": "fixture-only"},
			})
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			_ = inW.Close()

			var desc map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(outBuf.Bytes()), &desc); err != nil {
				t.Fatalf("invalid describe output %q: %v", outBuf.String(), err)
			}
			if str(desc, "kind") != "description" || str(desc, "defaultModel") != "gemini-4-neon" || str(desc, "defaultEffort") != "high" {
				t.Fatalf("unexpected description header: %#v", desc)
			}
			if commands, _ := desc["commands"].([]any); len(commands) != 1 || commands[0].(map[string]any)["name"] != "fixture" {
				t.Fatalf("missing early ACP command list: %#v", desc)
			}
			rawModels, _ := desc["models"].([]any)
			if len(rawModels) != 4 {
				t.Fatalf("expected 4 base models, got %d: %#v", len(rawModels), rawModels)
			}
			wantLevels := map[string][]string{
				"gemini-4-neon":                {"low", "medium", "high", "xhigh"},
				"gemini-4-carbon":              {"low", "medium", "high"},
				"gemini-pro-orchestrator-neon": {},
				"claude-opus-5-5":              {"low", "medium", "high"},
			}
			for _, item := range rawModels {
				m, _ := item.(map[string]any)
				id := str(m, "id")
				want, ok := wantLevels[id]
				if !ok {
					t.Fatalf("unexpected model in catalog: %#v", m)
				}
				var got []string
				for _, lv := range m["supportedEffortLevels"].([]any) {
					got = append(got, lv.(string))
				}
				if len(got) != len(want) || (len(got) > 0 && !slices.Equal(got, want)) {
					t.Fatalf("model %s efforts = %v, want %v", id, got, want)
				}
				if m["supportsEffort"] != (len(want) > 0) {
					t.Fatalf("model %s supportsEffort = %v, want %v", id, m["supportsEffort"], len(want) > 0)
				}
				if str(m, "defaultEffort") != tc.wantDefaults[id] {
					t.Fatalf("model %s defaultEffort = %q, want %q", id, str(m, "defaultEffort"), tc.wantDefaults[id])
				}
			}
		})
	}
}

func TestTurnModelAndEffortSelection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		model     string
		effort    string
		wantReply string
		wantModel string
	}{
		{name: "base model with explicit xhigh", model: "gemini-4-neon", effort: "xhigh", wantReply: "gemini-4-neon|xhigh", wantModel: "gemini-4-neon"},
		{name: "switch model and effort", model: "gemini-4-carbon", effort: "medium", wantReply: "gemini-4-carbon|medium", wantModel: "gemini-4-carbon"},
		{name: "switch to non-effort model ignores stale effort", model: "gemini-pro-orchestrator-neon", effort: "high", wantReply: "gemini-pro-orchestrator-neon|", wantModel: "gemini-pro-orchestrator-neon"},
		{name: "legacy variant id resolves base model and effort", model: "gemini-4-neon-xhigh", effort: "", wantReply: "gemini-4-neon|xhigh", wantModel: "gemini-4-neon"},
		{name: "legacy variant id honors explicit effort override", model: "gemini-4-neon-xhigh", effort: "low", wantReply: "gemini-4-neon|low", wantModel: "gemini-4-neon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TEST_AGY_FIXTURE", "catalog")
			dir := t.TempDir()
			var mu sync.Mutex
			var replyText, resultModel string
			var finish map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				_, suffix, _ := strings.Cut(r.URL.Path, "/storage/turn/")
				var body any = map[string]any{}
				if suffix == "base" {
					body = nil
				}
				if strings.HasPrefix(suffix, "events/") {
					var ev map[string]any
					if json.Unmarshal(raw, &ev) == nil {
						mu.Lock()
						if str(ev, "type") == "result" {
							resultModel = str(ev, "model")
						}
						if upd, _ := ev["update"].(map[string]any); upd != nil && str(upd, "sessionUpdate") == "agent_message_chunk" {
							if c, _ := upd["content"].(map[string]any); c != nil {
								replyText += str(c, "text")
							}
						}
						mu.Unlock()
					}
				} else if suffix == "finish" {
					mu.Lock()
					_ = json.Unmarshal(raw, &finish)
					mu.Unlock()
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(body)
			}))
			defer srv.Close()

			inW, _, done := runWorkerInProcess(t, map[string]any{
				"action":     "start",
				"dir":        dir,
				"cwd":        dir,
				"binary":     testSelfBinary(t),
				"turn":       "turn",
				"endpoint":   srv.URL,
				"credential": "fixture-only",
				"config":     map[string]any{"authType": "api_key", "apiKey": "fixture-only"},
				"text":       "hello",
				"model":      tc.model,
				"effort":     tc.effort,
			})
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			_ = inW.Close()

			if str(finish, "error") != "" {
				t.Fatalf("unexpected finish error: %v", finish)
			}
			if replyText != tc.wantReply || resultModel != tc.wantModel {
				t.Fatalf("reply=%q resultModel=%q, want reply=%q model=%q", replyText, resultModel, tc.wantReply, tc.wantModel)
			}
		})
	}
}

func TestNativeChildUsesAssignedEgress(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://node.example.test")
	t.Setenv("MIRA_NODE_TOKEN", "fixture")
	w := agyWorker{spec: workerSpec{EgressEnv: map[string]string{"HTTPS_PROXY": "http://engine.example.test", "NO_PROXY": "", "MIRA_NODE_ACCOUNT_GATEWAY": "binding"}}}
	env := map[string]string{}
	for _, pair := range w.buildChildEnv("") {
		k, v, _ := strings.Cut(pair, "=")
		env[k] = v
	}
	if env["HTTPS_PROXY"] != "http://engine.example.test" || env["MIRA_NODE_ACCOUNT_GATEWAY"] != "binding" || env["MIRA_NODE_TOKEN"] != "" || os.Getenv("HTTPS_PROXY") != "http://node.example.test" {
		t.Fatal("storage and provider environments are not isolated")
	}
}
