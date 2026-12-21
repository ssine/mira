package clauderuntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ssine/mira/node/internal/procgroup"
)

// RunNativeWorker is the private child entrypoint for the pinned Claude CLI.
// The manager registers this worker and the CLI with account egress and owns the
// process group/job. The subprocess must inherit that group and OS identity.
func RunNativeWorker(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if len(args) == 1 && args[0] == "--node-store" {
		in, inOK := stdin.(*os.File)
		out, outOK := stdout.(*os.File)
		if !inOK || !outOK {
			return errors.New("Claude worker requires inherited standard pipes")
		}
		channel, err := openWorkerChannel(ctx, in, out)
		if err != nil {
			return err
		}
		defer channel.Close()
		commands := json.NewDecoder(channel.Commands)
		commands.UseNumber()
		var spec map[string]any
		if err := commands.Decode(&spec); err != nil {
			return err
		}
		if workerString(spec["action"]) != "start" {
			return errors.New("Claude turn requires an initial start command")
		}
		storage := newWorkerStorage(ctx, channel, spec)
		defer storage.Close()
		return runNativeTurn(ctx, spec, commands, channel.Ack, storage)
	}
	if len(args) != 0 {
		return errors.New("invalid Claude worker argument")
	}
	var spec map[string]any
	if err := json.NewDecoder(stdin).Decode(&spec); err != nil {
		return err
	}
	result, err := nativeOneShot(ctx, spec)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(result)
}

func workerString(v any) string {
	s, _ := v.(string)
	return s
}

func workerAccountConfig() string {
	if dir := os.Getenv("MIRA_NODE_CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	dir, _ := os.UserHomeDir()
	return filepath.Join(dir, ".claude")
}

type cliRecord struct {
	raw json.RawMessage
	err error
}

type nativeCLI struct {
	input  io.WriteCloser
	frames chan cliRecord
	done   chan struct{}
	output io.ReadCloser
	cancel context.CancelFunc
	write  sync.Mutex
}

func startNativeCLI(ctx context.Context, args []string, cwd string, extraEnv ...string) (*nativeCLI, error) {
	path := os.Getenv("MIRA_NODE_CLAUDE_BINARY")
	if !filepath.IsAbs(path) {
		return nil, errors.New("missing prepared native Claude executable")
	}
	ctx, cancel := context.WithCancel(ctx)
	prefix := []string{"--print", "--input-format=stream-json", "--output-format=stream-json", "--verbose"}
	cmd := exec.CommandContext(ctx, path, append(prefix, args...)...)
	if runtime.GOOS == "windows" {
		// Suppress a console window while retaining membership of the worker job.
		// Unix must keep the parent process group rather than configuring a new one.
		procgroup.Configure(cmd)
	}
	cmd.Dir = cwd
	cmd.Env = append(cmd.Environ(), append([]string{"CLAUDE_CODE_ENTRYPOINT=sdk-cli", "BUN_ENABLE_CRASH_REPORTING=0", "DISABLE_AUTOUPDATER=1"}, extraEnv...)...)
	cmd.WaitDelay = 3 * time.Second
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		input.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		input.Close()
		output.Close()
		return nil, err
	}
	p := &nativeCLI{input: input, output: output, frames: make(chan cliRecord), done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(p.done)
		defer close(p.frames)
		decoder := json.NewDecoder(output)
		for {
			var raw json.RawMessage
			err := decoder.Decode(&raw)
			if err != nil {
				if err != io.EOF {
					cancel()
				}
				waitErr := cmd.Wait()
				if err == io.EOF {
					err = waitErr
				}
				if err != nil {
					select {
					case p.frames <- cliRecord{err: err}:
					case <-ctx.Done():
					}
				}
				return
			}
			select {
			case p.frames <- cliRecord{raw: raw}:
			case <-ctx.Done():
				_ = cmd.Wait()
				return
			}
		}
	}()
	return p, nil
}

func (p *nativeCLI) send(v any) error {
	p.write.Lock()
	defer p.write.Unlock()
	return json.NewEncoder(p.input).Encode(v)
}

func (p *nativeCLI) control(id, subtype string, fields map[string]any) error {
	if fields == nil {
		fields = make(map[string]any)
	}
	fields["subtype"] = subtype
	return p.send(map[string]any{"type": "control_request", "request_id": id, "request": fields})
}

