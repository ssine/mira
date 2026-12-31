package channel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/executionstate"
	"github.com/ssine/mira/node/internal/miraserver/nodes"
)

type transactionDatabase interface {
	Begin(context.Context) (pgx.Tx, error)
}

type executionRoute struct {
	Binding    string
	Runtime    string
	Revision   int64
	Generation int64
	State      string
}

// Ordinary reconnects validate the current family under shared storage gates.
// Only a real account/runtime transition uses the full drain-and-handoff path.
func (channel *Channel) claimExecution(ctx context.Context, proxy *proxy, threadID string, handoff, turn bool) (int64, error) {
	if proxy.nodeAccountID == "" {
		return 0, nil
	}
	ctx, root, release, err := channel.QueueExecution(ctx, proxy.storeID, threadID)
	if err != nil {
		return 0, err
	}
	defer release()
	revision, handled, err := channel.claimCurrentExecution(ctx, proxy, threadID, root, turn)
	if err != nil || handled {
		return revision, err
	}
	if !handoff {
		return 0, errExecutionChanged
	}
	return channel.claimExecutionHandoff(ctx, proxy, threadID, root, turn)
}

func (channel *Channel) claimCurrentExecution(ctx context.Context, proxy *proxy, threadID, root string, turn bool) (int64, bool, error) {
	db, ok := channel.db.(transactionDatabase)
	if !ok {
		return 0, false, errors.New("execution transactions are unavailable")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "mira-execution:"+proxy.storeID+":"+root); err != nil {
		return 0, false, err
	}
	gate, _ := json.Marshal([]string{"mira-store", proxy.storeID})
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, string(gate)); err != nil {
		return 0, false, err
	}
	family, lockedRoot, err := readExecutionFamily(ctx, tx, proxy.storeID, threadID)
	if err != nil {
		return 0, false, err
	}
	if root != lockedRoot {
		return 0, false, errors.New("会话父子关系已变更，请重新打开")
	}
	current, err := channel.executionNode(ctx, tx, proxy.targetNodeID)
	if err != nil {
		return 0, false, err
	}
	account, err := nodes.SelectAccount(current, proxy.nodeAccountID)
	if err != nil || account == nil {
		return 0, false, errors.New("所选账号已不可用")
	}
	if stringValue(account.Reported["runtimeId"]) != proxy.runtimeID || account.Reported["status"] != "running" {
		return 0, false, errors.New("账号运行实例已变更，请重新连接")
	}
	var requested executionMember
	for _, member := range family {
		source, err := channel.executionSource(ctx, tx, member, proxy, account.IsDefault)
		if err != nil {
			return 0, false, err
		}
		if source != nil {
			return 0, false, nil
		}
		if member.ID == threadID {
			requested = member
		}
	}
	if err := validateRecoveryFamily(ctx, tx, proxy, threadID, family, turn); err != nil {
		return 0, false, err
	}
	key, _ := json.Marshal([]string{"mira-thread", proxy.storeID, threadID})
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, string(key)); err != nil {
		return 0, false, err
	}
	revision, err := writeExecutionRoute(ctx, tx, proxy, requested, turn, root)
	if err != nil {
		return 0, false, err
	}
	return revision, true, tx.Commit(ctx)
}

func validateRecoveryFamily(ctx context.Context, tx pgx.Tx, proxy *proxy, threadID string, family []executionMember, turn bool) error {
	if proxy.recoveryFailureID == "" {
		return nil
	}
	recoveryThread := proxy.recoveryThreadID
	if recoveryThread == "" {
		recoveryThread = threadID
	}
	if threadID != recoveryThread && (turn || !isRecoveryAncestor(family, recoveryThread, threadID)) {
		return errors.New("自动恢复只能加载当前对话的父节点")
	}
	return CheckAutomaticRecovery(ctx, tx, proxy.storeID, recoveryThread, proxy.recoveryFailureID)
}

