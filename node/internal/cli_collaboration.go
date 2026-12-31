package node

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

const collaborationPath = "/v1/collaboration/"

// A shell or a script inherits its managed main session. Never inspect the
// process tree, parse command text or infer a conversation from the directory.
func collaborationSource(getenv func(string) string) (string, error) {
	var source string
	for _, key := range []string{"CODEX_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "MIRA_CONVERSATION_ID"} {
		id := strings.ToLower(getenv(key))
		if id == "" {
			continue
		}
		if !conversationIDPattern.MatchString(id) || source != "" && source != id {
			return "", errors.New("invalid or conflicting Mira conversation identity")
		}
		source = id
	}
	return source, nil
}

func (c *cliClient) runCollaboration(ctx context.Context, args []string, stdin io.Reader) (any, error) {
	source, err := collaborationSource(os.Getenv)
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return nil, errors.New("missing conversation action")
	}
	action, args := args[0], args[1:]
	var result map[string]any
	switch action {
	case "wake":
		return c.runWake(ctx, source, args, stdin)
	case "agents", "self", "templates":
		if len(args) != 0 {
			return nil, errors.New("unexpected arguments")
		}
		route := collaborationPath + action
		if action != "templates" {
			route += "?sourceId=" + url.QueryEscape(source)
		}
		err = c.request(ctx, "GET", route, nil, &result)
		return result, err
	case "presets":
		if len(args) != 0 {
			return nil, errors.New("unexpected arguments")
		}
		err = c.request(ctx, "GET", "/v1/agent-presets", nil, &result)
		return result, err
	case "team":
		return c.runCollaborationTeam(ctx, source, args)
	case "wait", "cancel":
		if len(args) == 0 || action == "cancel" && len(args) != 1 {
			return nil, errors.New("provide request ID(s)")
		}
		for _, id := range args {
			if !conversationIDPattern.MatchString(id) {
				return nil, errors.New("invalid request UUID")
			}
		}
		for {
			if err := c.request(ctx, "POST", collaborationPath+action, map[string]any{"requestIds": args, "sourceId": source}, &result); err != nil {
				return nil, err
			}
			if action == "cancel" || result["pending"] != true {
				return result, nil
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Second):
			}
		}
	case "create", "send":
	default:
		return nil, fmt.Errorf("unknown conversation action %s", action)
	}
	f := flag.NewFlagSet(action, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var agent, cwd, target, topicID, template, preset string
	var teamFlags stringList
	var steer bool
	if action == "send" {
		if len(args) == 0 || !conversationIDPattern.MatchString(args[0]) {
			return nil, errors.New("send requires a conversation UUID")
		}
		target, args = strings.ToLower(args[0]), args[1:]
		f.BoolVar(&steer, "steer", false, "add input to the current turn only")
	} else {
		f.StringVar(&topicID, "original", "", "topic UUID from the host instructions")
		f.StringVar(&agent, "agent", "", "agent selector")
		f.StringVar(&cwd, "cwd", "", "absolute execution directory")
		f.StringVar(&template, "template", "", "prompt template ID or name")
		f.StringVar(&preset, "preset", "", "agent preset ID or name")
		f.Var(&teamFlags, "team", "comma-separated or repeated agent selectors for research team")
	}
	msg := f.String("message", "", "message")
	read := f.Bool("stdin", false, "read exact message from stdin")
	notify := f.Bool("notify-on-complete", false, "deliver completion to caller")
	request := f.String("request-id", "", "idempotency UUID")
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	if steer {
		// A separate route makes older Servers reject this instead of queuing it.
		action = "steer"
	}
	if f.NArg() != 0 || *read && *msg != "" {
		return nil, errors.New("use --message or --stdin")
	}
	var original, customInput bool
	f.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "original":
			original = true
		case "message", "stdin", "request-id":
			customInput = true
		}
	})
	if original && (!conversationIDPattern.MatchString(topicID) || source == "" || customInput) {
		return nil, errors.New("--original <topic-id> requires the host conversation and a topic UUID, without --message, --stdin or --request-id")
	}
	if *read {
		raw, err := io.ReadAll(io.LimitReader(stdin, (4<<20)+1))
		if err != nil {
			return nil, err
		}
		*msg = string(raw)
	}
	if !original && strings.TrimSpace(*msg) == "" || len(*msg) > 4<<20 || !utf8.ValidString(*msg) {
		return nil, errors.New("provide a nonempty UTF-8 message up to 4 MiB")
	}
	if action == "create" && agent == "" {
		return nil, errors.New("--agent is required (see mira agent list)")
	}
	if *notify && source == "" {
		return nil, errors.New("--notify-on-complete requires a managed conversation")
	}
	if !original && *request == "" {
		*request, err = randomUUID()
		if err != nil {
			return nil, err
		}
	}
	if !original && !conversationIDPattern.MatchString(*request) {
		return nil, errors.New("invalid --request-id")
	}
	body := map[string]any{"topicId": strings.ToLower(topicID), "sourceId": source, "requestId": *request, "targetId": target, "agent": agent, "cwd": cwd, "message": *msg, "notify": *notify}
	if template != "" {
		body["template"] = template
	}
	if preset != "" {
		body["preset"] = preset
	}
	if team := splitTeamSelectors(teamFlags); len(team) > 0 {
		body["team"] = team
	}
	for {
		result = nil
		if err := c.request(ctx, "POST", collaborationPath+action, body, &result); err != nil {
			if *request == "" {
				return nil, fmt.Errorf("%w (retry the same --original command for %s)", err, agent)
			}
			return nil, fmt.Errorf("%w (request %s)", err, *request)
		}
		if original {
			*request, _ = result["requestId"].(string)
		}
		if result["status"] == "failed" || result["status"] == "unknown" {
			return nil, fmt.Errorf("request %s: %v (%v)", *request, result["status"], result["reason"])
		}
		if turn, _ := result["turnId"].(string); steer && turn == "" {
			return nil, fmt.Errorf("steer %s: %v, no turn acknowledgement. Check conversation wait before continuing", *request, result["status"])
		}
		if action != "create" || result["targetId"] != "" || result["status"] == "cancelled" {
			return result, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("creation pending, check conversation wait %s", *request)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func splitTeamSelectors(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func (c *cliClient) runCollaborationTeam(ctx context.Context, source string, args []string) (any, error) {
	threadID := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if !conversationIDPattern.MatchString(args[0]) {
			return nil, errors.New("invalid conversation UUID")
		}
		threadID, args = strings.ToLower(args[0]), args[1:]
	}
	f := flag.NewFlagSet("team", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var preset string
	var clear bool
	var agents stringList
	f.Var(&agents, "agents", "comma-separated or repeated agent selectors")
	f.StringVar(&preset, "preset", "", "agent preset ID or name")
	f.BoolVar(&clear, "clear", false, "clear active participant group")
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	if f.NArg() != 0 {
		return nil, errors.New("usage: mira conversation team [conversation-id] --agents <a,b> | --preset <name> | --clear")
	}
	team := splitTeamSelectors(agents)
	if !clear && len(team) == 0 && strings.TrimSpace(preset) == "" {
		return nil, errors.New("provide --agents, --preset or --clear")
	}
	if clear && (len(team) > 0 || strings.TrimSpace(preset) != "") {
		return nil, errors.New("--clear cannot be combined with --agents or --preset")
	}
	if threadID == "" && source == "" {
		return nil, errors.New("provide a conversation UUID or run inside a managed conversation")
	}
	body := map[string]any{"threadId": threadID, "sourceId": source}
	if !clear {
		if len(team) > 0 {
			body["team"] = team
		}
		if strings.TrimSpace(preset) != "" {
			body["preset"] = strings.TrimSpace(preset)
		}
	}
	var result map[string]any
	if err := c.request(ctx, "POST", collaborationPath+"targets", body, &result); err != nil {
		return nil, err
	}
	return result, nil
}
