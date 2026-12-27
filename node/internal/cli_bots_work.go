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
	"unicode/utf8"
)

const botWorkHelp = `

Items and decisions:
  mira bot item list [--bot <id|slug|unbound>] [--state open|needs_you|suggested|planned|working|waiting|snoozed|closed|all]
  mira bot item get <item-id>
  mira bot item upsert [--bot <id|slug>] [--key KEY] [--title TEXT] [--suppress-days N] [--reopen]
  mira bot item update <item-id> [--title TEXT] [--state STATE] [--summary TEXT] [--done-means TEXT] [--waiting-reason TEXT]
      [--priority N] [--tag TEXT] [--ref URL] [--owner-conversation UUID] [--snooze-until RFC3339] [--result TEXT]
  mira bot item work <item-id> [--message TEXT|--stdin]
  mira bot item done|reopen <item-id> [--result TEXT]
  mira bot item cancel <item-id> [--result TEXT|--reason TEXT]
  mira bot ask [item-id] [--bot <id|slug>] [--title TEXT] [--question TEXT] [--context TEXT] [--recommendation TEXT]
      [--key KEY] [--option 'id:label*']... [--multi] [--draft TEXT|--draft-stdin] [--draft-label TEXT]
      [--editable=false] [--allow-comment=false] [--badge TEXT] [--ref URL] [--submit-label TEXT]
      [--record|--reply-conversation UUID] [--notify push|badge|none] [--supersede]
  mira bot decision list [--bot <id|slug|unbound>] [--item UUID] [--status open|answered|withdrawn|superseded|all]
  mira bot decision get|withdraw <decision-id>
  mira bot decision answer <decision-id> [--option ID]... [--draft TEXT|--draft-stdin] [--comment TEXT]
      [--close done|cancelled] [--reply-conversation UUID]
  mira bot decision dispatch <decision-id> [--reply-conversation UUID|--new-side]
  mira bot inbox list [--bucket needs_you|suggested|active|waiting|snoozed|closed|all] [--bot <id|slug|unbound>]
  mira bot inbox summary [--bot <id|slug|unbound>]
  mira bot inbox read [--item UUID --item-revision N] [--decision UUID --decision-revision N]

List pages use --cursor and --limit. Repeat --option, --badge, --tag or --ref.
An asterisk marks a recommended option. Item upsert accepts update fields.
Mutations support --request-id and --expected-revision. Use --file or --stdin for
a JSON object (item work --stdin reads plain text). --draft-stdin reads exact text.
Ask/upsert use the managed source automatically. Outside a managed session use
--source-conversation UUID. Both support --source-run UUID.
For the Web ongoing tab, list both --bucket active and --bucket waiting.`

