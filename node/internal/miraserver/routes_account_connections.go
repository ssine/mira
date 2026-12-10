package miraserver

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/accountegress"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

func validFlowID(id string) bool {
	if len(id) != 64 {
		return false
	}
	_, e := hex.DecodeString(id)
	return e == nil
}

func (server *Server) routeAccountConnections(ctx context.Context, w http.ResponseWriter, r *http.Request) (bool, error) {
	p := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(p) != 5 || p[0] != "v1" {
		return false, nil
	}
	if p[1] == "nodes" && p[3] == "account-connections" && claudeUUID(p[2]) && claudeUUID(p[4]) {
		if r.Method != http.MethodPost {
			return true, foundation.WriteErrorJSON(w, 405, "POST required", "method_not_allowed")
		}
		actor, e := server.authorize(ctx, w, r, "node", authOptions{ClientType: "node", NodeID: p[2]})
		if actor == nil || e != nil {
			return true, e
		}
		var body struct {
			Records []accountegress.Connection `json:"records"`
		}
		if e = foundation.ReadJSON(r, &body, 256<<10); e != nil {
			return true, e
		}
		if len(body.Records) == 0 || len(body.Records) > 65 {
			return true, foundation.WriteErrorJSON(w, 400, "invalid connection batch", "invalid_records")
		}
		for _, c := range body.Records {
			if !c.Valid() || !validFlowID(c.ID) || c.Account != p[4] {
				return true, foundation.WriteErrorJSON(w, 400, "invalid connection record", "invalid_records")
			}
		}
		var owns bool
		if e = server.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_node_codex_accounts WHERE node_id=$1 AND node_account_id=$2 UNION ALL SELECT 1 FROM mira_claude_accounts WHERE node_id=$1 AND node_account_id=$2 UNION ALL SELECT 1 FROM mira_agy_accounts WHERE node_id=$1 AND node_account_id=$2)`, actor.NodeID, p[4]).Scan(&owns); e != nil {
			return true, e
		}
		if !owns {
			return true, foundation.WriteErrorJSON(w, 404, "account not found on Node", "not_found")
		}
		// Re-encode the typed metadata before storage, so unknown input fields cannot become a payload channel.
		data, e := json.Marshal(body.Records)
		if e != nil {
			return true, e
		}
		_, e = server.pool.Exec(ctx, `INSERT INTO mira_account_connections(node_id,node_account_id,event_id,started_at,record)
  SELECT $1,$2, item->>'id',(item->>'start')::timestamptz,item FROM jsonb_array_elements($3::jsonb) item
  ON CONFLICT(node_id,event_id) DO NOTHING`, actor.NodeID, p[4], data)
		if e != nil {
			return true, e
		}
		return true, writeJSON(w, 200, map[string]any{"accepted": len(body.Records)})
	}
	if p[1] != "accounts" || p[4] != "connections" {
		return false, nil
	}
	if r.Method != http.MethodGet {
		return true, foundation.WriteErrorJSON(w, 405, "GET required", "method_not_allowed")
	}
	actor, e := server.authorize(ctx, w, r, "admin", authOptions{})
	if actor == nil || e != nil {
		return true, e
	}
	table, ok := accountEgressTable(p[2])
	if !ok || !claudeUUID(p[3]) {
		return true, foundation.WriteErrorJSON(w, 404, "unknown account", "not_found")
	}
	column := "node_account_id"
	if p[2] == "codex" {
		column = "account_id"
	}
	var key string
	if e = server.pool.QueryRow(ctx, "SELECT "+column+"::text FROM "+table+" WHERE node_account_id=$1", p[3]).Scan(&key); e != nil {
		if errors.Is(e, pgx.ErrNoRows) {
			return true, foundation.WriteErrorJSON(w, 404, "unknown account", "not_found")
		}
		return true, e
	}
	q := r.URL.Query()
	domain := q.Get("target")
	node := q.Get("node")
	scope := q.Get("scope")
	if len(domain) > 253 || node != "" && !claudeUUID(node) {
		return true, foundation.WriteErrorJSON(w, 400, "invalid connection filter", "invalid_filter")
	}
	var before, after *time.Time
	for name, dst := range map[string]**time.Time{"before": &before, "after": &after} {
		if q.Get(name) != "" {
			t, e := time.Parse(time.RFC3339Nano, q.Get(name))
			if e != nil {
				return true, foundation.WriteErrorJSON(w, 400, "invalid timestamp", "invalid_filter")
			}
			*dst = &t
		}
	}
	cursor := q.Get("cursor")
	if cursor != "" && (before == nil || !validFlowID(cursor)) {
		return true, foundation.WriteErrorJSON(w, 400, "invalid cursor", "invalid_filter")
	}
	sql := `SELECT c.node_id::text,c.started_at,c.record,c.observed_at FROM mira_account_connections c
 JOIN ` + table + ` a ON a.node_account_id=c.node_account_id AND a.node_id=c.node_id WHERE a.` + column + `=$1
 AND ($2='' OR c.node_id=NULLIF($2,'')::uuid)
 AND ($3='' OR strpos(lower(COALESCE(c.record->>'host','')),lower($3))>0 OR c.record->>'address'=$3
 OR EXISTS(SELECT 1 FROM jsonb_array_elements_text(c.record->'candidates') n WHERE strpos(lower(n),lower($3))>0))
 AND ($4='' OR c.record->>'scope'=$4 OR ($4='error' AND COALESCE(c.record->>'error','')<>''))
 AND ($5::timestamptz IS NULL OR (c.started_at,c.event_id)<($5::timestamptz,$6))
 AND ($7::timestamptz IS NULL OR c.started_at>=$7) ORDER BY c.started_at DESC,c.event_id DESC LIMIT 101`
	rows, e := server.pool.Query(ctx, sql, key, node, domain, scope, before, cursor, after)
	if e != nil {
		return true, e
	}
	defer rows.Close()
	type item struct {
		accountegress.Connection
		NodeID string    `json:"nodeId"`
		Synced time.Time `json:"syncedAt"`
	}
	records := []item{}
	hasMore := false
	var nextTime time.Time
	for rows.Next() {
		var it item
		var raw []byte
		var stamp time.Time
		if e = rows.Scan(&it.NodeID, &stamp, &raw, &it.Synced); e != nil {
			return true, e
		}
		if len(records) == 100 {
			hasMore = true
			break
		}
		if e = json.Unmarshal(raw, &it.Connection); e != nil {
			return true, e
		}
		records = append(records, it)
		nextTime = stamp
	}
	if e = rows.Err(); e != nil {
		return true, e
	}
	return true, writeJSON(w, 200, map[string]any{"records": records, "hasMore": hasMore, "before": nextTime})
}
