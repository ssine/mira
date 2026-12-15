package clauderuntime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const nativePrivacyInstructions = "Privacy defaults:\n- Do not put the signed-in account email address in a User-Agent, request header, URL, or request body unless the user asks for it or the remote service requires it.\n- Use a generic client name for shell HTTP requests. Prefer not to reveal the local username, hostname, or home-directory path in outbound requests.\n- New Git commits use the generic Claude author identity supplied by Mira. Keep secrets in environment variables and do not print them."

type nativeTurnStorage interface {
	Event(payload any, eventID string) error
	Emit(payload json.RawMessage) error
	Flush() error
	Restore(cwd, account string) (string, func(), error)
	Mirror(configDir string, frame json.RawMessage) error
}

// A result can precede a background notification or an accepted steer. Only
// the native state and the set of outstanding user commands identify true idle.
type nativeLifecycle struct {
	background, stateEvents, responseEnded, finished, idle bool
	steers                                                 map[string]bool
}

func (l *nativeLifecycle) observe(h cliHeader) {
	switch {
	case h.Type == "system" && h.Subtype == "session_state_changed":
		l.stateEvents = true
		l.idle = h.State == "idle"
		if h.State == "running" {
			l.responseEnded = false
		}
		if l.idle && l.responseEnded && !l.background && len(l.steers) == 0 {
			l.finished = true
		}
	case h.Type == "system" && h.Subtype == "background_tasks_changed":
		l.background = false
		for _, task := range h.Tasks {
			if !task.Ambient {
				l.background = true
				break
			}
		}
	case h.Type == "command_lifecycle" && (h.State == "completed" || h.State == "cancelled"):
		delete(l.steers, h.CommandUUID)
	case h.Type == "result" && h.Parent == "":
		for _, id := range h.UserMessageUUIDs {
			delete(l.steers, id)
		}
		l.responseEnded = true
		if !l.stateEvents && (h.IsError || !l.background && len(l.steers) == 0) {
			l.finished = true
		}
	}
}

func nativeUserMessage(session, text string, attachments []any, id string) map[string]any {
	if len(attachments) > 0 {
		lines := []string{"已附加文件（暂存在当前运行节点）："}
		for _, item := range attachments {
			file, _ := item.(map[string]any)
			path, name := workerString(file["path"]), workerString(file["name"])
			if name == "" {
				name = path
			}
			lines = append(lines, fmt.Sprintf("- `%s`：`%s`", strings.ReplaceAll(name, "`", "'"), strings.ReplaceAll(path, "`", "'")))
		}
		if text != "" {
			text += "\n\n"
		}
		text += strings.Join(lines, "\n")
	}
	frame := map[string]any{"type": "user", "session_id": session, "parent_tool_use_id": nil, "message": map[string]any{"role": "user", "content": []any{map[string]string{"type": "text", "text": text}}}}
	if id != "" {
		frame["uuid"] = id
	}
	return frame
}

type nativeQuestion struct {
	request     string
	toolUseID   string
	input       map[string]any
	asked       time.Time
	fingerprint [32]byte
}

// Compare token digests only. Answers can arrive hours after a subscription's
// rotated credentials were replaced by a different process on this Node.
func workerCredentialFingerprint(config string) [32]byte {
	var digest [32]byte
	f, err := os.Open(filepath.Join(config, ".credentials.json"))
	if err != nil {
		return digest
	}
	defer f.Close()
	var creds struct {
		OAuth struct {
			AccessToken  string
			RefreshToken string
		} `json:"claudeAiOauth"`
	}
	if json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&creds) == nil && (creds.OAuth.AccessToken != "" || creds.OAuth.RefreshToken != "") {
		return sha256.Sum256([]byte(creds.OAuth.AccessToken + "\n" + creds.OAuth.RefreshToken))
	}
	return digest
}

func (q nativeQuestion) stale(account string) bool {
	return time.Since(q.asked) >= time.Hour || q.fingerprint != ([32]byte{}) && q.fingerprint != workerCredentialFingerprint(account)
}

func answerContinuation(input, answers map[string]any) string {
	var pairs []string
	questions, _ := input["questions"].([]any)
	for _, q := range questions {
		item, _ := q.(map[string]any)
		name := workerString(item["question"])
		v := answers[name]
		if name == "" || v == nil || v == "" {
			continue
		}
		value := fmt.Sprint(v)
		if list, ok := v.([]any); ok {
			var names []string
			for _, s := range list {
				names = append(names, fmt.Sprint(s))
			}
			value = strings.Join(names, ", ")
		}
		pairs = append(pairs, fmt.Sprintf("\"%s\"=\"%s\"", name, value))
	}
	body := strings.Join(pairs, ", ")
	if len(pairs) == 0 {
		data, _ := json.Marshal(answers)
		body = string(data)
	}
	return "Your questions have been answered: " + body + ". You can now continue with these answers in mind."
}