func (c *cliClient) runBotWork(ctx context.Context, args []string, stdin io.Reader) (any, error) {
	group, args := args[0], args[1:]
	action := "ask"
	if group != "ask" {
		if len(args) == 0 {
			return nil, errors.New("missing action, see mira bot --help")
		}
		action, args = args[0], args[1:]
	}
	op := group + " " + action
	if group == "ask" {
		op = "ask"
	}
	var id string
	takesID := action != "list" && action != "summary" && action != "upsert"
	if takesID && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
		if !conversationIDPattern.MatchString(id) {
			return nil, errors.New("invalid UUID")
		}
	}
	if takesID && id == "" && op != "ask" && op != "inbox read" {
		return nil, errors.New("provide a UUID")
	}
	route := "/v1/bots/" + group + "s"
	if group == "inbox" {
		route = "/v1/inbox"
	}
	if id != "" && group != "inbox" {
		route += "/" + id
	}
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	if action == "list" || action == "get" || op == "inbox summary" {
		if action == "get" && group == "inbox" {
			return nil, errors.New("use item get")
		}
		if op == "inbox summary" {
			route += "/summary"
		}
		return c.readBotWork(ctx, route, op, f, args)
	}
	method := "POST"
	file := f.String("file", "", "JSON file")
	read := f.Bool("stdin", false, "read stdin")
	request := f.String("request-id", "", "operation UUID")
	revision := f.Int64("expected-revision", 0, "expected revision")
	fields := map[string]string{}
	str := func(name, key string) { f.String(name, "", key); fields[name] = key }
	boolean := func(name, key string) { f.Bool(name, false, key); fields[name] = key }
	integer := func(name, key string) { f.Int64(name, 0, key); fields[name] = key }
	var options, tags, refs, badges stringList
	var multi, record, draftStdin bool
	origin := func() {
		str("bot", "botId")
		str("source-conversation", "sourceConversationId")
		str("source-run", "sourceRunId")
	}
	switch op {
	case "item upsert", "item update":
		if action == "upsert" {
			route += "/upsert"
			origin()
			str("key", "externalKey")
			integer("suppress-days", "suppressDays")
			boolean("reopen", "reopen")
		} else {
			method = "PATCH"
		}
		str("title", "title")
		str("summary", "summary")
		str("state", "state")
		str("done-means", "doneMeans")
		str("waiting-reason", "waitingReason")
		str("snooze-until", "snoozeUntil")
		str("owner-conversation", "ownerConversationId")
		str("result", "resultNote")
		integer("priority", "priority")
		f.Var(&tags, "tag", "item tag")
		f.Var(&refs, "ref", "reference URL")
	case "item work":
		route += "/work"
		str("message", "message")
	case "item done", "item cancel", "item reopen":
		method = "PATCH"
		str("result", "resultNote")
		if action == "cancel" {
			str("reason", "resultNote")
		}
	case "ask":
		route = "/v1/bots/decisions"
		if id != "" {
			route = "/v1/bots/items/" + id + "/decisions"
		}
		origin()
		str("key", "decisionKey")
		str("title", "title")
		str("question", "question")
		str("context", "context")
		str("recommendation", "recommendation")
		str("reply-conversation", "replyConversationId")
		str("notify", "notifyLevel")
		str("submit-label", "submitLabel")
		boolean("allow-comment", "allowComment")
		boolean("supersede", "supersede")
		f.BoolVar(&multi, "multi", false, "multiple selection")
		f.BoolVar(&record, "record", false, "record only")
		f.Var(&badges, "badge", "badge text")
		f.Var(&refs, "ref", "reference URL")
		f.Bool("editable", true, "allow draft edits")
		f.String("draft-label", "", "draft label")
	case "decision answer":
		route += "/answer"
		str("reply-conversation", "replyConversationId")
		str("comment", "comment")
		str("close", "closeItem")
	case "decision dispatch":
		route += "/dispatch"
		str("reply-conversation", "replyConversationId")
		boolean("new-side", "newSide")
	case "decision withdraw":
		route += "/withdraw"
	case "inbox read":
		route += "/read"
		str("item", "itemId")
		str("decision", "decisionId")
		integer("item-revision", "itemRevision")
		integer("decision-revision", "decisionRevision")
		integer("revision", "revision")
	default:
		return nil, fmt.Errorf("unknown Bot command %q", op)
	}
	if op == "ask" || op == "decision answer" {
		f.String("draft", "", "draft text")
		f.BoolVar(&draftStdin, "draft-stdin", false, "read draft")
		f.Var(&options, "option", "choice")
	}
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	if f.NArg() != 0 || *read && (*file != "" || draftStdin) {
		return nil, errors.New("unexpected arguments or conflicting input flags")
	}
	provided := map[string]any{}
	f.Visit(func(v *flag.Flag) {
		if g, ok := v.Value.(flag.Getter); ok {
			provided[v.Name] = g.Get()
		}
	})
	if provided["reason"] != nil && provided["result"] != nil {
		return nil, errors.New("choose --reason or --result")
	}
	if draftStdin && provided["draft"] != nil || op == "item work" && *read && provided["message"] != nil {
		return nil, errors.New("choose only one text input")
	}
	body, operation, err := botMutationBody(stdin, *file, *read && op != "item work", *request, *revision, provided["expected-revision"] != nil)
	if err != nil {
		return nil, err
	}
	for k, v := range provided {
		if key := fields[k]; key != "" {
			body[key] = v
		}
	}
	if op == "ask" || op == "item upsert" {
		source, e := collaborationSource(os.Getenv)
		if e != nil {
			return nil, e
		}
		if source != "" {
			if v, ok := body["sourceConversationId"].(string); ok && !strings.EqualFold(v, source) {
				return nil, errors.New("conflicting source conversation")
			}
			body["sourceConversationId"] = source
		}
	} else if strings.HasPrefix(op, "item ") || strings.HasPrefix(op, "decision ") {
		source, e := collaborationSource(os.Getenv)
		if e != nil {
			return nil, e
		}
		if source != "" {
			body["actorConversationId"] = source
		}
	}
	if draftStdin || *read && op == "item work" {
		text, e := io.ReadAll(io.LimitReader(stdin, (4<<20)+1))
		if e != nil {
			return nil, e
		}
		if !utf8.Valid(text) || len(text) > 4<<20 {
			return nil, errors.New("expected UTF-8 text up to 4 MiB")
		}
		if draftStdin {
			provided["draft"] = string(text)
		} else {
			body["message"] = string(text)
		}
	}
	if len(refs) > 0 {
		values := []map[string]string{}
		for _, ref := range refs {
			u, e := url.Parse(ref)
			if e != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
				return nil, errors.New("--ref requires an HTTP(S) URL")
			}
			values = append(values, map[string]string{"type": "url", "url": ref})
		}
		body["references"] = values
	}
	if len(tags) > 0 {
		body["tags"] = []string(tags)
	}
	switch op {
	case "item done", "item cancel", "item reopen":
		body["state"] = map[string]string{"done": "done", "cancel": "cancelled", "reopen": "planned"}[action]
	case "ask":
		if record {
			body["resolveMode"] = "record"
		}
		if body["resolveMode"] == "record" && body["replyConversationId"] != nil {
			return nil, errors.New("--record cannot target a conversation")
		}
		if len(badges) > 0 {
			body["badges"] = []string(badges)
		}
		if len(options) > 0 {
			choice, e := botChoiceFlags(options, multi)
			if e != nil {
				return nil, e
			}
			body["choice"] = choice
		} else if multi {
			return nil, errors.New("--multi requires --option")
		}
		if provided["draft"] != nil || provided["draft-label"] != nil || provided["editable"] != nil {
			draft, _ := body["draft"].(map[string]any)
			if draft == nil {
				draft = map[string]any{"editable": true}
			}
			for name, key := range map[string]string{"draft": "text", "draft-label": "label", "editable": "editable"} {
				if v, ok := provided[name]; ok {
					draft[key] = v
				}
			}
			if draft["text"] == nil {
				return nil, errors.New("provide --draft or --draft-stdin")
			}
			body["draft"] = draft
		}
	case "decision answer":
		if len(options) > 0 {
			body["selected"] = []string(options)
		}
		if v, ok := provided["draft"]; ok {
			body["draft"] = v
		}
		if close, ok := body["closeItem"]; ok && close != "done" && close != "cancelled" {
			return nil, errors.New("--close requires done or cancelled")
		}
	case "decision dispatch":
		if body["newSide"] == true && body["replyConversationId"] != nil {
			return nil, errors.New("choose a reply conversation or --new-side")
		}
	case "inbox read":
		if id != "" {
			body["itemId"] = id
		}
		if body["itemId"] == nil && body["decisionId"] == nil {
			return nil, errors.New("provide --item or --decision")
		}
	}
	var result map[string]any
	if err = c.request(ctx, method, route, body, &result); err != nil {
		return nil, fmt.Errorf("%w (request %s)", err, operation)
	}
	return result, nil
}

