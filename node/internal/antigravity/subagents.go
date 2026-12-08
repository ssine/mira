//go:build !android

package antigravity

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxSubagentLineBytes  = 4 * 1024 * 1024
	maxSubagentBatchBytes = 4 * 1024 * 1024
	maxSubagentBatchEvts  = 150
	maxSubagentBatchSubs  = 32
)

var (
	subagentConvIDRE = regexp.MustCompile(`"conversationId"\s*:\s*"(` + agyUUIDPattern + `)"`)
	subagentSenderRE = regexp.MustCompile(`sender=(` + agyUUIDPattern + `)`)
	subagentUUIDRE   = regexp.MustCompile(`^` + agyUUIDPattern + `$`)
	invokeToolNameRE = regexp.MustCompile(`(?i)^(?:run\s+)?invoke_subagent$`)
)

// subagentThreadID matches miraserver.agySubagentThreadID byte-for-byte.
func subagentThreadID(sessionID, nativeID string) string {
	if sessionID == "" || nativeID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("mira-agy-subagent-v1:" + strings.ToLower(sessionID) + ":" + strings.ToLower(nativeID)))
	sum[6] = (sum[6] & 0x0f) | 0x50
	sum[8] = (sum[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

type subagentMeta struct {
	parentNativeID string
	role           string
	typeName       string
	invokeCallID   string
}

type invokeCallHint struct {
	role     string
	typeName string
}

type subagentSyncEvent struct {
	StepIndex int64           `json:"stepIndex"`
	Status    string          `json:"status"`
	CreatedAt string          `json:"createdAt,omitempty"`
	Payload   json.RawMessage `json:"payload"`
}

type subagentSyncItem struct {
	NativeID       string              `json:"nativeId"`
	ParentNativeID string              `json:"parentNativeId,omitempty"`
	Role           string              `json:"role,omitempty"`
	TypeName       string              `json:"typeName,omitempty"`
	Model          string              `json:"model,omitempty"`
	Status         string              `json:"status"`
	StartedAt      string              `json:"startedAt,omitempty"`
	UpdatedAt      string              `json:"updatedAt,omitempty"`
	Events         []subagentSyncEvent `json:"events,omitempty"`
}

type subagentSyncBatch struct {
	RootNativeID string             `json:"rootNativeId"`
	Subagents    []subagentSyncItem `json:"subagents"`
}

type subagentTracker struct {
	mu           sync.Mutex
	scanMu       sync.Mutex
	nativeDir    string
	sessionID    string
	rootNativeID string
	store        *agyStoreClient

	sawInvoke     bool
	unsupported   bool
	dbScanFrom    map[string]int64
	parentCalls   map[string]bool
	invokeCalls   map[string]bool
	childCalls    map[string]string
	callToChild   map[string]string
	invokeHints   map[string]invokeCallHint
	metaByChild   map[string]*subagentMeta
	sentStepHash  map[string]map[int64]string
	sentMetaHash  map[string]string
	syncWake      chan struct{}
	stopCh        chan struct{}
	doneCh        chan struct{}
	startedLoop   bool
}

func newSubagentTracker(nativeDir, sessionID, rootNativeID string, store *agyStoreClient) *subagentTracker {
	return &subagentTracker{
		nativeDir:    nativeDir,
		sessionID:    sessionID,
		rootNativeID: rootNativeID,
		store:        store,
		dbScanFrom:   map[string]int64{},
		parentCalls:  map[string]bool{},
		invokeCalls:  map[string]bool{},
		childCalls:   map[string]string{},
		callToChild:  map[string]string{},
		invokeHints:  map[string]invokeCallHint{},
		metaByChild:  map[string]*subagentMeta{},
		sentStepHash: map[string]map[int64]string{},
		sentMetaHash: map[string]string{},
		syncWake:     make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
		doneCh:       make(chan struct{}),
	}
}

func (t *subagentTracker) start(ctx context.Context) {
	t.mu.Lock()
	if t.startedLoop || t.store == nil {
		if !t.startedLoop {
			t.startedLoop = true
			close(t.doneCh)
		}
		t.mu.Unlock()
		return
	}
	t.startedLoop = true
	t.mu.Unlock()
	go func() {
		defer close(t.doneCh)
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-t.stopCh:
				return
			case <-ctx.Done():
				return
			case <-t.syncWake:
				t.Sync(ctx, false)
			case <-ticker.C:
				t.Sync(ctx, false)
			}
		}
	}()
}

