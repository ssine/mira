package miraserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

type botPrecheck struct {
	Command    string   `json:"command"`
	Args       []string `json:"args"`
	Cwd        string   `json:"cwd"`
	Timeout    int      `json:"timeoutSeconds"`
	PassStdout bool     `json:"passStdout"`
}

type automationFields struct {
	Name        string             `json:"name"`
	Trigger     string             `json:"triggerKind"`
	Cron        string             `json:"cronExpr"`
	Zone        string             `json:"timezone"`
	Period      int64              `json:"periodSeconds"`
	At          *time.Time         `json:"runAt,omitempty"`
	Mode        string             `json:"mode"`
	Agent       *agentPresetTarget `json:"agentOverride,omitempty"`
	TemplateID  string             `json:"templateId"`
	PresetID    string             `json:"presetId"`
	Prompt      string             `json:"prompt"`
	Check       *botPrecheck       `json:"precheck,omitempty"`
	Missed      string             `json:"missedPolicy"`
	MaxFailures int                `json:"maxConsecutiveFailures"`
	MaxDaily    int                `json:"maxRunsPerDay"`
	Enabled     bool               `json:"enabled"`
}

type botAutomation struct {
	automationFields
	ID       string     `json:"id"`
	BotID    string     `json:"botId"`
	Sticky   string     `json:"stickyConversationId"`
	Failures int        `json:"consecutiveFailures"`
	Paused   string     `json:"pausedReason"`
	Next     *time.Time `json:"nextRunAt"`
	Revision int64      `json:"revision"`
	Source   string     `json:"updatedSource"`
	Deleted  *time.Time `json:"deletedAt,omitempty"`
}

const automationCols = `id::text,bot_id::text,name,trigger_kind,coalesce(cron_expr,''),coalesce(timezone,''),
 coalesce(period_seconds,0),run_at,mode,coalesce(sticky_conversation_id::text,''),agent_override,coalesce(template_id,''),
 coalesce(preset_id::text,''),prompt,precheck_json,missed_policy,max_consecutive_failures,consecutive_failures,
 coalesce(max_runs_per_day,0),enabled,paused_reason,next_run_at,revision,updated_source,deleted_at`

func scanAutomation(row pgx.Row) (a botAutomation, err error) {
	err = row.Scan(&a.ID, &a.BotID, &a.Name, &a.Trigger, &a.Cron, &a.Zone, &a.Period, &a.At, &a.Mode, &a.Sticky,
		&a.Agent, &a.TemplateID, &a.PresetID, &a.Prompt, &a.Check, &a.Missed, &a.MaxFailures, &a.Failures, &a.MaxDaily,
		&a.Enabled, &a.Paused, &a.Next, &a.Revision, &a.Source, &a.Deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		err = botError(404, "Automation not found")
	}
	return
}

func getAutomation(ctx context.Context, db foundation.DBTX, id string, lock bool) (botAutomation, error) {
	sql := "SELECT " + automationCols + " FROM mira_bot_automations WHERE id=$1 AND deleted_at IS NULL"
	if lock {
		// The archive trigger retires the conversation before pausing a reuse
		// rule. Take those locks in the same order when dispatching or settling.
		if _, err := db.Exec(ctx, `SELECT c.request_id FROM mira_bot_conversations c JOIN mira_bot_automations a
   ON a.sticky_conversation_id=c.conversation_id WHERE a.id=$1 AND a.deleted_at IS NULL FOR UPDATE OF c`, id); err != nil {
			return botAutomation{}, err
		}
		sql += " FOR UPDATE"
	}
	return scanAutomation(db.QueryRow(ctx, sql, id))
}

// Advance from the original interval grid or the next local cron occurrence.
// Never iterate once per missed interval.
func (a botAutomation) nextAfter(now time.Time) (*time.Time, error) {
	var next time.Time
	switch a.Trigger {
	case "manual":
		return nil, nil
	case "once":
		if a.At == nil || a.At.IsZero() {
			return nil, botError(400, "Provide runAt in RFC3339")
		}
		if a.Next != nil {
			return nil, nil
		}
		return a.At, nil
	case "interval":
		if a.Period < 60 || a.Period > int64((1<<63-1)/time.Second) {
			return nil, botError(400, "periodSeconds must be at least 60 and fit a duration")
		}
		d := time.Duration(a.Period) * time.Second
		if a.Next == nil {
			next = now.Add(d)
		} else {
			next = now.Add(d - now.Sub(*a.Next)%d)
		}
	case "cron":
		schedule, err := (scriptSpec{Cron: a.Cron, Timezone: a.Zone}).schedule()
		if err != nil {
			return nil, botError(400, err.Error())
		}
		next = schedule.Next(now)
		if next.IsZero() {
			return nil, botError(400, "Cron has no occurrence within five years")
		}
	default:
		return nil, botError(400, "Choose cron, interval, once or manual")
	}
	return &next, nil
}

