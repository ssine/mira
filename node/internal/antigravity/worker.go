//go:build !android

package antigravity

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ssine/mira/node/internal/accountegress"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ssine/mira/node/internal/procgroup"
)

const (
	maxACPMessageBytes = 64 * 1024 * 1024
	maxEventQueueBytes = 72 * 1024 * 1024
	eventBackpressure  = 6 * 1024 * 1024
)

var (
	workerEnvStripRE = regexp.MustCompile(`(?i)^(MIRA_|GOOGLE_|GEMINI_|CLOUDSDK_|ANTIGRAVITY_|AGY_|OPENAI_API_KEY$|ANTHROPIC_API_KEY$)`)
	effortStripRE    = regexp.MustCompile(`(?i)-(minimal|low|medium|high|xhigh|max)$`)
	effortNameRE     = regexp.MustCompile(`(?i)effort|thinking|thought`)
	manualCompactRE  = regexp.MustCompile(`(?i)^/compact(?:\s|$)`)
	secretRedactRE   = regexp.MustCompile(`(?i)(Bearer\s+|AIza)[^\s"]+`)
	titlePreferred   = []*regexp.Regexp{
		regexp.MustCompile(`(?i)flash-lite`),
		regexp.MustCompile(`(?i)^gemini-2\.5-flash$`),
		regexp.MustCompile(`(?i)^gemini-3\.6-flash`),
		regexp.MustCompile(`(?i)^gemini-3\.7-flash`),
		regexp.MustCompile(`(?i)^gemini-3\.8-flash`),
		regexp.MustCompile(`(?i)flash`),
	}
)

type workerSpec struct {
	EgressEnv    map[string]string `json:"egressEnv"`
	AccountID    string            `json:"accountId"`
	IdentityDir  string            `json:"identityDir"`
	Action       string            `json:"action"`
	Dir          string            `json:"dir"`
	Cwd          string            `json:"cwd"`
	Binary       string            `json:"binary"`
	Profile      string            `json:"profile"`
	Session      string            `json:"session"`
	Turn         string            `json:"turn"`
	CacheEnabled bool              `json:"cacheEnabled"`
	Endpoint     string            `json:"endpoint"`
	Credential   string            `json:"credential"`
	Config       account           `json:"config"`
	Text         string            `json:"text"`
	Model        string            `json:"model"`
	Effort       string            `json:"effort"`
	Attachments  []map[string]any  `json:"attachments"`
	Instructions string            `json:"instructions"`
	Prompt       string            `json:"prompt"`
}

type pendingRPC struct {
	ch chan rpcResult
}

type rpcResult struct {
	val map[string]any
	err error
}

type pendingQuestion struct {
	rawID  json.RawMessage
	method string
	params map[string]any
}

type steerEntry struct {
	signature string
	done      chan struct{}
	result    map[string]any
	err       error
}

type queuedEvent struct {
	payload any
	id      string
	bytes   int
	done    chan error
}

type agyWorker struct {
	ctx       context.Context
	cancel    context.CancelFunc
	spec      workerSpec
	store     *agyStoreClient
	home      string
	nativeDir string
	cwd       string
	titleMode bool
	outMu     sync.Mutex
	stdout    io.Writer
	login     *googleLoginSync

	childMu   sync.Mutex
	child     *exec.Cmd
	childIn   io.WriteCloser
	childDone chan struct{}
	childExit bool

	mu                   sync.Mutex
	nextRPCID            int64
	pending              map[int64]*pendingRPC
	answers              map[string]*pendingQuestion
	steers               map[string]*steerEntry
	extraWG              sync.WaitGroup
	sessionID            string
	activeModel          string
	media                *mediaReader
	compaction           *compactionReader
	subagents            *subagentTracker
	lastUsedTokens       int64
	manualCompactPending int
	titleText            string
	recording            bool
	commandCatalog       []any
	commandSession       string
	finished             bool
	stopping             bool
	failed               error

	evMu          sync.Mutex
	evCond        *sync.Cond
	evQueue       []*queuedEvent
	evQueuedBytes int
	evInFlight    bool
	evClosed      bool
	evDone        chan struct{}

	aborted atomic.Bool
}

func readLineBounded(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(buf)+len(part) > maxBytes {
			return nil, errors.New("Oversized ACP message")
		}
		buf = append(buf, part...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			if err == io.EOF && len(buf) > 0 {
				return bytes.TrimRight(buf, "\r\n"), nil
			}
			return nil, err
		}
		return bytes.TrimRight(buf, "\r\n"), nil
	}
}

func RunWorker(parentCtx context.Context, stdin io.Reader, stdout io.Writer) error {
	reader := bufio.NewReaderSize(stdin, 64*1024)
	firstLine, err := readLineBounded(reader, 16*1024*1024)
	if err != nil {
		return err
	}
	var spec workerSpec
	if err := json.Unmarshal(firstLine, &spec); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	var store *agyStoreClient
	if spec.Action == "start" {
		store, err = newAgyStoreClient(spec.Endpoint, spec.Credential, spec.Turn)
		if err != nil {
			return err
		}
	}
	home, err := filepath.Abs(filepath.Join(spec.Dir, "home"))
	if err != nil {
		return err
	}
	nativeDir := filepath.Join(home, ".gemini", "antigravity-cli")
	cwd := spec.Cwd
	if cwd == "" {
		cwd = spec.Dir
	}
	titleMode := spec.Action == "title"
	if titleMode {
		cwd = filepath.Join(spec.Dir, "empty")
	}

	w := &agyWorker{
		ctx:       ctx,
		cancel:    cancel,
		spec:      spec,
		store:     store,
		home:      home,
		nativeDir: nativeDir,
		cwd:       cwd,
		titleMode: titleMode,
		stdout:    stdout,
		pending:   map[int64]*pendingRPC{},
		answers:   map[string]*pendingQuestion{},
		steers:    map[string]*steerEntry{},
		evDone:    make(chan struct{}),
	}
	w.evCond = sync.NewCond(&w.evMu)
	if store != nil {
		go w.runEventLoop()
	} else {
		close(w.evDone)
	}

	go w.watchControls(reader)

	runErr := w.run()

	w.mu.Lock()
	w.finished = true
	w.mu.Unlock()

	w.stopChild()
	w.mu.Lock()
	st := w.subagents
	w.mu.Unlock()
	if st != nil {
		sCtx, sCancel := context.WithTimeout(context.Background(), 15*time.Second)
		st.stopAndFinalSync(sCtx)
		sCancel()
	}
	if w.login != nil {
		_ = w.login.Close()
	}
	// Never leave a temporary OAuth token copy inside the persistent session cache.
	_ = os.Remove(filepath.Join(nativeDir, tokenFile))

	if runErr != nil {
		msg := w.redactError(runErr)
		if store != nil {
			fCtx, fCancel := context.WithTimeout(context.Background(), 65*time.Second)
			_ = store.finish(fCtx, map[string]string{"error": msg})
			fCancel()
		} else if titleMode {
			w.emit(map[string]any{"kind": "title", "error": msg})
		} else if spec.Action == "usage" {
			w.emit(map[string]any{"kind": "usage", "error": msg})
		} else {
			w.emit(map[string]any{"kind": "description", "error": msg})
		}
	}

	w.closeEventLoop()
	return nil
}

