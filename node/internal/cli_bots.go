package node

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

const botHelp = `Usage:
  mira bot self [--conversation UUID]
  mira bot list [--include-archived]
  mira bot get <id|slug>
  mira bot create --slug <slug> --name <name> --cwd <absolute> (--agent <selector> | --engine <engine> --node <selector> [--account UUID])
  mira bot update <id|slug> --expected-revision N [configuration fields]
  mira bot pause|resume|archive|unarchive <id|slug> [--expected-revision N]
  mira bot chat <id|slug> [--home|--new-home|--side|--task] (--message <text>|--stdin)
      [--cwd <absolute>] [--notify-on-complete] [--expected-revision N]
  mira bot conversations <id|slug> [--include-quiet] [--limit N] [--before request-UUID]
  mira bot view list <id|slug>
  mira bot view open <id|slug> <view-UUID> [--website]
  mira bot view add <id|slug> --name <name> (--url <url> | --site <site-UUID> [--path /path] | --node <selector> --path <absolute>)
      [--id UUID] [--expected-revision N]
  mira bot view remove <id|slug> <view-UUID> [--expected-revision N]
  mira bot view replace <id|slug> --expected-revision N (--file <file>|--stdin)

Create/update accept --file <JSON file> or --stdin and flag overrides:
  --slug --name --description --cwd --instructions --template --preset
  --agent (see mira agent list) or --engine --node --account
  --model --effort --fast[=false] --pinned[=false] --sort-order --status
  --context-file <path> (repeat to replace the index) or --clear-context-files
Find template and preset IDs with mira template list and mira agent presets.
Use an empty string to clear optional text. View replacement takes {"views":[...]}
in display order. View open prints a URL without launching a browser. --website
uses the signed-in console to request a temporary file preview.
All mutations accept --request-id UUID. Retry with the same ID and parameters.
Chat returns a queue receipt. Use mira conversation wait <requestId> for the result.
Add --json for a machine-readable envelope.` + botWorkHelp + botAutoHelp