func (t *subagentTracker) stopAndFinalSync(ctx context.Context) {
	t.mu.Lock()
	started := t.startedLoop
	t.mu.Unlock()
	if started {
		select {
		case <-t.stopCh:
		default:
			close(t.stopCh)
		}
		<-t.doneCh
	}
	t.Sync(ctx, true)
}

func (t *subagentTracker) triggerSync() {
	select {
	case t.syncWake <- struct{}{}:
	default:
	}
}

func (t *subagentTracker) noteInvokeCall(toolCallID, title string, rawInput any) bool {
	if !invokeToolNameRE.MatchString(strings.TrimSpace(title)) {
		return false
	}
	hint := parseInvokeHint(rawInput)
	t.mu.Lock()
	t.sawInvoke = true
	if toolCallID != "" {
		t.parentCalls[toolCallID] = true
		t.invokeCalls[toolCallID] = true
		if hint.role != "" || hint.typeName != "" {
			t.invokeHints[toolCallID] = hint
		}
	}
	t.mu.Unlock()
	t.triggerSync()
	return true
}

func (t *subagentTracker) isInvokeCall(toolCallID string) bool {
	if toolCallID == "" {
		return false
	}
	t.mu.Lock()
	ok := t.invokeCalls[toolCallID]
	t.mu.Unlock()
	return ok
}

func parseInvokeHint(rawInput any) invokeCallHint {
	var m map[string]any
	switch v := rawInput.(type) {
	case map[string]any:
		m = v
	case string:
		_ = json.Unmarshal([]byte(v), &m)
	}
	if m == nil {
		return invokeCallHint{}
	}
	role, _ := m["Role"].(string)
	if role == "" {
		role, _ = m["role"].(string)
	}
	typeName, _ := m["TypeName"].(string)
	if typeName == "" {
		typeName, _ = m["typeName"].(string)
	}
	return invokeCallHint{role: strings.TrimSpace(role), typeName: strings.TrimSpace(typeName)}
}

func (t *subagentTracker) hasSubagentsLocked() bool {
	if t.sawInvoke || len(t.metaByChild) > 0 || len(t.childCalls) > 0 {
		return true
	}
	convDir := filepath.Join(t.nativeDir, "conversations")
	entries, err := os.ReadDir(convDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".db") {
			continue
		}
		id := strings.TrimSuffix(name, ".db")
		if subagentUUIDRE.MatchString(id) && !strings.EqualFold(id, t.rootNativeID) {
			return true
		}
	}
	return false
}

func splitPrefixedToolCallID(toolCallID string) (prefixUUID, rawID string, ok bool) {
	prefix, rest, found := strings.Cut(toolCallID, ":")
	if !found || rest == "" || !subagentUUIDRE.MatchString(prefix) {
		return "", "", false
	}
	return strings.ToLower(prefix), rest, true
}

// isPrefixedChildToolCall returns true immediately when agy namespaces a leaked
// subagent toolCallId as "<childNativeId>:<rawToolCallId>".
func (t *subagentTracker) isPrefixedChildToolCall(toolCallID string) bool {
	prefix, _, ok := splitPrefixedToolCallID(toolCallID)
	if !ok || t.rootNativeID == "" || strings.EqualFold(prefix, t.rootNativeID) {
		return false
	}
	t.mu.Lock()
	t.sawInvoke = true
	t.childCalls[toolCallID] = prefix
	t.mu.Unlock()
	t.triggerSync()
	return true
}