// Queue admission is held across both transactions. Roll back the ordinary
// path's shared store gate before waiting for old processes to flush writes.
func (channel *Channel) claimExecutionHandoff(ctx context.Context, proxy *proxy, threadID, root string, turn bool) (int64, error) {
	db, ok := channel.db.(transactionDatabase)
	if !ok {
		return 0, errors.New("execution transactions are unavailable")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(context.Background())

	// All members use the root's execution gate. Do not hold canonical storage
	// locks while waiting for old processes to drain their outstanding writes.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "mira-execution:"+proxy.storeID+":"+root); err != nil {
		return 0, err
	}
	family, lockedRoot, err := readExecutionFamily(ctx, tx, proxy.storeID, threadID)
	if err != nil {
		return 0, err
	}
	if lockedRoot != root {
		return 0, errors.New("会话父子关系已变更，请重新打开")
	}
	if err := validateRecoveryFamily(ctx, tx, proxy, threadID, family, turn); err != nil {
		return 0, err
	}
	current, err := channel.executionNode(ctx, tx, proxy.targetNodeID)
	if err != nil {
		return 0, err
	}
	account, err := nodes.SelectAccount(current, proxy.nodeAccountID)
	if err != nil || account == nil {
		return 0, errors.New("所选账号已不可用")
	}
	if stringValue(account.Reported["runtimeId"]) != proxy.runtimeID || account.Reported["status"] != "running" {
		return 0, errors.New("账号运行实例已变更，请重新连接")
	}

	drained := map[string]bool{}
	ids := make([]string, 0, len(family))
	for _, member := range family {
		ids = append(ids, member.ID)
	}
	for _, member := range family {
		source, err := channel.executionSource(ctx, tx, member, proxy, account.IsDefault)
		if err != nil {
			return 0, err
		}
		if source == nil {
			continue
		}
		if proxy.recoveryFailureID != "" {
			return 0, errors.New("会话树账号已变化，已取消自动恢复")
		}
		if threadID != root {
			return 0, errors.New("子 Agent 与主会话共用账号，请先从主会话切换账号")
		}
		if len(family) > 1 && len(drained) == 0 {
			if err = channel.requireTreeExecutionProtocol(ctx, tx, proxy); err != nil {
				return 0, err
			}
		}
		if !drained[source.key()] {
			release, unloadErr := channel.unloadAccountThreads(ctx, tx, *source, root, ids)
			if unloadErr != nil {
				return 0, unloadErr
			}
			defer func() {
				_ = tx.Rollback(context.Background())
				release()
			}()
			drained[source.key()] = true
		}
	}

	// A handoff takes the store gate exclusively only after draining the selected threads. This
	// freezes graph membership/generations and makes every route switch atomic.
	gate, _ := json.Marshal([]string{"mira-store", proxy.storeID})
	lock := "SELECT pg_advisory_xact_lock(hashtextextended($1,0))"
	if _, err = tx.Exec(ctx, lock, string(gate)); err != nil {
		return 0, err
	}
	family, lockedRoot, err = readExecutionFamily(ctx, tx, proxy.storeID, threadID)
	if err != nil {
		return 0, err
	}
	if lockedRoot != root {
		return 0, errors.New("会话父子关系已变更，请重新打开")
	}
	for _, member := range family {
		source, err := channel.executionSource(ctx, tx, member, proxy, account.IsDefault)
		if err != nil {
			return 0, err
		}
		if source != nil && !drained[source.key()] {
			return 0, errors.New("会话树的执行账号已变更，请重新打开主会话")
		}
	}
	var requestedRevision int64
	for _, member := range family {
		key, _ := json.Marshal([]string{"mira-thread", proxy.storeID, member.ID})
		if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", string(key)); err != nil {
			return 0, err
		}
		revision, err := writeExecutionRoute(ctx, tx, proxy, member, turn && member.ID == threadID, root)
		if err != nil {
			return 0, err
		}
		if member.ID == threadID {
			requestedRevision = revision
		}
	}
	return requestedRevision, tx.Commit(ctx)
}