type turnInput struct {
	updates               chan map[string]any
	mu                    sync.Mutex
	active                *nativeCLI
	interrupted, finished bool
	interruptWrite        chan error
}

// The reader sends the interrupt directly even if history mirroring or a
// durable event write is being retried. Storage acknowledgements still drain.
func (c *turnInput) read(ctx context.Context, commands *json.Decoder, storage nativeTurnStorage) {
	defer close(c.updates)
	for {
		var command map[string]any
		if commands.Decode(&command) != nil {
			return
		}
		if command["action"] == "interrupt" {
			c.mu.Lock()
			if !c.finished && !c.interrupted {
				c.interrupted = true
				p := c.active
				c.interruptWrite = make(chan error, 1)
				written := c.interruptWrite
				go func() { written <- storage.Event(map[string]any{"type": "mira_interrupt_requested"}, "") }()
				c.mu.Unlock()
				if p != nil {
					_ = p.control("interrupt", "interrupt", map[string]any{"cancel_queued": true})
				}
			} else {
				c.mu.Unlock()
			}
		}
		select {
		case c.updates <- command:
		case <-ctx.Done():
			return
		}
	}
}

func (c *turnInput) stopped() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.interrupted
}

type nativeTurn struct {
	spec                  map[string]any
	store                 nativeTurnStorage
	account, session, cwd string
	control               *turnInput
	ack                   *json.Encoder
	steerAcks             map[string]map[string]any
	failed, degraded      bool
}

func runNativeTurn(ctx context.Context, spec map[string]any, commands *json.Decoder, ack io.Writer, store nativeTurnStorage) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := &turnInput{updates: make(chan map[string]any, 32)}
	t := &nativeTurn{spec: spec, store: store, account: workerAccountConfig(), session: workerString(spec["sessionId"]), cwd: workerString(spec["cwd"]), control: c, ack: json.NewEncoder(ack), steerAcks: make(map[string]map[string]any)}
	go c.read(ctx, commands, store)
	text := workerString(spec["text"])
	attachments, _ := spec["attachments"].([]any)
	if attachments == nil {
		attachments = []any{}
	}
	prompt := nativeUserMessage(t.session, text, attachments, "")
	err := store.Event(map[string]any{"type": "mira_user", "message": prompt["message"], "text": text, "attachments": attachments}, "")
	resume, _ := spec["resume"].(bool)
	for err == nil && !c.stopped() {
		var continuation string
		continuation, err = t.runCLI(ctx, resume, prompt)
		if err != nil || continuation == "" {
			break
		}
		prompt = nativeUserMessage(t.session, continuation, nil, "")
		resume = true
		t.failed = false
	}
	c.mu.Lock()
	c.finished = true
	interrupted, write := c.interrupted, c.interruptWrite
	c.mu.Unlock()
	if write != nil && <-write != nil {
		t.degraded = true
	}
	if err != nil && !interrupted {
		t.failed = true
		if store.Event(map[string]any{"type": "mira_error", "message": limitedWorkerText(err.Error(), 4000)}, "") != nil {
			t.degraded = true
		}
	}
	if err := store.Flush(); err != nil {
		t.degraded = true
	}
	return store.Event(map[string]any{"type": "mira_completed", "failed": t.failed && !interrupted, "degraded": t.degraded, "interrupted": interrupted}, "")
}

type nativeResponse struct {
	turn         *nativeTurn
	process      *nativeCLI
	configDir    string
	questions    map[string]nativeQuestion
	lifecycle    nativeLifecycle
	interruptAck bool
	continuation string
}

