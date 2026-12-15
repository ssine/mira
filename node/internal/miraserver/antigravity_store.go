package miraserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/coldstore"
)

// Only the reserved turn's Node can read its base checkpoint or stage a successor.
// Chunks are immutable and deduplicated within a session. The head advances in
// the same transaction as the completion receipt and terminal event.
const (
	agyChunkSize     = 1 << 20
	agyFormatRawV1   = "raw-v1"
	agyFormatZstdV2  = "zstd-v2"
	agyFormatDeltaV2 = "delta-v2"
	agyMaxDeltaDepth = 128
)

func agyDigest(b []byte) []byte { h := sha256.Sum256(b); return h[:] }
func agyHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
func agyBody(r *http.Request, n int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r.Body, n+1))
	if int64(len(data)) > n {
		return nil, claudeError(413, "Request is too large")
	}
	return data, err
}

type agyChainLink struct {
	TurnID        string `json:"turnId"`
	Format        string `json:"format"`
	Count         int64  `json:"chunks"`
	Bytes         int64  `json:"bytes"`
	Hash          string `json:"hash"`
	ContentSHA256 string `json:"contentSha256,omitempty"`
}

type agyCheckpoint struct {
	TurnID        string         `json:"turnId,omitempty"`
	NativeID      string         `json:"nativeId"`
	Version       string         `json:"version"`
	Count         int64          `json:"chunks"`
	Bytes         int64          `json:"bytes"`
	Hash          string         `json:"hash"`
	Error         string         `json:"error,omitempty"`
	Interrupted   bool           `json:"interrupted,omitempty"`
	Fork          bool           `json:"fork,omitempty"`
	Format        string         `json:"format,omitempty"`
	DeltaBaseTurn string         `json:"deltaBaseTurn,omitempty"`
	ContentSHA256 string         `json:"contentSha256,omitempty"`
	Chain         []agyChainLink `json:"chain,omitempty"`
}

func agyLoadDeltaChain(ctx context.Context, tx pgx.Tx, sessionID, headTurnID string) (agyCheckpoint, error) {
	var head agyCheckpoint
	seen := map[string]bool{}
	chain := make([]agyChainLink, 0, 8)
	cur := headTurnID
	for cur != "" {
		if seen[cur] || len(chain) >= agyMaxDeltaDepth {
			return head, claudeError(409, "Antigravity checkpoint delta chain is invalid")
		}
		seen[cur] = true
		var link agyChainLink
		var status, nativeID, version, deltaBase, contentSHA string
		var inherited bool
		err := tx.QueryRow(ctx, `SELECT status,coalesce(native_id::text,''),coalesce(runtime_version,''),coalesce(chunk_count,0),coalesce(byte_count,0),coalesce(manifest_hash,''),inherited,checkpoint_format,coalesce(delta_base_turn::text,''),coalesce(content_sha256,'')
 FROM mira_agy_turns WHERE id=$1 AND session_id=$2`, cur, sessionID).Scan(
			&status, &nativeID, &version, &link.Count, &link.Bytes, &link.Hash, &inherited, &link.Format, &deltaBase, &contentSHA,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return head, claudeError(409, "Confirmed checkpoint link is missing")
		}
		if err != nil {
			return head, err
		}
		if (status != "completed" && status != "interrupted") || link.Count <= 0 || link.Bytes <= 0 || len(link.Hash) != 64 {
			return head, claudeError(409, "Confirmed checkpoint link is incomplete")
		}
		link.TurnID = cur
		link.ContentSHA256 = contentSHA
		if len(chain) == 0 {
			head = agyCheckpoint{
				TurnID:        cur,
				NativeID:      nativeID,
				Version:       version,
				Count:         link.Count,
				Bytes:         link.Bytes,
				Hash:          link.Hash,
				Fork:          inherited,
				Format:        link.Format,
				DeltaBaseTurn: deltaBase,
				ContentSHA256: contentSHA,
			}
		}
		chain = append(chain, link)
		if link.Format == agyFormatDeltaV2 {
			if deltaBase == "" {
				return head, claudeError(409, "Delta checkpoint is missing its base turn")
			}
			cur = deltaBase
			continue
		}
		if deltaBase != "" {
			return head, claudeError(409, "Keyframe checkpoint has unexpected delta base")
		}
		break
	}
	if len(chain) == 0 || chain[len(chain)-1].Format == agyFormatDeltaV2 {
		return head, claudeError(409, "Antigravity checkpoint chain is missing a keyframe")
	}
	for l, r := 0, len(chain)-1; l < r; l, r = l+1, r-1 {
		chain[l], chain[r] = chain[r], chain[l]
	}
	head.Chain = chain
	return head, nil
}