// isChildToolCall returns true when an ACP tool_call / tool_call_update belongs
// to a child subagent DB rather than the parent conversation.
func (t *subagentTracker) isChildToolCall(toolCallID string) bool {
	if toolCallID == "" {
		return false
	}
	if t.isPrefixedChildToolCall(toolCallID) {
		return true
	}
	lookupID := toolCallID
	if prefix, rest, ok := splitPrefixedToolCallID(toolCallID); ok && strings.EqualFold(prefix, t.rootNativeID) {
		lookupID = rest
	}
	t.mu.Lock()
	if t.parentCalls[toolCallID] || t.parentCalls[lookupID] {
		t.mu.Unlock()
		return false
	}
	if _, ok := t.childCalls[toolCallID]; ok {
		t.mu.Unlock()
		return true
	}
	if _, ok := t.childCalls[lookupID]; ok {
		t.mu.Unlock()
		return true
	}
	if !t.hasSubagentsLocked() {
		t.mu.Unlock()
		return false
	}
	t.mu.Unlock()

	t.refreshDBs()
	t.mu.Lock()
	if _, ok := t.childCalls[toolCallID]; ok {
		t.mu.Unlock()
		return true
	}
	if _, ok := t.childCalls[lookupID]; ok {
		t.mu.Unlock()
		return true
	}
	if t.parentCalls[toolCallID] || t.parentCalls[lookupID] {
		t.mu.Unlock()
		return false
	}
	t.mu.Unlock()

	// Brief retry in case ACP emitted the tool_call slightly ahead of SQLite WAL commit.
	time.Sleep(15 * time.Millisecond)
	t.refreshDBs()
	t.mu.Lock()
	_, isChild := t.childCalls[toolCallID]
	if !isChild {
		_, isChild = t.childCalls[lookupID]
	}
	t.mu.Unlock()
	return isChild
}

// lookupSpawnedSubagent returns metadata for a completed invoke_subagent call.
func (t *subagentTracker) lookupSpawnedSubagent(toolCallID string) (childNativeID, threadID, role, typeName string, ok bool) {
	if toolCallID == "" {
		return "", "", "", "", false
	}
	for attempt := 0; attempt < 2; attempt++ {
		t.refreshDBs()
		t.mu.Lock()
		cid := t.callToChild[toolCallID]
		if cid != "" {
			m := t.metaByChild[cid]
			hint := t.invokeHints[toolCallID]
			if m != nil {
				role = m.role
				typeName = m.typeName
			}
			if role == "" {
				role = hint.role
			}
			if typeName == "" {
				typeName = hint.typeName
			}
			tid := subagentThreadID(t.sessionID, cid)
			t.mu.Unlock()
			t.triggerSync()
			return cid, tid, role, typeName, true
		}
		t.mu.Unlock()
		if attempt == 0 {
			time.Sleep(20 * time.Millisecond)
		}
	}
	return "", "", "", "", false
}

func extractStepToolInfo(metadata, payload []byte) (callID, toolName, role, typeName, spawnedID string) {
	for _, f := range scanProtoWire(metadata) {
		if f.field != 4 || f.wire != 2 {
			continue
		}
		for _, sf := range scanProtoWire(f.data) {
			if sf.wire != 2 || len(sf.data) == 0 {
				continue
			}
			switch sf.field {
			case 1:
				callID = string(sf.data)
			case 2:
				toolName = string(sf.data)
			case 3:
				if strings.EqualFold(toolName, "invoke_subagent") || bytes.Contains(sf.data, []byte(`"Role"`)) {
					var args map[string]any
					if json.Unmarshal(sf.data, &args) == nil {
						if r, _ := args["Role"].(string); r != "" {
							role = strings.TrimSpace(r)
						}
						if tn, _ := args["TypeName"].(string); tn != "" {
							typeName = strings.TrimSpace(tn)
						}
					}
				}
			}
		}
	}
	if !strings.EqualFold(toolName, "invoke_subagent") && !bytes.Contains(payload, []byte("conversationId")) {
		return callID, toolName, role, typeName, ""
	}
	for _, f := range scanProtoWire(payload) {
		if f.field != 140 || f.wire != 2 {
			continue
		}
		for _, gf := range scanProtoWire(f.data) {
			if gf.wire != 2 {
				continue
			}
			switch gf.field {
			case 1:
				var k, v string
				for _, kv := range scanProtoWire(gf.data) {
					if kv.wire != 2 {
						continue
					}
					if kv.field == 1 {
						k = string(kv.data)
					} else if kv.field == 2 {
						v = string(kv.data)
					}
				}
				if strings.EqualFold(k, "Role") && v != "" && role == "" {
					role = strings.TrimSpace(v)
				} else if strings.EqualFold(k, "TypeName") && v != "" && typeName == "" {
					typeName = strings.TrimSpace(v)
				}
			case 2:
				for _, rf := range scanProtoWire(gf.data) {
					if rf.field == 1 && rf.wire == 2 {
						if m := subagentConvIDRE.FindSubmatch(rf.data); len(m) == 2 {
							spawnedID = strings.ToLower(string(m[1]))
						}
					}
				}
			}
		}
	}
	return callID, toolName, role, typeName, spawnedID
}

