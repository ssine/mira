package node

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const botAutoHelp = `

Automation:
  mira bot auto list [--bot <id|slug>]
  mira bot auto get <rule>
  mira bot auto create <bot> --name NAME (--cron '0 9 * * *' --tz Asia/Shanghai | --every 1h | --at RFC3339 | --manual)
      (--message TEXT | --stdin | --file PATH) [--enable|--disabled] [--mode fresh|reuse]
      [--precheck /absolute/command [--precheck-arg ARG ...] [--precheck-cwd PATH] [--precheck-stdout] [--precheck-timeout SEC]]
      [--missed skip|coalesce_one] [--max-failures N] [--max-runs-per-day N]
      [--agent SELECTOR|--engine ENGINE --node NODE [--account UUID]] [--model MODEL] [--effort EFFORT] [--fast]
      [--template ID] [--preset ID]
  mira bot auto update <rule> --expected-revision N [create fields] [--clear-precheck] [--clear-agent]
  mira bot auto pause|resume|delete <rule>
  mira bot auto run <rule> [--skip-precheck]
  mira bot auto runs <rule> [--limit N] [--cursor TOKEN]
  mira bot auto rerun <run> [--skip-precheck]
  mira bot auto noop [--detail TEXT]
  mira bot runs <bot> [--limit N] [--cursor TOKEN]
  mira bot stats <bot> [--days 7]

New rules start paused. --stdin and --file read the literal UTF-8 prompt.
Updating a precheck or Agent replaces that object. All writes accept --request-id.
Use --expected-revision for an existing rule, including a run or rerun.`

func (c *cliClient) runBotAuto(ctx context.Context, args []string, stdin io.Reader) (any, error) {
	op, args := args[0], args[1:]
	if op == "auto" {
		if len(args) == 0 {
			return nil, errors.New("provide an auto action")
		}
		op, args = "auto "+args[0], args[1:]
	}
	var id string
	validBot := func(v string) bool { return v != "" && !strings.ContainsAny(v, "/?#.") && !strings.HasPrefix(v, "-") }
	if op != "auto list" && op != "auto noop" {
		if len(args) == 0 || !validBot(args[0]) {
			return nil, errors.New("provide a Bot, automation or run ID")
		}
		id, args = args[0], args[1:]
		if op != "auto create" && op != "runs" && op != "stats" && !conversationIDPattern.MatchString(id) {
			return nil, errors.New("provide an automation or run UUID")
		}
	}
	const root = "/v1/bots/"
	path := root + "automations/" + id
	method := "POST"
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var bot, cursor string
	var days, limit int
	switch op {
	case "auto list":
		method = "GET"
		path = root + "automations"
		f.StringVar(&bot, "bot", "", "Bot ID or slug")
	case "auto get":
		method = "GET"
	case "auto runs", "runs":
		method = "GET"
		if op == "runs" {
			path = root + url.PathEscape(id)
		}
		path += "/runs"
		f.IntVar(&limit, "limit", 50, "page size")
		f.StringVar(&cursor, "cursor", "", "page cursor")
	case "stats":
		method = "GET"
		path = root + url.PathEscape(id) + "/stats"
		f.IntVar(&days, "days", 7, "window")
	case "auto create":
		path = root + url.PathEscape(id) + "/automations"
	case "auto update", "auto pause", "auto resume":
		method = "PATCH"
	case "auto delete":
		method = "DELETE"
	case "auto noop":
		path += "noop"
		f.String("detail", "", "short note")
	case "auto run", "auto rerun":
		if op == "auto run" {
			path += "/run"
		} else {
			path = root + "runs/" + id + "/rerun"
		}
		f.Bool("skip-precheck", false, "bypass precheck")
	default:
		return nil, errors.New("unknown bot auto action")
	}
	var request string
	var revision int64
	if method != "GET" {
		f.StringVar(&request, "request-id", "", "operation UUID")
		f.Int64Var(&revision, "expected-revision", 0, "rule revision")
	}
	var argv stringList
	if op == "auto create" || op == "auto update" {
		for _, k := range strings.Fields("name cron tz every at mode message file precheck precheck-cwd missed agent engine node account model effort template preset") {
			f.String(k, "", k)
		}
		for _, k := range strings.Fields("manual stdin precheck-stdout clear-precheck clear-agent enable disabled fast") {
			f.Bool(k, false, k)
		}
		for _, k := range strings.Fields("precheck-timeout max-failures max-runs-per-day") {
			f.Int(k, 0, k)
		}
		f.Var(&argv, "precheck-arg", "repeatable argument")
	}
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	if f.NArg() != 0 {
		return nil, errors.New("unexpected positional arguments")
	}
	var result map[string]any
	if method == "GET" {
		q := url.Values{}
		if bot != "" {
			if !validBot(bot) {
				return nil, errors.New("invalid --bot")
			}
			path = root + url.PathEscape(bot) + "/automations"
		}
		if op == "stats" {
			if days < 1 || days > 90 {
				return nil, errors.New("--days must be 1..90")
			}
			q.Set("days", strconv.Itoa(days))
		}
		if op == "runs" || op == "auto runs" {
			if limit < 1 || limit > 100 {
				return nil, errors.New("--limit must be 1..100")
			}
			q.Set("limit", strconv.Itoa(limit))
			if cursor != "" {
				q.Set("cursor", cursor)
			}
		}
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		err := c.request(ctx, method, path, nil, &result)
		return result, err
	}
	values := map[string]any{}
	f.Visit(func(v *flag.Flag) {
		if g, ok := v.Value.(flag.Getter); ok {
			values[v.Name] = g.Get()
		}
	})
	body, operation, err := botMutationBody(stdin, "", false, request, revision, values["expected-revision"] != nil)
	if err != nil {
		return nil, err
	}
	switch op {
	case "auto pause", "auto resume":
		body["enabled"] = op == "auto resume"
	case "auto noop":
		source, e := collaborationSource(os.Getenv)
		if e != nil {
			return nil, e
		}
		if source == "" {
			return nil, errors.New("noop requires a managed automation conversation")
		}
		body["sourceConversationId"] = source
		if v, ok := values["detail"]; ok {
			body["detail"] = v
		}
	case "auto run", "auto rerun":
		body["skipPrecheck"] = values["skip-precheck"] == true
	case "auto create", "auto update":
		if err = c.botAutoFields(ctx, op == "auto create", body, values, argv, stdin); err != nil {
			return nil, err
		}
	}
	if err = c.request(ctx, method, path, body, &result); err != nil {
		return nil, fmt.Errorf("%w (request %s)", err, operation)
	}
	return result, nil
}

