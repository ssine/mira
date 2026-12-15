package miraserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/coldstore"
)

func claudeRootEventUUID(raw []byte) string {
	var e struct {
		UUID     string          `json:"uuid"`
		ParentID json.RawMessage `json:"parent_tool_use_id"`
	}
	if json.Unmarshal(raw, &e) != nil || e.UUID == "" {
		return ""
	}
	if len(e.ParentID) > 0 && string(e.ParentID) != "null" {
		return ""
	}
	return e.UUID
}

func claudeRewriteEntryForFork(raw []byte, newSessionIDJSON json.RawMessage) (out []byte, keep bool, isCompactSummary bool, parentUUID string) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw, true, false, ""
	}
	var entryType string
	_ = json.Unmarshal(obj["type"], &entryType)
	if entryType == "cost-state" {
		return nil, false, false, ""
	}
	_ = json.Unmarshal(obj["isCompactSummary"], &isCompactSummary)
	_ = json.Unmarshal(obj["parentUuid"], &parentUUID)
	if _, hasSession := obj["sessionId"]; hasSession {
		obj["sessionId"] = newSessionIDJSON
		rewritten, err := json.Marshal(obj)
		if err == nil {
			raw = rewritten
		}
	}
	return raw, true, isCompactSummary, parentUUID
}