func (t *subagentTracker) refreshDBs() {
	t.scanMu.Lock()
	defer t.scanMu.Unlock()

	convDir := filepath.Join(t.nativeDir, "conversations")
	entries, err := os.ReadDir(convDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".db") || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		convID := strings.ToLower(strings.TrimSuffix(name, ".db"))
		if !subagentUUIDRE.MatchString(convID) {
			continue
		}
		dbPath := filepath.Join(convDir, name)
		info, err := os.Stat(dbPath)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			continue
		}
		t.scanConversationDB(convID, dbPath)
	}
}

func (t *subagentTracker) scanConversationDB(convID, dbPath string) {
	t.mu.Lock()
	scanFrom := t.dbScanFrom[convID]
	t.mu.Unlock()

	db, err := sql.Open("sqlite", sqliteFileURI(dbPath, "_pragma=busy_timeout(200)&_pragma=query_only(1)"))
	if err != nil {
		return
	}
	defer db.Close()

	rows, err := db.Query("SELECT idx, status, metadata, step_payload FROM steps WHERE idx >= ? ORDER BY idx", scanFrom)
	if err != nil {
		return
	}
	defer rows.Close()

	isRoot := strings.EqualFold(convID, t.rootNativeID)
	var minPending *int64
	maxIdx := scanFrom - 1

	type observedRow struct {
		callID    string
		role      string
		typeName  string
		spawnedID string
	}
	var observed []observedRow

	for rows.Next() {
		var idx, status int64
		var metadata, payload []byte
		if err := rows.Scan(&idx, &status, &metadata, &payload); err != nil {
			continue
		}
		if idx > maxIdx {
			maxIdx = idx
		}
		callID, _, role, typeName, spawnedID := extractStepToolInfo(metadata, payload)
		if callID != "" || spawnedID != "" {
			observed = append(observed, observedRow{callID: callID, role: role, typeName: typeName, spawnedID: spawnedID})
		}
		terminal := status == 3 || status == 4 || status == 5
		if !terminal && minPending == nil {
			v := idx
			minPending = &v
		}
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if minPending != nil {
		t.dbScanFrom[convID] = *minPending
	} else if maxIdx >= scanFrom {
		t.dbScanFrom[convID] = maxIdx + 1
	}
	for _, row := range observed {
		if row.callID != "" {
			if isRoot {
				t.parentCalls[row.callID] = true
			} else {
				t.childCalls[row.callID] = convID
			}
		}
		if row.spawnedID != "" && !strings.EqualFold(row.spawnedID, t.rootNativeID) {
			t.sawInvoke = true
			m := t.metaByChild[row.spawnedID]
			if m == nil {
				m = &subagentMeta{}
				t.metaByChild[row.spawnedID] = m
			}
			if m.parentNativeID == "" {
				m.parentNativeID = convID
			}
			if row.role != "" {
				m.role = row.role
			}
			if row.typeName != "" {
				m.typeName = row.typeName
			}
			if row.callID != "" {
				m.invokeCallID = row.callID
				t.callToChild[row.callID] = row.spawnedID
				if hint, ok := t.invokeHints[row.callID]; ok {
					if m.role == "" {
						m.role = hint.role
					}
					if m.typeName == "" {
						m.typeName = hint.typeName
					}
				}
			}
		}
	}
}

type parsedTranscriptStep struct {
	StepIndex int64           `json:"step_index"`
	Source    string          `json:"source"`
	Type      string          `json:"type"`
	Status    string          `json:"status"`
	CreatedAt string          `json:"created_at"`
	Model     string          `json:"model"`
	Content   string          `json:"content"`
	ToolCalls json.RawMessage `json:"tool_calls"`
}

func readSubagentTranscript(path string) ([]subagentSyncEvent, string, string, string, string, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", "", "", "", "", err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64*1024)
	var events []subagentSyncEvent
	var senderID, latestModel, startedAt, updatedAt, status string
	status = "running"
	for {
		line, err := readLineBounded(r, maxSubagentLineBytes)
		if err != nil && err != io.EOF {
			break
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var parsed parsedTranscriptStep
			if json.Unmarshal(trimmed, &parsed) == nil && parsed.StepIndex >= 0 {
				if parsed.CreatedAt != "" {
					if startedAt == "" {
						startedAt = parsed.CreatedAt
					}
					updatedAt = parsed.CreatedAt
				}
				if parsed.Model != "" {
					latestModel = parsed.Model
				}
				if parsed.StepIndex == 0 && senderID == "" && parsed.Content != "" {
					if m := subagentSenderRE.FindStringSubmatch(parsed.Content); len(m) == 2 {
						senderID = strings.ToLower(m[1])
					}
				}
				hasTools := len(bytes.TrimSpace(parsed.ToolCalls)) > 2 // not "", "null", or "[]"
				switch {
				case strings.EqualFold(parsed.Status, "ERROR"):
					status = "failed"
				case parsed.Type == "PLANNER_RESPONSE" && strings.EqualFold(parsed.Status, "DONE") && !hasTools:
					status = "completed"
				default:
					status = "running"
				}
				rawCopy := append(json.RawMessage(nil), trimmed...)
				events = append(events, subagentSyncEvent{
					StepIndex: parsed.StepIndex,
					Status:    parsed.Status,
					CreatedAt: parsed.CreatedAt,
					Payload:   rawCopy,
				})
			}
		}
		if err == io.EOF {
			break
		}
	}
	return events, senderID, latestModel, startedAt, updatedAt, status, nil
}

func (t *subagentTracker) Sync(ctx context.Context, final bool) {
	t.mu.Lock()
	if t.unsupported || t.store == nil {
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()

	t.refreshDBs()

	brainDir := filepath.Join(t.nativeDir, "brain")
	entries, err := os.ReadDir(brainDir)
	if err != nil {
		return
	}
	var childIDs []string
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		id := strings.ToLower(e.Name())
		if !subagentUUIDRE.MatchString(id) || strings.EqualFold(id, t.rootNativeID) {
			continue
		}
		childIDs = append(childIDs, id)
	}
	if len(childIDs) == 0 {
		return
	}
	sort.Strings(childIDs)

	var pendingItems []subagentSyncItem
	pendingDigests := map[string]map[int64]string{}
	pendingMetaHashes := map[string]string{}

	for _, childID := range childIDs {
		tpath := filepath.Join(brainDir, childID, ".system_generated", "logs", "transcript.jsonl")
		info, err := os.Lstat(tpath)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		allEvents, senderID, model, startedAt, updatedAt, status, err := readSubagentTranscript(tpath)
		if err != nil || len(allEvents) == 0 {
			continue
		}
		if final && status == "running" {
			status = "completed"
		}

		t.mu.Lock()
		m := t.metaByChild[childID]
		var parentNativeID, role, typeName string
		if m != nil {
			parentNativeID = m.parentNativeID
			role = m.role
			typeName = m.typeName
		}
		if parentNativeID == "" {
			parentNativeID = senderID
		}
		if parentNativeID == "" {
			parentNativeID = t.rootNativeID
		}
		sentSteps := t.sentStepHash[childID]
		prevMetaHash := t.sentMetaHash[childID]
		t.mu.Unlock()

		var deltaEvents []subagentSyncEvent
		stepHashes := map[int64]string{}
		for _, ev := range allEvents {
			h := sha256Hex(ev.Payload)
			if sentSteps != nil && sentSteps[ev.StepIndex] == h {
				continue
			}
			deltaEvents = append(deltaEvents, ev)
			stepHashes[ev.StepIndex] = h
		}
		metaHash := sha256Hex([]byte(parentNativeID + "\x00" + role + "\x00" + typeName + "\x00" + model + "\x00" + status))
		if len(deltaEvents) == 0 && metaHash == prevMetaHash {
			continue
		}
		pendingItems = append(pendingItems, subagentSyncItem{
			NativeID:       childID,
			ParentNativeID: parentNativeID,
			Role:           role,
			TypeName:       typeName,
			Model:          model,
			Status:         status,
			StartedAt:      startedAt,
			UpdatedAt:      updatedAt,
			Events:         deltaEvents,
		})
		pendingDigests[childID] = stepHashes
		pendingMetaHashes[childID] = metaHash
	}

	if len(pendingItems) == 0 {
		return
	}

	// Flush in bounded batches so large parallel subagent runs never exceed
	// per-request event or byte limits.
	sendBatch := func(items []subagentSyncItem) bool {
		if len(items) == 0 {
			return true
		}
		body, err := json.Marshal(subagentSyncBatch{
			RootNativeID: t.rootNativeID,
			Subagents:    items,
		})
		if err != nil {
			return false
		}
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, err = t.store.request(reqCtx, "subagents", http.MethodPost, body)
		cancel()
		if err != nil {
			if strings.Contains(err.Error(), "HTTP 404") || strings.Contains(err.Error(), "HTTP 405") {
				t.mu.Lock()
				t.unsupported = true
				t.mu.Unlock()
			}
			return false
		}
		t.mu.Lock()
		for _, item := range items {
			if t.sentStepHash[item.NativeID] == nil {
				t.sentStepHash[item.NativeID] = map[int64]string{}
			}
			for _, ev := range item.Events {
				if h, ok := pendingDigests[item.NativeID][ev.StepIndex]; ok {
					t.sentStepHash[item.NativeID][ev.StepIndex] = h
				}
			}
			if mh, ok := pendingMetaHashes[item.NativeID]; ok {
				t.sentMetaHash[item.NativeID] = mh
			}
		}
		t.mu.Unlock()
		return true
	}

	var curBatch []subagentSyncItem
	curEvents := 0
	curBytes := 0
	for _, item := range pendingItems {
		if len(item.Events) == 0 {
			if len(curBatch) >= maxSubagentBatchSubs {
				if !sendBatch(curBatch) {
					return
				}
				curBatch, curEvents, curBytes = nil, 0, 0
			}
			curBatch = append(curBatch, item)
			continue
		}
		// Split a subagent's events if it has many new steps at once.
		offset := 0
		for offset < len(item.Events) {
			var slice []subagentSyncEvent
			sliceBytes := 0
			for offset < len(item.Events) {
				evBytes := len(item.Events[offset].Payload) + 128
				if len(slice) > 0 && (curEvents+len(slice) >= maxSubagentBatchEvts || curBytes+sliceBytes+evBytes > maxSubagentBatchBytes) {
					break
				}
				slice = append(slice, item.Events[offset])
				sliceBytes += evBytes
				offset++
				if len(slice) >= maxSubagentBatchEvts || sliceBytes >= maxSubagentBatchBytes {
					break
				}
			}
			if len(curBatch) > 0 && (len(curBatch) >= maxSubagentBatchSubs || curEvents+len(slice) > maxSubagentBatchEvts || curBytes+sliceBytes > maxSubagentBatchBytes) {
				if !sendBatch(curBatch) {
					return
				}
				curBatch, curEvents, curBytes = nil, 0, 0
			}
			part := item
			part.Events = slice
			curBatch = append(curBatch, part)
			curEvents += len(slice)
			curBytes += sliceBytes
		}
	}
	sendBatch(curBatch)
}