func (w *agyWorker) emit(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	w.outMu.Lock()
	_, _ = w.stdout.Write(raw)
	w.outMu.Unlock()
}

func (w *agyWorker) redactError(err error) string {
	detail := "Antigravity turn failed"
	if err != nil && err.Error() != "" {
		detail = err.Error()
	}
	for _, secret := range []string{w.spec.Credential, w.spec.Config.APIKey} {
		if secret != "" {
			detail = strings.ReplaceAll(detail, secret, "[redacted]")
		}
	}
	detail = secretRedactRE.ReplaceAllString(detail, "[redacted]")
	return truncateUTF8(detail, 600)
}

func (w *agyWorker) abort(err error) {
	if err == nil {
		return
	}
	w.mu.Lock()
	if w.failed == nil {
		w.failed = err
	}
	failErr := w.failed
	for id, p := range w.pending {
		delete(w.pending, id)
		select {
		case p.ch <- rpcResult{err: failErr}:
		default:
		}
	}
	w.mu.Unlock()
	if w.aborted.CompareAndSwap(false, true) {
		w.childMu.Lock()
		cmd := w.child
		w.childMu.Unlock()
		if cmd != nil {
			procgroup.Kill(cmd)
		}
	}
}

func (w *agyWorker) getFailed() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failed
}

func (w *agyWorker) runEventLoop() {
	defer close(w.evDone)
	for {
		w.evMu.Lock()
		for len(w.evQueue) == 0 && !w.evClosed {
			w.evCond.Wait()
		}
		if len(w.evQueue) == 0 && w.evClosed {
			w.evMu.Unlock()
			return
		}
		item := w.evQueue[0]
		w.evQueue = w.evQueue[1:]
		w.evInFlight = true
		w.evMu.Unlock()

		var err error
		if f := w.getFailed(); f != nil {
			err = f
		} else {
			err = w.store.event(w.ctx, item.payload, item.id)
			if err != nil {
				w.abort(err)
			}
		}

		w.evMu.Lock()
		w.evQueuedBytes -= item.bytes
		w.evInFlight = false
		w.evCond.Broadcast()
		w.evMu.Unlock()

		item.done <- err
		close(item.done)
	}
}

func (w *agyWorker) closeEventLoop() {
	if w.store == nil {
		return
	}
	w.evMu.Lock()
	w.evClosed = true
	w.evCond.Broadcast()
	w.evMu.Unlock()
	<-w.evDone
}

func (w *agyWorker) enqueueEvent(v any, id string) (<-chan error, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	n := len(raw)
	done := make(chan error, 1)
	w.evMu.Lock()
	if w.evQueuedBytes+n > maxEventQueueBytes {
		w.evMu.Unlock()
		err := errors.New("Antigravity event queue exceeded its limit")
		w.abort(err)
		done <- err
		close(done)
		return done, err
	}
	w.evQueuedBytes += n
	w.evQueue = append(w.evQueue, &queuedEvent{payload: v, id: id, bytes: n, done: done})
	w.evCond.Signal()
	w.evMu.Unlock()
	return done, nil
}

func (w *agyWorker) waitEvents() error {
	if w.store == nil {
		return nil
	}
	w.evMu.Lock()
	for len(w.evQueue) > 0 || w.evInFlight {
		w.evCond.Wait()
	}
	w.evMu.Unlock()
	return w.getFailed()
}

func (w *agyWorker) waitBackpressure() {
	if w.store == nil {
		return
	}
	w.evMu.Lock()
	for w.evQueuedBytes > eventBackpressure && (len(w.evQueue) > 0 || w.evInFlight) {
		w.evCond.Wait()
	}
	w.evMu.Unlock()
}

func (w *agyWorker) sendJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	w.childMu.Lock()
	in := w.childIn
	if in == nil {
		w.childMu.Unlock()
		return errors.New("Antigravity ACP closed")
	}
	_, err = in.Write(raw)
	w.childMu.Unlock()
	if err != nil {
		return errors.New("Antigravity ACP closed")
	}
	return nil
}

func (w *agyWorker) notify(method string, params any) {
	_ = w.sendJSON(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (w *agyWorker) reply(rawID json.RawMessage, result any) {
	_ = w.sendJSON(map[string]any{"jsonrpc": "2.0", "id": rawID, "result": result})
}

func (w *agyWorker) replyError(rawID json.RawMessage, code int, msg string) {
	_ = w.sendJSON(map[string]any{"jsonrpc": "2.0", "id": rawID, "error": map[string]any{"code": code, "message": msg}})
}

func (w *agyWorker) rpc(method string, params any, timeout time.Duration) (map[string]any, error) {
	w.mu.Lock()
	if w.failed != nil {
		err := w.failed
		w.mu.Unlock()
		return nil, err
	}
	w.nextRPCID++
	id := w.nextRPCID
	p := &pendingRPC{ch: make(chan rpcResult, 1)}
	w.pending[id] = p
	w.mu.Unlock()

	if err := w.sendJSON(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		w.mu.Lock()
		delete(w.pending, id)
		w.mu.Unlock()
		return nil, err
	}

	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case res := <-p.ch:
			return res.val, res.err
		case <-timer.C:
			w.mu.Lock()
			delete(w.pending, id)
			w.mu.Unlock()
			return nil, errors.New("ACP timed out: " + method)
		}
	}
	res := <-p.ch
	return res.val, res.err
}

func (w *agyWorker) emitCompactions(preTokensFallback int64) {
	w.mu.Lock()
	cr := w.compaction
	rec := w.recording
	w.mu.Unlock()
	if cr == nil || !rec {
		return
	}
	for _, c := range cr.poll() {
		preTokens := preTokensFallback
		if preTokens <= 0 {
			preTokens = c.inputTokens
		}
		w.mu.Lock()
		trigger := "auto"
		if w.manualCompactPending > 0 {
			w.manualCompactPending--
			trigger = "manual"
		}
		w.mu.Unlock()
		ev := map[string]any{
			"type":    "compaction",
			"stepIdx": c.stepIdx,
			"trigger": trigger,
		}
		if preTokens > 0 {
			ev["preTokens"] = preTokens
		}
		if c.summary != "" {
			ev["summary"] = c.summary
		}
		_, _ = w.enqueueEvent(ev, "")
	}
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n == float64(int64(n)) {
			return int64(n), true
		}
	case int64:
		return n, true
	case int:
		return int64(n), true
	case json.Number:
		if x, err := n.Int64(); err == nil {
			return x, true
		}
	}
	return 0, false
}

