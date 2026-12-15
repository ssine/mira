package miraserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

func agyEventIsAssistantProse(raw []byte) bool {
	if !bytes.Contains(raw, []byte(`"agent_message_chunk"`)) {
		return false
	}
	var p map[string]any
	if json.Unmarshal(raw, &p) != nil {
		return false
	}
	update, _ := p["update"].(map[string]any)
	if update["sessionUpdate"] != "agent_message_chunk" {
		return false
	}
	content, _ := update["content"].(map[string]any)
	text, _ := content["text"].(string)
	return content["type"] == "text" && text != ""
}

// agyFork creates an independent Antigravity session cloned through the end of
// targetTurn (or saved_turn when lastTurnId is omitted). Inherited turns carry
// their verified checkpoints with inherited=true so the first post-fork turn
// calls ACP session/fork and session spend starts fresh after the branch point.
func (s *Server) agyFork(ctx context.Context, w http.ResponseWriter, r *http.Request, sourceID string) error {
	b, err := s.readBody(r)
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
		"sourceId":   sourceID,
	})
	digest := agyDigest(canonical)
	checkReplay := func(q agyQuery) (bool, error) {
		var prior []byte
		e := q.QueryRow(ctx, `SELECT creation_digest FROM mira_agy_sessions WHERE id=$1`, requestID).Scan(&prior)
		if errors.Is(e, pgx.ErrNoRows) {
			return false, nil
		}
		if e != nil {
			return false, e
		}
		if !bytes.Equal(prior, digest) {
			return false, claudeError(409, "Fork request ID already used")
		}
		return true, nil
	}
	if replayed, err := checkReplay(s.pool); err != nil {
		return err
	} else if replayed {
		return writeJSON(w, 200, map[string]string{"sessionId": requestID})
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, `["mira-agy-fork-title"]`); err != nil {
		return err
	}
	if replayed, err := checkReplay(tx); err != nil {
		return err
	} else if replayed {
		return writeJSON(w, 200, map[string]string{"sessionId": requestID})
	}

	var srcNode, srcAccount, srcCwd, srcTitle, srcModel, srcEffort string
	var savedTurn, activeTurn *string
	err = tx.QueryRow(ctx, `SELECT node_id::text,account_id::text,cwd,title,model,effort,saved_turn::text,active_turn::text
 FROM mira_agy_sessions WHERE id=$1 FOR SHARE`, sourceID).Scan(
		&srcNode, &srcAccount, &srcCwd, &srcTitle, &srcModel, &srcEffort, &savedTurn, &activeTurn,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return claudeError(404, "Antigravity session not found")
	}
	if err != nil {
		return err
	}
	targetTurnID := lastTurnID
	if targetTurnID == "" {
		if savedTurn == nil || *savedTurn == "" {
			return claudeError(409, "此会话尚无可分支的已完成轮次。")
		}
		targetTurnID = *savedTurn
	}
	if activeTurn != nil && *activeTurn == targetTurnID {
		return claudeError(409, "该轮次尚未结束，暂无法从此位置分支。")
	}

	type agyTurnRow struct {
		id               string
		nodeID           string
		accountID        string
		baseTurn         *string
		status           string
		nativeID         *string
		runtimeVersion   *string
		chunkCount       *int64
		byteCount        *int64
		manifestHash     *string
		checkpointFormat string
		deltaBaseTurn    *string
		contentSHA256    *string
		createdAt        time.Time
	}
	turnRows, err := tx.Query(ctx, `SELECT id::text,node_id::text,account_id::text,base_turn::text,status,
 native_id::text,runtime_version,chunk_count,byte_count,manifest_hash,checkpoint_format,delta_base_turn::text,content_sha256,created_at
 FROM mira_agy_turns WHERE session_id=$1`, sourceID)
	if err != nil {
		return err
	}
	byID := map[string]*agyTurnRow{}
	for turnRows.Next() {
		t := &agyTurnRow{}
		if err = turnRows.Scan(
			&t.id, &t.nodeID, &t.accountID, &t.baseTurn, &t.status,
			&t.nativeID, &t.runtimeVersion, &t.chunkCount, &t.byteCount, &t.manifestHash,
			&t.checkpointFormat, &t.deltaBaseTurn, &t.contentSHA256, &t.createdAt,
		); err != nil {
			turnRows.Close()
			return err
		}
		byID[t.id] = t
	}
	turnRows.Close()
	if err = turnRows.Err(); err != nil {
		return err
	}

	target := byID[targetTurnID]
	if target == nil {
		return claudeError(404, "未找到目标轮次。")
	}
	if target.status != "completed" && target.status != "interrupted" {
		return claudeError(409, "仅支持从已完成或已中断的轮次结束位置分支。")
	}
	if target.nativeID == nil || *target.nativeID == "" ||
		target.runtimeVersion == nil || *target.runtimeVersion == "" ||
		target.chunkCount == nil || *target.chunkCount <= 0 ||
		target.byteCount == nil || *target.byteCount <= 0 ||
		target.manifestHash == nil || len(*target.manifestHash) != 64 {
		return claudeError(409, "该轮次缺少已确认的快照，暂无法从此位置分支。")
	}

	// Walk base_turn lineage backward from targetTurn so orphaned failed attempts
	// are omitted and the cloned chain matches the restored native checkpoint.
	var chain []*agyTurnRow
	seen := map[string]bool{}
	for cur := target; cur != nil && !seen[cur.id]; {
		seen[cur.id] = true
		chain = append(chain, cur)
		if cur.baseTurn == nil || *cur.baseTurn == "" {
			break
		}
		cur = byID[*cur.baseTurn]
	}
	for l, r := 0, len(chain)-1; l < r; l, r = l+1, r-1 {
		chain[l], chain[r] = chain[r], chain[l]
	}

	turnMap := make(map[string]string, len(chain))
	oldTurnIDs := make([]string, 0, len(chain))
	for _, t := range chain {
		newID, err := randomUUID()
		if err != nil {
			return err
		}
		turnMap[t.id] = newID
		oldTurnIDs = append(oldTurnIDs, t.id)
	}

	titleRows, err := tx.Query(ctx, `SELECT title FROM mira_agy_sessions`)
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
	forkTitle := NextForkTitle(srcTitle, usedTitles)

	_, err = tx.Exec(ctx, `INSERT INTO mira_agy_sessions(
 id,creation_digest,node_id,account_id,cwd,title,model,effort,forked_from_session_id,forked_from_turn_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		requestID, digest, srcNode, srcAccount, srcCwd, forkTitle, srcModel, srcEffort, sourceID, targetTurnID,
	)
	if err != nil {
		return err
	}

	// Determine which turns need their checkpoints copied: always include
	// targetTurn's delta dependency chain and compact v2 turns, while skipping
	// older bulky raw-v1 turns prior to targetTurn.
	copyParts := map[string]bool{}
	targetDeltaTurns := map[string]bool{}
	for cur := target; cur != nil && !targetDeltaTurns[cur.id]; {
		targetDeltaTurns[cur.id] = true
		copyParts[cur.id] = true
		if cur.checkpointFormat != agyFormatDeltaV2 || cur.deltaBaseTurn == nil || *cur.deltaBaseTurn == "" {
			break
		}
		next := byID[*cur.deltaBaseTurn]
		if next == nil || !seen[next.id] {
			return claudeError(409, "该轮次增量基线不完整，暂无法分支。")
		}
		cur = next
	}
	for _, t := range chain {
		if t.checkpointFormat == agyFormatZstdV2 || t.checkpointFormat == agyFormatDeltaV2 {
			validChain := true
			visited := map[string]bool{}
			for cur := t; cur != nil && !visited[cur.id]; {
				visited[cur.id] = true
				if cur.checkpointFormat != agyFormatDeltaV2 {
					break
				}
				if cur.deltaBaseTurn == nil || *cur.deltaBaseTurn == "" || !seen[*cur.deltaBaseTurn] {
					validChain = false
					break
				}
				cur = byID[*cur.deltaBaseTurn]
			}
			if validChain {
				for id := range visited {
					copyParts[id] = true
				}
			}
		}
	}

	copyTurnIDs := make([]string, 0, len(copyParts))
	for _, t := range chain {
		var mappedBase, mappedDeltaBase *string
		if t.baseTurn != nil {
			if id, ok := turnMap[*t.baseTurn]; ok {
				mappedBase = &id
			}
		}
		var chunkCount, byteCount *int64
		var manifestHash, contentSHA *string
		format := agyFormatRawV1
		if copyParts[t.id] {
			copyTurnIDs = append(copyTurnIDs, t.id)
			chunkCount, byteCount, manifestHash, contentSHA = t.chunkCount, t.byteCount, t.manifestHash, t.contentSHA256
			format = t.checkpointFormat
			if format == "" {
				format = agyFormatRawV1
			}
			if t.deltaBaseTurn != nil {
				if id, ok := turnMap[*t.deltaBaseTurn]; ok {
					mappedDeltaBase = &id
				}
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO mira_agy_turns(
 id,session_id,node_id,account_id,runtime_id,request_digest,base_turn,status,execution_known,
 native_id,runtime_version,chunk_count,byte_count,manifest_hash,checkpoint_format,delta_base_turn,content_sha256,created_at,inherited)
 VALUES($1,$2,$3,$4,'fork',$5,$6,$7,false,$8,$9,$10,$11,$12,$13,$14,$15,$16,true)`,
			turnMap[t.id], requestID, t.nodeID, t.accountID, agyDigest([]byte("fork:"+t.id)),
			mappedBase, t.status, t.nativeID, t.runtimeVersion, chunkCount, byteCount, manifestHash,
			format, mappedDeltaBase, contentSHA, t.createdAt,
		)
		if err != nil {
			return err
		}
	}

	_, err = tx.Exec(ctx, `INSERT INTO mira_agy_chunks(session_id,hash,body,cold_sha256)
 SELECT DISTINCT $2::uuid,c.hash,c.body,c.cold_sha256
 FROM mira_agy_parts p JOIN mira_agy_chunks c ON c.session_id=p.session_id AND c.hash=p.hash
 WHERE p.session_id=$1::uuid AND p.turn_id=ANY($3::uuid[])
 ON CONFLICT DO NOTHING`, sourceID, requestID, copyTurnIDs)
	if err != nil {
		return err
	}
	for _, t := range chain {
		if !copyParts[t.id] {
			continue
		}
		tag, err := tx.Exec(ctx, `INSERT INTO mira_agy_parts(turn_id,ordinal,session_id,hash,size)
 SELECT $2::uuid,ordinal,$3::uuid,hash,size FROM mira_agy_parts WHERE turn_id=$1::uuid`,
			t.id, turnMap[t.id], requestID,
		)
		if err != nil {
			return err
		}
		if targetDeltaTurns[t.id] && (t.chunkCount == nil || tag.RowsAffected() != *t.chunkCount) {
			return claudeError(409, "该轮次快照分片不完整，暂无法分支。")
		}
	}

	type agyEventRow struct {
		seq       int64
		turnID    string
		payload   []byte
		digest    []byte
		cold      *string
		createdAt time.Time
	}
	evRows, err := tx.Query(ctx, `SELECT seq,turn_id::text,payload,digest,cold_sha256,created_at FROM mira_agy_events
 WHERE session_id=$1 AND turn_id=ANY($2::uuid[]) ORDER BY seq`, sourceID, oldTurnIDs)
	if err != nil {
		return err
	}
	events := []agyEventRow{}
	for evRows.Next() {
		var ev agyEventRow
		if err = evRows.Scan(&ev.seq, &ev.turnID, &ev.payload, &ev.digest, &ev.cold, &ev.createdAt); err != nil {
			evRows.Close()
			return err
		}
		events = append(events, ev)
	}
	evRows.Close()
	if err = evRows.Err(); err != nil {
		return err
	}

	oldSeqToNew := make(map[int64]int64, len(events))
	var latestProse int64
	for i, ev := range events {
		newSeq := int64(i + 1)
		oldSeqToNew[ev.seq] = newSeq
		newEventID, err := randomUUID()
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO mira_agy_events(session_id,seq,turn_id,event_id,payload,digest,cold_sha256,created_at)
 VALUES($1,$2,$3,$4,$5::json,$6,$7,$8)`,
			requestID, newSeq, turnMap[ev.turnID], newEventID, string(ev.payload), ev.digest, ev.cold, ev.createdAt,
		)
		if err != nil {
			return err
		}
		if agyEventIsAssistantProse(ev.payload) {
			latestProse = newSeq
		}
	}

	type agyMsgRow struct {
		itemSeq    int64
		role       string
		body       string
		recordedAt *time.Time
	}
	msgRows, err := tx.Query(ctx, `SELECT item_seq,role,body,recorded_at FROM mira_conversation_messages
 WHERE engine='antigravity' AND store_id='' AND thread_id=$1 AND generation=1 ORDER BY item_seq`, sourceID)
	if err != nil {
		return err
	}
	msgs := []agyMsgRow{}
	for msgRows.Next() {
		var m agyMsgRow
		if err = msgRows.Scan(&m.itemSeq, &m.role, &m.body, &m.recordedAt); err != nil {
			msgRows.Close()
			return err
		}
		if _, ok := oldSeqToNew[m.itemSeq]; ok {
			msgs = append(msgs, m)
		}
	}
	msgRows.Close()
	if err = msgRows.Err(); err != nil {
		return err
	}
	for _, m := range msgs {
		_, err = tx.Exec(ctx, `INSERT INTO mira_conversation_messages(engine,store_id,thread_id,generation,item_seq,role,body,recorded_at)
 VALUES('antigravity','',$1,1,$2,$3,$4,$5)`,
			requestID, oldSeqToNew[m.itemSeq], m.role, m.body, m.recordedAt,
		)
		if err != nil {
			return err
		}
	}

	eventCount := int64(len(events))
	_, err = tx.Exec(ctx, `UPDATE mira_agy_sessions SET saved_turn=$2,next_seq=$3,read_seq=$4,latest_prose=$5 WHERE id=$1`,
		requestID, turnMap[targetTurnID], eventCount+1, eventCount, latestProse,
	)
	if err != nil {
		return err
	}
	if err = agyRefreshSessionUsageTx(ctx, tx, requestID); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]string{"sessionId": requestID})
}
