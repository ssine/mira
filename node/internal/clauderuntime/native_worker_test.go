package clauderuntime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNativeLifecycleWaitsForBackgroundAndAcceptedInput(t *testing.T) {
	life := nativeLifecycle{steers: map[string]bool{"extra": true}}
	for _, raw := range []string{
		`{"type":"system","subtype":"session_state_changed","state":"running"}`,
		`{"type":"system","subtype":"background_tasks_changed","tasks":[{"ambient":false}]}`,
		`{"type":"result","user_message_uuids":["first"]}`,
		`{"type":"system","subtype":"session_state_changed","state":"idle"}`,
		`{"type":"command_lifecycle","state":"completed","command_uuid":"extra"}`,
		`{"type":"system","subtype":"background_tasks_changed","tasks":[]}`,
	} {
		h, err := (cliRecord{raw: []byte(raw)}).header()
		if err != nil {
			t.Fatal(err)
		}
		life.observe(h)
		if life.finished {
			t.Fatalf("closed before final idle: %s", raw)
		}
	}
	life.observe(cliHeader{Type: "system", Subtype: "session_state_changed", State: "idle"})
	if !life.finished {
		t.Fatal("did not recognize completion")
	}
}

func TestNativeLifecycleCompletionBoundaries(t *testing.T) {
	result := cliHeader{Type: "result"}
	failed := cliHeader{Type: "result", IsError: true}
	rootWithSteer := cliHeader{Type: "result", UserMessageUUIDs: []string{"user", "steer"}}
	running := cliHeader{Type: "system", Subtype: "session_state_changed", State: "running"}
	idle := cliHeader{Type: "system", Subtype: "session_state_changed", State: "idle"}
	requiresAction := cliHeader{Type: "system", Subtype: "session_state_changed", State: "requires_action"}
	allDone := cliHeader{Type: "system", Subtype: "background_tasks_changed"}
	ambient := allDone
	background := allDone
	if err := json.Unmarshal([]byte(`{"tasks":[{"ambient":true}]}`), &ambient); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"tasks":[{"ambient":false}]}`), &background); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		events []cliHeader
		steer  bool
		finish bool
	}{
		{"ordinary native response", []cliHeader{running, result, idle}, false, true},
		{"error followed by a background notification", []cliHeader{running, background, failed, idle, allDone, running, result, idle}, false, true},
		{"ambient observers do not own the turn", []cliHeader{running, ambient, result, idle}, false, true},
		{"child and requires action", []cliHeader{running, {Type: "result", Parent: "tool"}, idle, requiresAction, result, requiresAction}, false, false},
		{"initial idle", []cliHeader{idle, running, failed, idle}, false, true},
		{"steer acknowledged at tool boundary", []cliHeader{running, {Type: "command_lifecycle", State: "completed", CommandUUID: "steer"}, result, idle}, true, true},
		{"steer queued past first result", []cliHeader{running, result, idle, running, rootWithSteer, idle}, true, true},
		{"old explicit CLI without native state", []cliHeader{background, result, background, result, allDone, result}, false, true},
		{"legacy error during background", []cliHeader{background, failed}, false, true},
		{"legacy cancelled steer", []cliHeader{{Type: "command_lifecycle", State: "cancelled", CommandUUID: "steer"}, result}, true, true},
		{"legacy failed with pending steer", []cliHeader{failed}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			life := nativeLifecycle{steers: make(map[string]bool)}
			if tc.steer {
				life.steers["steer"] = true
			}
			for i, h := range tc.events {
				life.observe(h)
				if want := tc.finish && i == len(tc.events)-1; life.finished != want {
					t.Fatalf("event %d (%s/%s): finished=%t, want %t", i, h.Type, h.State, life.finished, want)
				}
			}
		})
	}
}

func TestNativeFastModeArguments(t *testing.T) {
	for _, tc := range []struct {
		allowed string
		choice  any
		want    string
	}{
		{"1", true, `--settings={"fastMode":true}`}, {"1", false, `--settings={"fastMode":false}`},
		{"1", nil, `--settings={"fastMode":true}`}, {"", true, ""},
	} {
		t.Setenv("MIRA_NODE_CLAUDE_FAST_MODE", tc.allowed)
		turn := &nativeTurn{spec: map[string]any{"fastMode": tc.choice}, session: "test-session"}
		var settings string
		for _, arg := range turn.arguments(false) {
			if strings.HasPrefix(arg, "--settings=") {
				settings = arg
			}
		}
		if settings != tc.want {
			t.Errorf("account %q, choice %v: got %q, want %q", tc.allowed, tc.choice, settings, tc.want)
		}
	}
}

func TestNativeQuestionRotation(t *testing.T) {
	dir := t.TempDir()
	write := func(access string) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]string{"accessToken": access, "refreshToken": "test"}})
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("first")
	first := workerCredentialFingerprint(dir)
	if (nativeQuestion{asked: time.Now(), fingerprint: first}).stale(dir) {
		t.Fatal("fresh answer should use the waiting process")
	}
	if !(nativeQuestion{asked: time.Now().Add(-time.Hour)}).stale(dir) {
		t.Fatal("long-held question should restart even without file-backed tokens")
	}
	write("second")
	if !(nativeQuestion{asked: time.Now(), fingerprint: first}).stale(dir) {
		t.Fatal("rotated question credentials should restart")
	}
	if first == ([32]byte{}) || first == workerCredentialFingerprint(dir) {
		t.Fatal("rotated account credentials must start a fresh native process")
	}
	q := map[string]any{"questions": []any{map[string]any{"question": "Options?"}}}
	if got := answerContinuation(q, map[string]any{"Options?": []any{"A", "B"}}); got != `Your questions have been answered: "Options?"="A, B". You can now continue with these answers in mind.` {
		t.Fatal(got)
	}
}

type nativeTestStore struct {
	mu               sync.Mutex
	events           []map[string]any
	mirrors          int
	question         chan string
	releaseInterrupt <-chan struct{}
	rootTranscript   string
	restores         int
}

func (s *nativeTestStore) Event(payload any, _ string) error {
	event := payload.(map[string]any)
	if event["type"] == "mira_interrupt_requested" && s.releaseInterrupt != nil {
		<-s.releaseInterrupt
	}
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
	if event["type"] == "mira_question" {
		s.question <- workerString(event["questionId"])
	}
	return nil
}
func (s *nativeTestStore) Emit(raw json.RawMessage) error {
	var event map[string]any
	if err := json.Unmarshal(raw, &event); err != nil {
		return err
	}
	return s.Event(event, "")
}
func (s *nativeTestStore) Flush() error { return nil }
func (s *nativeTestStore) Mirror(_ string, frame json.RawMessage) error {
	var data struct {
		FilePath string
		Entries  []json.RawMessage
	}
	if err := json.Unmarshal(frame, &data); err != nil {
		return err
	}
	s.mu.Lock()
	s.mirrors += len(data.Entries)
	if strings.HasSuffix(data.FilePath, ".jsonl") {
		s.rootTranscript = data.FilePath
	}
	s.mu.Unlock()
	return nil
}
func (s *nativeTestStore) Restore(string, string) (string, func(), error) {
	src, err := os.ReadFile(s.rootTranscript)
	if err != nil {
		return "", nil, err
	}
	dst, err := os.MkdirTemp("", "mira-native-test-restore-")
	if err != nil {
		return "", nil, err
	}
	clean := func() { os.RemoveAll(dst) }
	project := filepath.Join(dst, "projects", "mira-session")
	if err := os.MkdirAll(project, 0700); err != nil {
		clean()
		return "", nil, err
	}
	if err := os.WriteFile(filepath.Join(project, filepath.Base(s.rootTranscript)), src, 0600); err != nil {
		clean()
		return "", nil, err
	}
	s.restores++
	return dst, clean, nil
}

func nativeFixtureReply(w http.ResponseWriter, model string, block map[string]any) {
	reason := "end_turn"
	start := map[string]any{"type": "text", "text": ""}
	delta := map[string]any{"type": "text_delta", "text": block["text"]}
	if block["type"] == "tool_use" {
		reason = "tool_use"
		start = map[string]any{"type": "tool_use", "name": block["name"], "id": block["id"], "input": map[string]any{}}
		input, _ := json.Marshal(block["input"])
		delta = map[string]any{"type": "input_json_delta", "partial_json": string(input)}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	emit := func(v map[string]any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", v["type"], b)
	}
	emit(map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_" + uuid.NewString(), "type": "message", "role": "assistant", "content": []any{}, "model": model, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 20, "output_tokens": 10}}})
	emit(map[string]any{"type": "content_block_start", "index": 0, "content_block": start})
	emit(map[string]any{"type": "content_block_delta", "index": 0, "delta": delta})
	emit(map[string]any{"type": "content_block_stop", "index": 0})
	emit(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": reason, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 10}})
	emit(map[string]any{"type": "message_stop"})
}

func TestNativeWorkerWithPinnedClaude(t *testing.T) {
	path := os.Getenv("MIRA_TEST_CLAUDE_BINARY")
	if path == "" {
		t.Skip("set MIRA_TEST_CLAUDE_BINARY to a pinned Claude executable to run the native protocol fixture")
	}
	home, work := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MIRA_NODE_CLAUDE_CONFIG_DIR", home)
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("MIRA_NODE_CLAUDE_BINARY", path)
	t.Setenv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1")
	t.Setenv("ANTHROPIC_API_KEY", "fixture")
	for _, name := range []string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN", "MIRA_NODE_CLAUDE_DEBUG_FILE", "ALL_PROXY", "all_proxy", "MIRA_NODE_ACCOUNT_GATEWAY"} {
		t.Setenv(name, "")
	}
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	t.Setenv("https_proxy", "http://127.0.0.1:1")
	t.Setenv("no_proxy", "127.0.0.1,localhost")
	t.Setenv("PATH", "")
	for _, mode := range []string{"question and steer", "rotated answer", "interrupt", "describe", "title", "usage"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			requests := make(chan string, 8)
			cancelledRequest := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "count_tokens") {
					fmt.Fprint(w, `{"input_tokens":20}`)
					return
				}
				if r.URL.Path != "/v1/messages" {
					fmt.Fprint(w, "{}")
					return
				}
				var body struct {
					Model    string
					Messages json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return
				}
				io.Copy(io.Discard, r.Body)
				select {
				case requests <- string(body.Messages):
				case <-ctx.Done():
					return
				}
				if mode == "interrupt" {
					select {
					case <-ctx.Done():
					case <-r.Context().Done():
						cancelledRequest <- "closed"
					}
					return
				}
				block := map[string]any{"type": "text", "text": "fixture final"}
				if (mode == "question and steer" || mode == "rotated answer") && !strings.Contains(string(body.Messages), "toolu_question") {
					block = map[string]any{"type": "tool_use", "name": "AskUserQuestion", "id": "toolu_question", "input": map[string]any{"questions": []any{map[string]any{"question": "Which color?", "header": "Color", "multiSelect": false, "options": []any{map[string]string{"label": "blue", "description": "Blue"}, map[string]string{"label": "red", "description": "Red"}}}}}}
				}
				nativeFixtureReply(w, body.Model, block)
			}))
			defer server.Close()
			t.Setenv("ANTHROPIC_BASE_URL", server.URL)
			if mode == "describe" || mode == "title" || mode == "usage" {
				result, err := nativeOneShot(ctx, map[string]any{"action": mode, "prompt": "fixture title", "model": "claude-sonnet-4-5"})
				if err != nil {
					t.Fatal(err)
				}
				if mode == "describe" && result["models"] == nil || mode == "title" && result["text"] != "fixture final" || mode == "usage" && result["rate_limits_available"] != false {
					t.Fatalf("unexpected %s response: %#v", mode, result)
				}
				return
			}
			control, send := io.Pipe()
			defer control.Close()
			defer send.Close()
			releaseInterrupt := make(chan struct{})
			release := sync.OnceFunc(func() { close(releaseInterrupt) })
			defer release()
			store := &nativeTestStore{question: make(chan string, 1), releaseInterrupt: releaseInterrupt}
			if mode == "rotated answer" {
				if err := os.WriteFile(filepath.Join(home, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"fixture-first","refreshToken":"unused"}}`), 0600); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(filepath.Join(home, ".credentials.json"))
			}
			spec := map[string]any{"sessionId": uuid.NewString(), "cwd": work, "text": "Use the question tool.", "model": "claude-sonnet-4-5"}
			var acks bytes.Buffer
			done := make(chan error, 1)
			go func() { done <- runNativeTurn(ctx, spec, json.NewDecoder(control), &acks, store) }()
			next := func(c <-chan string) string {
				t.Helper()
				select {
				case msg := <-c:
					return msg
				case err := <-done:
					t.Fatalf("turn ended before expected event: %v %#v", err, store.events)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				return ""
			}
			next(requests)
			encoder := json.NewEncoder(send)
			switch mode {
			case "interrupt":
				if err := encoder.Encode(map[string]any{"action": "interrupt"}); err != nil {
					t.Fatal(err)
				}
				next(cancelledRequest)
				release()
			case "question and steer", "rotated answer":
				id := next(store.question)
				if mode == "rotated answer" {
					if err := os.WriteFile(filepath.Join(home, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"fixture-second","refreshToken":"unused"}}`), 0600); err != nil {
						t.Fatal(err)
					}
				} else if err := encoder.Encode(map[string]any{"action": "steer", "steerId": uuid.NewString(), "text": "queued-marker"}); err != nil {
					t.Fatal(err)
				}
				if err := encoder.Encode(map[string]any{"action": "answer", "questionId": id, "answers": map[string]string{"Which color?": "selected-blue-marker"}}); err != nil {
					t.Fatal(err)
				}
				body := next(requests)
				if mode == "question and steer" && !strings.Contains(body, "queued-marker") || !strings.Contains(body, "selected-blue-marker") {
					t.Fatal("next model request lacks the additional input or answer")
				}
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if mode == "rotated answer" {
				var kinds []string
				for _, e := range store.events {
					if v := workerString(e["type"]); strings.HasPrefix(v, "mira_") {
						kinds = append(kinds, v)
					}
				}
				if got := strings.Join(kinds, ","); got != "mira_user,mira_question,mira_answer,mira_question_resume,mira_completed" {
					t.Fatalf("stale answer state transitions: %s", got)
				}
			}
			if mode == "rotated answer" && store.restores != 1 {
				t.Fatalf("expected a fresh process after token rotation, got %d restores", store.restores)
			}
			last := store.events[len(store.events)-1]
			if last["type"] != "mira_completed" || last["failed"] != false || last["degraded"] != false || last["interrupted"] != (mode == "interrupt") {
				t.Fatalf("unexpected completion %#v", last)
			}
			if mode == "question and steer" && (!strings.Contains(acks.String(), `"accepted":true`) || store.mirrors == 0) {
				t.Fatalf("missing steer acknowledgement or raw transcript: %s, %d", acks.String(), store.mirrors)
			}
		})
	}
}
