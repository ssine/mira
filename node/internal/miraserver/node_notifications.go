package miraserver

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
	"github.com/ssine/mira/node/internal/miraserver/views"
)

func (server *Server) routeNodeNotifications(ctx context.Context, w http.ResponseWriter, r *http.Request) (bool, error) {
	if r.URL.Path == "/v1/notifications/alerts" {
		return true, server.postNodeAlert(ctx, w, r)
	}
	if r.URL.Path == "/v1/notifications/alerts/dismiss" {
		return true, server.dismissNodeAlerts(ctx, w, r)
	}
	if r.URL.Path != "/v1/push/node-subscription" {
		return false, nil
	}
	principal, err := server.authorize(ctx, w, r, "admin", authOptions{CSRF: true})
	if err != nil || principal == nil {
		return true, err
	}
	key := r.URL.Query().Get("nodeKey")
	if r.Method != http.MethodGet {
		if r.Method != http.MethodPost && r.Method != http.MethodDelete {
			return true, foundation.WriteErrorJSON(w, 405, "method not allowed", "method_not_allowed")
		}
		var body struct {
			NodeKey string `json:"nodeKey"`
		}
		if err = foundation.ReadJSON(r, &body, 1024); err != nil {
			return true, err
		}
		key = body.NodeKey
	}
	if len(key) == 0 || len(key) > 256 {
		return true, foundation.WriteErrorJSON(w, 400, "无效的设备", "invalid_node")
	}
	tx, err := server.pool.Begin(ctx)
	if err != nil {
		return true, err
	}
	defer tx.Rollback(ctx)
	var nodeID string
	err = tx.QueryRow(ctx, `SELECT node_id FROM codex_nodes WHERE node_key=$1 AND platform='android' AND approval_status='approved' FOR UPDATE`, key).Scan(&nodeID)
	if err == pgx.ErrNoRows {
		return true, foundation.WriteErrorJSON(w, 404, "请先连接并批准这台 Android 设备", "node_not_found")
	}
	if err != nil {
		return true, err
	}
	enabled := false
	switch r.Method {
	case http.MethodGet:
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_node_notification_subscriptions WHERE node_id=$1 AND session_id=$2)`, nodeID, principal.SessionID).Scan(&enabled)
	case http.MethodDelete:
		_, err = tx.Exec(ctx, `DELETE FROM mira_node_notification_subscriptions WHERE node_id=$1 AND session_id=$2`, nodeID, principal.SessionID)
	case http.MethodPost:
		// A new login does not inherit an old session's queued notifications.
		_, err = tx.Exec(ctx, `DELETE FROM mira_node_notification_subscriptions WHERE node_id=$1 AND session_id<>$2`, nodeID, principal.SessionID)
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO mira_node_notification_subscriptions(node_id,session_id) VALUES($1,$2) ON CONFLICT(node_id) DO NOTHING`, nodeID, principal.SessionID)
		}
		enabled = true
	}
	if err != nil {
		return true, err
	}
	if err = tx.Commit(ctx); err != nil {
		return true, err
	}
	return true, writeJSON(w, 200, map[string]any{"enabled": enabled})
}

func enqueueNodeCompletion(ctx context.Context, tx pgx.Tx, storeID, threadID string, generation int64, turnID, title string, completionSeq int64) error {
	// Lock subscriptions in a stable order so simultaneous turns cannot exceed
	// the 128 pending deliveries per device. Completed IDs remain dedup tombstones.
	rows, err := tx.Query(ctx, `SELECT s.node_id FROM mira_node_notification_subscriptions s
 JOIN mira_admin_sessions a USING(session_id) JOIN codex_nodes n USING(node_id)
 WHERE a.revoked_at IS NULL AND a.expires_at>now() AND n.approval_status='approved'
 ORDER BY s.node_id FOR UPDATE OF s`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err != nil {
		return err
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	readSeq, err := views.CompletionReadItemSeq(ctx, tx, storeID, threadID, generation, completionSeq)
	if err != nil {
		return err
	}
	for _, id := range ids {
		_, err = tx.Exec(ctx, `INSERT INTO mira_node_notification_deliveries(node_id,store_id,thread_id,generation,turn_id,title,read_item_seq)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, id, storeID, threadID, generation, turnID, title, readSeq)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE mira_node_notification_deliveries SET finished=true WHERE delivery_id IN
 (SELECT delivery_id FROM mira_node_notification_deliveries WHERE node_id=$1 AND NOT finished ORDER BY created_at DESC,delivery_id DESC OFFSET 128)`, id)
		if err != nil {
			return err
		}
	}
	return nil
}

func (server *Server) startNodeNotificationWorker(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if err := server.processNodeNotification(ctx); err != nil && ctx.Err() == nil {
				server.config.Logger.Print("native notification processing failed")
			}
		}
	}()
	return func() { cancel(); <-done }
}