func (w *agyWorker) receive(raw []byte) {
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params map[string]any  `json:"params"`
		Result map[string]any  `json:"result"`
		Error  *struct {
			Message any `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		w.abort(err)
		return
	}
	if envelope.Method == "" {
		var id int64
		if len(envelope.ID) > 0 && json.Unmarshal(envelope.ID, &id) == nil {
			w.mu.Lock()
			p := w.pending[id]
			delete(w.pending, id)
			w.mu.Unlock()
			if p != nil {
				if envelope.Error != nil {
					msg := fmt.Sprint(envelope.Error.Message)
					p.ch <- rpcResult{err: errors.New("ACP: " + truncateUTF8(msg, 450))}
				} else {
					p.ch <- rpcResult{val: envelope.Result}
				}
			}
		}
		return
	}

	if envelope.Method == "session/update" {
		params := envelope.Params
		if params == nil {
			return
		}
		update, _ := params["update"].(map[string]any)
		updType, _ := update["sessionUpdate"].(string)
		sid, _ := params["sessionId"].(string)

		w.mu.Lock()
		rec := w.recording
		curSID := w.sessionID
		// The ACP catalog may arrive before session/new returns its ID.
		if !rec && updType == "available_commands_update" {
			w.commandCatalog, _ = update["availableCommands"].([]any)
			w.commandSession = sid
		}
		w.mu.Unlock()

		if w.titleMode {
			if rec && sid == curSID {
				if updType == "agent_message_chunk" {
					if content, _ := update["content"].(map[string]any); content != nil && content["type"] == "text" {
						if txt, _ := content["text"].(string); txt != "" {
							w.mu.Lock()
							w.titleText += txt
							tooLong := len([]rune(w.titleText)) > 8192 || len(w.titleText) > 8192
							w.mu.Unlock()
							if tooLong {
								if curSID != "" {
									w.notify("session/cancel", map[string]any{"sessionId": curSID})
								}
								w.abort(errors.New("Generated title is too long"))
							}
						}
					}
				} else if updType == "tool_call" {
					if curSID != "" {
						w.notify("session/cancel", map[string]any{"sessionId": curSID})
					}
					w.abort(errors.New("Title generation does not allow tool or approval requests"))
				}
			}
			return
		}

		if !rec && sid == curSID && updType == "usage_update" {
			if used, ok := asInt64(update["used"]); ok && used > 0 {
				w.mu.Lock()
				w.lastUsedTokens = used
				w.mu.Unlock()
			}
			return
		}

		if rec && sid == curSID {
			if updType == "usage_update" {
				w.mu.Lock()
				priorUsed := w.lastUsedTokens
				w.mu.Unlock()
				ev := map[string]any{"type": "acp"}
				for k, v := range params {
					ev[k] = v
				}
				_, _ = w.enqueueEvent(ev, "")
				w.emitCompactions(priorUsed)
				if used, ok := asInt64(update["used"]); ok && used > 0 {
					w.mu.Lock()
					w.lastUsedTokens = used
					w.mu.Unlock()
				}
				return
			}
			if updType == "tool_call" || updType == "tool_call_update" {
				toolCallID, _ := update["toolCallId"].(string)
				titleStr, _ := update["title"].(string)
				w.mu.Lock()
				st := w.subagents
				w.mu.Unlock()
				if st != nil && toolCallID != "" {
					if st.isPrefixedChildToolCall(toolCallID) {
						return
					}
					isInvoke := false
					if updType == "tool_call" {
						isInvoke = st.noteInvokeCall(toolCallID, titleStr, update["rawInput"])
					} else {
						if titleStr != "" && invokeToolNameRE.MatchString(strings.TrimSpace(titleStr)) {
							st.noteInvokeCall(toolCallID, titleStr, update["rawInput"])
						}
						isInvoke = st.isInvokeCall(toolCallID)
					}
					if !isInvoke && st.isChildToolCall(toolCallID) {
						return
					}
				}
			}
			if updType == "agent_message_chunk" || updType == "agent_thought_chunk" || updType == "tool_call" || updType == "tool_call_update" {
				w.mu.Lock()
				used := w.lastUsedTokens
				w.mu.Unlock()
				w.emitCompactions(used)
			}
			if updType == "config_option_update" {
				if opts, _ := update["configOptions"].([]any); len(opts) > 0 {
					for _, rawOpt := range opts {
						opt, _ := rawOpt.(map[string]any)
						if opt == nil {
							continue
						}
						if opt["category"] == "model" || opt["id"] == "model" {
							if cv, _ := opt["currentValue"].(string); cv != "" {
								w.mu.Lock()
								w.activeModel = cv
								w.mu.Unlock()
							}
							break
						}
					}
				}
			} else if updType == "tool_call_update" {
				statusStr, _ := update["status"].(string)
				toolCallID, _ := update["toolCallId"].(string)
				w.mu.Lock()
				mr := w.media
				st := w.subagents
				w.mu.Unlock()
				var newUpdate map[string]any
				ensureNewUpdate := func() map[string]any {
					if newUpdate == nil {
						newUpdate = map[string]any{}
						for k, v := range update {
							newUpdate[k] = v
						}
					}
					return newUpdate
				}
				if (statusStr == "completed" || statusStr == "failed") && toolCallID != "" && !hasImageContent(update["content"]) && mr != nil {
					if media := mr.forToolCall(toolCallID); len(media) > 0 {
						nu := ensureNewUpdate()
						existing, _ := update["content"].([]any)
						combined := make([]any, 0, len(existing)+len(media))
						combined = append(combined, existing...)
						for _, m := range media {
							combined = append(combined, m)
						}
						nu["content"] = combined
					}
				}
				if statusStr == "completed" && toolCallID != "" && st != nil && st.isInvokeCall(toolCallID) {
					if childNativeID, childThreadID, role, typeName, ok := st.lookupSpawnedSubagent(toolCallID); ok {
						nu := ensureNewUpdate()
						nu["subagentNativeId"] = childNativeID
						if childThreadID != "" {
							nu["subagentThreadId"] = childThreadID
						}
						if role != "" {
							nu["subagentRole"] = role
						}
						if typeName != "" {
							nu["subagentTypeName"] = typeName
						}
					}
				}
				if newUpdate != nil {
					newParams := map[string]any{}
					for k, v := range params {
						newParams[k] = v
					}
					newParams["update"] = newUpdate
					params = newParams
				}
			}
			ev := map[string]any{"type": "acp"}
			for k, v := range params {
				ev[k] = v
			}
			_, _ = w.enqueueEvent(ev, "")
		}
		return
	}

	if len(envelope.ID) == 0 || bytes.Equal(bytes.TrimSpace(envelope.ID), []byte("null")) {
		return
	}
	rawID := append(json.RawMessage(nil), envelope.ID...)

	if w.titleMode && (envelope.Method == "session/request_permission" || envelope.Method == "elicitation/create") {
		if envelope.Method == "session/request_permission" {
			w.reply(rawID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
		} else {
			w.reply(rawID, map[string]any{"action": "cancel"})
		}
		w.mu.Lock()
		curSID := w.sessionID
		w.mu.Unlock()
		if curSID != "" {
			w.notify("session/cancel", map[string]any{"sessionId": curSID})
		}
		w.abort(errors.New("Title generation does not allow tool or approval requests"))
		return
	}

	w.mu.Lock()
	rec := w.recording
	w.mu.Unlock()

	if rec && envelope.Method == "session/request_permission" {
		opts, _ := envelope.Params["options"].([]any)
		var chosen string
		for _, rawOpt := range opts {
			opt, _ := rawOpt.(map[string]any)
			if opt != nil && opt["kind"] == "allow_once" {
				chosen, _ = opt["optionId"].(string)
				break
			}
		}
		if chosen == "" {
			for _, rawOpt := range opts {
				opt, _ := rawOpt.(map[string]any)
				if opt != nil && opt["kind"] == "allow_always" {
					chosen, _ = opt["optionId"].(string)
					break
				}
			}
		}
		if chosen == "" {
			w.reply(rawID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
			w.abort(errors.New("Antigravity permission request has no allow option"))
			return
		}
		result := map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": chosen}}
		done, err := w.enqueueEvent(map[string]any{
			"type":   "permission",
			"method": envelope.Method,
			"params": envelope.Params,
			"result": result,
		}, "")
		if err != nil {
			return
		}
		go func() {
			if err := <-done; err != nil {
				return
			}
			w.mu.Lock()
			stopping := w.stopping
			w.mu.Unlock()
			if stopping {
				w.reply(rawID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
			} else {
				w.reply(rawID, result)
			}
		}()
		return
	}

	if rec && envelope.Method == "elicitation/create" {
		key := randomUUIDv4()
		w.mu.Lock()
		w.answers[key] = &pendingQuestion{rawID: rawID, method: envelope.Method, params: envelope.Params}
		w.mu.Unlock()
		_, _ = w.enqueueEvent(map[string]any{
			"type":       "question",
			"questionId": key,
			"method":     envelope.Method,
			"params":     envelope.Params,
		}, "")
		return
	}

	w.replyError(rawID, -32601, "Unsupported client operation")
}

func (w *agyWorker) consume(stdout io.Reader) {
	r := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, err := readLineBounded(r, maxACPMessageBytes)
		if err != nil {
			if err != io.EOF {
				w.abort(err)
			}
			return
		}
		if len(line) > 0 {
			w.receive(line)
		}
		w.waitBackpressure()
	}
}

func attachmentText(text string, attachments []map[string]any) string {
	var parts []string
	if text != "" {
		parts = append(parts, text)
	}
	for _, a := range attachments {
		p, _ := a["path"].(string)
		if p == "" {
			p, _ = a["absolutePath"].(string)
		}
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "\n")
}

func (w *agyWorker) sendPrompt(text string, attachments []map[string]any) (map[string]any, error) {
	full := attachmentText(text, attachments)
	if manualCompactRE.MatchString(strings.TrimSpace(full)) {
		w.mu.Lock()
		w.manualCompactPending++
		w.mu.Unlock()
	}
	w.mu.Lock()
	sid := w.sessionID
	w.mu.Unlock()
	return w.rpc("session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": full}},
	}, 0)
}

func (w *agyWorker) handleControl(b map[string]any) (map[string]any, error) {
	ctrl, _ := b["control"].(string)
	if ctrl == "interrupt" {
		w.mu.Lock()
		w.stopping = true
		sid := w.sessionID
		fin := w.finished
		pendingAnswers := make([]*pendingQuestion, 0, len(w.answers))
		for k, q := range w.answers {
			pendingAnswers = append(pendingAnswers, q)
			delete(w.answers, k)
		}
		w.mu.Unlock()
		if sid != "" && !fin {
			w.notify("session/cancel", map[string]any{"sessionId": sid})
		}
		for _, q := range pendingAnswers {
			if q.method == "session/request_permission" {
				w.reply(q.rawID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
			} else {
				w.reply(q.rawID, map[string]any{"action": "cancel"})
			}
		}
		w.childMu.Lock()
		hasChild := w.child != nil
		w.childMu.Unlock()
		if hasChild && !fin {
			go func() {
				timer := time.NewTimer(8 * time.Second)
				defer timer.Stop()
				select {
				case <-timer.C:
					w.mu.Lock()
					done := w.finished
					w.mu.Unlock()
					if !done {
						w.abort(errors.New("Antigravity did not acknowledge cancellation"))
					}
				case <-w.ctx.Done():
				}
			}()
		}
		return map[string]any{"accepted": true}, nil
	}

	w.mu.Lock()
	canAccept := w.recording && !w.finished && !w.stopping
	w.mu.Unlock()
	if !canAccept {
		return nil, errors.New("Antigravity turn is not accepting input")
	}

	if ctrl == "answer" {
		qid, _ := b["questionId"].(string)
		w.mu.Lock()
		q := w.answers[qid]
		if q != nil {
			delete(w.answers, qid)
		}
		w.mu.Unlock()
		if q == nil {
			return nil, errors.New("Question is no longer pending")
		}
		data, _ := b["answers"].(map[string]any)
		if data == nil {
			data = map[string]any{}
		}
		var result map[string]any
		if q.method == "session/request_permission" {
			var chosen string
			for _, v := range data {
				if arr, ok := v.([]any); ok && len(arr) > 0 {
					chosen, _ = arr[0].(string)
				} else {
					chosen, _ = v.(string)
				}
				break
			}
			var optionID string
			if opts, _ := q.params["options"].([]any); len(opts) > 0 {
				for _, rawOpt := range opts {
					opt, _ := rawOpt.(map[string]any)
					if opt != nil && (opt["optionId"] == chosen || opt["name"] == chosen) {
						optionID, _ = opt["optionId"].(string)
						break
					}
				}
			}
			if optionID == "" {
				return nil, errors.New("Choose one of the permission options")
			}
			result = map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": optionID}}
		} else {
			result = map[string]any{"action": "accept", "content": data}
		}
		done, err := w.enqueueEvent(map[string]any{
			"type":       "answer",
			"questionId": qid,
			"answers":    data,
		}, qid)
		if err != nil {
			return nil, err
		}
		if err := <-done; err != nil {
			return nil, err
		}
		w.reply(q.rawID, result)
		return map[string]any{"accepted": true}, nil
	}

	if ctrl == "steer" {
		reqID, _ := b["requestId"].(string)
		text, _ := b["text"].(string)
		if reqID == "" || text == "" {
			return nil, errors.New("Invalid additional input")
		}
		var attachments []map[string]any
		if rawAtt, ok := b["attachments"].([]any); ok {
			for _, item := range rawAtt {
				if m, ok := item.(map[string]any); ok {
					attachments = append(attachments, m)
				}
			}
		}
		sigBytes, _ := json.Marshal([]any{text, attachments})
		signature := string(sigBytes)

		w.mu.Lock()
		if prior := w.steers[reqID]; prior != nil {
			w.mu.Unlock()
			if prior.signature != signature {
				return nil, errors.New("Additional input ID conflict")
			}
			<-prior.done
			return prior.result, prior.err
		}
		entry := &steerEntry{signature: signature, done: make(chan struct{})}
		w.steers[reqID] = entry
		w.extraWG.Add(1)
		w.mu.Unlock()

		go func() {
			defer w.extraWG.Done()
			ackSent := false
			failSteer := func(e error) {
				if !ackSent {
					entry.err = e
					close(entry.done)
					ackSent = true
				}
				w.abort(e)
			}
			evDone, err := w.enqueueEvent(map[string]any{
				"type":        "user",
				"text":        text,
				"attachments": b["attachments"],
				"steer":       true,
			}, reqID)
			if err != nil {
				failSteer(err)
				return
			}
			if err := <-evDone; err != nil {
				failSteer(err)
				return
			}
			respCh := make(chan rpcResult, 1)
			go func() {
				res, err := w.sendPrompt(text, attachments)
				if err != nil {
					w.abort(err)
				}
				respCh <- rpcResult{val: res, err: err}
			}()
			ackDone, err := w.enqueueEvent(map[string]any{"type": "steer_ack", "requestId": reqID}, "")
			if err != nil {
				failSteer(err)
				return
			}
			if err := <-ackDone; err != nil {
				failSteer(err)
				return
			}
			entry.result = map[string]any{"accepted": true, "turnId": w.spec.Turn}
			close(entry.done)
			ackSent = true

			res := <-respCh
			if res.err != nil {
				return
			}
			if res.val != nil {
				w.mu.Lock()
				model := w.activeModel
				w.mu.Unlock()
				ev := map[string]any{
					"type":      "result",
					"steer":     true,
					"requestId": reqID,
					"result":    res.val,
				}
				if model != "" {
					ev["model"] = model
				}
				d, err := w.enqueueEvent(ev, "")
				if err == nil {
					<-d
				}
			}
		}()
		<-entry.done
		return entry.result, entry.err
	}

	return nil, errors.New("Unknown Antigravity control")
}

func (w *agyWorker) watchControls(reader *bufio.Reader) {
	for {
		line, err := readLineBounded(reader, 16*1024*1024)
		if err != nil {
			w.mu.Lock()
			fin := w.finished
			w.mu.Unlock()
			if !fin {
				w.abort(errors.New("Mira worker control disconnected"))
			}
			return
		}
		if len(line) == 0 {
			continue
		}
		var b map[string]any
		if json.Unmarshal(line, &b) != nil {
			continue
		}
		go func(msg map[string]any) {
			id, _ := msg["id"].(string)
			res, err := w.handleControl(msg)
			if id == "" {
				return
			}
			if err != nil {
				w.emit(map[string]any{"id": id, "error": err.Error()})
				return
			}
			out := map[string]any{"id": id}
			for k, v := range res {
				out[k] = v
			}
			w.emit(out)
		}(b)
	}
}

func (w *agyWorker) stopChild() {
	w.childMu.Lock()
	cmd := w.child
	in := w.childIn
	done := w.childDone
	exited := w.childExit
	w.childIn = nil
	w.childMu.Unlock()
	if cmd == nil || exited {
		return
	}
	if in != nil {
		_ = in.Close()
	}
	select {
	case <-done:
		return
	case <-time.After(4500 * time.Millisecond):
	}
	procgroup.Kill(cmd)
	select {
	case <-done:
	case <-time.After(2500 * time.Millisecond):
	}
}

func findConfigOptions(raw any) (modelOpt, effortOpt map[string]any) {
	rawOpts, _ := raw.([]any)
	for _, item := range rawOpts {
		opt, _ := item.(map[string]any)
		if opt == nil {
			continue
		}
		cat, _ := opt["category"].(string)
		oid, _ := opt["id"].(string)
		if modelOpt == nil && (cat == "model" || oid == "model") {
			modelOpt = opt
		}
		if effortOpt == nil && (cat == "thought_level" || effortNameRE.MatchString(oid)) {
			effortOpt = opt
		}
	}
	return modelOpt, effortOpt
}

func effortValues(opt map[string]any) []string {
	levels := []string{}
	for _, x := range scalarOptions(opt) {
		if v, _ := x["value"].(string); v != "" {
			levels = append(levels, v)
		}
	}
	return levels
}

func splitVariantModel(model string, modelOpt map[string]any) (string, string) {
	if model == "" || modelOpt == nil {
		return "", ""
	}
	offered := map[string]bool{}
	for _, o := range scalarOptions(modelOpt) {
		if v, _ := o["value"].(string); v != "" {
			offered[v] = true
		}
	}
	if offered[model] {
		return "", ""
	}
	match := effortStripRE.FindStringSubmatch(model)
	if len(match) != 2 {
		return "", ""
	}
	base := model[:len(model)-len(match[0])]
	if !offered[base] {
		return "", ""
	}
	return base, strings.ToLower(match[1])
}

func variantEffortsFromAvailable(session map[string]any, baseIDs map[string]bool) (map[string][]string, bool) {
	modelsObj, _ := session["models"].(map[string]any)
	if modelsObj == nil {
		return nil, false
	}
	avail, _ := modelsObj["availableModels"].([]any)
	if len(avail) == 0 {
		return nil, false
	}
	found := map[string]map[string]bool{}
	anyVariant := false
	for _, item := range avail {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		mid, _ := m["modelId"].(string)
		if mid == "" || baseIDs[mid] {
			continue
		}
		match := effortStripRE.FindStringSubmatch(mid)
		if len(match) != 2 {
			continue
		}
		base := mid[:len(mid)-len(match[0])]
		if !baseIDs[base] {
			continue
		}
		if found[base] == nil {
			found[base] = map[string]bool{}
		}
		found[base][strings.ToLower(match[1])] = true
		anyVariant = true
	}
	if !anyVariant {
		return nil, false
	}
	order := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	out := make(map[string][]string, len(found))
	for base, set := range found {
		levels := make([]string, 0, len(set))
		for _, lv := range order {
			if set[lv] {
				levels = append(levels, lv)
			}
		}
		out[base] = levels
	}
	return out, true
}

func scalarOptions(opt map[string]any) []map[string]any {
	if opt == nil {
		return nil
	}
	rawOpts, _ := opt["options"].([]any)
	var out []map[string]any
	for _, item := range rawOpts {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		if sub, ok := m["options"].([]any); ok {
			for _, s := range sub {
				if sm, ok := s.(map[string]any); ok {
					out = append(out, sm)
				}
			}
		} else {
			out = append(out, m)
		}
	}
	return out
}

func pickTitleModel(session, modelOpt map[string]any, requested string) string {
	var values []string
	if modelOpt != nil {
		for _, o := range scalarOptions(modelOpt) {
			if v, _ := o["value"].(string); v != "" {
				values = append(values, v)
			}
		}
	} else if models, _ := session["models"].(map[string]any); models != nil {
		if avail, _ := models["availableModels"].([]any); len(avail) > 0 {
			for _, raw := range avail {
				if m, _ := raw.(map[string]any); m != nil {
					if v, _ := m["modelId"].(string); v != "" {
						values = append(values, v)
					}
				}
			}
		}
	}
	contains := func(target string) bool {
		for _, v := range values {
			if v == target {
				return true
			}
		}
		return false
	}
	if requested != "" {
		if len(values) == 0 || contains(requested) {
			return requested
		}
		stripped := effortStripRE.ReplaceAllString(requested, "")
		if contains(stripped) {
			return stripped
		}
		return requested
	}
	for _, re := range titlePreferred {
		for _, v := range values {
			if re.MatchString(v) {
				return v
			}
		}
	}
	return ""
}

// AGY 1.5.25 uses bash -c for Linux run_command. Keep AGY's own
// credential-user-scope under private XDG_CONFIG_HOME even with --gemini-dir.
// Pass paths as data, never as shell source, and restore unset vs empty.
const toolBashInit = `unset BASH_ENV XDG_CONFIG_HOME MIRA_AGY_BASH_INIT
if [[ -v MIRA_AGY_XDG_CONFIG_HOME ]]; then
    export XDG_CONFIG_HOME="$MIRA_AGY_XDG_CONFIG_HOME"
    unset MIRA_AGY_XDG_CONFIG_HOME
fi
if [[ -v MIRA_AGY_BASH_ENV ]]; then
    export BASH_ENV="$MIRA_AGY_BASH_ENV"
    unset MIRA_AGY_BASH_ENV
    if [[ -n "$BASH_ENV" && -f "$BASH_ENV" ]]; then
        # Bash reads a relative BASH_ENV from cwd, without a PATH search.
        if [[ "$BASH_ENV" == /* ]]; then
            builtin source -- "$BASH_ENV"
        else
            builtin source -- "./$BASH_ENV"
        fi
    fi
fi
`

func (w *agyWorker) buildChildEnv(bashInit string) []string {
	envMap := map[string]string{}
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || workerEnvStripRE.MatchString(k) {
			continue
		}
		envMap[k] = v
	}
	for key, value := range w.spec.EgressEnv {
		envMap[key] = value
	}
	envMap[disableAutoUpdate] = "true"
	envMap["AGY_CLI_FORCE_FILE_TOKEN_STORAGE"] = "1"
	if bashInit == "" {
		envMap["HOME"] = w.home
		envMap["USERPROFILE"] = w.home
		envMap["APPDATA"] = filepath.Join(w.home, "config")
		envMap["LOCALAPPDATA"] = filepath.Join(w.home, "local")
		envMap["XDG_DATA_HOME"] = filepath.Join(w.home, "data")
		envMap["XDG_CACHE_HOME"] = filepath.Join(w.home, "cache")
	} else {
		for _, key := range []string{"XDG_CONFIG_HOME", "BASH_ENV"} {
			if value, ok := envMap[key]; ok {
				envMap["MIRA_AGY_"+key] = value
			}
		}
		// Bash expands BASH_ENV. A single variable reference prevents shell
		// syntax in the installation path from being interpreted.
		envMap["MIRA_AGY_BASH_INIT"] = bashInit
		envMap["BASH_ENV"] = "$MIRA_AGY_BASH_INIT"
	}
	envMap["XDG_CONFIG_HOME"] = filepath.Join(w.home, "config")
	if w.spec.Config.AuthType == "api_key" {
		envMap["GEMINI_API_KEY"] = w.spec.Config.APIKey
		if w.spec.Config.BaseURL != "" {
			envMap["GOOGLE_GEMINI_BASE_URL"] = w.spec.Config.BaseURL
		}
	}
	out := make([]string, 0, len(envMap))
	for k, v := range envMap {
		out = append(out, k+"="+v)
	}
	return out
}

func (w *agyWorker) acpCommand() (*exec.Cmd, error) {
	args := []string{"acp", "--disable-telemetry"}
	var bashInit string
	if w.spec.Action == "start" && runtime.GOOS == "linux" {
		args = append(args, "--gemini-dir", filepath.Dir(w.nativeDir))
		bashInit = filepath.Join(w.home, "tool-env.bash")
		if err := atomicReplaceFile(bashInit, []byte(toolBashInit)); err != nil {
			return nil, err
		}
	}
	cmd := exec.Command(w.spec.Binary, args...)
	cmd.Dir = w.cwd
	cmd.Env = append(w.buildChildEnv(bashInit), "MIRA_CONVERSATION_ID="+w.spec.Session)
	return cmd, nil
}

func (w *agyWorker) run() error {
	if err := os.MkdirAll(w.nativeDir, 0o700); err != nil {
		return err
	}
	if w.titleMode {
		if err := os.MkdirAll(w.cwd, 0o700); err != nil {
			return err
		}
	}
	if w.spec.Config.AuthType == "google" {
		lg, err := newGoogleLoginSync(w.spec.Profile, w.nativeDir)
		if err != nil {
			return err
		}
		w.login = lg
	} else {
		_ = os.Remove(filepath.Join(w.nativeDir, tokenFile))
	}

	settings := map[string]any{"trustedWorkspaces": []string{w.cwd}}
	if w.spec.Config.AuthType == "api_key" {
		settings["modelProvider"] = "gemini"
	}
	if w.titleMode {
		settings["permissions"] = map[string]any{
			"deny": []string{
				"command(*)",
				"read_file(*)",
				"write_file(*)",
				"read_url(*)",
				"execute_url(*)",
				"download_url(*)",
				"mcp(*)",
			},
		}
	}
	settingsRaw, _ := json.Marshal(settings)
	if err := os.WriteFile(filepath.Join(w.nativeDir, "settings.json"), settingsRaw, 0o600); err != nil {
		return err
	}
	geminiMD := w.spec.Instructions
	if w.titleMode {
		geminiMD = "You write short conversation titles. Reply with ONLY the requested JSON object and nothing else. Do not call any tools or read any files.\n"
	}
	if err := os.WriteFile(filepath.Join(w.home, ".gemini", "GEMINI.md"), []byte(geminiMD), 0o600); err != nil {
		return err
	}

	network := accountegress.New(w.spec.IdentityDir)
	// The usage CLI (including refresh before an ACP turn) has no --gemini-dir.
	env := w.buildChildEnv("")
	if w.login != nil {
		refreshed, err := w.login.RefreshExpired(w.ctx, func() (any, error) {
			u, uErr := readPlanUsage(w.ctx, w.spec.Binary, env, w.cwd, network, w.spec.AccountID)
			if uErr != nil {
				if w.spec.Action == "usage" {
					return nil, uErr
				}
				return nil, nil
			}
			return u, nil
		})
		if err != nil {
			return err
		}
		if w.spec.Action == "usage" {
			var usage planUsageResult
			if u, ok := refreshed.(planUsageResult); ok {
				usage = u
			} else {
				var uErr error
				usage, uErr = readPlanUsage(w.ctx, w.spec.Binary, env, w.cwd, network, w.spec.AccountID)
				if uErr != nil {
					return uErr
				}
			}
			if err := w.login.Sync(); err != nil {
				return err
			}
			w.emit(map[string]any{"kind": "usage", "available": usage.Available, "windows": usage.Windows})
			return nil
		}
	} else if w.spec.Action == "usage" {
		usage, err := readPlanUsage(w.ctx, w.spec.Binary, env, w.cwd, network, w.spec.AccountID)
		if err != nil {
			return err
		}
		w.emit(map[string]any{"kind": "usage", "available": usage.Available, "windows": usage.Windows})
		return nil
	}

	w.mu.Lock()
	stopping := w.stopping
	w.mu.Unlock()
	if stopping {
		return errors.New("Turn cancelled before sampling")
	}

	var base *restoredCheckpoint
	if w.store != nil {
		var err error
		base, err = restoreCheckpoint(w.ctx, w.store, w.nativeDir, Version, w.spec.Dir, w.spec.CacheEnabled)
		if err != nil {
			return err
		}
	}

	cmd, err := w.acpCommand()
	if err != nil {
		return err
	}
	procgroup.Configure(cmd)
	childIn, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	childOut, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	releaseGuard, err := network.BindCommand(w.spec.AccountID, cmd, nil)
	if err != nil {
		return err
	}
	defer releaseGuard()
	if err := cmd.Start(); err != nil {
		return err
	}
	guard, err := procgroup.Guard(cmd)
	if err != nil {
		procgroup.Kill(cmd)
		_ = cmd.Wait()
		return err
	}
	defer guard()

	childDone := make(chan struct{})
	outputDone := make(chan struct{})
	w.childMu.Lock()
	w.child = cmd
	w.childIn = childIn
	w.childDone = childDone
	w.childMu.Unlock()

	// Drain childOut completely before calling cmd.Wait, since Wait closes the
	// stdout pipe as soon as the child exits and would race with consume().
	go func() {
		defer close(childDone)
		w.consume(childOut)
		close(outputDone)
		_ = cmd.Wait()
		w.childMu.Lock()
		w.childExit = true
		w.childIn = nil
		w.childMu.Unlock()
		w.mu.Lock()
		for id, p := range w.pending {
			delete(w.pending, id)
			select {
			case p.ch <- rpcResult{err: errors.New("Antigravity ACP exited")}:
			default:
			}
		}
		w.mu.Unlock()
	}()

	handshake, err := w.rpc("initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{"elicitation": map[string]any{"form": map[string]any{}}},
		"clientInfo":         map[string]any{"name": "Mira", "version": "1"},
	}, 30*time.Second)
	if err != nil {
		return err
	}
	protoVer, _ := asInt64(handshake["protocolVersion"])
	agentInfo, _ := handshake["agentInfo"].(map[string]any)
	agentVer, _ := agentInfo["version"].(string)
	if protoVer != 1 || agentVer != Version {
		return errors.New("Incompatible Antigravity ACP runtime")
	}
	if w.spec.Config.AuthType == "api_key" {
		if _, err := w.rpc("authenticate", map[string]any{"methodId": "gemini-api-key"}, 30*time.Second); err != nil {
			return err
		}
	}

	sessionParams := map[string]any{"cwd": w.cwd, "mcpServers": []any{}}
	var session map[string]any
	if base != nil {
		method := "session/load"
		if base.Fork {
			method = "session/fork"
		}
		sessionParams["sessionId"] = base.NativeID
		session, err = w.rpc(method, sessionParams, 30*time.Second)
	} else {
		session, err = w.rpc("session/new", sessionParams, 30*time.Second)
	}
	if err != nil {
		return err
	}
	sid, _ := session["sessionId"].(string)
	if sid == "" && base != nil && !base.Fork {
		sid = base.NativeID
	}
	if sid == "" || (base != nil && !base.Fork && sid != base.NativeID) {
		return errors.New("Unexpected native Antigravity session ID")
	}
	w.mu.Lock()
	w.sessionID = sid
	w.mu.Unlock()

	modelOpt, effortOpt := findConfigOptions(session["configOptions"])

	sessionCurrentModel := ""
	if modelOpt != nil {
		sessionCurrentModel, _ = modelOpt["currentValue"].(string)
	}
	if sessionCurrentModel == "" {
		if modelsObj, _ := session["models"].(map[string]any); modelsObj != nil {
			sessionCurrentModel, _ = modelsObj["currentModelId"].(string)
		}
	}

	if w.titleMode {
		chosen := pickTitleModel(session, modelOpt, w.spec.Model)
		if chosen != "" && chosen != sessionCurrentModel {
			var setErr error
			if modelOpt != nil {
				var res map[string]any
				res, setErr = w.rpc("session/set_config_option", map[string]any{"sessionId": sid, "configId": modelOpt["id"], "value": chosen}, 30*time.Second)
				if setErr == nil {
					if rawOpts, _ := res["configOptions"].([]any); len(rawOpts) > 0 {
						nextModel, nextEffort := findConfigOptions(rawOpts)
						if nextModel != nil {
							modelOpt = nextModel
						}
						effortOpt = nextEffort
					}
				}
			} else {
				_, setErr = w.rpc("session/set_model", map[string]any{"sessionId": sid, "modelId": chosen}, 30*time.Second)
			}
			if setErr != nil && w.spec.Model != "" {
				return setErr
			}
		}
		if effortOpt != nil {
			for _, o := range scalarOptions(effortOpt) {
				if o["value"] == "low" {
					_, _ = w.rpc("session/set_config_option", map[string]any{"sessionId": sid, "configId": effortOpt["id"], "value": "low"}, 30*time.Second)
					break
				}
			}
		}
		w.mu.Lock()
		w.recording = true
		w.mu.Unlock()
		if _, err := w.rpc("session/prompt", map[string]any{
			"sessionId": sid,
			"prompt":    []map[string]any{{"type": "text", "text": w.spec.Prompt}},
		}, 0); err != nil {
			return err
		}
		w.mu.Lock()
		w.finished = true
		w.mu.Unlock()
		w.stopChild()
		<-outputDone
		if err := w.getFailed(); err != nil {
			return err
		}
		if w.login != nil {
			_ = w.login.Sync()
		}
		w.mu.Lock()
		titleOut := truncateUTF8(w.titleText, 8192)
		w.mu.Unlock()
		w.emit(map[string]any{"kind": "title", "text": titleOut})
		return nil
	}

	if w.store == nil {
		initialEfforts := effortValues(effortOpt)
		defaultEffort := ""
		if effortOpt != nil {
			defaultEffort, _ = effortOpt["currentValue"].(string)
		}
		var models []map[string]any
		if baseModels := scalarOptions(modelOpt); len(baseModels) > 0 {
			baseIDs := make(map[string]bool, len(baseModels))
			for _, m := range baseModels {
				if mid, _ := m["value"].(string); mid != "" {
					baseIDs[mid] = true
				}
			}
			variantEfforts, hasVariants := variantEffortsFromAvailable(session, baseIDs)
			models = make([]map[string]any, 0, len(baseModels))
			for _, m := range baseModels {
				mid, _ := m["value"].(string)
				if mid == "" {
					continue
				}
				dn, _ := m["name"].(string)
				if dn == "" {
					dn = mid
				}
				levels := []string{}
				modelDefaultEffort := ""
				if mid == sessionCurrentModel {
					levels = initialEfforts
					modelDefaultEffort = defaultEffort
				} else {
					res, err := w.rpc("session/set_config_option", map[string]any{"sessionId": sid, "configId": modelOpt["id"], "value": mid}, 10*time.Second)
					if err == nil {
						if rawOpts, _ := res["configOptions"].([]any); len(rawOpts) > 0 {
							_, nextEffort := findConfigOptions(rawOpts)
							levels = effortValues(nextEffort)
							if nextEffort != nil {
								modelDefaultEffort, _ = nextEffort["currentValue"].(string)
							}
						} else if hasVariants {
							if v := variantEfforts[mid]; len(v) > 0 {
								levels = v
							}
						} else {
							levels = initialEfforts
						}
					} else if hasVariants {
						if v := variantEfforts[mid]; len(v) > 0 {
							levels = v
						}
					} else {
						levels = initialEfforts
					}
				}
				entry := map[string]any{
					"id":                    mid,
					"displayName":           dn,
					"supportsEffort":        len(levels) > 0,
					"supportedEffortLevels": levels,
				}
				if modelDefaultEffort != "" && len(levels) > 0 {
					entry["defaultEffort"] = modelDefaultEffort
				}
				models = append(models, entry)
			}
		} else {
			var rawModels []map[string]any
			if modelsObj, _ := session["models"].(map[string]any); modelsObj != nil {
				if avail, _ := modelsObj["availableModels"].([]any); len(avail) > 0 {
					for _, item := range avail {
						if m, ok := item.(map[string]any); ok {
							rawModels = append(rawModels, m)
						}
					}
				}
			}
			models = make([]map[string]any, 0, len(rawModels))
			for _, m := range rawModels {
				mid, _ := m["modelId"].(string)
				if mid == "" {
					mid, _ = m["value"].(string)
				}
				dn, _ := m["name"].(string)
				if dn == "" {
					dn = mid
				}
				entry := map[string]any{
					"id":                    mid,
					"displayName":           dn,
					"supportsEffort":        len(initialEfforts) > 0,
					"supportedEffortLevels": initialEfforts,
				}
				if defaultEffort != "" && len(initialEfforts) > 0 {
					entry["defaultEffort"] = defaultEffort
				}
				models = append(models, entry)
			}
		}
		desc := map[string]any{
			"kind":         "description",
			"models":       models,
			"defaultModel": sessionCurrentModel,
		}
		if defaultEffort != "" {
			desc["defaultEffort"] = defaultEffort
		}
		w.mu.Lock()
		if w.commandSession == sid {
			desc["commands"] = w.commandCatalog
		}
		w.mu.Unlock()
		w.emit(desc)
		return nil
	}

	model := w.spec.Model
	if model == "" {
		model = w.spec.Config.Model
	}
	effort := w.spec.Effort
	targetModel := model
	if baseModel, inferredEffort := splitVariantModel(model, modelOpt); baseModel != "" {
		targetModel = baseModel
		if effort == "" {
			effort = inferredEffort
		}
	}
	activeModel := sessionCurrentModel
	if targetModel != "" && targetModel != sessionCurrentModel {
		if modelOpt != nil {
			res, err := w.rpc("session/set_config_option", map[string]any{"sessionId": sid, "configId": modelOpt["id"], "value": targetModel}, 30*time.Second)
			if err != nil {
				return err
			}
			if rawOpts, _ := res["configOptions"].([]any); len(rawOpts) > 0 {
				nextModel, nextEffort := findConfigOptions(rawOpts)
				if nextModel != nil {
					modelOpt = nextModel
				}
				effortOpt = nextEffort
			}
			if cv, _ := modelOpt["currentValue"].(string); cv != "" {
				activeModel = cv
			} else {
				activeModel = targetModel
			}
		} else {
			if _, err := w.rpc("session/set_model", map[string]any{"sessionId": sid, "modelId": targetModel}, 30*time.Second); err != nil {
				return err
			}
			activeModel = targetModel
		}
	}
	if activeModel == "" && targetModel != "" {
		activeModel = targetModel
	}
	if effort != "" && effortOpt != nil {
		if _, err := w.rpc("session/set_config_option", map[string]any{"sessionId": sid, "configId": effortOpt["id"], "value": effort}, 30*time.Second); err != nil {
			return err
		}
	}

	mr := newMediaReader(w.nativeDir, sid)
	cr := newCompactionReader(w.nativeDir, sid)
	st := newSubagentTracker(w.nativeDir, w.spec.Session, sid, w.store)
	primedTokens := cr.prime()
	w.mu.Lock()
	w.activeModel = activeModel
	w.media = mr
	w.compaction = cr
	w.subagents = st
	if primedTokens > 0 && w.lastUsedTokens == 0 {
		w.lastUsedTokens = primedTokens
	}
	w.recording = true
	stoppedNow := w.stopping
	w.mu.Unlock()
	st.start(w.ctx)
	if stoppedNow {
		return errors.New("Turn cancelled before sampling")
	}

	primaryPrompt, err := w.sendPrompt(w.spec.Text, w.spec.Attachments)
	if err != nil {
		return err
	}
	w.extraWG.Wait()

	w.mu.Lock()
	finalTokens := w.lastUsedTokens
	w.mu.Unlock()
	w.emitCompactions(finalTokens)

	w.mu.Lock()
	w.finished = true
	finalModel := w.activeModel
	wasStopping := w.stopping
	w.mu.Unlock()

	if err := w.waitEvents(); err != nil {
		return err
	}
	resEv := map[string]any{"type": "result", "result": primaryPrompt}
	if finalModel != "" {
		resEv["model"] = finalModel
	}
	if done, err := w.enqueueEvent(resEv, ""); err != nil {
		return err
	} else if err := <-done; err != nil {
		return err
	}

	w.stopChild()
	<-outputDone
	if err := w.waitEvents(); err != nil {
		return err
	}
	st.stopAndFinalSync(w.ctx)
	if w.login != nil {
		_ = w.login.Sync()
	}

	if base != nil && base.Fork && base.NativeID != "" && base.NativeID != sid {
		for _, rel := range []string{
			"conversations/" + base.NativeID + ".db",
			"conversations/" + base.NativeID + ".db-wal",
			"conversations/" + base.NativeID + ".db-shm",
			"annotations/" + base.NativeID + ".pbtxt",
			"brain/" + base.NativeID,
		} {
			_ = removeAllForce(filepath.Join(w.nativeDir, filepath.FromSlash(rel)))
		}
	}

	stopReason, _ := primaryPrompt["stopReason"].(string)
	interrupted := wasStopping || stopReason == "cancelled"
	checkpoint, err := saveCheckpoint(w.ctx, w.store, w.nativeDir, w.spec.Dir, sid, Version, interrupted, base)
	if err != nil {
		return err
	}
	if err := w.store.finish(w.ctx, checkpoint); err != nil {
		return err
	}
	if w.spec.CacheEnabled && w.spec.Dir != "" && w.spec.Turn != "" {
		_ = writeCacheMetaFile(w.spec.Dir, sessionCacheMeta{
			Version:        1,
			SessionID:      w.spec.Session,
			TurnID:         w.spec.Turn,
			NativeID:       sid,
			RuntimeVersion: Version,
			Format:         checkpoint.Format,
			ManifestHash:   checkpoint.Hash,
			ContentSHA256:  checkpoint.ContentSHA256,
			UpdatedAt:      time.Now().UTC().Format(time.RFC3339Nano),
		})
	}
	return nil
}