func (a botAutomation) target(b botRecord) botRecord {
	if a.Agent != nil {
		b.DefaultAgent = *a.Agent
	}
	if a.TemplateID != "" {
		b.TemplateID = a.TemplateID
	}
	if a.PresetID != "" {
		b.PresetID = a.PresetID
	}
	return b
}

func (s *Server) validateAutomation(ctx context.Context, tx pgx.Tx, a *botAutomation, b botRecord) error {
	if !validBotLabel(a.Name) || strings.TrimSpace(a.Prompt) == "" || !validScriptText(a.Prompt, 256<<10) ||
		(a.Mode != "fresh" && a.Mode != "reuse") || (a.Missed != "skip" && a.Missed != "coalesce_one") ||
		a.MaxFailures < 1 || a.MaxFailures > 2147483647 || a.MaxDaily < 0 || a.MaxDaily > 2147483647 {
		return botError(400, "Invalid automation name, prompt, mode, missed policy or limits")
	}
	if a.Trigger != "interval" && a.Period != 0 || a.Trigger != "cron" && a.Cron != "" || a.Trigger != "once" && a.At != nil {
		return botError(400, "Conflicting trigger fields")
	}
	if a.Zone != "" {
		if _, e := time.LoadLocation(a.Zone); e != nil || a.Zone == "Local" {
			return botError(400, "Invalid IANA timezone")
		}
	}
	if _, err := a.nextAfter(time.Now()); err != nil {
		return err
	}
	target := a.target(b)
	if err := s.validateBotAgent(ctx, tx, &target.DefaultAgent, target.Cwd); err != nil {
		return err
	}
	if a.Agent != nil {
		a.Agent = &target.DefaultAgent
	}
	if _, err := botTemplate(ctx, tx, &target); err != nil {
		return err
	}
	if a.TemplateID != "" {
		a.TemplateID = target.TemplateID
	}
	if a.PresetID != "" {
		a.PresetID = target.PresetID
	}
	if pc := a.Check; pc != nil {
		if pc.PassStdout && len(a.Prompt)+strings.Count(a.Prompt, "{{precheck_output}}")*(8<<10) > 1<<20 {
			return botError(400, "Expanded precheck prompt would exceed 1 MiB")
		}
		if pc.Timeout == 0 {
			pc.Timeout = 60
		}
		if pc.Timeout < 1 || pc.Timeout > 3600 {
			return botError(400, "precheck timeout must be 1–3600 seconds")
		}
		node, err := s.nodes.GetWithQuery(ctx, tx, target.DefaultAgent.NodeID, false)
		if err != nil {
			return err
		}
		if node == nil || !claudeCwd(pc.Command, node.Platform) || pc.Cwd != "" && !claudeCwd(pc.Cwd, node.Platform) {
			return botError(400, "Use absolute precheck paths on the execution Node")
		}
		cwd := pc.Cwd
		if cwd == "" {
			cwd = b.Cwd
		}
		if err = validateScriptCommand(pc.Command, cwd, pc.Args); err != nil {
			return err
		}
		if pc.Args == nil {
			pc.Args = []string{}
		}
	}
	return nil
}