func (t *nativeTurn) arguments(resume bool) []string {
	args := []string{"--thinking=adaptive", "--thinking-display=summarized", "--setting-sources=user,project,local", "--permission-prompt-tool=stdio", "--permission-mode=bypassPermissions", "--allow-dangerously-skip-permissions", "--include-partial-messages", "--session-mirror"}
	if resume {
		args = append(args, "--resume="+t.session)
	} else {
		args = append(args, "--session-id="+t.session)
	}
	if model := workerString(t.spec["model"]); model != "" {
		args = append(args, "--model="+model)
	}
	if effort := workerString(t.spec["effort"]); effort != "" {
		args = append(args, "--effort="+effort)
	}
	if os.Getenv("MIRA_NODE_CLAUDE_FAST_MODE") == "1" {
		args = append(args, fmt.Sprintf("--settings={\"fastMode\":%t}", t.spec["fastMode"] != false))
	}
	if path := os.Getenv("MIRA_NODE_CLAUDE_DEBUG_FILE"); path != "" {
		args = append(args, "--debug-file="+path)
	}
	return args
}

func (t *nativeTurn) runCLI(ctx context.Context, resume bool, prompt map[string]any) (string, error) {
	config := t.account
	env := []string{"CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS=1"}
	if resume {
		dir, clean, err := t.store.Restore(t.cwd, t.account)
		if err != nil {
			return "", err
		}
		defer clean()
		config = dir
		env = append(env, "CLAUDE_CODE_PROJECT_DIR_NAME=mira-session")
		if runtime.GOOS == "windows" && os.Getenv("CLAUDE_SECURESTORAGE_CONFIG_DIR") == "" {
			env = append(env, "CLAUDE_SECURESTORAGE_CONFIG_DIR="+t.account)
		}
	}
	env = append(env, "CLAUDE_CONFIG_DIR="+config)
	if t.control.stopped() {
		return "", nil
	}
	p, err := startNativeCLI(ctx, t.arguments(resume), t.cwd, env...)
	if err != nil {
		return "", err
	}
	defer p.stopTurn(func(raw json.RawMessage) {
		if err := t.store.Mirror(config, raw); err != nil {
			t.degraded = true
		}
	})
	c := t.control
	defer func() { c.mu.Lock(); c.active = nil; c.mu.Unlock() }()
	instructions := nativePrivacyInstructions
	if extra := workerString(t.spec["instructions"]); extra != "" {
		instructions += "\n\n" + extra
	}
	if err := p.control("initialize", "initialize", map[string]any{"appendSystemPrompt": instructions}); err != nil {
		return "", err
	}
	response := nativeResponse{turn: t, process: p, configDir: config, questions: make(map[string]nativeQuestion), lifecycle: nativeLifecycle{steers: make(map[string]bool)}}
	// Start/steer events must reach the native stream after its initialization,
	// and never let a prompt race an interrupt received during restore.
	c.mu.Lock()
	if c.interrupted {
		c.mu.Unlock()
		return "", nil
	}
	err = p.send(prompt)
	c.active = p
	c.mu.Unlock()
	if err != nil {
		return "", err
	}
	for {
		select {
		case record, ok := <-p.frames:
			if !ok {
				if !response.lifecycle.finished && !c.stopped() {
					return "", errors.New("Claude exited before its background work and final response completed")
				}
				return response.continuation, nil
			}
			if err := response.observe(record); err != nil {
				// A denied stale question deliberately interrupts this native
				// process. The pinned CLI reports a final error result and exits
				// with code 1 after flushing its transcript. Only this completed
				// handoff may continue through that specific exit status.
				var exit *exec.ExitError
				if response.continuation != "" && response.lifecycle.finished && errors.As(err, &exit) && exit.ExitCode() == 1 {
					return response.continuation, nil
				}
				return "", err
			}
		case command, ok := <-c.updates:
			if !ok {
				return "", errors.New("Mira Node closed the Claude control stream")
			}
			if err := response.command(command); err != nil {
				return "", err
			}
		case <-ctx.Done():
			return "", ctx.Err()
		}
		if response.lifecycle.finished || response.interruptAck && response.lifecycle.idle {
			p.closeInput()
		}
	}
}