// A fresh account may not have touched the remote store yet. A bounded list
// probes its actual adapter without starting a turn or trusting a version name.
func (channel *Channel) requireTreeExecutionProtocol(ctx context.Context, tx pgx.Tx, proxy *proxy) error {
	check := func() (bool, error) {
		var supported bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_codex_account_protocols WHERE node_account_id=$1::uuid AND runtime_id=$2::uuid AND protocol>=2)`, proxy.nodeAccountID, proxy.runtimeID).Scan(&supported)
		return supported, err
	}
	if supported, err := check(); err != nil || supported {
		return err
	}
	if channel.accounts != nil {
		session, err := channel.accounts.open(ctx, proxy.targetNodeID, proxy.nodeAccountID, proxy.runtimeID, false)
		if err != nil {
			return err
		}
		defer channel.accounts.closeSession(session)
		if _, err = channel.accounts.call(ctx, session, "thread/list", map[string]any{"limit": 1}); err != nil {
			return err
		}
		if supported, err := check(); err != nil || supported {
			return err
		}
	}
	return errors.New("目标 Codex 运行时需要升级后才能完整切换父子会话的账号")
}

type executionMember struct {
	ID         string
	Parent     string
	Generation int64
	Previous   executionRoute
	SourceNode string
	LegacyNode string
}

type executionSource struct{ Node, Binding, Runtime string }

var errExecutionChanged = errors.New("此对话或父子会话已切换到其他账号，请重新打开主会话后再发送")

func (source executionSource) key() string {
	return source.Node + ":" + source.Binding + ":" + source.Runtime
}

func (channel *Channel) executionSource(ctx context.Context, tx pgx.Tx, member executionMember, proxy *proxy, defaultAccount bool) (*executionSource, error) {
	if member.Previous.Binding != "" {
		if member.Previous.Binding == proxy.nodeAccountID && member.Previous.Runtime == proxy.runtimeID {
			return nil, nil
		}
		// After a restart, a scheduled wake or queued send can rebind the same
		// account through the regular root handoff. Check each member again under
		// the store gate so automatic delivery cannot undo a user's account switch.
		if proxy.actorKey == "internal:"+collaborationActor &&
			(member.SourceNode != proxy.targetNodeID || member.Previous.Binding != proxy.nodeAccountID ||
				member.Previous.Generation != member.Generation || member.Previous.Runtime == "" || proxy.runtimeID == "") {
			return nil, errExecutionChanged
		}
		return &executionSource{member.SourceNode, member.Previous.Binding, member.Previous.Runtime}, nil
	}
	if member.LegacyNode == "" || (member.LegacyNode == proxy.targetNodeID && defaultAccount) {
		return nil, nil
	}
	if proxy.actorKey == "internal:"+collaborationActor {
		return nil, errExecutionChanged
	}
	node, err := channel.executionNode(ctx, tx, member.LegacyNode)
	if err != nil {
		return nil, err
	}
	account, err := selectExecutionSourceAccount(node, "")
	if err != nil {
		return nil, err
	}
	if account == nil {
		return nil, errors.New("旧节点需要升级或停止其 Codex 实例后才能切换账号")
	}
	return &executionSource{member.LegacyNode, account.NodeAccountID, stringValue(account.Reported["runtimeId"])}, nil
}

// Prefer generation-scoped graph edges. Legacy parent metadata fills only rows
// with no graph entry; a stale edge must not attach a recreated parent/child.
const executionFamilySQL = `WITH RECURSIVE edges AS (
 SELECT e.parent_thread_id AS parent,e.child_thread_id AS child FROM mira_agent_graph_edges e
 JOIN codex_thread_projections p ON p.store_id=e.store_id AND p.thread_id=e.parent_thread_id AND p.active_generation=e.parent_generation
 JOIN codex_thread_projections c ON c.store_id=e.store_id AND c.thread_id=e.child_thread_id AND c.active_generation=e.child_generation WHERE e.store_id=$1
 UNION SELECT c.parent_thread_id,c.thread_id FROM codex_thread_projections c
 JOIN codex_thread_projections p ON p.store_id=c.store_id AND p.thread_id=c.parent_thread_id
 WHERE c.store_id=$1 AND NOT EXISTS(SELECT 1 FROM mira_agent_graph_edges e WHERE e.store_id=c.store_id AND e.child_thread_id=c.thread_id)
), ancestors(id) AS (SELECT $2::text UNION SELECT e.parent FROM edges e JOIN ancestors a ON e.child=a.id),
roots(id) AS (SELECT a.id FROM ancestors a WHERE NOT EXISTS(SELECT 1 FROM edges e WHERE e.child=a.id)),
family(id) AS (SELECT id FROM roots UNION SELECT e.child FROM edges e JOIN family f ON e.parent=f.id)
SELECT p.thread_id,p.active_generation,COALESCE(r.node_account_id::text,''),COALESCE(r.runtime_id,''),COALESCE(r.revision,0),COALESCE(r.generation,0),COALESCE(r.state,''),COALESCE(b.node_id::text,''),COALESCE(l.node_id::text,''),(SELECT count(*) FROM roots),(SELECT min(id) FROM roots),COALESCE(parent_edge.parent,'')
FROM family f JOIN codex_thread_projections p ON p.store_id=$1 AND p.thread_id=f.id
LEFT JOIN edges parent_edge ON parent_edge.child=p.thread_id
LEFT JOIN mira_codex_execution_routes r ON r.store_id=p.store_id AND r.thread_id=p.thread_id
LEFT JOIN mira_node_codex_accounts b USING(node_account_id)
LEFT JOIN mira_codex_thread_runtimes l ON l.store_id=p.store_id AND l.thread_id=p.thread_id
ORDER BY p.thread_id`

func readExecutionFamily(ctx context.Context, tx pgx.Tx, storeID, threadID string) ([]executionMember, string, error) {
	// Recursive row estimates can spuriously trigger seconds of JIT compilation
	// for a small metadata traversal. Keep this transaction's queries interpreted.
	if _, err := tx.Exec(ctx, "SET LOCAL jit=off"); err != nil {
		return nil, "", err
	}
	rows, err := tx.Query(ctx, executionFamilySQL, storeID, threadID)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var family []executionMember
	var root string
	found := false
	for rows.Next() {
		var member executionMember
		var roots int
		if err = rows.Scan(&member.ID, &member.Generation, &member.Previous.Binding, &member.Previous.Runtime, &member.Previous.Revision, &member.Previous.Generation, &member.Previous.State, &member.SourceNode, &member.LegacyNode, &roots, &root, &member.Parent); err != nil {
			return nil, "", err
		}
		if roots != 1 {
			return nil, "", errors.New("会话父子关系不一致，无法切换账号")
		}
		found = found || member.ID == threadID
		family = append(family, member)
	}
	if err = rows.Err(); err != nil {
		return nil, "", err
	}
	if !found {
		return nil, "", errors.New("对话尚未完成持久化或父子关系存在循环，请稍后重试")
	}
	return family, root, nil
}

func writeExecutionRoute(ctx context.Context, tx pgx.Tx, proxy *proxy, member executionMember, turn bool, root string) (int64, error) {
	// The family was read before acquiring this member's storage lock. A
	// concurrent delete may have won the lock; do not reserve a turn from that
	// stale read after the deletion committed.
	var deleted bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_thread_actions WHERE store_id=$1 AND thread_id=$2 AND action='delete')`, proxy.storeID, member.ID).Scan(&deleted); err != nil {
		return 0, err
	}
	if deleted {
		return 0, channelError("此会话已永久删除，不能继续写入或恢复。", http.StatusGone, "thread_deleted")
	}
	// History may have completed while we waited for the thread lock. Repair
	// legacy missed notifications before reserving a new turn, then re-read;
	// using the earlier family snapshot could erase a fresh starting reservation.
	if err := executionstate.ReconcileCompleted(ctx, tx, proxy.storeID, member.ID); err != nil {
		return 0, err
	}
	var previous executionRoute
	err := tx.QueryRow(ctx, `SELECT node_account_id::text,runtime_id,revision,generation,state
 FROM mira_codex_execution_routes WHERE store_id=$1 AND thread_id=$2`, proxy.storeID, member.ID).
		Scan(&previous.Binding, &previous.Runtime, &previous.Revision, &previous.Generation, &previous.State)
	if err != nil && err != pgx.ErrNoRows {
		return 0, err
	}
	if proxy.recoveryFailureID != "" && turn {
		if err := CheckAutomaticRecovery(ctx, tx, proxy.storeID, member.ID, proxy.recoveryFailureID); err != nil {
			return 0, err
		}
	}
	exists := previous.Binding != ""
	changed := !exists || previous.Binding != proxy.nodeAccountID || previous.Runtime != proxy.runtimeID || previous.Generation != member.Generation
	revision, state, kind := previous.Revision, previous.State, "bound"
	if changed {
		revision++
		state = "idle"
	}
	// Background delivery must never steer a user's in-flight turn.
	if turn && proxy.actorKey == "internal:"+collaborationActor && (previous.State == "running" || previous.State == "starting") {
		return 0, ErrConversationBusy
	}
	// Same-runtime turn/start can steer; retain its running state and turn ID.
	starting := turn && state != "starting" && state != "running"
	if starting {
		state = "starting"
		kind = "turn_requested"
	}
	if changed || starting {
		operationID, err := randomUUID()
		if err != nil {
			return 0, err
		}
		detailMap := map[string]string{"rootThreadId": root}
		if starting && proxy.recoveryFailureID != "" {
			detailMap["recoveryFailureId"] = proxy.recoveryFailureID
		}
		detail, _ := json.Marshal(detailMap)
		if _, err = tx.Exec(ctx, `INSERT INTO mira_codex_execution_events(operation_id,store_id,thread_id,generation,node_account_id,runtime_id,revision,kind,detail) VALUES($1::uuid,$2,$3,$4,$5::uuid,$6,$7,$8,$9::jsonb)`, operationID, proxy.storeID, member.ID, member.Generation, proxy.nodeAccountID, proxy.runtimeID, revision, kind, detail); err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO mira_codex_execution_routes(store_id,thread_id,generation,node_account_id,runtime_id,revision,state) VALUES($1,$2,$3,$4::uuid,$5,$6,$7) ON CONFLICT(store_id,thread_id) DO UPDATE SET generation=EXCLUDED.generation,node_account_id=EXCLUDED.node_account_id,runtime_id=EXCLUDED.runtime_id,revision=EXCLUDED.revision,state=EXCLUDED.state,turn_id=NULL,updated_at=NOW()`, proxy.storeID, member.ID, member.Generation, proxy.nodeAccountID, proxy.runtimeID, revision, state); err != nil {
			return 0, err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO mira_codex_thread_runtimes(store_id,thread_id,node_id,node_account_id,bound_at) VALUES($1,$2,$3::uuid,$4::uuid,NOW()) ON CONFLICT(store_id,thread_id) DO UPDATE SET node_id=EXCLUDED.node_id,node_account_id=EXCLUDED.node_account_id,bound_at=EXCLUDED.bound_at`, proxy.storeID, member.ID, proxy.targetNodeID, proxy.nodeAccountID)
	return revision, err
}

