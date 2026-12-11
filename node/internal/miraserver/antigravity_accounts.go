package miraserver

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

func (s *Server) agyAccounts(ctx context.Context, w http.ResponseWriter, r *http.Request, p []string, actor *foundation.Principal) error {
	if len(p) == 0 && r.Method == "POST" {
		b, e := s.readBody(r)
		if e != nil {
			return e
		}
		node, name, auth := claudeString(b, "nodeId"), strings.TrimSpace(claudeString(b, "name")), claudeString(b, "authType")
		if !claudeUUID(node) || name == "" || len(name) > 128 || (auth != "api_key" && auth != "google") {
			return claudeError(400, "Choose a Node, name and authentication method")
		}
		n, e := s.nodes.Get(ctx, node, false)
		if e != nil {
			return e
		}
		if n == nil || n.ApprovalStatus != "approved" || n.Capabilities["antigravityRuntimeV1"] != true {
			return claudeError(409, "Antigravity unavailable")
		}
		id, e := randomUUID()
		if e != nil {
			return e
		}
		tx, e := s.pool.Begin(ctx)
		if e != nil {
			return e
		}
		defer tx.Rollback(ctx)
		_, e = tx.Exec(ctx, "INSERT INTO mira_agy_accounts(node_account_id,node_id,name,auth_type) VALUES($1,$2,$3,$4)", id, node, name, auth)
		if e != nil {
			return e
		}
		e = foundation.AppendAudit(ctx, tx, foundation.AuditEvent{Action: "antigravity_account.created", Principal: actor, TargetNodeID: node, Request: r, Metadata: map[string]any{"nodeAccountId": id}}, s.config.Foundation.TrustProxyHeaders)
		if e != nil {
			return e
		}
		if e = tx.Commit(ctx); e != nil {
			return e
		}
		return writeJSON(w, 200, map[string]any{"engine": agyEngine, "nodeAccountId": id, "nodeId": node, "name": name, "authType": auth, "configured": false, "enabled": true})
	}
	if len(p) < 1 || len(p) > 3 || !claudeUUID(p[0]) {
		return claudeError(404, "Unknown Antigravity account")
	}
	id := p[0]
	if len(p) == 2 && r.Method == "GET" {
		switch p[1] {
		case "usage":
			return s.accountPlanUsage(ctx, w, r, id, googlePlan)
		case "usage-history":
			return s.accountPlanHistory(ctx, w, r, id, googlePlan)
		}
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var node, auth string
	var enabled, deleted bool
	e = tx.QueryRow(ctx, "SELECT node_id::text,auth_type,enabled,deleted_at IS NOT NULL FROM mira_agy_accounts WHERE node_account_id=$1 FOR UPDATE", id).Scan(&node, &auth, &enabled, &deleted)
	if errors.Is(e, pgx.ErrNoRows) {
		return claudeError(404, "Account not found")
	}
	if e != nil {
		return e
	}
	if len(p) == 1 && r.Method == "DELETE" {
		if deleted {
			return writeJSON(w, 200, map[string]bool{"ok": true})
		}
		var busy bool
		e = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM mira_agy_turns WHERE account_id=$1 AND status='running')", id).Scan(&busy)
		if e != nil {
			return e
		}
		if busy {
			return claudeError(409, "This account has an active turn")
		}
		if enabled {
			return &foundation.HTTPError{Status: 409, Code: "account_busy", Message: "请先停用此账号，再删除账号；历史会话会保留"}
		}
		if _, e = tx.Exec(ctx, "UPDATE mira_agy_accounts SET deleted_at=now(),enabled=false,revision=revision+1 WHERE node_account_id=$1", id); e != nil {
			return e
		}
		if e = foundation.AppendAudit(ctx, tx, foundation.AuditEvent{Action: "antigravity_account.deleted", Principal: actor, TargetNodeID: node, Request: r, Metadata: map[string]any{"nodeAccountId": id}}, s.config.Foundation.TrustProxyHeaders); e != nil {
			return e
		}
		if e = tx.Commit(ctx); e != nil {
			return e
		}
		return writeJSON(w, 200, map[string]bool{"ok": true})
	}
	if deleted {
		return &foundation.HTTPError{Status: 409, Code: "account_deleted", Message: "此账号已删除"}
	}
	var busy bool
	e = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM mira_agy_turns WHERE account_id=$1 AND status='running')", id).Scan(&busy)
	if e != nil {
		return e
	}
	if busy {
		return claudeError(409, "This account has an active turn")
	}
	if len(p) == 1 && r.Method == "PATCH" {
		b, e := s.readBody(r)
		if e != nil {
			return e
		}
		if name, ok := b["name"].(string); ok {
			name = strings.TrimSpace(name)
			if name == "" || len(name) > 128 {
				return claudeError(400, "Invalid name")
			}
			_, e = tx.Exec(ctx, "UPDATE mira_agy_accounts SET name=$2 WHERE node_account_id=$1", id, name)
			if e != nil {
				return e
			}
		}
		if enabled, ok := b["enabled"].(bool); ok {
			_, e = tx.Exec(ctx, "UPDATE mira_agy_accounts SET enabled=$2 WHERE node_account_id=$1", id, enabled)
			if e != nil {
				return e
			}
		}
		if e = tx.Commit(ctx); e != nil {
			return e
		}
		return writeJSON(w, 200, map[string]bool{"ok": true})
	}
	if len(p) < 2 {
		return claudeError(405, "Unknown account operation")
	}
	action := strings.Join(p[1:], "/")
	var b map[string]any
	if r.Method == "POST" {
		b, e = s.readBody(r)
		if e != nil {
			return e
		}
	} else if action == "login" && r.Method == "GET" {
		action = "login/status"
		b = map[string]any{"sessionId": r.URL.Query().Get("sessionId")}
	} else {
		return claudeError(405, "Unknown account operation")
	}
	switch action {
	case "configure":
	case "login", "login/status", "login/complete", "login/cancel", "logout":
		if auth != "google" {
			return claudeError(409, "Choose a Google account")
		}
	default:
		return claudeError(404, "Unknown account operation")
	}
	params := map[string]any{"action": "account/" + action, "account": id, "authType": auth}
	for _, k := range []string{"apiKey", "baseUrl", "model", "sessionId", "code"} {
		if v, ok := b[k].(string); ok {
			if len(v) > 16384 {
				return claudeError(400, "Invalid account setting")
			}
			params[k] = v
		}
	}
	if auth == "google" && action == "configure" {
		delete(params, "apiKey")
		params["baseUrl"] = ""
	}
	result, e := s.agyInvoke(ctx, node, params)
	if e != nil {
		return e
	}
	m, _ := result.(map[string]any)
	configured, has := m["configured"].(bool)
	if has {
		_, e = tx.Exec(ctx, "UPDATE mira_agy_accounts SET configured=$2,revision=revision+1 WHERE node_account_id=$1 AND configured<>$2", id, configured)
		if e != nil {
			return e
		}
	}
	if configured && m["status"] == "completed" && claudeString(m, "sessionId") != "" {
		_, e = tx.Exec(ctx, "UPDATE mira_agy_accounts SET login_session=$2,credential_revision=credential_revision+1,revision=revision+1 WHERE node_account_id=$1 AND login_session<>$2", id, claudeString(m, "sessionId"))
		if e != nil {
			return e
		}
	}
	if action == "logout" {
		_, e = tx.Exec(ctx, "UPDATE mira_agy_accounts SET login_session='',credential_revision=credential_revision+1 WHERE node_account_id=$1", id)
		if e != nil {
			return e
		}
	}
	if action == "configure" {
		_, e = tx.Exec(ctx, "UPDATE mira_agy_accounts SET model=$2,base_url=COALESCE($3,base_url),revision=revision+1 WHERE node_account_id=$1", id, claudeString(b, "model"), params["baseUrl"])
		if e != nil {
			return e
		}
	}
	if e = tx.Commit(ctx); e != nil {
		return e
	}
	return writeJSON(w, 200, result)
}