func (c *cliClient) runBot(ctx context.Context, args []string, stdin io.Reader) (any, error) {
	if len(args) == 0 {
		return nil, errors.New("see mira bot --help")
	}
	switch args[0] {
	case "auto", "runs", "stats":
		return c.runBotAuto(ctx, args, stdin)
	case "item", "ask", "decision", "inbox":
		return c.runBotWork(ctx, args, stdin)
	}
	action, args := args[0], args[1:]
	if action == "view" {
		if len(args) < 2 {
			return nil, errors.New("provide a view action and Bot")
		}
		action, args = "view "+args[0], args[1:]
	}
	route := "/v1/bots"
	if action != "list" && action != "create" && action != "self" {
		if len(args) == 0 || args[0] == "" || strings.ContainsAny(args[0], "/?#.") || strings.HasPrefix(args[0], "-") {
			return nil, errors.New("provide a Bot UUID or slug")
		}
		route += "/" + url.PathEscape(args[0])
		args = args[1:]
	}
	if strings.HasPrefix(action, "view ") {
		route += "/views"
	}
	if action == "view open" {
		return c.botViewOpen(ctx, route, args)
	}
	f := flag.NewFlagSet(action, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var result map[string]any
	switch action {
	case "self", "get", "list", "conversations", "view list":
		values := url.Values{}
		var archived, quiet bool
		var id, before string
		var limit int
		switch action {
		case "self":
			f.StringVar(&id, "conversation", "", "managed conversation ID")
		case "list":
			f.BoolVar(&archived, "include-archived", false, "include archived Bots")
		case "conversations":
			route += "/conversations"
			f.BoolVar(&quiet, "include-quiet", false, "include quiet conversations")
			f.StringVar(&before, "before", "", "request UUID cursor")
			f.IntVar(&limit, "limit", 50, "page size")
		}
		if err := f.Parse(args); err != nil {
			return nil, err
		}
		if f.NArg() != 0 {
			return nil, errors.New("unexpected Bot arguments")
		}
		if archived {
			values.Set("includeArchived", "1")
		}
		if quiet {
			values.Set("includeQuiet", "1")
		}
		if action == "self" {
			source, err := collaborationSource(os.Getenv)
			if err != nil {
				return nil, err
			}
			if id == "" {
				id = source
			}
			if !conversationIDPattern.MatchString(id) || source != "" && !strings.EqualFold(source, id) {
				return nil, errors.New("bot self requires a managed conversation or --conversation UUID")
			}
			route += "/self"
			values.Set("sourceId", id)
		}
		if action == "conversations" {
			if limit < 1 || limit > 100 || before != "" && !conversationIDPattern.MatchString(before) {
				return nil, errors.New("use --limit 1..100 and a request UUID for --before")
			}
			if before != "" {
				values.Set("before", before)
			}
			values.Set("limit", strconv.Itoa(limit))
		}
		if len(values) > 0 {
			route += "?" + values.Encode()
		}
		err := c.request(ctx, "GET", route, nil, &result)
		return result, err
	}

	request := f.String("request-id", "", "idempotency UUID")
	revision := f.Int64("expected-revision", 0, "configuration revision")
	method := "POST"
	var file, message, node, selector, viewID string
	var read, notify, clearFiles bool
	var files stringList
	fields := map[string]string{}
	targetFields := map[string]string{}
	var roles []string
	switch action {
	case "create", "update":
		if action == "update" {
			method = "PATCH"
		}
		f.StringVar(&file, "file", "", "JSON configuration")
		f.BoolVar(&read, "stdin", false, "read JSON configuration")
		f.StringVar(&selector, "agent", "", "agent selector")
		f.StringVar(&node, "node", "", "execution Node")
		f.Var(&files, "context-file", "context file")
		f.BoolVar(&clearFiles, "clear-context-files", false, "clear context file index")
		f.Bool("fast", false, "fast mode")
		f.Bool("pinned", false, "pin Bot")
		f.Int("sort-order", 0, "sort order")
		fields = map[string]string{"slug": "slug", "name": "name", "description": "description", "cwd": "cwd", "template": "templateId", "preset": "presetId", "instructions": "instructions", "status": "status"}
		targetFields = map[string]string{"engine": "engine", "account": "nodeAccountId", "model": "model", "effort": "effort"}
	case "pause", "resume", "archive", "unarchive":
		method = "PATCH"
	case "chat":
		route += "/conversations"
		roles = []string{"home", "new-home", "side", "task"}
		for _, role := range roles {
			f.Bool(role, false, "conversation role")
		}
		f.StringVar(&message, "message", "", "task text")
		f.BoolVar(&read, "stdin", false, "read task")
		f.BoolVar(&notify, "notify-on-complete", false, "notify the caller")
		fields["cwd"] = "cwd"
	case "view add":
		fields = map[string]string{"name": "name", "kind": "kind", "url": "url", "site": "siteId", "path": "path", "id": "id"}
		f.StringVar(&node, "node", "", "file Node")
	case "view remove":
		method = "DELETE"
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			viewID, args = args[0], args[1:]
		}
		f.StringVar(&viewID, "id", viewID, "view UUID")
	case "view replace":
		method = "PUT"
		f.StringVar(&file, "file", "", "JSON views")
		f.BoolVar(&read, "stdin", false, "read JSON views")
	default:
		return nil, fmt.Errorf("unknown Bot command %q", action)
	}
	for name := range fields {
		f.String(name, "", name)
	}
	for name := range targetFields {
		f.String(name, "", name)
	}
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	if f.NArg() != 0 || file != "" && read {
		return nil, errors.New("unexpected arguments or both --file and --stdin")
	}
	provided := map[string]any{}
	f.Visit(func(v *flag.Flag) {
		if getter, ok := v.Value.(flag.Getter); ok {
			provided[v.Name] = getter.Get()
		}
	})
	body, operation, err := botMutationBody(stdin, file, action != "chat" && read, *request, *revision, provided["expected-revision"] != nil)
	if err != nil {
		return nil, err
	}
	for flagName, key := range fields {
		if v, ok := provided[flagName]; ok {
			body[key] = v
		}
	}

	switch action {
	case "create", "update":
		if action == "update" && body["expectedRevision"] == nil {
			return nil, errors.New("bot update requires --expected-revision")
		}
		if clearFiles && len(files) > 0 {
			return nil, errors.New("choose --context-file or --clear-context-files")
		}
		if clearFiles {
			body["contextFiles"] = []string{}
		}
		if len(files) > 0 {
			body["contextFiles"] = []string(files)
		}
		if v, ok := provided["pinned"]; ok {
			body["pinned"] = v
		}
		if v, ok := provided["sort-order"]; ok {
			body["sortOrder"] = v
		}
		agent, _ := body["defaultAgent"].(map[string]any)
		if agent == nil {
			agent = map[string]any{}
		}
		if selector != "" {
			if node != "" || provided["engine"] != nil || provided["account"] != nil {
				return nil, errors.New("use --agent or explicit --engine/--node/--account")
			}
			var err error
			agent, err = c.botAgent(ctx, selector)
			if err != nil {
				return nil, err
			}
		}
		for flagName, key := range targetFields {
			if v, ok := provided[flagName]; ok {
				agent[key] = v
			}
		}
		if v, ok := provided["fast"]; ok {
			agent["fast"] = v
		}
		if node != "" {
			id, err := c.botNodeID(ctx, node)
			if err != nil {
				return nil, err
			}
			agent["nodeId"] = id
		}
		if len(agent) > 0 {
			body["defaultAgent"] = agent
		}
		if action == "create" {
			for _, key := range []string{"name", "slug", "cwd"} {
				if v, _ := body[key].(string); strings.TrimSpace(v) == "" {
					return nil, fmt.Errorf("provide --%s or its JSON field", key)
				}
			}
			if agent["engine"] == nil || agent["nodeId"] == nil {
				return nil, errors.New("use --agent or provide --engine and --node")
			}
		}
	case "pause", "resume", "archive", "unarchive":
		body["status"] = map[string]string{"pause": "paused", "resume": "active", "archive": "archived", "unarchive": "paused"}[action]
	case "chat":
		role := ""
		for _, v := range roles {
			if provided[v] != true {
				continue
			}
			if role != "" {
				return nil, errors.New("choose only one chat role")
			}
			role = v
		}
		if role == "new-home" {
			body["newHome"] = true
			role = "home"
		}
		if role == "" {
			role = "home"
		}
		body["role"] = role
		if read {
			if provided["message"] != nil {
				return nil, errors.New("use --message or --stdin")
			}
			raw, err := io.ReadAll(io.LimitReader(stdin, (4<<20)+1))
			if err != nil {
				return nil, err
			}
			message = string(raw)
		}
		if len(message) > 4<<20 || !utf8.ValidString(message) || strings.TrimSpace(message) == "" || strings.ContainsRune(message, 0) {
			return nil, errors.New("provide --message or --stdin with up to 4 MiB of UTF-8 text")
		}
		body["message"] = message
		if notify {
			source, err := collaborationSource(os.Getenv)
			if err != nil {
				return nil, err
			}
			if source == "" {
				return nil, errors.New("--notify-on-complete requires a managed conversation")
			}
			body["sourceId"], body["notify"] = source, true
		}
	case "view add":
		if node != "" {
			id, err := c.botNodeID(ctx, node)
			if err != nil {
				return nil, err
			}
			body["nodeId"] = id
		}
		if body["kind"] == nil {
			switch {
			case body["siteId"] != nil:
				body["kind"] = "site"
			case body["url"] != nil:
				body["kind"] = "url"
			case body["nodeId"] != nil:
				body["kind"] = "file"
			default:
				return nil, errors.New("provide --url, --site, or --node and --path")
			}
		}
		if body["name"] == nil {
			return nil, errors.New("--name is required")
		}
	case "view remove":
		if !conversationIDPattern.MatchString(viewID) {
			return nil, errors.New("provide a view UUID")
		}
		body["id"] = viewID
	case "view replace":
		if body["expectedRevision"] == nil || body["views"] == nil {
			return nil, errors.New("provide views and --expected-revision")
		}
	}
	if err := c.request(ctx, method, route, body, &result); err != nil {
		return nil, fmt.Errorf("%w (request %s)", err, operation)
	}
	return result, nil
}