type nodeNotificationSender interface {
	DeliverNotification(context.Context, string, map[string]any) (any, error)
}

func (server *Server) processNodeNotification(ctx context.Context) error {
	return server.processNodeNotificationWith(ctx, server.channel)
}

func (server *Server) processNodeNotificationWith(ctx context.Context, sender nodeNotificationSender) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tx, err := server.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `DELETE FROM mira_node_notification_subscriptions s USING mira_admin_sessions a,codex_nodes n
 WHERE s.session_id=a.session_id AND s.node_id=n.node_id AND (a.revoked_at IS NOT NULL OR a.expires_at<=now() OR n.approval_status<>'approved')`)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM mira_node_notification_deliveries WHERE delivery_id IN(SELECT delivery_id FROM mira_node_notification_deliveries WHERE expires_at<=now() LIMIT 128)`)
	if err != nil {
		return err
	}
	var id, nodeID, threadID, title, storeID, kind, body, level, link string
	var generation int64
	var expires time.Time
	var read, attempted bool
	// A read can arrive before the first attempt, while the phone is posting,
	// or after its acknowledgement. Match the exact generation and reply in
	// all three cases. Pending deliveries take priority over old dismissals.
	err = tx.QueryRow(ctx, `SELECT d.delivery_id,d.node_id,d.thread_id,d.title,d.store_id,d.generation,d.expires_at,d.kind,d.body,d.level,d.url,
 (r.item_count IS NOT NULL) OR (d.kind='alert' AND d.dismiss_after IS NOT NULL), d.dismiss_after IS NOT NULL
 FROM mira_node_notification_deliveries d
 JOIN mira_node_notification_subscriptions s USING(node_id) JOIN mira_admin_sessions a USING(session_id) JOIN codex_nodes n USING(node_id)
 LEFT JOIN mira_thread_read_positions r ON r.store_id=d.store_id AND r.thread_id=d.thread_id
 AND r.generation=d.generation AND r.item_count>=d.read_item_seq
 WHERE ((NOT d.finished AND d.next_attempt_at<=now()) OR (d.dismiss_after<=now() AND (r.item_count IS NOT NULL OR d.kind='alert')))
 AND d.expires_at>now() AND a.revoked_at IS NULL AND a.expires_at>now() AND n.approval_status='approved'
 ORDER BY d.finished,CASE WHEN d.finished THEN d.dismiss_after ELSE d.next_attempt_at END,d.created_at
 LIMIT 1 FOR UPDATE OF d SKIP LOCKED`).Scan(
		&id, &nodeID, &threadID, &title, &storeID, &generation, &expires, &kind, &body, &level, &link, &read, &attempted)
	if err == pgx.ErrNoRows {
		return tx.Commit(ctx)
	}
	if err != nil {
		return err
	}
	if read {
		// A lost acknowledgement can leave a visible notification. Only a
		// never-attempted delivery can be dropped silently.
		_, err = tx.Exec(ctx, `UPDATE mira_node_notification_deliveries SET finished=true,title='',
 dismiss_after=CASE WHEN dismiss_after IS NOT NULL THEN now()+interval '30 seconds' END
 WHERE delivery_id=$1`, id)
		if err != nil {
			return err
		}
		if err = tx.Commit(ctx); err != nil || !attempted {
			return err
		}
		// Omit threadId so older Android clients cannot post a dismissal
		// as a completion. Cancel by delivery ID, never by conversation.
		params := map[string]any{"kind": "dismiss", "deliveryId": id}
		if kind == "alert" {
			params["targetKind"] = "alert"
		}
		result, err := sender.DeliverNotification(ctx, nodeID, params)
		ack, _ := result.(map[string]any)
		if err != nil || ack["accepted"] != true {
			return nil
		}
		_, err = server.pool.Exec(ctx, `UPDATE mira_node_notification_deliveries
 SET dismiss_after=NULL,expires_at=LEAST(expires_at,created_at+interval '1 day') WHERE delivery_id=$1`, id)
		return err
	}
	valid := kind == "alert"
	if !valid {
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM codex_thread_projections p WHERE store_id=$1 AND thread_id=$2 AND active_generation=$3 AND parent_thread_id IS NULL AND lower(COALESCE(source_kind,'')) NOT LIKE '%subagent%'
 AND NOT EXISTS(SELECT 1 FROM mira_agent_graph_edges g WHERE g.store_id=p.store_id AND g.child_thread_id=p.thread_id AND g.child_generation=p.active_generation)
 AND NOT EXISTS(SELECT 1 FROM mira_thread_actions a WHERE a.store_id=p.store_id AND a.thread_id=p.thread_id AND a.action='delete'))`, storeID, threadID, generation).Scan(&valid)
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE mira_node_notification_deliveries SET next_attempt_at=now()+interval '30 seconds',finished=$2,
 dismiss_after=CASE WHEN NOT $2 AND read_item_seq IS NOT NULL THEN now() END WHERE delivery_id=$1`, id, !valid)
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	if !valid {
		return nil
	}
	// Release locks before waiting for a phone. Only a correlated acknowledgement
	// after Android posts/deduplicates the notification completes this delivery.
	params := map[string]any{"deliveryId": id, "threadId": threadID, "title": strings.TrimSpace(title), "expiresAt": expires.UnixMilli()}
	if kind == "alert" {
		params = map[string]any{"deliveryId": id, "kind": "alert", "title": title, "body": body, "level": level, "url": link, "expiresAt": expires.UnixMilli()}
	}
	result, err := sender.DeliverNotification(ctx, nodeID, params)
	ack, _ := result.(map[string]any)
	if err != nil || ack["accepted"] != true {
		return nil
	}
	// Keep only the ID and read coordinates of a posted completion beyond
	// the delivery TTL. Never extend a pending delivery or an old APK's row.
	track := kind == "completion" && ack["dismissible"] == true && ack["suppressed"] != true
	_, err = server.pool.Exec(ctx, `UPDATE mira_node_notification_deliveries SET finished=true,
 title=CASE WHEN kind='completion' THEN '' ELSE title END,
 dismiss_after=CASE WHEN $2 THEN dismiss_after END,
 expires_at=CASE WHEN $2 AND dismiss_after IS NOT NULL THEN created_at+interval '30 days' ELSE expires_at END
 WHERE delivery_id=$1 AND NOT finished`, id, track)
	return err
}

// Alert levels map to separate Android channels so the user can tune their sound.
var nodeAlertLevels = map[string]bool{"critical": true, "warning": true, "info": true}

const (
	nodeAlertTitleLimit = 120
	nodeAlertBodyLimit  = 1000
	nodeAlertURLLimit   = 2048
	nodeAlertLifetime   = 12 * time.Hour
	// Node control relay limit is 4096 bytes of JSON params.
	nodeAlertPayloadBytes = 3000
)

type nodeAlertRequest struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Level string `json:"level"`
	URL   string `json:"url"`
}

func (request *nodeAlertRequest) validate() error {
	request.Title, request.Body = strings.TrimSpace(request.Title), strings.TrimSpace(request.Body)
	if request.Level == "" {
		request.Level = "warning"
	}
	switch {
	case request.Title == "" || utf8.RuneCountInString(request.Title) > nodeAlertTitleLimit:
		return &HTTPError{Status: 400, Code: "invalid_alert", Message: "title must be 1-120 characters"}
	case utf8.RuneCountInString(request.Body) > nodeAlertBodyLimit:
		return &HTTPError{Status: 400, Code: "invalid_alert", Message: "body must be at most 1000 characters"}
	case !nodeAlertLevels[request.Level]:
		return &HTTPError{Status: 400, Code: "invalid_alert", Message: "level must be critical, warning or info"}
	case !utf8.ValidString(request.Title + request.Body):
		return &HTTPError{Status: 400, Code: "invalid_alert", Message: "alert text must be UTF-8"}
	case len(request.Title)+len(request.Body)+len(request.URL) > nodeAlertPayloadBytes:
		// Nodes drop control payloads over 4 KiB; keep room for the envelope.
		return &HTTPError{Status: 400, Code: "invalid_alert", Message: "title, body and url together must fit in 3000 bytes"}
	}
	if request.URL != "" {
		parsed, err := url.Parse(request.URL)
		if err != nil || len(request.URL) > nodeAlertURLLimit || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
			return &HTTPError{Status: 400, Code: "invalid_alert", Message: "url must be an https URL without credentials"}
		}
	}
	return nil
}

// postNodeAlert lets any trusted local client (the mira CLI with its Node
// credential) queue a system alert for every Android device whose administrator
// enabled native notifications. It reuses the completion queue, retries and limits.
func (server *Server) postNodeAlert(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	if r.Method != http.MethodPost {
		return foundation.WriteErrorJSON(w, 405, "method not allowed", "method_not_allowed")
	}
	principal, err := server.authorize(ctx, w, r, "trusted", authOptions{CSRF: true, ClientType: "cli"})
	if err != nil || principal == nil {
		return err
	}
	var body nodeAlertRequest
	if err = foundation.ReadJSON(r, &body, 8*1024); err != nil {
		return err
	}
	if err = body.validate(); err != nil {
		return err
	}
	var source any
	if principal.NodeID != "" {
		source = principal.NodeID
	}
	tx, err := server.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	deliveries, err := enqueueNodeAlerts(ctx, tx, body, source, "")
	if err != nil {
		return err
	}
	if len(deliveries) == 0 {
		return &HTTPError{Status: 409, Code: "no_notification_device", Message: "no Android device has native notifications enabled"}
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return writeJSON(w, 202, map[string]any{"queued": len(deliveries), "deliveryIds": deliveries, "expiresInSeconds": int64(nodeAlertLifetime / time.Second)})
}

// dismissNodeAlerts cancels queued system alerts before delivery or schedules a
// dismissal frame for alerts already posted to Android devices.
func (server *Server) dismissNodeAlerts(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	if r.Method != http.MethodPost {
		return foundation.WriteErrorJSON(w, 405, "method not allowed", "method_not_allowed")
	}
	principal, err := server.authorize(ctx, w, r, "trusted", authOptions{CSRF: true, ClientType: "cli"})
	if err != nil || principal == nil {
		return err
	}
	var body struct {
		DeliveryIDs []string `json:"deliveryIds"`
	}
	if err = foundation.ReadJSON(r, &body, 8*1024); err != nil {
		return err
	}
	if len(body.DeliveryIDs) == 0 || len(body.DeliveryIDs) > 64 {
		return &HTTPError{Status: 400, Code: "invalid_alert", Message: "provide 1 to 64 deliveryIds"}
	}
	ids := make([]string, 0, len(body.DeliveryIDs))
	for _, id := range body.DeliveryIDs {
		id = strings.ToLower(strings.TrimSpace(id))
		if !claudeUUID(id) {
			return &HTTPError{Status: 400, Code: "invalid_alert", Message: "deliveryIds must be UUIDs"}
		}
		ids = append(ids, id)
	}
	tx, err := server.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	cancelled, dismissed, err := dismissNodeAlertsTx(ctx, tx, ids)
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{
		"cancelled": cancelled,
		"dismissed": dismissed,
	})
}

// The optional Decision link and every subscribed delivery share the caller's
// transaction. An empty subscription list is a successful no-op for Decisions.
func enqueueNodeAlerts(ctx context.Context, tx pgx.Tx, body nodeAlertRequest, source any, decisionID string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT s.node_id FROM mira_node_notification_subscriptions s
 JOIN mira_admin_sessions a USING(session_id) JOIN codex_nodes n USING(node_id)
 WHERE a.revoked_at IS NULL AND a.expires_at>now() AND n.approval_status='approved'
 ORDER BY s.node_id FOR UPDATE OF s`)
	if err != nil {
		return nil, err
	}
	var targets []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		targets = append(targets, id)
	}
	rows.Close()
	if err == nil {
		err = rows.Err()
	}
	if err != nil {
		return nil, err
	}
	deliveries := make([]string, 0, len(targets))
	for _, nodeID := range targets {
		var deliveryID string
		err = tx.QueryRow(ctx, `INSERT INTO mira_node_notification_deliveries
 (node_id,store_id,thread_id,generation,turn_id,title,kind,body,level,url,source_node_id,expires_at)
 VALUES($1,'alert',gen_random_uuid()::text,0,'alert',$2,'alert',$3,$4,$5,$6,now()+$7::bigint*interval '1 second')
 RETURNING delivery_id`, nodeID, body.Title, body.Body, body.Level, body.URL, source, int64(nodeAlertLifetime/time.Second)).Scan(&deliveryID)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `UPDATE mira_node_notification_deliveries SET finished=true WHERE delivery_id IN
 (SELECT delivery_id FROM mira_node_notification_deliveries WHERE node_id=$1 AND NOT finished ORDER BY created_at DESC,delivery_id DESC OFFSET 128)`, nodeID)
		if err != nil {
			return nil, err
		}
		if decisionID != "" {
			if _, err = tx.Exec(ctx, `INSERT INTO mira_bot_notification_links(decision_id,delivery_id,node_id) VALUES($1,$2,$3)`, decisionID, deliveryID, nodeID); err != nil {
				return nil, err
			}
		}
		deliveries = append(deliveries, deliveryID)
	}

	return deliveries, nil
}

// next_attempt_at is advanced before the worker releases its lock for the
// device RPC. A lost acknowledgement can leave an unfinished alert visible.
func dismissNodeAlertsTx(ctx context.Context, tx pgx.Tx, ids []string) (cancelled, dismissed int64, err error) {
	err = tx.QueryRow(ctx, `WITH changed AS (
        UPDATE mira_node_notification_deliveries SET finished=true,
            dismiss_after=CASE WHEN finished OR next_attempt_at>created_at THEN now() END,
            expires_at=greatest(expires_at,now()+interval '1 hour')
        WHERE delivery_id=ANY($1::uuid[]) AND kind='alert' RETURNING dismiss_after)
        SELECT count(*) FILTER(WHERE dismiss_after IS NULL),count(*) FILTER(WHERE dismiss_after IS NOT NULL) FROM changed`, ids).Scan(&cancelled, &dismissed)
	return
}