func (p *nativeCLI) reply(id string, response map[string]any) error {
	return p.send(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": response}})
}

func (p *nativeCLI) toolReply(id, toolUseID string, response map[string]any) error {
	if toolUseID != "" {
		response["toolUseID"] = toolUseID
	}
	return p.reply(id, response)
}

func (p *nativeCLI) closeInput() { _ = p.input.Close() }

// On a normal one-shot the caller already has the answer, but the CLI may be
// committing a rotated OAuth token. Drain final messages for a bounded interval.
func (p *nativeCLI) close() {
	p.closeInput()
	p.drain(nil)
}

// A failed turn can still have a token write or native transcript mirrors in
// flight. Ask the CLI to stop immediately, drain its remaining stdout during
// the grace period, then kill a process that is still unresponsive.
func (p *nativeCLI) stopTurn(mirror func(json.RawMessage)) {
	select {
	case <-p.done:
		p.cancel()
		return
	default:
	}
	go func() {
		_ = p.control("closing", "interrupt", map[string]any{"cancel_queued": true})
		p.closeInput()
	}()
	p.drain(mirror)
}

func (p *nativeCLI) drain(mirror func(json.RawMessage)) {
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	defer p.cancel()
	for {
		select {
		case record, ok := <-p.frames:
			if !ok {
				<-p.done
				return
			}
			if mirror != nil && record.err == nil {
				var envelope struct{ Type string }
				if json.Unmarshal(record.raw, &envelope) == nil && envelope.Type == "transcript_mirror" {
					mirror(record.raw)
				}
			}
		case <-timer.C:
			p.abort()
			return
		}
	}
}

func (p *nativeCLI) abort() {
	p.cancel()
	_ = p.output.Close()
	p.closeInput()
	<-p.done
}

type cliHeader struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	State     string `json:"state"`
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype   string         `json:"subtype"`
		ToolUseID string         `json:"tool_use_id"`
		ToolName  string         `json:"tool_name"`
		Input     map[string]any `json:"input"`
	} `json:"request"`
	Response struct {
		Subtype string         `json:"subtype"`
		ID      string         `json:"request_id"`
		Value   map[string]any `json:"response"`
		Error   string         `json:"error"`
	} `json:"response"`
	SdkHostOnly      bool     `json:"sdk_host_only"`
	Parent           string   `json:"parent_tool_use_id"`
	IsError          bool     `json:"is_error"`
	Result           string   `json:"result"`
	Errors           []string `json:"errors"`
	CommandUUID      string   `json:"command_uuid"`
	UserMessageUUIDs []string `json:"user_message_uuids"`
	Tasks            []struct {
		Ambient bool `json:"ambient"`
	} `json:"tasks"`
}

func (r cliRecord) header() (cliHeader, error) {
	var header cliHeader
	if r.err != nil {
		return header, r.err
	}
	decoder := json.NewDecoder(bytes.NewReader(r.raw))
	decoder.UseNumber()
	err := decoder.Decode(&header)
	return header, err
}

func nativeOneShot(ctx context.Context, spec map[string]any) (map[string]any, error) {
	action := workerString(spec["action"])
	var args []string
	init := make(map[string]any)
	switch action {
	case "title":
		args = []string{"--tools=", "--strict-mcp-config", "--setting-sources=", "--max-turns=1", "--thinking=disabled", "--no-session-persistence"}
		if model := workerString(spec["model"]); model != "" {
			args = append(args, "--model="+model)
		}
		init["systemPrompt"] = []string{"You write short conversation titles. Reply with exactly the JSON object requested and nothing else."}
	case "usage":
		args = []string{"--setting-sources=", "--strict-mcp-config"}
		if debugPath := os.Getenv("MIRA_NODE_CLAUDE_DEBUG_FILE"); debugPath != "" {
			args = append(args, "--debug-file="+debugPath)
		}
	case "describe":
		args = []string{"--setting-sources=user,project,local"}
	default:
		return nil, errors.New("unknown Claude worker action")
	}
	p, err := startNativeCLI(ctx, args, "", "CLAUDE_CONFIG_DIR="+workerAccountConfig())
	if err != nil {
		return nil, err
	}
	defer p.close()
	if err := p.control("initialize", "initialize", init); err != nil {
		return nil, err
	}
	for record := range p.frames {
		h, err := record.header()
		if err != nil {
			return nil, err
		}
		switch h.Type {
		case "control_response":
			if h.Response.Subtype != "success" {
				return nil, fmt.Errorf("Claude rejected %s", h.Response.ID)
			}
			if h.Response.ID == "initialize" {
				switch action {
				case "describe":
					return map[string]any{"models": h.Response.Value["models"], "account": h.Response.Value["account"], "commands": h.Response.Value["commands"]}, nil
				case "usage":
					if err := p.control("usage", "get_usage", map[string]any{"skip_behaviors": true}); err != nil {
						return nil, err
					}
				case "title":
					if err := p.send(nativeUserMessage("", workerString(spec["prompt"]), nil, "")); err != nil {
						return nil, err
					}
				}
			} else if h.Response.ID == "usage" {
				raw := h.Response.Value
				return map[string]any{"subscription_type": raw["subscription_type"], "rate_limits_available": raw["rate_limits_available"] == true, "rate_limits": raw["rate_limits"]}, nil
			}
		case "result":
			if action == "title" {
				if h.IsError {
					message := strings.Join(h.Errors, "\n")
					if message == "" {
						message = h.Result
					}
					if message == "" {
						message = h.Subtype
					}
					return map[string]any{"error": limitedWorkerText(message, 1000)}, nil
				}
				return map[string]any{"text": limitedWorkerText(h.Result, 8192)}, nil
			}
		case "control_request":
			if err := p.reply(h.RequestID, map[string]any{"behavior": "deny", "message": "No tools are available for this request."}); err != nil {
				return nil, err
			}
		}
	}
	return nil, errors.New("native Claude exited before its response")
}

func limitedWorkerText(text string, limit int) string {
	runes := []rune(text)
	return string(runes[:min(len(runes), limit)])
}
