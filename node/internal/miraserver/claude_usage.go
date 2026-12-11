package miraserver

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/clauderuntime"
	serverchannel "github.com/ssine/mira/node/internal/miraserver/channel"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
	serverviews "github.com/ssine/mira/node/internal/miraserver/views"
)

const (
	planUsageTTL        = 5 * time.Minute
	planUsageIdleTTL    = 2 * time.Hour
	planUsageErrorTTL   = 30 * time.Second
	planUsageMinRefresh = 30 * time.Second
	planUsageMaxEntries = 256
	// The sampler reuses a browser read only when it is this recent, so each
	// stored sample describes its own five-minute slot.
	planUsageSampleAge       = time.Minute
	planUsageSampleEvery     = 5 * time.Minute
	planUsageIdleSampleEvery = 2 * time.Hour
)

// planUsageCache keeps the latest subscription quota per provider and account.
// Each read starts a native process on the execution Node, so
// browsers and the history sampler share one in-flight read and a five-minute
// result. The cache is disposable and never used for admission decisions;
// the provider’s sample table holds the durable observations.
type planUsageCache struct {
	mu      sync.Mutex
	entries map[string]*planUsageEntry
}

type planUsageEntry struct {
	revision   int64
	usage      any
	observedAt time.Time
	message    string
	status     int
	expiresAt  time.Time
	attemptAt  time.Time
	pending    chan struct{}
}

// SQL identifiers come only from the two fixed provider descriptors.
type planProvider struct {
	engine, label, accounts, samples, auth, capability string
}

var claudePlan = planProvider{"claude", "Claude", "mira_claude_accounts", "mira_claude_account_usage_samples", "subscription", "claudeUsageV1"}
var googlePlan = planProvider{agyEngine, "Antigravity", "mira_agy_accounts", "mira_agy_account_usage_samples", "google", "antigravityUsageV1"}

type planUsageAccount struct {
	loginSession string
	nodeID       string
	authType     string
	configured   bool
	enabled      bool
	revision     int64
}

func (server *Server) accountPlanUsage(ctx context.Context, w http.ResponseWriter, r *http.Request, id string, provider planProvider) error {
	account, err := server.planAccount(ctx, id, provider)
	if err != nil {
		return err
	}
	if !account.configured {
		return claudeError(409, "Log in to this "+provider.label+" subscription account first")
	}
	forceRefresh := r.URL.Query().Get("refresh") == "1"
	if !forceRefresh {
		if stored, ok, err := server.freshStoredPlanUsage(ctx, id, account, provider); err != nil {
			return err
		} else if ok {
			w.Header().Set("Cache-Control", "no-store")
			return writeJSON(w, 200, map[string]any{"nodeAccountId": id, "usage": stored.usage, "stale": false, "observedAt": stored.observedAt.UnixMilli()})
		}
	}
	maxAge := planUsageTTL
	if forceRefresh {
		maxAge = planUsageMinRefresh
	}
	entry, err := server.readPlanUsage(ctx, id, account, maxAge, provider)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	if entry.usage == nil {
		// An offline Node or failed read still shows the last stored sample.
		var observed time.Time
		var usage []byte
		query := "SELECT sampled_at,usage FROM " + provider.samples + " WHERE node_account_id=$1 AND status='ok'"
		args := []any{id}
		if provider == googlePlan {
			query += " AND credential_revision=$2"
			args = append(args, account.revision)
		}
		err = server.pool.QueryRow(ctx, query+" ORDER BY sampled_at DESC LIMIT 1", args...).Scan(&observed, &usage)
		if errors.Is(err, pgx.ErrNoRows) {
			return claudeError(entry.status, entry.message)
		}
		if err != nil {
			return err
		}
		var value any
		if err = json.Unmarshal(usage, &value); err != nil {
			return err
		}
		entry.usage, entry.observedAt = value, observed
	}
	if provider == googlePlan {
		latest, err := server.planAccount(ctx, id, provider)
		if err != nil {
			return err
		}
		if latest.revision != account.revision || !latest.configured {
			return claudeError(409, "Google login changed during the usage read")
		}
	}
	result := map[string]any{"nodeAccountId": id, "usage": entry.usage, "stale": entry.message != "", "observedAt": entry.observedAt.UnixMilli()}
	if entry.message != "" {
		result["message"] = entry.message
	}
	return writeJSON(w, 200, result)
}