func (s *Server) saveAutomation(ctx context.Context, tx pgx.Tx, op botOperation, b botRecord, a botAutomation, remove bool) (botAutomation, error) {
	create := a.ID == ""
	fields := op.Fields
	if create {
		a = botAutomation{ID: uuid.NewString(), BotID: b.ID, automationFields: automationFields{Mode: "fresh", Missed: "coalesce_one", MaxFailures: 3}}
		if op.Revision != nil {
			return a, botError(400, "Cannot set expectedRevision for creation")
		}
	} else if op.Revision == nil && !remove && !(len(fields) == 1 && hasBotField(fields, "enabled")) {
		return a, botError(400, "expectedRevision required")
	}
	if remove {
		if len(fields) != 0 {
			return a, botError(400, "Unexpected delete fields")
		}
		if err := automationIdle(ctx, tx, a.ID); err != nil {
			return a, err
		}
		return scanAutomation(tx.QueryRow(ctx, `UPDATE mira_bot_automations SET enabled=false,next_run_at=NULL,deleted_at=now(),revision=revision+1,
    updated_at=now(),updated_source=$2 WHERE id=$1 RETURNING `+automationCols, a.ID, op.Source))
	}
	if len(fields) == 0 {
		return a, botError(400, "Provide automation fields")
	}
	before := a.automationFields
	if hasBotField(fields, "runAt") {
		a.At = nil
	}
	if hasBotField(fields, "triggerKind") {
		var t struct {
			Trigger string `json:"triggerKind"`
		}
		data, _ := json.Marshal(fields)
		if json.Unmarshal(data, &t) != nil {
			return a, botError(400, "Invalid trigger")
		}
		if t.Trigger != a.Trigger {
			a.Cron = ""
			a.Zone = ""
			a.At = nil
			a.Period = 0
		}
	}
	if hasBotField(fields, "agentOverride") {
		a.Agent = nil
	}
	if hasBotField(fields, "precheck") {
		a.Check = nil
	}
	wasEnabled := a.Enabled
	if err := op.decode(&a.automationFields); err != nil {
		return a, err
	}
	if !create && (len(fields) != 1 || !hasBotField(fields, "enabled")) {
		if err := automationIdle(ctx, tx, a.ID); err != nil {
			return a, err
		}
	}
	if a.Mode != "reuse" {
		a.Sticky = ""
	}
	if a.Enabled || create || !hasBotField(fields, "enabled") || len(fields) != 1 {
		if err := s.validateAutomation(ctx, tx, &a, b); err != nil {
			return a, err
		}
	}
	if a.Enabled && b.Status == "archived" {
		return a, botError(409, "Unarchive the Bot first")
	}
	if !a.Enabled {
		a.Next = nil
		if wasEnabled || create {
			a.Paused = "manual"
		}
	} else {
		if !wasEnabled {
			a.Failures = 0
			a.Paused = ""
		}
		// A full Web form can resubmit the unchanged schedule. Keep the
		// original interval grid and any pending offline occurrence.
		changed := before.Trigger != a.Trigger || before.Period != a.Period || before.Zone != a.Zone || before.Cron != a.Cron ||
			a.At != nil && (before.At == nil || !a.At.Equal(*before.At))
		if !wasEnabled || changed {
			a.Next = nil
			next, err := a.nextAfter(time.Now().UTC())
			if err != nil {
				return a, err
			}
			a.Next = next
		}
	}
	args := []any{a.ID, a.Name, a.Trigger, a.Cron, a.Zone, a.Period, a.At, a.Mode, a.Sticky, a.Agent, a.TemplateID, a.PresetID, a.Prompt, a.Check, a.Missed, a.MaxFailures, a.Failures, a.MaxDaily, a.Enabled, a.Paused, a.Next, op.Source}
	sql := `UPDATE mira_bot_automations SET name=$2,trigger_kind=$3,cron_expr=nullif($4,''),timezone=nullif($5,''),
 period_seconds=nullif($6::bigint,0),run_at=$7,mode=$8,sticky_conversation_id=nullif($9,'')::uuid,agent_override=$10,
 template_id=nullif($11,''),preset_id=nullif($12,'')::uuid,prompt=$13,precheck_json=$14,missed_policy=$15,
 max_consecutive_failures=$16,consecutive_failures=$17,max_runs_per_day=nullif($18::int,0),enabled=$19,
 paused_reason=$20,next_run_at=$21,updated_source=$22,updated_at=now(),revision=revision+1 WHERE id=$1`
	if create {
		args = append(args, b.ID)
		sql = `INSERT INTO mira_bot_automations(id,name,trigger_kind,cron_expr,timezone,period_seconds,run_at,mode,
  sticky_conversation_id,agent_override,template_id,preset_id,prompt,precheck_json,missed_policy,max_consecutive_failures,
  consecutive_failures,max_runs_per_day,enabled,paused_reason,next_run_at,updated_source,bot_id)
  VALUES($1,$2,$3,nullif($4,''),nullif($5,''),nullif($6::bigint,0),$7,$8,nullif($9,'')::uuid,$10,nullif($11,''),
  nullif($12,'')::uuid,$13,$14,$15,$16,$17,nullif($18::int,0),$19,$20,$21,$22,$23)`
	}
	return scanAutomation(tx.QueryRow(ctx, sql+" RETURNING "+automationCols, args...))
}

const activeRun = `status IN ('prechecking','queued','running')`

