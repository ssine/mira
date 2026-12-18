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
	case "agents", "self":
		if len(args) != 0 {
			return nil, errors.New("unexpected arguments")
		}
		err = c.request(ctx, "GET", collaborationPath+action+"?sourceId="+url.QueryEscape(source), nil, &result)
		return result, err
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
	var agent, cwd, target, topicID string
	if action == "send" {
		if len(args) == 0 || !conversationIDPattern.MatchString(args[0]) {
			return nil, errors.New("send requires a conversation UUID")
		}
		target, args = strings.ToLower(args[0]), args[1:]
	} else {
		f.StringVar(&topicID, "original", "", "topic UUID from the host instructions")
		f.StringVar(&agent, "agent", "", "agent selector")
		f.StringVar(&cwd, "cwd", "", "absolute execution directory")
	}
	msg := f.String("message", "", "message")
	read := f.Bool("stdin", false, "read exact message from stdin")
	notify := f.Bool("notify-on-complete", false, "deliver completion to caller")
	request := f.String("request-id", "", "idempotency UUID")
	if err := f.Parse(args); err != nil {
		return nil, err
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