func (server *Server) planAccount(ctx context.Context, id string, provider planProvider) (planUsageAccount, error) {
	var account planUsageAccount
	loginColumn := "''"
	if provider == googlePlan {
		loginColumn = "login_session"
	}
	err := server.pool.QueryRow(ctx, "SELECT node_id::text,auth_type,configured,enabled,credential_revision,"+loginColumn+" FROM "+provider.accounts+" WHERE node_account_id=$1", id).
		Scan(&account.nodeID, &account.authType, &account.configured, &account.enabled, &account.revision, &account.loginSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return account, claudeError(404, provider.label+" account not found")
	}
	if err != nil {
		return account, err
	}
	if account.authType != provider.auth {
		return account, claudeError(409, provider.label+" API accounts do not report plan usage")
	}
	return account, nil
}

func (server *Server) readPlanUsage(ctx context.Context, id string, account planUsageAccount, maxAge time.Duration, provider planProvider) (planUsageEntry, error) {
	return server.planUsage.read(ctx, provider.engine+"/"+id, account.revision, maxAge, func(ctx context.Context) (any, error) {
		node, err := server.nodes.Get(ctx, account.nodeID, false)
		if err != nil {
			return nil, err
		}
		switch {
		case node == nil || node.ApprovalStatus != "approved":
			return nil, claudeError(409, provider.label+" account Node is unavailable")
		case node.Capabilities[provider.capability] != true:
			return nil, claudeError(409, "Upgrade this Node to read "+provider.label+" plan usage")
		case node.Status != "online" || !server.channel.IsConnected(account.nodeID):
			return nil, claudeError(409, provider.label+" account Node is offline")
		}
		if provider == googlePlan {
			result, err := server.channel.Invoke(ctx, account.nodeID, agyEngine, map[string]any{"action": "usage", "account": id}, 45*time.Second)
			if err != nil {
				return nil, err
			}
			return googleUsageResult(result, account.loginSession)
		}
		return server.channel.Invoke(ctx, account.nodeID, "claude", map[string]any{
			"action": "account/usage", "nodeAccountId": id,
		}, 45*time.Second)
	})
}