func automationIdle(ctx context.Context, tx pgx.Tx, id string) error {
	var busy bool
	err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM mira_bot_runs WHERE automation_id=$1 AND "+activeRun+")", id).Scan(&busy)
	if err == nil && busy {
		return botError(409, "Wait for the active run to finish")
	}
	return err
}

func (s *Server) routeAutomations(ctx context.Context, w http.ResponseWriter, r *http.Request, p *foundation.Principal, key, part string) error {
	method := r.Method
	id, sub, _ := strings.Cut(part, "/")
	var botKey, ruleID, runID string
	switch key {
	case "automations":
		if id == "noop" && sub == "" && method == "POST" {
			return s.botWrite(ctx, w, r, p, "bot.automation.noop", botNoop(ctx))
		}
		if part != "" {
			if !claudeUUID(id) {
				return botError(400, "Invalid automation ID")
			}
			if sub != "" && sub != "run" && sub != "runs" {
				return botError(404, "Unknown automation route")
			}
			ruleID = id
		} else if method != "GET" {
			return botError(400, "Provide a Bot")
		}
	case "runs":
		if !claudeUUID(id) || sub != "rerun" || method != "POST" {
			return botError(400, "Invalid rerun")
		}
		runID = id
	default:
		botKey = key
		sub = part
	}
	if method == "GET" {
		botID := ""
		if botKey != "" {
			b, err := getBot(ctx, s.pool, botKey, false)
			if err != nil {
				return err
			}
			botID = b.ID
		}
		switch sub {
		case "stats":
			days := 7
			if r.URL.Query().Has("days") {
				days, _ = strconv.Atoi(r.URL.Query().Get("days"))
			}
			if days < 1 || days > 90 {
				return botError(400, "days must be 1–90")
			}
			return s.botStats(ctx, w, botID, days)
		case "runs":
			return s.listBotRuns(ctx, w, r, botID, ruleID)
		case "", "automations":
			if ruleID != "" {
				a, err := getAutomation(ctx, s.pool, ruleID, false)
				if err != nil {
					return err
				}
				return writeJSON(w, 200, a)
			}
			rows, err := s.pool.Query(ctx, "SELECT "+automationCols+" FROM mira_bot_automations WHERE deleted_at IS NULL AND ($1='' OR bot_id::text=$1) ORDER BY created_at DESC,id", botID)
			if err != nil {
				return err
			}
			data, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (botAutomation, error) { return scanAutomation(row) })
			if err != nil {
				return err
			}
			return writeJSON(w, 200, map[string]any{"data": data})
		}
	}
	action := map[string]string{"POST automations": "create", "PATCH ": "update", "DELETE ": "delete", "POST run": "run", "POST rerun": "rerun"}[method+" "+sub]
	if action == "" || action == "create" && botKey == "" {
		return botError(405, "Unsupported automation operation")
	}
	return s.botWrite(ctx, w, r, p, "bot.automation."+action, func(tx pgx.Tx, op botOperation) (string, any, error) {
		var a botAutomation
		var scheduled *time.Time
		if runID != "" {
			err := tx.QueryRow(ctx, "SELECT automation_id::text,scheduled_for FROM mira_bot_runs WHERE id=$1 AND automation_id IS NOT NULL", runID).Scan(&ruleID, &scheduled)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", nil, botError(404, "Run not found")
			}
			if err != nil {
				return "", nil, err
			}
		}
		if ruleID != "" {
			current, err := getAutomation(ctx, tx, ruleID, false)
			if err != nil {
				return "", nil, err
			}
			botKey = current.BotID
		}
		b, err := getBot(ctx, tx, botKey, true)
		if err != nil {
			return "", nil, err
		}
		if ruleID != "" {
			a, err = getAutomation(ctx, tx, ruleID, true)
			if err != nil {
				return "", nil, err
			}
			if op.Revision != nil && *op.Revision != a.Revision {
				return "", nil, botError(409, "Automation revision changed")
			}
		}
		if action == "run" || action == "rerun" {
			var in struct {
				Skip bool `json:"skipPrecheck"`
			}
			if err = op.decode(&in); err != nil {
				return "", nil, err
			}
			if b.Status == "archived" {
				return "", nil, botError(409, "Unarchive the Bot first")
			}
			kind := "manual"
			if action == "rerun" {
				kind = "rerun"
			}
			result, err := s.queueAutomation(ctx, tx, b, a, kind, scheduled, in.Skip, op.Source, time.Now().UTC(), s.channel.IsConnected)
			return b.ID, result, err
		}
		result, err := s.saveAutomation(ctx, tx, op, b, a, action == "delete")
		return b.ID, result, err
	})
}
