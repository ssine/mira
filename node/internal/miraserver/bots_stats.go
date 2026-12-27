package miraserver

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/views"
)

type botCost struct {
	USD      float64            `json:"usd"`
	ByEngine map[string]float64 `json:"byEngine"`
	Sessions int                `json:"sessions"`
	Covered  int                `json:"covered"`
	Partial  bool               `json:"partial"`
	Coverage string             `json:"coverage"`
}

func (s *Server) botStats(ctx context.Context, w http.ResponseWriter, bot string, days int) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	now := time.Now().UTC()
	from := now.AddDate(0, 0, -days)
	var attempts, scheduled, skipped, precheck, runs, quiet, failures, unknown, items, done, decisions, open int
	err = tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE trigger_kind='scheduled'),
 count(*) FILTER(WHERE status IN ('skipped_offline','skipped_overlap','skipped_precheck') OR status='cancelled' AND detail='daily_limit'),
 count(*) FILTER(WHERE status='skipped_precheck'),
 count(*) FILTER(WHERE turn_id IS NOT NULL OR status IN ('running','completed','quiet')),
 count(*) FILTER(WHERE status='quiet'),count(*) FILTER(WHERE status IN ('failed','precheck_failed')),count(*) FILTER(WHERE status='unknown'),
 (SELECT count(*) FROM mira_bot_items WHERE bot_id=$1 AND created_at BETWEEN $2 AND $3),
 (SELECT count(*) FROM mira_bot_items WHERE bot_id=$1 AND state='done' AND closed_at BETWEEN $2 AND $3),
 (SELECT count(*) FROM mira_bot_decisions WHERE bot_id=$1 AND created_at BETWEEN $2 AND $3),
 (SELECT count(*) FROM mira_bot_decisions WHERE bot_id=$1 AND status='open')
 FROM mira_bot_runs WHERE bot_id=$1 AND created_at BETWEEN $2 AND $3`, bot, from, now).Scan(&attempts, &scheduled, &skipped, &precheck, &runs, &quiet, &failures, &unknown, &items, &done, &decisions, &open)
	if err != nil {
		return err
	}
	cost, err := botCosts(ctx, tx, bot, from, now)
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"botId": bot, "days": days, "from": from, "to": now, "triggers": attempts, "scheduled": scheduled,
		"skipped": skipped, "skippedPrecheck": precheck, "modelRuns": runs, "quiet": quiet, "failures": failures, "unknown": unknown,
		"newItems": items, "completedItems": done, "decisions": decisions, "needsYou": open, "cost": cost})
}

// The unique conversation binding, never the many runs of a sticky rule,
// is the unit of attribution. Do not add account/session rollups to turn costs.
func botCosts(ctx context.Context, tx pgx.Tx, bot string, from, to time.Time) (botCost, error) {
	c := botCost{ByEngine: map[string]float64{}, Coverage: "按 Bot 直接绑定的全部会话去重。Codex 和 Antigravity 为可定价用量估算，Claude 为上报增量。无可用数据的会话和子会话未计入。"}
	rows, err := tx.Query(ctx, `SELECT c.engine,c.conversation_id::text,coalesce(a.model,'') FROM mira_bot_conversations c
 LEFT JOIN mira_agy_sessions a ON c.engine='antigravity' AND c.conversation_id=a.id
 WHERE c.bot_id=$1 AND c.conversation_id IS NOT NULL`, bot)
	if err != nil {
		return c, err
	}
	type binding struct{ Engine, ID, Model string }
	sessions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[binding])
	if err != nil {
		return c, err
	}
	c.Sessions = len(sessions)
	var codex, claude []string
	for _, session := range sessions {
		switch session.Engine {
		case "codex":
			codex = append(codex, session.ID)
		case "claude":
			claude = append(claude, session.ID)
		case agyEngine:
			m, e := agyComputeMetricsQuery(ctx, tx, session.ID, session.Model)
			if e != nil {
				return c, e
			}
			covered := false
			for _, turn := range m.turns {
				at, ok := turn.completedAt()
				if turn.inherited || !ok || at.Before(from) || at.After(to) {
					continue
				}
				estimate := turn.totals.estimateMap()
				if estimate["status"] != "complete" {
					c.Partial = true
				}
				if amount, ok := estimate["amount"].(float64); ok {
					c.ByEngine[agyEngine] += amount
					covered = true
				}
			}
			if covered {
				c.Covered++
			}
		}
	}
	if len(codex) > 0 {
		value, n, partial, e := views.ThreadCosts(ctx, tx, codex, from, to)
		if e != nil {
			return c, e
		}
		c.ByEngine["codex"] = value
		c.Covered += n
		c.Partial = c.Partial || partial
	}
	if len(claude) > 0 {
		var value float64
		var n int
		var partial bool
		err = tx.QueryRow(ctx, `SELECT coalesce(sum(cost_delta),0)::float8,count(DISTINCT session_id) FILTER(WHERE cost_delta IS NOT NULL),
   coalesce(bool_or(cost_partial),false) FROM mira_claude_usage_deltas WHERE session_id=ANY($1::uuid[]) AND happened_at BETWEEN $2 AND $3`, claude, from, to).Scan(&value, &n, &partial)
		if err != nil {
			return c, err
		}
		c.ByEngine["claude"] = value
		c.Covered += n
		c.Partial = c.Partial || partial
	}
	for _, value := range c.ByEngine {
		c.USD += value
	}
	c.Partial = c.Partial || c.Covered < c.Sessions
	return c, nil
}