func (s *nativeResponse) observe(record cliRecord) error {
	h, err := record.header()
	if err != nil {
		return err
	}
	t, p := s.turn, s.process
	switch h.Type {
	case "control_response":
		if h.Response.ID == "initialize" && h.Response.Subtype != "success" {
			return errors.New("native Claude initialization failed")
		}
		if h.Response.ID == "interrupt" {
			if h.Response.Subtype != "success" {
				return errors.New("native Claude rejected the interrupt")
			}
			s.interruptAck = true
		}
		return nil
	case "control_request":
		switch h.Request.Subtype {
		case "elicitation":
			// User/project MCP servers run inside the CLI. A host without an
			// elicitation callback declines an optional request from such a server.
			return p.reply(h.RequestID, map[string]any{"action": "decline"})
		case "request_user_dialog":
			// No custom dialog kinds are advertised at initialization. A reply
			// here would preempt the native client's own deadline or another host.
			return nil
		case "can_use_tool":
		default:
			return p.send(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": h.RequestID, "error": "Unsupported Claude host control request"}})
		}
		if h.Request.ToolName != "AskUserQuestion" {
			return p.toolReply(h.RequestID, h.Request.ToolUseID, map[string]any{"behavior": "allow", "updatedInput": h.Request.Input})
		}
		for _, pending := range s.questions {
			if pending.request == h.RequestID {
				return nil
			}
		}
		if h.Request.Input == nil {
			return errors.New("native question lacks an input object")
		}
		id := uuid.NewString()
		s.questions[id] = nativeQuestion{request: h.RequestID, toolUseID: h.Request.ToolUseID, input: h.Request.Input, asked: time.Now(), fingerprint: workerCredentialFingerprint(t.account)}
		return t.store.Event(map[string]any{"type": "mira_question", "questionId": id, "questions": h.Request.Input["questions"]}, id)
	case "control_cancel_request":
		for id, q := range s.questions {
			if q.request == h.RequestID {
				delete(s.questions, id)
			}
		}
		return nil
	case "keep_alive":
		return nil
	case "transcript_mirror":
		if err := t.store.Mirror(s.configDir, record.raw); err != nil {
			t.degraded = true
			return t.store.Event(map[string]any{"type": "system", "subtype": "mirror_error", "session_id": t.session, "uuid": uuid.NewString(), "error": limitedWorkerText(err.Error(), 1000)}, "")
		}
		return nil
	}
	s.lifecycle.observe(h)
	if h.Type == "system" && h.Subtype == "session_state_changed" && h.SdkHostOnly {
		return nil
	}
	if h.Type == "system" && (h.Subtype == "mirror_error" || h.Subtype == "session_writes_lost") {
		t.degraded = true
	}
	if h.Type == "result" && h.Parent == "" {
		t.failed = h.IsError
	}
	return t.store.Emit(record.raw)
}

func (s *nativeResponse) command(command map[string]any) error {
	t := s.turn
	switch command["action"] {
	case "steer":
		id := workerString(command["steerId"])
		if cached := t.steerAcks[id]; cached != nil {
			return t.ack.Encode(cached)
		}
		ack := map[string]any{"steerId": id, "accepted": false, "reason": "turn_finishing"}
		if !t.control.stopped() && !s.lifecycle.finished && s.continuation == "" {
			text := workerString(command["text"])
			attachments, _ := command["attachments"].([]any)
			if attachments == nil {
				attachments = []any{}
			}
			prompt := nativeUserMessage(t.session, text, attachments, id)
			err := t.store.Event(map[string]any{"type": "mira_steer", "steerId": id, "message": prompt["message"], "text": text, "attachments": attachments}, id)
			if err == nil && !t.control.stopped() {
				err = s.process.send(prompt)
				if err == nil {
					s.lifecycle.steers[id] = true
					ack = map[string]any{"steerId": id, "accepted": true}
				}
			}
			if ack["accepted"] != true {
				if err != nil {
					ack["reason"] = "unavailable"
				}
				_ = t.store.Event(map[string]any{"type": "mira_steer_rejected", "steerId": id}, "")
			}
		}
		t.steerAcks[id] = ack
		return t.ack.Encode(ack)
	case "answer":
		id := workerString(command["questionId"])
		q, ok := s.questions[id]
		if !ok || t.control.stopped() {
			return nil
		}
		delete(s.questions, id)
		answers, _ := command["answers"].(map[string]any)
		if answers == nil {
			answers = make(map[string]any)
		}
		if err := t.store.Event(map[string]any{"type": "mira_answer", "questionId": id, "answers": answers}, ""); err != nil {
			return err
		}
		if t.control.stopped() {
			return nil
		}
		if q.stale(t.account) {
			s.continuation = answerContinuation(q.input, answers)
			if err := t.store.Event(map[string]any{"type": "mira_question_resume", "questionId": id}, ""); err != nil {
				t.degraded = true
			}
			return s.process.toolReply(q.request, q.toolUseID, map[string]any{"behavior": "deny", "message": "The answer arrived after a long wait; the session continues in a fresh process with the answer as the next message.", "interrupt": true})
		}
		q.input["answers"] = answers
		return s.process.toolReply(q.request, q.toolUseID, map[string]any{"behavior": "allow", "updatedInput": q.input})
	}
	return nil
}