func (c *cliClient) botAutoFields(ctx context.Context, create bool, body, v map[string]any, argv []string, stdin io.Reader) error {
	str := func(k string) string { s, _ := v[k].(string); return s }
	copyFields := func(dst map[string]any, names map[string]string) {
		for flag, key := range names {
			if val, ok := v[flag]; ok {
				dst[key] = val
			}
		}
	}
	if !create && body["expectedRevision"] == nil {
		return errors.New("auto update requires --expected-revision")
	}
	if create && body["expectedRevision"] != nil {
		return errors.New("cannot set --expected-revision on create")
	}
	copyFields(body, map[string]string{"name": "name", "mode": "mode", "missed": "missedPolicy", "max-failures": "maxConsecutiveFailures", "max-runs-per-day": "maxRunsPerDay", "template": "templateId", "preset": "presetId", "tz": "timezone", "cron": "cronExpr", "at": "runAt", "message": "prompt"})
	if create && strings.TrimSpace(str("name")) == "" {
		return errors.New("provide --name")
	}
	if v["disabled"] == false || v["enable"] != nil && v["disabled"] != nil {
		return errors.New("choose --enable or --disabled")
	}
	if create || v["enable"] != nil || v["disabled"] != nil {
		body["enabled"] = v["enable"] == true
	}
	for flag, trigger := range map[string]string{"cron": "cron", "at": "once", "every": "interval", "manual": "manual"} {
		if v[flag] == nil || v[flag] == false {
			continue
		}
		if body["triggerKind"] != nil {
			return errors.New("choose one trigger")
		}
		body["triggerKind"] = trigger
		switch trigger {
		case "cron":
			if len(strings.Fields(str("cron"))) != 5 || str("tz") == "" {
				return errors.New("provide five cron fields and --tz")
			}
		case "once":
			if _, err := time.Parse(time.RFC3339, str("at")); err != nil {
				return errors.New("--at requires RFC3339 with timezone")
			}
		case "interval":
			d, err := time.ParseDuration(str("every"))
			if err != nil || d < time.Minute || d%time.Second != 0 {
				return errors.New("--every requires a duration in whole seconds, at least 1m")
			}
			body["periodSeconds"] = int64(d / time.Second)
		}
	}
	if create && body["triggerKind"] == nil {
		return errors.New("provide --cron, --every, --at or --manual")
	}
	if v["stdin"] == true || v["file"] != nil {
		if v["message"] != nil || v["stdin"] == true && v["file"] != nil {
			return errors.New("choose --message, --stdin or --file")
		}
		if v["file"] != nil {
			file, err := os.Open(str("file"))
			if err != nil {
				return err
			}
			defer file.Close()
			stdin = file
		}
		raw, err := io.ReadAll(io.LimitReader(stdin, (256<<10)+1))
		if err != nil {
			return err
		}
		if len(raw) > 256<<10 || !utf8.Valid(raw) {
			return errors.New("expected a UTF-8 prompt up to 256 KiB")
		}
		body["prompt"] = string(raw)
	}
	if prompt, _ := body["prompt"].(string); (create || body["prompt"] != nil) && strings.TrimSpace(prompt) == "" {
		return errors.New("provide a non-empty prompt")
	}
	pc := map[string]any{}
	copyFields(pc, map[string]string{"precheck": "command", "precheck-cwd": "cwd", "precheck-stdout": "passStdout", "precheck-timeout": "timeoutSeconds"})
	if len(argv) > 0 {
		pc["args"] = argv
	}
	if len(pc) > 0 {
		if str("precheck") == "" || v["clear-precheck"] == true {
			return errors.New("provide --precheck with its arguments or --clear-precheck")
		}
		body["precheck"] = pc
	} else if v["clear-precheck"] == true {
		body["precheck"] = nil
	}
	agent := map[string]any{}
	if v["agent"] != nil {
		if v["engine"] != nil || v["node"] != nil || v["account"] != nil {
			return errors.New("choose --agent or --engine/--node/--account")
		}
		var err error
		agent, err = c.botAgent(ctx, str("agent"))
		if err != nil {
			return err
		}
	}
	if v["node"] != nil {
		node, err := c.botNodeID(ctx, str("node"))
		if err != nil {
			return err
		}
		agent["nodeId"] = node
	}
	copyFields(agent, map[string]string{"engine": "engine", "account": "nodeAccountId", "model": "model", "effort": "effort", "fast": "fast"})
	if len(agent) > 0 {
		if agent["engine"] == nil || agent["nodeId"] == nil || v["clear-agent"] == true {
			return errors.New("provide --agent or --engine and --node, or --clear-agent")
		}
		body["agentOverride"] = agent
	} else if v["clear-agent"] == true {
		body["agentOverride"] = nil
	}
	return nil
}