func botChoiceFlags(options []string, multi bool) (map[string]any, error) {
	var choices []map[string]string
	recommended := []string{}
	seen := map[string]bool{}
	for _, raw := range options {
		id, label, ok := strings.Cut(raw, ":")
		id, label = strings.TrimSpace(id), strings.TrimSpace(label)
		if strings.HasSuffix(label, "*") {
			recommended = append(recommended, id)
			label = strings.TrimSpace(strings.TrimSuffix(label, "*"))
		}
		if !ok || id == "" || label == "" || seen[id] {
			return nil, errors.New("use --option 'id:label' with distinct IDs")
		}
		seen[id] = true
		choices = append(choices, map[string]string{"id": id, "label": label})
	}
	mode := "single"
	if multi {
		mode = "multiple"
	} else if len(recommended) > 1 {
		return nil, errors.New("single choice allows only one recommendation")
	}
	return map[string]any{"mode": mode, "options": choices, "recommended": recommended}, nil
}

func (c *cliClient) readBotWork(ctx context.Context, route, op string, f *flag.FlagSet, args []string) (any, error) {
	filters := map[string]string{}
	switch op {
	case "item list":
		filters["state"] = "state"
	case "inbox list":
		filters["bucket"] = "bucket"
	case "decision list":
		filters["status"] = "status"
		filters["item"] = "itemId"
	}
	if strings.HasSuffix(op, " list") {
		filters["cursor"] = "cursor"
		f.Int("limit", 50, "page size")
	}
	if !strings.HasSuffix(op, " get") {
		filters["bot"] = "bot"
	}
	for name := range filters {
		f.String(name, "", name)
	}
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	if f.NArg() != 0 {
		return nil, errors.New("unexpected arguments")
	}
	values := url.Values{}
	f.Visit(func(v *flag.Flag) {
		if v.Name == "limit" {
			values.Set("limit", v.Value.String())
		} else {
			values.Set(filters[v.Name], v.Value.String())
		}
	})
	if raw := values.Get("limit"); raw != "" {
		n, _ := strconv.Atoi(raw)
		if n < 1 || n > 100 {
			return nil, errors.New("--limit must be 1..100")
		}
	}
	if len(values) > 0 {
		route += "?" + values.Encode()
	}
	var result map[string]any
	err := c.request(ctx, "GET", route, nil, &result)
	return result, err
}