// accountPlanHistory returns stored weekly and five-hour remaining
// percentages. Failed samples are gaps; offline periods have no rows.
func (server *Server) accountPlanHistory(ctx context.Context, w http.ResponseWriter, r *http.Request, id string, provider planProvider) error {
	account, err := server.planAccount(ctx, id, provider)
	if err != nil {
		return err
	}
	rangeName := r.URL.Query().Get("range")
	if rangeName == "" {
		rangeName = "7d"
	}
	duration, ok := serverviews.HistoryRanges[rangeName]
	if !ok {
		return claudeError(400, "range must be 24h, 7d or 30d")
	}
	now := time.Now()
	from := now.Add(-duration)
	query := "SELECT sampled_at,status,usage FROM " + provider.samples + " WHERE node_account_id=$1 AND sampled_at BETWEEN $2 AND $3"
	args := []any{id, from, now}
	selected := r.URL.Query().Get("window")
	if selected == "" {
		selected = "gemini-weekly"
	}
	windows := map[string]map[string]string{}
	if provider == googlePlan {
		if !googleWindowID.MatchString(selected) {
			return claudeError(400, "Invalid quota window")
		}
		query += " AND credential_revision=$4"
		args = append(args, account.revision)
	}
	rows, err := server.pool.Query(ctx, query+" ORDER BY sampled_at LIMIT 8642", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var points []map[string]any
	// Carry forward the latest valid observation right before `from` when it
	// falls inside one idle window so sparse 2-hour sampling starts flat at `from`.
	var priorAt time.Time
	var priorStatus string
	var priorRaw []byte
	priorQuery := "SELECT sampled_at,status,usage FROM " + provider.samples + " WHERE node_account_id=$1 AND sampled_at < $2"
	priorArgs := []any{id, from}
	if provider == googlePlan {
		priorQuery += " AND credential_revision=$3"
		priorArgs = append(priorArgs, account.revision)
	}
	if err := server.pool.QueryRow(ctx, priorQuery+" ORDER BY sampled_at DESC LIMIT 1", priorArgs...).Scan(&priorAt, &priorStatus, &priorRaw); err == nil &&
		priorStatus == "ok" && from.Sub(priorAt) <= planUsageIdleSampleEvery+planUsageSampleEvery {
		if carried := buildPlanHistoryPoint(provider, from, priorStatus, priorRaw, selected, windows); carried["remaining"] != nil {
			carried["carried"] = true
			points = append(points, carried)
		}
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if points == nil {
		points = []map[string]any{}
	}
	for rows.Next() {
		var at time.Time
		var status string
		var raw []byte
		if err = rows.Scan(&at, &status, &raw); err != nil {
			return err
		}
		point := buildPlanHistoryPoint(provider, at, status, raw, selected, windows)
		if len(points) == 1 && points[0]["carried"] == true && points[0]["at"] == point["at"] {
			points[0] = point
			continue
		}
		points = append(points, point)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	result := map[string]any{
		"nodeAccountId": id, "range": rangeName, "from": from.UnixMilli(), "to": now.UnixMilli(),
		"intervalMs": planUsageSampleEvery.Milliseconds(), "idleIntervalMs": planUsageIdleSampleEvery.Milliseconds(),
		"points": points,
	}
	if provider == googlePlan {
		result["window"] = selected
		result["windows"] = windows
	}
	return writeJSON(w, 200, result)
}

func buildPlanHistoryPoint(provider planProvider, at time.Time, status string, raw []byte, selected string, windows map[string]map[string]string) map[string]any {
	point := map[string]any{"at": at.UnixMilli(), "status": status, "remaining": nil, "session": nil, "resetsAt": nil}
	var usage clauderuntime.PlanUsage
	if provider == googlePlan {
		var plan googleUsage
		if status == "ok" && json.Unmarshal(raw, &plan) == nil {
			for _, window := range plan.Windows {
				windows[window.ID] = map[string]string{"group": window.Group, "window": window.Window, "name": window.Name}
				if window.ID == selected {
					point["remaining"] = window.Remaining
					point["resetsAt"] = window.ResetsAt
				}
			}
		}
	} else if status == "ok" && json.Unmarshal(raw, &usage) == nil {
		if remaining, resetsAt := claudeRemaining(usage.SevenDay); remaining != nil {
			point["remaining"], point["resetsAt"] = *remaining, resetsAt
		}
		if remaining, _ := claudeRemaining(usage.FiveHour); remaining != nil {
			point["session"] = *remaining
		}
	}
	return point
}

func claudeRemaining(window *clauderuntime.UsageWindow) (*float64, any) {
	if window == nil || window.Utilization == nil {
		return nil, nil
	}
	remaining := math.Max(0, math.Min(100, 100-*window.Utilization))
	var resetsAt any
	if window.ResetsAt != nil {
		resetsAt = *window.ResetsAt
	}
	return &remaining, resetsAt
}

// startPlanUsageSampler records plan usage for enabled, logged-in
// subscription accounts every five minutes while Mira observes request
// activity, falling back to every two hours while idle.
// Only approved, connected Nodes advertising the provider capability are read.
func (server *Server) startPlanUsageSampler(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		delay := 5 * time.Second
		for {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			delay = 30 * time.Second
			for _, provider := range []planProvider{claudePlan, googlePlan} {
				if err := server.samplePlanUsage(ctx, provider); err != nil && ctx.Err() == nil {
					server.config.Logger.Print(provider.label + " plan usage sampling failed")
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

func planProviderActivitySQL(provider planProvider, accountExpr, sinceExpr string) string {
	if provider == googlePlan {
		return `(EXISTS (SELECT 1 FROM mira_agy_turns gt WHERE gt.account_id=` + accountExpr + ` AND NOT gt.inherited AND (gt.status='running' OR gt.created_at>` + sinceExpr + `))
 OR EXISTS (SELECT 1 FROM mira_agy_events ge JOIN mira_agy_turns gt ON gt.id=ge.turn_id WHERE gt.account_id=` + accountExpr + ` AND NOT gt.inherited AND ge.created_at>` + sinceExpr + `))`
	}
	return `(EXISTS (SELECT 1 FROM mira_claude_sessions cs WHERE cs.node_account_id=` + accountExpr + ` AND (cs.active_turn IS NOT NULL OR cs.updated_at>` + sinceExpr + `))
 OR EXISTS (SELECT 1 FROM mira_claude_usage cu WHERE cu.node_account_id=` + accountExpr + ` AND NOT cu.inherited AND cu.happened_at>` + sinceExpr + `))`
}

// freshStoredPlanUsage returns a recent durable sample without contacting the
// upstream provider when the account is within its active (5m) or idle (2h)
// freshness window.
func (server *Server) freshStoredPlanUsage(ctx context.Context, id string, account planUsageAccount, provider planProvider) (planUsageEntry, bool, error) {
	node, err := server.nodes.Get(ctx, account.nodeID, false)
	if err != nil {
		return planUsageEntry{}, false, err
	}
	if node == nil || node.ApprovalStatus != "approved" || node.Status != "online" ||
		node.Capabilities[provider.capability] != true || !server.channel.IsConnected(account.nodeID) {
		return planUsageEntry{}, false, nil
	}
	var observed time.Time
	var usage []byte
	query := "SELECT sampled_at,usage FROM " + provider.samples + " WHERE node_account_id=$1 AND status='ok'"
	args := []any{id}
	if provider == googlePlan {
		query += " AND credential_revision=$2"
		args = append(args, account.revision)
	}
	err = server.pool.QueryRow(ctx, query+" ORDER BY sampled_at DESC LIMIT 1", args...).Scan(&observed, &usage)
	if errors.Is(err, pgx.ErrNoRows) {
		return planUsageEntry{}, false, nil
	}
	if err != nil {
		return planUsageEntry{}, false, err
	}
	age := time.Since(observed)
	if age >= planUsageIdleTTL {
		return planUsageEntry{}, false, nil
	}
	if age >= planUsageTTL {
		var active bool
		err = server.pool.QueryRow(ctx, "SELECT "+planProviderActivitySQL(provider, "$1::uuid", "$2"), id, observed).Scan(&active)
		if err != nil {
			return planUsageEntry{}, false, err
		}
		if active {
			return planUsageEntry{}, false, nil
		}
	}
	var value any
	if err = json.Unmarshal(usage, &value); err != nil {
		return planUsageEntry{}, false, err
	}
	return planUsageEntry{usage: value, observedAt: observed}, true, nil
}

func (server *Server) samplePlanUsage(ctx context.Context, provider planProvider) error {
	loginColumn := "''"
	generation := ""
	if provider == googlePlan {
		loginColumn = "a.login_session"
		generation = " AND s.credential_revision=a.credential_revision"
	}
	activitySQL := planProviderActivitySQL(provider, "a.node_account_id", "latest.sampled_at")
	rows, err := server.pool.Query(ctx, `SELECT a.node_account_id::text,a.node_id::text,a.credential_revision,`+loginColumn+`
 FROM `+provider.accounts+` a JOIN codex_nodes n ON n.node_id=a.node_id
 LEFT JOIN LATERAL (
   SELECT s.sampled_at FROM `+provider.samples+` s
   WHERE s.node_account_id=a.node_account_id`+generation+`
   ORDER BY s.sampled_at DESC LIMIT 1
 ) latest ON true
 WHERE a.auth_type=$1 AND a.configured AND a.enabled AND a.deleted_at IS NULL AND n.approval_status='approved'
 AND n.capabilities->>$2='true' AND n.last_seen_at>now()-interval '15 seconds'
 AND (n.channel_status->>'connected')::boolean IS TRUE
 AND (
   latest.sampled_at IS NULL
   OR latest.sampled_at<=now()-interval '2 hours'
   OR (latest.sampled_at<=now()-interval '5 minutes' AND `+activitySQL+`)
 )
 ORDER BY a.node_account_id LIMIT 64`, provider.auth, provider.capability)
	if err != nil {
		return err
	}
	type due struct {
		id      string
		account planUsageAccount
	}
	var accounts []due
	for rows.Next() {
		var value due
		if err = rows.Scan(&value.id, &value.account.nodeID, &value.account.revision, &value.account.loginSession); err != nil {
			rows.Close()
			return err
		}
		accounts = append(accounts, value)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, value := range accounts {
		node, err := server.nodes.Get(ctx, value.account.nodeID, false)
		if err != nil {
			return err
		}
		if node == nil || node.ApprovalStatus != "approved" || node.Status != "online" ||
			node.Capabilities[provider.capability] != true || !server.channel.IsConnected(node.NodeID) {
			continue
		}
		entry, err := server.readPlanUsage(ctx, value.id, value.account, planUsageSampleAge, provider)
		if err != nil {
			return err
		}
		status, at, usage := "error", time.Now(), []byte(nil)
		if entry.usage != nil && entry.message == "" {
			status, at = "ok", entry.observedAt
			if usage, err = json.Marshal(entry.usage); err != nil {
				return err
			}
		}
		_, err = server.pool.Exec(ctx, `INSERT INTO `+provider.samples+`
		  (node_account_id,sample_slot,sampled_at,credential_revision,status,usage)
		  SELECT $1,$2,$3,$4,$5,$6::jsonb WHERE EXISTS (SELECT 1 FROM `+provider.accounts+` WHERE node_account_id=$1 AND configured AND credential_revision=$4)
		  ON CONFLICT DO NOTHING`, value.id, at.UnixMilli()/planUsageSampleEvery.Milliseconds(), at, value.account.revision, status, usage)
		if err != nil {
			return err
		}
	}
	return nil
}

// read returns a snapshot of the account's entry, refreshing it when its last
// attempt expired or is older than maxAge.
// A failed refresh keeps the last successful value for the same credential
// revision and reports the failure beside it.
func (cache *planUsageCache) read(ctx context.Context, id string, revision int64, maxAge time.Duration, load func(context.Context) (any, error)) (planUsageEntry, error) {
	for {
		now := time.Now()
		cache.mu.Lock()
		if cache.entries == nil {
			cache.entries = map[string]*planUsageEntry{}
		}
		entry := cache.entries[id]
		if entry != nil && entry.revision != revision && entry.pending == nil {
			delete(cache.entries, id)
			entry = nil
		}
		if entry != nil && entry.pending != nil {
			pending := entry.pending
			cache.mu.Unlock()
			select {
			case <-pending:
				continue
			case <-ctx.Done():
				return planUsageEntry{}, ctx.Err()
			}
		}
		fresh := entry != nil && now.Before(entry.expiresAt) && now.Sub(entry.attemptAt) < maxAge
		if fresh {
			snapshot := *entry
			cache.mu.Unlock()
			return snapshot, nil
		}
		if entry == nil {
			cache.pruneLocked(now)
			entry = &planUsageEntry{revision: revision}
			cache.entries[id] = entry
		}
		pending := make(chan struct{})
		entry.pending = pending
		entry.attemptAt = now
		cache.mu.Unlock()

		// The browser may disconnect; the shared read still completes so other
		// callers and the next poll reuse it.
		loadContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 50*time.Second)
		usage, err := load(loadContext)
		cancel()

		cache.mu.Lock()
		finished := time.Now()
		if err == nil && usage != nil {
			entry.usage, entry.observedAt, entry.message = usage, finished, ""
			entry.expiresAt = finished.Add(planUsageTTL)
		} else {
			entry.status, entry.message = planUsageFailure(err)
			entry.expiresAt = finished.Add(planUsageErrorTTL)
		}
		entry.pending = nil
		close(pending)
		snapshot := *entry
		cache.mu.Unlock()
		return snapshot, nil
	}
}

func (cache *planUsageCache) pruneLocked(now time.Time) {
	if len(cache.entries) < planUsageMaxEntries {
		return
	}
	for key, entry := range cache.entries {
		if entry.pending == nil && now.Sub(entry.attemptAt) > time.Hour {
			delete(cache.entries, key)
		}
	}
	for key, entry := range cache.entries {
		if len(cache.entries) < planUsageMaxEntries {
			break
		}
		if entry.pending == nil {
			delete(cache.entries, key)
		}
	}
}

func planUsageFailure(err error) (int, string) {
	var public *HTTPError
	if errors.As(err, &public) {
		return public.Status, public.Message
	}
	var base *foundation.HTTPError
	if errors.As(err, &base) {
		return base.Status, base.Message
	}
	var channelError *serverchannel.Error
	if errors.As(err, &channelError) {
		return channelError.Status, channelError.Message
	}
	message := "Plan usage is unavailable"
	if err != nil {
		message = err.Error()
	}
	if len(message) > 300 {
		message = message[:300]
	}
	return 502, message
}