func (channel *Channel) recordExecutionStatus(ctx context.Context, proxy *proxy, threadID, kind, state, turnID string) error {
	if proxy.nodeAccountID == "" || threadID == "" {
		return nil
	}
	db, ok := channel.db.(transactionDatabase)
	if !ok {
		return errors.New("execution transactions are unavailable")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	// Serialize notification observations with history commits and new claims.
	// In particular, read completion evidence AFTER acquiring the lock so a
	// delayed start cannot use a snapshot taken before completion committed.
	storeKey, _ := json.Marshal([]string{"mira-store", proxy.storeID})
	threadKey, _ := json.Marshal([]string{"mira-thread", proxy.storeID, threadID})
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, string(storeKey)); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, string(threadKey)); err != nil {
		return err
	}
	operationID, err := randomUUID()
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `WITH changed AS (
	 UPDATE mira_codex_execution_routes route SET state=$5,turn_id=NULLIF($6,''),updated_at=NOW()
	 WHERE store_id=$1 AND thread_id=$2 AND node_account_id=$3::uuid AND runtime_id=$4
	   AND (($8='request_failed' AND state='starting' AND turn_id IS NULL)
	     OR ($8='turn/started' AND (state='starting' OR (state='running' AND turn_id=$6) OR (state='idle' AND turn_id IS DISTINCT FROM $6)))
	     OR ($8='turn/completed' AND state='running' AND turn_id=$6))
	   AND ($8<>'turn/started' OR NOT EXISTS(
	     SELECT 1 FROM mira_codex_execution_events e WHERE e.store_id=route.store_id AND e.thread_id=route.thread_id
	     AND e.generation=route.generation AND e.kind='turn/completed' AND e.turn_id=$6))
	   AND (state IS DISTINCT FROM $5 OR turn_id IS DISTINCT FROM NULLIF($6,'')) RETURNING *
	) INSERT INTO mira_codex_execution_events(operation_id,store_id,thread_id,generation,node_account_id,runtime_id,revision,kind,turn_id)
	 SELECT $7::uuid,store_id,thread_id,generation,node_account_id,runtime_id,revision,$8,turn_id FROM changed`, proxy.storeID, threadID, proxy.nodeAccountID, proxy.runtimeID, state, turnID, operationID, kind)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