// Return a navigable URL without launching anything on the execution Node.
// Only an authenticated browser may mint a per-session preview grant.
func (c *cliClient) botViewOpen(ctx context.Context, route string, args []string) (any, error) {
	if len(args) < 1 || !conversationIDPattern.MatchString(args[0]) {
		return nil, errors.New("provide a view UUID from bot view list")
	}
	f := flag.NewFlagSet("view open", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	website := f.Bool("website", false, "open a file as a website")
	if err := f.Parse(args[1:]); err != nil {
		return nil, err
	}
	if f.NArg() != 0 {
		return nil, errors.New("unexpected view arguments")
	}
	var list struct {
		Data []struct{ ID, Name, Kind, NodeID, SiteID, Path, URL string }
	}
	if err := c.request(ctx, "GET", route, nil, &list); err != nil {
		return nil, err
	}
	for _, v := range list.Data {
		if !strings.EqualFold(v.ID, args[0]) {
			continue
		}
		if *website && v.Kind != "file" {
			return nil, errors.New("--website is only for file views")
		}
		target := v.URL
		switch v.Kind {
		case "file":
			q := url.Values{"nodeId": {v.NodeID}, "path": {v.Path}}
			if *website {
				q.Set("view", "site")
			}
			target = strings.TrimRight(c.identity.ServerURL, "/") + "/files.html?" + q.Encode()
		case "site":
			var site struct{ URL string }
			if err := c.request(ctx, "GET", "/v1/sites/"+url.PathEscape(v.SiteID), nil, &site); err != nil {
				return nil, err
			}
			base, err := url.Parse(site.URL)
			if err != nil || base.Host == "" {
				return nil, errors.New("site has no configured preview origin")
			}
			path := v.Path
			if path == "" {
				path = "/"
			}
			link, err := base.Parse(path)
			if err != nil || link.Scheme != base.Scheme || link.Host != base.Host || strings.ContainsAny(path, "\\\r\n\t") || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
				return nil, errors.New("invalid port site path")
			}
			target = link.String()
		case "url":
		default:
			return nil, errors.New("unsupported view kind")
		}
		link, err := url.Parse(target)
		if err != nil || link.Hostname() == "" || link.User != nil || (link.Scheme != "https" && link.Scheme != "http") {
			return nil, errors.New("invalid view URL")
		}
		return map[string]any{"id": v.ID, "kind": v.Kind, "name": v.Name, "url": link.String()}, nil
	}
	return nil, errors.New("Bot view not found")
}