func agyServePart(ctx context.Context, tx pgx.Tx, w http.ResponseWriter, turnID string, ordinal int64) error {
	var data []byte
	var hash string
	var cold *string
	err := tx.QueryRow(ctx, `SELECT c.body,p.hash,c.cold_sha256 FROM mira_agy_parts p JOIN mira_agy_chunks c USING(session_id,hash) WHERE p.turn_id=$1 AND p.ordinal=$2`, turnID, ordinal).Scan(&data, &hash, &cold)
	if errors.Is(err, pgx.ErrNoRows) {
		return claudeError(409, "Confirmed checkpoint part is missing")
	}
	if err != nil {
		return err
	}
	if data, err = coldstore.Hydrate(ctx, data, cold); err != nil {
		return err
	}
	if hex.EncodeToString(agyDigest(data)) != hash {
		return claudeError(409, "Checkpoint part is damaged")
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, err = w.Write(data)
	return err
}

func (s *Server) agyStorage(ctx context.Context, w http.ResponseWriter, r *http.Request, node string, parts []string) error {
	if len(parts) < 2 || !claudeUUID(parts[0]) {
		return claudeError(404, "Unknown Antigravity turn")
	}
	turn, op := parts[0], parts[1]
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var id, status, active, base string
	var complete []byte
	// Acquire the session lock first, then read the turn in a fresh statement.
	// A concurrent identical finish may commit while this transaction waits.
	err = tx.QueryRow(ctx, `SELECT s.id::text FROM mira_agy_sessions s JOIN mira_agy_turns t ON t.session_id=s.id WHERE t.id=$1 AND t.node_id=$2 FOR UPDATE OF s`, turn, node).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return claudeError(403, "This Node does not own the turn")
	}
	if err != nil {
		return err
	}
	err = tx.QueryRow(ctx, `SELECT t.status,coalesce(s.active_turn::text,''),coalesce(t.base_turn::text,''),t.completion_digest
 FROM mira_agy_turns t JOIN mira_agy_sessions s ON s.id=t.session_id WHERE t.id=$1`, turn).Scan(&status, &active, &base, &complete)
	if err != nil {
		return err
	}
	if op == "finish" && len(parts) == 2 && r.Method == "POST" {
		raw, e := agyBody(r, 32<<10)
		if e != nil {
			return e
		}
		if complete != nil {
			if !bytes.Equal(complete, agyDigest(raw)) {
				return claudeError(409, "Completion receipt differs")
			}
			return writeJSON(w, 200, map[string]bool{"ok": true})
		}
		if active != turn || status != "running" {
			return claudeError(409, "Turn is no longer active")
		}
		var c agyCheckpoint
		if json.Unmarshal(raw, &c) != nil {
			return claudeError(400, "Invalid checkpoint")
		}
		if err = s.agyFinish(ctx, tx, id, turn, base, c, raw); err != nil {
			return err
		}
	} else {
		if active != turn || status != "running" {
			return claudeError(409, "Turn is no longer active")
		}
		switch {
		case op == "base" && len(parts) == 2 && r.Method == "GET":
			if base == "" {
				return writeJSON(w, 200, nil)
			}
			c, err := agyLoadDeltaChain(ctx, tx, id, base)
			if err != nil {
				return err
			}
			return writeJSON(w, 200, c)
		case op == "chain" && len(parts) == 4 && claudeUUID(parts[2]) && r.Method == "GET":
			if base == "" {
				return claudeError(404, "No base checkpoint")
			}
			n, e := strconv.ParseInt(parts[3], 10, 64)
			if e != nil || n < 0 {
				return claudeError(400, "Invalid part ordinal")
			}
			meta, err := agyLoadDeltaChain(ctx, tx, id, base)
			if err != nil {
				return err
			}
			allowed := false
			for _, link := range meta.Chain {
				if link.TurnID == parts[2] {
					allowed = true
					break
				}
			}
			if !allowed {
				return claudeError(403, "Turn is not in this checkpoint chain")
			}
			return agyServePart(ctx, tx, w, parts[2], n)
		case (op == "base" || op == "parts") && len(parts) == 3:
			n, e := strconv.ParseInt(parts[2], 10, 64)
			if e != nil || n < 0 {
				return claudeError(400, "Invalid part ordinal")
			}
			if op == "base" && r.Method == "GET" && base != "" {
				return agyServePart(ctx, tx, w, base, n)
			}
			if op != "parts" || r.Method != "PUT" {
				return claudeError(405, "Invalid checkpoint operation")
			}
			data, e := agyBody(r, agyChunkSize)
			if e != nil {
				return e
			}
			if len(data) == 0 {
				return claudeError(400, "Empty checkpoint part")
			}
			hash := hex.EncodeToString(agyDigest(data))
			stored, media, e := coldstore.PackChunk(ctx, tx, data)
			if e != nil {
				return e
			}
			_, err = tx.Exec(ctx, `INSERT INTO mira_agy_chunks(session_id,hash,body,cold_sha256) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, id, hash, stored, media)
			if err != nil {
				return err
			}
			tag, e := tx.Exec(ctx, `INSERT INTO mira_agy_parts VALUES($1,$2,$3,$4,$5) ON CONFLICT(turn_id,ordinal) DO UPDATE SET hash=excluded.hash WHERE mira_agy_parts.hash=excluded.hash`, turn, n, id, hash, len(data))
			if e != nil {
				return e
			}
			if tag.RowsAffected() == 0 {
				return claudeError(409, "Checkpoint part already has different content")
			}
		case op == "events" && len(parts) == 3 && claudeUUID(parts[2]) && r.Method == "POST":
			data, e := agyBody(r, 64<<20)
			if e != nil {
				return e
			}
			if !json.Valid(data) {
				return claudeError(400, "Invalid Antigravity event")
			}
			if err = agyAppendEvent(ctx, tx, id, turn, parts[2], data); err != nil {
				return err
			}
		case op == "subagents" && len(parts) == 2 && r.Method == "POST":
			data, e := agyBody(r, 8<<20)
			if e != nil {
				return e
			}
			threads, e := agyStoreSubagents(ctx, tx, id, turn, data)
			if e != nil {
				return e
			}
			if err = tx.Commit(ctx); err != nil {
				return err
			}
			return writeJSON(w, 200, map[string]any{"ok": true, "threads": threads})
		default:
			return claudeError(404, "Unknown Antigravity storage operation")
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]bool{"ok": true})
}

func agyAppendEvent(ctx context.Context, tx pgx.Tx, id, turn, operation string, raw []byte) error {
	digest := agyDigest(raw)
	var old []byte
	var owner string
	err := tx.QueryRow(ctx, "SELECT turn_id::text,digest FROM mira_agy_events WHERE event_id=$1", operation).Scan(&owner, &old)
	if err == nil {
		if owner != turn || !bytes.Equal(old, digest) {
			return claudeError(409, "Event operation already used")
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var seq int64
	err = tx.QueryRow(ctx, `UPDATE mira_agy_sessions SET next_seq=next_seq+1,updated_at=now() WHERE id=$1 RETURNING next_seq-1`, id).Scan(&seq)
	if err != nil {
		return err
	}
	stored, media, err := coldstore.Pack(ctx, tx, raw)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO mira_agy_events(session_id,seq,turn_id,event_id,payload,digest,cold_sha256) VALUES($1,$2,$3,$4,$5::json,$6,$7)`, id, seq, turn, operation, stored, digest, media)
	if err != nil {
		return err
	}
	// Index only known prose. ACP tool content is an array and future ACP
	// notifications can carry arbitrary shapes. The original event remains canonical.
	var p map[string]any
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	var role, body string
	update, _ := p["update"].(map[string]any)
	eventType, _ := p["type"].(string)
	sessionUpdate, _ := update["sessionUpdate"].(string)
	usageRelevant := eventType == "user" || eventType == "steer_ack" || eventType == "result" || eventType == "finished" || sessionUpdate == "config_option_update"
	if eventType == "user" {
		role = "user"
		body, _ = p["text"].(string)
	} else if sessionUpdate == "agent_message_chunk" {
		content, _ := update["content"].(map[string]any)
		if content["type"] == "text" {
			role = "assistant"
			body, _ = content["text"].(string)
		}
	}
	if body != "" {
		if role == "assistant" {
			if _, err = tx.Exec(ctx, "UPDATE mira_agy_sessions SET latest_prose=$2 WHERE id=$1", id, seq); err != nil {
				return err
			}
		}
		body = stringsNoNUL(body)
		merged := false
		if role == "assistant" {
			// Join consecutive stream fragments so a phrase spanning two chunks is searchable.
			tag, e := tx.Exec(ctx, `UPDATE mira_conversation_messages SET body=body||$3
     WHERE engine='antigravity' AND store_id='' AND thread_id=$1 AND generation=1 AND role='assistant' AND octet_length(body)<65536 AND item_seq=(
       SELECT max(item_seq) FROM mira_conversation_messages WHERE engine='antigravity' AND store_id='' AND thread_id=$1 AND generation=1)
     AND EXISTS(SELECT 1 FROM mira_agy_events WHERE session_id=$1::text::uuid AND seq=$2::bigint-1 AND turn_id=$4 AND payload::text ~ '"sessionUpdate"[[:space:]]*:[[:space:]]*"agent_message_chunk"')`, id, seq, body, turn)
			if e != nil {
				return e
			}
			merged = tag.RowsAffected() > 0
		}
		if !merged {
			if _, err = tx.Exec(ctx, `INSERT INTO mira_conversation_messages(engine,store_id,thread_id,generation,item_seq,role,body,recorded_at) VALUES('antigravity','',$1,1,$2,$3,$4,now())`, id, seq, role, body); err != nil {
				return err
			}
		}
	}
	if usageRelevant {
		return agyRefreshSessionUsageTx(ctx, tx, id)
	}
	return nil
}
func (s *Server) agyFinish(ctx context.Context, tx pgx.Tx, id, turn, baseTurn string, c agyCheckpoint, raw []byte) error {
	status := "failed"
	format := c.Format
	deltaBase := c.DeltaBaseTurn
	contentSHA := c.ContentSHA256
	if c.Error == "" {
		if format == "" {
			format = agyFormatRawV1
		}
		if !claudeUUID(c.NativeID) || len(c.Version) == 0 || len(c.Version) > 128 || c.Count <= 0 || c.Bytes <= 0 || len(c.Hash) != 64 {
			return claudeError(400, "Incomplete native checkpoint")
		}
		switch format {
		case agyFormatRawV1:
			if deltaBase != "" || (contentSHA != "" && !agyHex64(contentSHA)) {
				return claudeError(400, "Invalid raw checkpoint metadata")
			}
		case agyFormatZstdV2:
			if deltaBase != "" || !agyHex64(contentSHA) {
				return claudeError(400, "Invalid compressed checkpoint metadata")
			}
		case agyFormatDeltaV2:
			if !claudeUUID(deltaBase) || deltaBase != baseTurn || !agyHex64(contentSHA) {
				return claudeError(400, "Invalid delta checkpoint base")
			}
			baseMeta, err := agyLoadDeltaChain(ctx, tx, id, deltaBase)
			if err != nil {
				return err
			}
			if (baseMeta.Format != agyFormatZstdV2 && baseMeta.Format != agyFormatDeltaV2) || len(baseMeta.Chain) >= agyMaxDeltaDepth {
				return claudeError(409, "Delta checkpoint requires a compatible base chain")
			}
		default:
			return claudeError(400, "Unsupported checkpoint format")
		}
		rows, err := tx.Query(ctx, `SELECT ordinal,hash,size FROM mira_agy_parts WHERE turn_id=$1 ORDER BY ordinal`, turn)
		if err != nil {
			return err
		}
		h := sha256.New()
		var count, total int64
		for rows.Next() {
			var n, size int64
			var hash string
			if err = rows.Scan(&n, &hash, &size); err != nil {
				rows.Close()
				return err
			}
			if n != count {
				rows.Close()
				return claudeError(409, "Missing checkpoint part")
			}
			fmt.Fprintln(h, hash)
			count++
			total += size
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		if c.Count != count || c.Bytes != total || c.Hash != hex.EncodeToString(h.Sum(nil)) {
			return claudeError(409, "Checkpoint manifest mismatch")
		}
		status = "completed"
		if c.Interrupted {
			status = "interrupted"
		}
		_, err = tx.Exec(ctx, `UPDATE mira_agy_sessions SET saved_turn=$2 WHERE id=$1`, id, turn)
		if err != nil {
			return err
		}
	} else {
		if len(c.Error) > 4096 {
			return claudeError(400, "Invalid error length")
		}
		format, deltaBase, contentSHA = agyFormatRawV1, "", ""
		// Failed turns never become recoverable; reclaim any staged parts and
		// unreferenced chunks immediately in separate statements so the chunk
		// cleanup observes the deleted parts.
		if _, err := tx.Exec(ctx, `DELETE FROM mira_agy_parts WHERE turn_id=$1`, turn); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM mira_agy_chunks c WHERE c.session_id=$1 AND NOT EXISTS (SELECT 1 FROM mira_agy_parts p WHERE p.session_id=c.session_id AND p.hash=c.hash)`, id); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE mira_agy_turns SET status=$2,native_id=NULLIF($3,'')::uuid,runtime_version=$4,chunk_count=$5,byte_count=$6,manifest_hash=$7,completion_digest=$8,checkpoint_format=$9,delta_base_turn=NULLIF($10,'')::uuid,content_sha256=NULLIF($11,'') WHERE id=$1`, turn, status, c.NativeID, c.Version, c.Count, c.Bytes, c.Hash, agyDigest(raw), format, deltaBase, contentSHA)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE mira_agy_sessions SET active_turn=NULL WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if err = agySettleSubagents(ctx, tx, id, status); err != nil {
		return err
	}
	ev, _ := json.Marshal(map[string]any{"type": "finished", "status": status, "error": c.Error})
	op, err := randomUUID()
	if err != nil {
		return err
	}
	return agyAppendEvent(ctx, tx, id, turn, op, ev)
}
