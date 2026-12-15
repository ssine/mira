package miraserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ssine/mira/node/internal/miraserver/coldstore"
	"github.com/ssine/mira/node/internal/miraserver/views"
)

func TestSharedMedia(t *testing.T) {
	f := newClaudeFixture(t)
	ctx := context.Background()
	pool := f.server.pool
	objects := &coldTestObjects{objects: map[string][]byte{}}
	store, err := coldstore.New(objects, coldstore.Options{})
	if err != nil {
		t.Fatal(err)
	}
	store.ConfigureMedia(pool, true)
	old := coldstore.Default()
	coldstore.SetDefault(store)
	defer coldstore.SetDefault(old)
	blob := strings.Repeat("same bytes", 4096)
	data := base64.StdEncoding.EncodeToString([]byte(blob))
	audio := map[string]any{"type": "input_audio", "audio_url": "data:audio/wav;base64," + data}
	image := map[string]any{"type": "input_image", "image_url": "data:image/png;base64," + data}
	output := map[string]any{"type": "function_call_output", "call_id": "tool", "output": []any{audio, image}}
	record := map[string]any{"type": "response_item", "payload": output}
	compact := map[string]any{"type": "compacted", "payload": map[string]any{"replacement_history": []any{output, output}}}
	thread, child := uuidClaude(), uuidClaude()
	snapshot := map[string]any{
		"created_threads": map[string]any{thread: map[string]any{"thread_id": thread}, child: map[string]any{"thread_id": child, "parent_thread_id": thread}},
		"histories":       map[string]any{thread: []any{record, compact}, child: []any{record}}}
	result, err := PutSnapshot(ctx, pool, "media", map[string]any{"expectedVersion": 0, "snapshot": snapshot}, http.Header{"X-Codex-Operation-Id": []string{uuidClaude()}})
	if err != nil || result.Status != 200 {
		t.Fatal(result.Status, err)
	}
	for id, count := range map[string]int{thread: 6, child: 2} {
		recorder := httptest.NewRecorder()
		if err = f.server.streamThreadHistory(ctx, recorder, httptest.NewRequest("GET", "/history", nil), "media", id, nil, nil); err != nil || strings.Count(recorder.Body.String(), data) != count {
			t.Fatal("canonical stream", id, err)
		}
	}
	// Sealed uploads carry the same manifest through the v2 INSERT ... SELECT.
	upload := uuidClaude()
	line, _ := json.Marshal(compact)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO mira_history_uploads(store_id,upload_id,thread_id,item_count,total_bytes,received_bytes,status) VALUES('media',$1,$2,1,$3,$3,'sealed')`, upload, thread, len(line)); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO mira_history_upload_chunks VALUES('media',$1,0,$2)`, upload, line); err != nil {
		t.Fatal(err)
	}
	if err = sealHistoryUpload(ctx, tx, "media", upload, 1, int64(len(line))); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	result, err = CommitDelta(ctx, pool, "media", map[string]any{"expectedVersion": 1, "stateChanges": []any{}, "historyChanges": []any{map[string]any{"threadId": thread, "mode": "append", "expectedGeneration": 1, "expectedItemCount": 2, "itemsUploadId": upload}}}, http.Header{"X-Codex-Operation-Id": []string{uuidClaude()}})
	if err != nil || result.Status != 200 {
		t.Fatal(result.Status, err)
	}
	history, err := GetThreadHistory(ctx, pool, "media", thread, nil, nil)
	encoded, _ := json.Marshal(history.Body)
	if err != nil || bytes.Count(encoded, []byte(data)) != 10 {
		t.Fatal("v2 history", err)
	}
	view := views.New(pool)
	pic, err := view.GetTranscriptImage(ctx, "media", thread, 1, 1, 1)
	if err != nil || pic.Status != 200 || !strings.Contains(fmt.Sprint(pic.Body), data) {
		t.Fatal("codex image", err)
	}

	id, _, headers := f.reserved()
	route := "/v1/claude/sessions/" + id
	user := `{"type":"user","uuid":"` + uuidClaude() + `","message":{"role":"user","content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}}]}]},"unknown":"\u0000"}`
	event := map[string]any{"eventId": uuidClaude(), "payload": json.RawMessage(user)}
	for range 2 {
		if code, _ := f.request("POST", route+"/events", event, headers); code != 200 {
			t.Fatal("event", code)
		}
	}
	if code, _ := f.request("POST", route+"/entries?operationId="+uuidClaude(), user+"\n", headers); code != 200 {
		t.Fatal("entries", code)
	}
	if code, body := f.request("GET", route+"/entries", nil, headers); code != 200 || string(body) != user+"\n" {
		t.Fatal("exact native entry", code, len(body))
	}
	for _, source := range []string{"events", "history"} {
		if code, body := f.request("GET", route+"/"+source, nil, nil); code != 200 || !bytes.Contains(body, []byte(data)) {
			t.Fatal("legacy history", code)
		}
		page := f.call("GET", route+"/"+source+"?images=lazy", nil)
		if len(fmt.Sprint(page)) > 4096 {
			t.Fatal("inline media on lazy page")
		}
		block := page["data"].([]any)[0].(map[string]any)["payload"].(map[string]any)["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)
		href := block["source"].(map[string]any)["href"].(string)
		if f.call("GET", href, nil)["url"] != "data:image/png;base64,"+data {
			t.Fatal("lazy Claude image")
		}
		if code, _ := f.request("GET", href, nil, map[string]string{"Cookie": ""}); code != 401 {
			t.Fatal("anonymous image", code)
		}
	}

	agy, account, turn := uuidClaude(), uuidClaude(), uuidClaude()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type) VALUES($1,$2,'Test','api_key')", account, f.nodeID)
	exec("INSERT INTO mira_agy_sessions(id,creation_digest,node_id,account_id,cwd,title,active_turn) VALUES($1,'',$2,$3,'/test','AGY',$4)", agy, f.nodeID, account, turn)
	exec("INSERT INTO mira_agy_turns(id,session_id,node_id,account_id,runtime_id,request_digest) VALUES($1,$2,$3,$4,'fixture','')", turn, agy, f.nodeID, account)
	auth := map[string]string{"Cookie": "", "Authorization": "Bearer " + f.token}
	base := "/v1/antigravity/storage/" + turn
	if code, _ := f.request("POST", base+"/events/"+uuidClaude(), `{"type":"acp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"image","mimeType":"image/png","data":"`+data+`"}}}`, auth); code != 200 {
		t.Fatal("acp", code)
	}
	if code, _ := f.request("PUT", base+"/parts/0", blob, auth); code != 200 {
		t.Fatal("binary", code)
	}
	recorder := httptest.NewRecorder()
	tx2, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx2.Rollback(ctx)
	if err = agyServePart(ctx, tx2, recorder, turn, 0); err != nil || recorder.Body.String() != blob {
		t.Fatal("chunk restore", err)
	}
	if err = tx2.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if url := f.call("GET", "/v1/antigravity/sessions/"+agy+"/image?seq=1&index=0", nil)["url"]; url != "data:image/png;base64,"+data {
		t.Fatal("acp image")
	}
	var count, size, refs int
	if err = pool.QueryRow(ctx, "SELECT count(*),sum(octet_length(body)),(SELECT sum(uses) FROM mira_media_manifests) FROM mira_media_objects").Scan(&count, &size, &refs); err != nil || count != 1 || size != len(blob) || refs != 9 {
		t.Fatal("shared content", count, size, refs, err)
	}
	// A scoped migration must skip the sibling and leave the general scan untouched.
	rawRecord, _ := json.Marshal(record)
	exec("UPDATE codex_thread_events SET payload=$1::json,cold_sha256=NULL WHERE item_seq=1", rawRecord)
	func() {
		stop := store.StartMedia(ctx, pool, true, nil, thread)
		defer stop()
		deadline := time.Now().Add(10 * time.Second)
		for {
			var done bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_media_scans WHERE source=$1 AND position_key='null'::jsonb)`, "codex_thread_events/"+thread).Scan(&done); err != nil {
				t.Fatal(err)
			}
			if done {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("scoped scan timed out")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	var untouched string
	if err = pool.QueryRow(ctx, "SELECT thread_id FROM codex_thread_events WHERE cold_sha256 IS NULL").Scan(&untouched); err != nil || untouched != child {
		t.Fatal("scoped backfill", err)
	}
	// Restore older inline representations and run the real backfill worker.
	exec("UPDATE mira_agy_chunks SET body=$1,cold_sha256=NULL", []byte(blob))
	exec("UPDATE mira_claude_entries SET payload=$1::json,cold_sha256=NULL", user)
	exec("UPDATE mira_claude_events SET payload=$1::json,cold_sha256=NULL", user)
	func() {
		stop := store.StartMedia(ctx, pool, true, nil)
		defer stop()
		deadline := time.Now().Add(12 * time.Second)
		for {
			var finished bool
			if e := pool.QueryRow(ctx, `SELECT count(*)=6 FROM mira_media_scans WHERE position_key='null'::jsonb`).Scan(&finished); e != nil {
				t.Fatal(e)
			}
			if finished {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("background migration timed out")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	if err = pool.QueryRow(ctx, "SELECT count(*),COALESCE(sum(octet_length(body)),0),(SELECT sum(uses) FROM mira_media_manifests) FROM mira_media_objects").Scan(&count, &size, &refs); err != nil || count != 1 || size != 0 || refs != 9 || objects.count() != 1 {
		t.Fatal("verified migration", count, size, refs, err)
	}
	if code, body := f.request("GET", route+"/entries", nil, headers); code != 200 || string(body) != user+"\n" {
		t.Fatal("remote entry", code)
	}
	// New clients negotiate per-prefix writes and a once-per-history dictionary.
	sha := coldstore.Digest([]byte(blob))
	recorder = httptest.NewRecorder()
	if err = streamStoreHeadWithMedia(ctx, pool, recorder, "media", []string{thread}, true); err != nil || !strings.Contains(recorder.Body.String(), `"mediaV1":["`+sha+`"]`) {
		t.Fatal("media head", err)
	}
	var packed any
	if err = json.Unmarshal(bytes.ReplaceAll(line, []byte(data), []byte(coldstore.MediaMarker+sha)), &packed); err != nil {
		t.Fatal(err)
	}
	change := map[string]any{"threadId": thread, "mode": "appendMediaV1", "expectedGeneration": 1, "expectedItemCount": 3, "items": []any{packed}}
	request := map[string]any{"expectedVersion": 2, "stateChanges": []any{}, "historyChanges": []any{change}}
	op := http.Header{"X-Codex-Operation-Id": []string{uuidClaude()}}
	change["expectedItemCount"] = 0
	if result, err = CommitDelta(ctx, pool, "media", request, op); err != nil || result.Status != 400 {
		t.Fatal("hash outside prefix", result.Status, err)
	}
	change["expectedItemCount"] = 3
	for range 2 {
		if result, err = CommitDelta(ctx, pool, "media", request, op); err != nil || result.Status != 200 {
			t.Fatal("media append", result.Status, err)
		}
	}
	recorder = httptest.NewRecorder()
	if err = f.server.streamThreadHistory(ctx, recorder, httptest.NewRequest("GET", "/history?media=1", nil), "media", thread, nil, nil); err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Items       []string
		MediaV1     map[string]string
		MediaRowsV1 map[int]string
	}
	if err = json.Unmarshal(recorder.Body.Bytes(), &wire); err != nil || len(wire.Items) != 4 || len(wire.MediaRowsV1) != 4 || wire.MediaV1[sha] != data || strings.Count(recorder.Body.String(), data) != 1 {
		t.Fatal("history dictionary", err)
	}
	for i, item := range wire.Items {
		original := strings.ReplaceAll(item, coldstore.MediaMarker+sha, data)
		if coldstore.Digest([]byte(original)) != wire.MediaRowsV1[i] {
			t.Fatal("bad reconstructed hash", i)
		}
	}
	history, err = GetThreadHistory(ctx, pool, "media", thread, nil, nil)
	encoded, _ = json.Marshal(history.Body)
	if err != nil || bytes.Count(encoded, []byte(data)) != 14 {
		t.Fatal("canonical append", err)
	}
	// An outage cannot make the transcript list depend on original media.
	objects.mu.Lock()
	objects.objects = map[string][]byte{}
	objects.mu.Unlock()
	page, err := view.GetTranscript(ctx, "media", thread, views.TranscriptOptions{Tail: true, Limit: 50})
	if err != nil || page.Status != 200 || strings.Contains(fmt.Sprint(page.Body), "TUlSQU1FRElBVjEw") {
		t.Fatal("projection", err)
	}
	if _, err = GetThreadHistory(ctx, pool, "media", thread, nil, nil); err == nil {
		t.Fatal("silently returned partial history")
	}
	recorder = httptest.NewRecorder()
	if err = f.server.streamThreadHistory(ctx, recorder, httptest.NewRequest("GET", "/history", nil), "media", thread, nil, nil); err == nil || recorder.Body.Len() != 0 {
		t.Fatal("partial stream", err)
	}
	if status, _ := f.request("GET", route+"/events?images=lazy", nil, nil); status != 200 {
		t.Fatal("lazy read required missing media", status)
	}
}