func (c *cliClient) botNodeID(ctx context.Context, selector string) (string, error) {
	if conversationIDPattern.MatchString(selector) {
		return selector, nil
	}
	n, err := c.resolveNode(ctx, selector)
	if err != nil {
		return "", err
	}
	return selectorValue(n, "nodeId"), nil
}

func (c *cliClient) botAgent(ctx context.Context, selector string) (map[string]any, error) {
	source, err := collaborationSource(os.Getenv)
	if err != nil {
		return nil, err
	}
	var agents struct {
		Data []map[string]any `json:"data"`
	}
	if err = c.request(ctx, "GET", collaborationPath+"agents?sourceId="+url.QueryEscape(source), nil, &agents); err != nil {
		return nil, err
	}
	var match map[string]any
	for _, a := range agents.Data {
		if a["id"] != selector && a["nodeAccountId"] != selector && !strings.EqualFold(selectorValue(a, "name"), selector) && !strings.EqualFold(selectorValue(a, "engine"), selector) {
			continue
		}
		if match != nil {
			return nil, errors.New("ambiguous --agent, use an exact ID from mira agent list")
		}
		match = map[string]any{"model": "", "effort": "", "fast": false, "nodeAccountId": ""}
		for _, key := range []string{"engine", "nodeId", "nodeAccountId", "model", "effort", "fast"} {
			if v, ok := a[key]; ok {
				match[key] = v
			}
		}
	}
	if match == nil {
		return nil, errors.New("unknown --agent, use mira agent list")
	}
	return match, nil
}

func botMutationBody(stdin io.Reader, file string, read bool, request string, revision int64, revisionSet bool) (map[string]any, string, error) {
	body := map[string]any{}
	if file != "" || read {
		if file != "" {
			input, err := os.Open(file)
			if err != nil {
				return nil, "", err
			}
			defer input.Close()
			stdin = input
		}
		raw, err := io.ReadAll(io.LimitReader(stdin, (8<<20)+1))
		if err != nil {
			return nil, "", err
		}
		if len(raw) > 8<<20 || !utf8.Valid(raw) || json.Unmarshal(raw, &body) != nil || body == nil {
			return nil, "", errors.New("provide a UTF-8 JSON object up to 8 MiB")
		}
	}
	if revisionSet {
		if revision < 1 {
			return nil, "", errors.New("--expected-revision must be positive")
		}
		body["expectedRevision"] = revision
	}
	if request == "" && body["requestId"] == nil {
		id, err := randomUUID()
		if err != nil {
			return nil, "", err
		}
		request = id
	}
	if request != "" {
		body["requestId"] = request
	}
	operation, _ := body["requestId"].(string)
	if !conversationIDPattern.MatchString(operation) {
		return nil, "", errors.New("invalid --request-id")
	}
	return body, operation, nil
}
