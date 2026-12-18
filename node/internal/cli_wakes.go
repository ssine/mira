package node

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"unicode/utf8"
)

func (c *cliClient) runWake(ctx context.Context, source string, args []string, stdin io.Reader) (any, error) {
	f := flag.NewFlagSet("conversation wake", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	thread := f.String("conversation", source, "target conversation UUID")
	id := f.String("request-id", "", "stable UUID for creation")
	at := f.String("at", "", "future RFC3339 timestamp")
	after := f.String("after", "", "duration from now")
	every := f.String("every", "", "interval after completion")
	message := f.String("message", "", "wake prompt")
	read := f.Bool("stdin", false, "read wake prompt from stdin")
	list := f.Bool("list", false, "list scheduled wakes")
	actions := map[string]*string{}
	for _, name := range []string{"cancel", "pause", "resume", "now"} {
		actions[name] = f.String(name, "", "wake UUID")
	}
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	if f.NArg() != 0 || !conversationIDPattern.MatchString(*thread) {
		return nil, errors.New("use a managed conversation or provide --conversation <UUID>")
	}
	target := strings.ToLower(*thread)
	op := "create"
	if *list {
		op = "list"
	}
	var conflict bool
	f.Visit(func(option *flag.Flag) {
		if value, ok := actions[option.Name]; ok {
			if op != "create" || *id != "" || !conversationIDPattern.MatchString(*value) {
				conflict = true
				return
			}
			op = option.Name
			*id = *value
		}
	})
	if conflict || op != "create" && (*read || *message != "" || *after != "" || *at != "" || *every != "" || *list && *id != "") {
		return nil, errors.New("use one wake operation without scheduling options")
	}
	var result map[string]any
	path := collaborationPath + "wake"
	if op == "list" {
		err := c.request(ctx, "GET", path+"?threadId="+url.QueryEscape(target), nil, &result)
		return result, err
	}
	if op == "create" {
		if *at != "" && *after != "" || *at == "" && *after == "" && *every == "" {
			return nil, errors.New("choose --after or --at, or use --every")
		}
		if *read {
			if *message != "" {
				return nil, errors.New("use --message or --stdin")
			}
			raw, err := io.ReadAll(io.LimitReader(stdin, 4097))
			if err != nil {
				return nil, err
			}
			*message = string(raw)
		}
		if len(*message) > 4096 || !utf8.ValidString(*message) {
			return nil, errors.New("wake message must be UTF-8 up to 4096 bytes")
		}
		if *id == "" {
			v, err := randomUUID()
			if err != nil {
				return nil, err
			}
			*id = v
		}
		if !conversationIDPattern.MatchString(*id) {
			return nil, errors.New("invalid request UUID")
		}
	}
	body := map[string]string{"threadId": target, "id": strings.ToLower(*id), "action": op, "at": *at, "after": *after, "every": *every, "message": *message}
	if err := c.request(ctx, "POST", path, body, &result); err != nil {
		return nil, fmt.Errorf("%w (wake %s)", err, *id)
	}
	return result, nil
}