// claudeFork creates an independent Claude session truncated at the end of
// targetTurn (or the latest completed/interrupted turn when lastTurnId is
// omitted). Native root transcript entries are truncated, rewritten to the new
// sessionId and stripped of cost-state so resumed turns stay isolated in both
// context and SDK spend.
func (server *Server) claudeFork(ctx context.Context, w http.ResponseWriter, r *http.Request, source claudeSession) error {
	b, err := server.readBody(r)
	if err != nil {
		return err
	}
	requestID := claudeString(b, "requestId")
	lastTurnID := claudeString(b, "lastTurnId")
	if !claudeUUID(requestID) || (lastTurnID != "" && !claudeUUID(lastTurnID)) {
		return claudeError(400, "Invalid fork request")
	}
	canonical, _ := json.Marshal(map[string]any{
		"action":     "fork",
		"lastTurnId": lastTurnID,
		"sourceId":   source.ID,
	})
	digestSum := sha256.Sum256(canonical)
	createDigest := hex.EncodeToString(digestSum[:])

	checkReplay := func(q agyQuery) (string, bool, error) {
		var existingID, storedDigest string
		e := q.QueryRow(ctx, `SELECT session_id::text,create_digest FROM mira_claude_sessions WHERE request_id=$1`, requestID).Scan(&existingID, &storedDigest)
		if errors.Is(e, pgx.ErrNoRows) {
			return "", false, nil
		}
		if e != nil {
			return "", false, e
		}
		if storedDigest != createDigest {
			return "", false, claudeError(409, "Fork request ID was already used with different parameters")
		}
		return existingID, true, nil
	}
	if existingID, replayed, err := checkReplay(server.pool); err != nil {
		return err
	} else if replayed {
		return writeJSON(w, 200, map[string]string{"sessionId": existingID})
	}

	tx, err := server.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, `["mira-claude-fork-title"]`); err != nil {
		return err
	}
	if existingID, replayed, err := checkReplay(tx); err != nil {
		return err
	} else if replayed {
		return writeJSON(w, 200, map[string]string{"sessionId": existingID})
	}

	src, err := scanClaude(tx.QueryRow(ctx, `SELECT `+claudeColumns+` FROM mira_claude_sessions WHERE session_id=$1 FOR SHARE`, source.ID))
	if err != nil {
		return err
	}
	if src.Persistence == "incomplete" {
		return claudeError(409, "原会话的原生历史不完整，暂无法分支。")
	}

	type claudeTurnRow struct {
		turnID      string
		nodeID      string
		revision    int64
		runtimeID   string
		request     []byte
		status      string
		errText     string
		createdAt   time.Time
		completedAt *time.Time
		accountID   *string
		accountName *string
	}
	turnRows, err := tx.Query(ctx, `SELECT turn_id::text,node_id::text,revision,runtime_id,request,status,error,created_at,completed_at,node_account_id::text,account_name
 FROM mira_claude_turns WHERE session_id=$1 ORDER BY revision ASC`, src.ID)
	if err != nil {
		return err
	}
	turns := []claudeTurnRow{}
	for turnRows.Next() {
		var t claudeTurnRow
		if err = turnRows.Scan(&t.turnID, &t.nodeID, &t.revision, &t.runtimeID, &t.request, &t.status, &t.errText, &t.createdAt, &t.completedAt, &t.accountID, &t.accountName); err != nil {
			turnRows.Close()
			return err
		}
		turns = append(turns, t)
	}
	turnRows.Close()
	if err = turnRows.Err(); err != nil {
		return err
	}

	var target *claudeTurnRow
	if lastTurnID != "" {
		for i := range turns {
			if turns[i].turnID == lastTurnID {
				target = &turns[i]
				break
			}
		}
		if target == nil {
			return claudeError(404, "未找到目标轮次。")
		}
		if (src.ActiveTurn != nil && *src.ActiveTurn == target.turnID) ||
			(target.status != "completed" && target.status != "interrupted") {
			return claudeError(409, "仅支持从已完成或已中断的轮次结束位置分支。")
		}
	} else {
		for i := len(turns) - 1; i >= 0; i-- {
			t := &turns[i]
			if (t.status == "completed" || t.status == "interrupted") &&
				(src.ActiveTurn == nil || *src.ActiveTurn != t.turnID) {
				target = t
				break
			}
		}
		if target == nil {
			return claudeError(409, "此会话尚无可分支的已完成轮次。")
		}
	}

	prefixTurns := []claudeTurnRow{}
	prefixTurnIDs := []string{}
	laterTurnIDs := []string{}
	turnMap := map[string]string{}
	for _, t := range turns {
		if t.revision <= target.revision {
			newID, err := randomUUID()
			if err != nil {
				return err
			}
			prefixTurns = append(prefixTurns, t)
			prefixTurnIDs = append(prefixTurnIDs, t.turnID)
			turnMap[t.turnID] = newID
		} else {
			laterTurnIDs = append(laterTurnIDs, t.turnID)
		}
	}

	type claudeEventRow struct {
		turnID    string
		eventType string
		payload   []byte
		cold      *string
	}
	evRows, err := tx.Query(ctx, `SELECT turn_id::text,event_type,payload,cold_sha256
 FROM mira_claude_events
 WHERE session_id=$1 AND turn_id=ANY($2::uuid[]) AND event_type<>'stream_event'
 ORDER BY seq`, src.ID, prefixTurnIDs)
	if err != nil {
		return err
	}
	events := []claudeEventRow{}
	eventColdSHAs := []string{}
	for evRows.Next() {
		var ev claudeEventRow
		if err = evRows.Scan(&ev.turnID, &ev.eventType, &ev.payload, &ev.cold); err != nil {
			evRows.Close()
			return err
		}
		if ev.cold != nil {
			eventColdSHAs = append(eventColdSHAs, *ev.cold)
		}
		events = append(events, ev)
	}
	evRows.Close()
	if err = evRows.Err(); err != nil {
		return err
	}
	if len(eventColdSHAs) > 0 {
		if err = coldstore.Prefetch(ctx, eventColdSHAs); err != nil {
			return err
		}
		for i := range events {
			if events[i].cold != nil {
				hydrated, err := coldstore.Hydrate(ctx, events[i].payload, events[i].cold)
				if err != nil {
					return err
				}
				events[i].payload = hydrated
			}
		}
	}

	targetUUIDs := []string{}
	prefixUUIDs := []string{}
	for _, ev := range events {
		if uid := claudeRootEventUUID(ev.payload); uid != "" {
			prefixUUIDs = append(prefixUUIDs, uid)
			if ev.turnID == target.turnID {
				targetUUIDs = append(targetUUIDs, uid)
			}
		}
	}

	var cutSeq, minNextSeq int64
	if len(laterTurnIDs) > 0 {
		laterRows, err := tx.Query(ctx, `SELECT payload FROM mira_claude_events
 WHERE session_id=$1 AND turn_id=ANY($2::uuid[]) AND event_type<>'stream_event'`, src.ID, laterTurnIDs)
		if err != nil {
			return err
		}
		laterUUIDs := []string{}
		for laterRows.Next() {
			var raw []byte
			if err = laterRows.Scan(&raw); err != nil {
				laterRows.Close()
				return err
			}
			if uid := claudeRootEventUUID(raw); uid != "" {
				laterUUIDs = append(laterUUIDs, uid)
			}
		}
		laterRows.Close()
		if err = laterRows.Err(); err != nil {
			return err
		}
		if len(laterUUIDs) > 0 {
			if err = tx.QueryRow(ctx, `SELECT coalesce(min(seq),0) FROM mira_claude_entries
 WHERE session_id=$1 AND subpath='' AND entry_uuid=ANY($2::text[])`, src.ID, laterUUIDs).Scan(&minNextSeq); err != nil {
				return err
			}
		}
		if len(targetUUIDs) > 0 {
			if err = tx.QueryRow(ctx, `SELECT coalesce(max(seq),0) FROM mira_claude_entries
 WHERE session_id=$1 AND subpath='' AND ($2::bigint=0 OR seq<$2) AND entry_uuid=ANY($3::text[])`, src.ID, minNextSeq, targetUUIDs).Scan(&cutSeq); err != nil {
				return err
			}
		}
		if cutSeq == 0 && len(prefixUUIDs) > 0 {
			if err = tx.QueryRow(ctx, `SELECT coalesce(max(seq),0) FROM mira_claude_entries
 WHERE session_id=$1 AND subpath='' AND ($2::bigint=0 OR seq<$2) AND entry_uuid=ANY($3::text[])`, src.ID, minNextSeq, prefixUUIDs).Scan(&cutSeq); err != nil {
				return err
			}
		}
		if cutSeq == 0 {
			return claudeError(409, "未找到该轮次对应的原生对话记录，暂无法从此位置分支。")
		}
	} else {
		if err = tx.QueryRow(ctx, `SELECT coalesce(max(seq),0) FROM mira_claude_entries WHERE session_id=$1 AND subpath=''`, src.ID).Scan(&cutSeq); err != nil {
			return err
		}
		if cutSeq == 0 {
			return claudeError(409, "此会话尚无已保存的原生对话记录，暂无法分支。")
		}
	}

	// Read up to cutSeq, plus a small lookahead when later turns exist so a
	// trailing compact summary chained to cutSeq is preserved cleanly.
	readLimit := cutSeq
	if len(laterTurnIDs) > 0 {
		if minNextSeq > 0 && minNextSeq-1 > cutSeq {
			readLimit = min(minNextSeq-1, cutSeq+8)
		} else if minNextSeq == 0 {
			readLimit = cutSeq + 8
		}
	}
	type claudeEntryRow struct {
		seq       int64
		entryUUID *string
		payload   []byte
		cold      *string
	}
	entryRows, err := tx.Query(ctx, `SELECT seq,entry_uuid,payload,cold_sha256 FROM mira_claude_entries
 WHERE session_id=$1 AND subpath='' AND seq<=$2 ORDER BY seq`, src.ID, readLimit)
	if err != nil {
		return err
	}
	rawEntries := []claudeEntryRow{}
	entryColdSHAs := []string{}
	for entryRows.Next() {
		var row claudeEntryRow
		if err = entryRows.Scan(&row.seq, &row.entryUUID, &row.payload, &row.cold); err != nil {
			entryRows.Close()
			return err
		}
		if row.cold != nil {
			entryColdSHAs = append(entryColdSHAs, *row.cold)
		}
		rawEntries = append(rawEntries, row)
	}
	entryRows.Close()
	if err = entryRows.Err(); err != nil {
		return err
	}
	if len(entryColdSHAs) > 0 {
		if err = coldstore.Prefetch(ctx, entryColdSHAs); err != nil {
			return err
		}
		for i := range rawEntries {
			if rawEntries[i].cold != nil {
				hydrated, err := coldstore.Hydrate(ctx, rawEntries[i].payload, rawEntries[i].cold)
				if err != nil {
					return err
				}
				rawEntries[i].payload = hydrated
			}
		}
	}

	newSessionID, err := randomUUID()
	if err != nil {
		return err
	}
	newSessionIDJSON, _ := json.Marshal(newSessionID)

	type preparedEntry struct {
		entryUUID *string
		payload   []byte
	}
	keptUUIDs := map[string]bool{}
	prepared := make([]preparedEntry, 0, len(rawEntries))
	for _, row := range rawEntries {
		rewritten, keep, isCompactSummary, parentUUID := claudeRewriteEntryForFork(row.payload, newSessionIDJSON)
		if row.seq > cutSeq {
			if !keep || !isCompactSummary || parentUUID == "" || !keptUUIDs[parentUUID] {
				break
			}
		}
		if !keep {
			continue
		}
		if row.entryUUID != nil && *row.entryUUID != "" {
			keptUUIDs[*row.entryUUID] = true
		}
		prepared = append(prepared, preparedEntry{entryUUID: row.entryUUID, payload: rewritten})
	}
	if len(prepared) == 0 {
		return claudeError(409, "此轮次缺少有效的原生对话记录，暂无法分支。")
	}

	var transcriptStarted, transcriptUpdated *time.Time
	err = tx.QueryRow(ctx, `SELECT started_at,updated_at FROM mira_claude_transcripts WHERE session_id=$1 AND subpath=''`, src.ID).Scan(&transcriptStarted, &transcriptUpdated)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}

	titleRows, err := tx.Query(ctx, `SELECT title FROM mira_claude_sessions`)
	if err != nil {
		return err
	}
	usedTitles := []string{}
	for titleRows.Next() {
		var title string
		if err = titleRows.Scan(&title); err != nil {
			titleRows.Close()
			return err
		}
		usedTitles = append(usedTitles, title)
	}
	titleRows.Close()
	if err = titleRows.Err(); err != nil {
		return err
	}
	forkTitle := NextForkTitle(src.Title, usedTitles)

	_, err = tx.Exec(ctx, `INSERT INTO mira_claude_sessions(
 session_id,request_id,create_digest,node_id,cwd,title,model,effort,node_account_id,
 archived,revision,active_turn,persistence,forked_from_session_id,forked_from_turn_id,fast_mode)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,'')::uuid,false,$10,NULL,'saved',$11,$12,$13)`,
		newSessionID, requestID, createDigest, src.NodeID, src.Cwd, forkTitle, src.Model, src.Effort, src.AccountID,
		target.revision, src.ID, target.turnID, src.FastMode,
	)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `INSERT INTO mira_claude_transcripts(session_id,subpath,thread_id,parent_thread_id,source_kind,next_seq,started_at,updated_at)
 VALUES($1,'',$1,NULL,'claude_session',$2,$3,$4)`,
		newSessionID, int64(len(prepared))+1, transcriptStarted, transcriptUpdated,
	)
	if err != nil {
		return err
	}

	for i, entry := range prepared {
		stored, media, err := coldstore.Pack(ctx, tx, entry.payload)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO mira_claude_entries(session_id,subpath,seq,entry_uuid,payload,cold_sha256) VALUES($1,'',$2,$3,$4::json,$5)`,
			newSessionID, int64(i+1), entry.entryUUID, stored, media,
		)
		if err != nil {
			return err
		}
	}

	for _, t := range prefixTurns {
		_, err = tx.Exec(ctx, `INSERT INTO mira_claude_turns(
 turn_id,session_id,node_id,revision,runtime_id,request,status,error,created_at,completed_at,node_account_id,account_name,inherited)
 VALUES($1,$2,$3,$4,$5,$6::json,$7,$8,$9,$10,$11,$12,true)`,
			turnMap[t.turnID], newSessionID, t.nodeID, t.revision, t.runtimeID, string(t.request),
			t.status, t.errText, t.createdAt, t.completedAt, t.accountID, t.accountName,
		)
		if err != nil {
			return err
		}
	}

	var maxEventSeq int64
	for _, ev := range events {
		newEventID, err := randomUUID()
		if err != nil {
			return err
		}
		var seq int64
		stored, media, err := coldstore.Pack(ctx, tx, ev.payload)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO mira_claude_events(event_id,session_id,turn_id,event_type,payload,cold_sha256)
 VALUES($1,$2,$3,$4,$5::json,$6) RETURNING seq`,
			newEventID, newSessionID, turnMap[ev.turnID], ev.eventType, stored, media,
		).Scan(&seq)
		if err != nil {
			return err
		}
		if seq > maxEventSeq {
			maxEventSeq = seq
		}
	}

	_, err = tx.Exec(ctx, `UPDATE mira_claude_sessions SET read_seq=$2 WHERE session_id=$1`, newSessionID, maxEventSeq)
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]string{"sessionId": newSessionID})
}
