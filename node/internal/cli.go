package node

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"github.com/ssine/mira/node/internal/installation"
	"github.com/ssine/mira/node/internal/transport"
)

type cliOptions struct {
	JSON     bool
	Timeout  time.Duration
	Identity string
	// Installation records how Identity was chosen, for status and errors.
	Installation cliInstallation
}

type cliHTTPError struct {
	Status  int
	Code    string
	Message string
	Current json.RawMessage
}

func (value *cliHTTPError) Error() string { return value.Message }

type cliClient struct {
	options  cliOptions
	identity *persistedNodeState
	http     *http.Client
}

type stringList []string

func (values *stringList) String() string         { return strings.Join(*values, ",") }
func (values *stringList) Set(value string) error { *values = append(*values, value); return nil }

func parseGlobalCLI(args []string) (cliOptions, []string, error) {
	resolved, err := resolveCLIInstallation()
	if err != nil {
		return cliOptions{}, nil, err
	}
	applyInstallationSettings(resolved.StateDir)
	options := cliOptions{Timeout: 30 * time.Second, Identity: resolved.IdentityFile, Installation: resolved}
	remaining := make([]string, 0, len(args))
	parsing := true
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			parsing = false
			remaining = append(remaining, arg)
			continue
		}
		if !parsing {
			remaining = append(remaining, arg)
			continue
		}
		switch {
		case arg == "--json":
			options.JSON = true
		case arg == "--version" && len(remaining) == 0:
			remaining = append(remaining, "version")
		case arg == "--timeout":
			if index+1 >= len(args) {
				return options, nil, fmt.Errorf("%s requires a value", arg)
			}
			index++
			if options.Timeout, err = time.ParseDuration(args[index]); err != nil {
				return options, nil, fmt.Errorf("parse --timeout: %w", err)
			}
		case strings.HasPrefix(arg, "--timeout="):
			options.Timeout, err = time.ParseDuration(strings.TrimPrefix(arg, "--timeout="))
			if err != nil {
				return options, nil, fmt.Errorf("parse --timeout: %w", err)
			}
		case arg == "--server" || strings.HasPrefix(arg, "--server="):
			if len(remaining) > 0 && remaining[0] == "setup" {
				remaining = append(remaining, arg)
				continue
			}
			return options, nil, fmt.Errorf("--server is not supported: a Node credential is bound to the Server URL in its identity file")
		default:
			if len(remaining) == 0 && arg == "agy" {
				parsing = false
			}
			remaining = append(remaining, arg)
		}
	}
	if options.Timeout < 100*time.Millisecond || options.Timeout > 10*time.Minute {
		return options, nil, fmt.Errorf("--timeout must be between 100ms and 10m")
	}
	return options, remaining, nil
}

func newCLIClient(options cliOptions) (*cliClient, error) {
	identity, err := loadIdentity(options.Identity)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, notEnrolledError(options, false)
		}
		return nil, err
	}
	if identity.NodeID == "" || identity.Enrollment.Status != "approved" {
		return nil, notEnrolledError(options, true)
	}
	server := strings.TrimRight(identity.ServerURL, "/")
	parsed, err := url.Parse(server)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("identity Server URL must be an absolute HTTP(S) URL")
	}
	identityCopy := *identity
	identityCopy.ServerURL = strings.TrimRight(server, "/")
	return &cliClient{options: options, identity: &identityCopy, http: &http.Client{Timeout: options.Timeout}}, nil
}

func (client *cliClient) request(ctx context.Context, method, route string, body any, result any) error {
	var input io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		input = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, client.identity.ServerURL+route, input)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+client.identity.Token)
	request.Header.Set("X-Mira-Client-Type", "cli")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.http.Do(request)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return &cliHTTPError{Status: 504, Code: "timeout", Message: "Mira request timed out"}
		}
		return err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 64*1024*1024))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		value := struct {
			Error   string          `json:"error"`
			Code    string          `json:"code"`
			Current json.RawMessage `json:"current"`
		}{}
		_ = json.Unmarshal(payload, &value)
		if value.Error == "" {
			value.Error = fmt.Sprintf("Mira Server returned HTTP %d", response.StatusCode)
		}
		return &cliHTTPError{Status: response.StatusCode, Code: value.Code, Message: value.Error, Current: value.Current}
	}
	if result != nil && len(payload) > 0 {
		return json.Unmarshal(payload, result)
	}
	return nil
}

func (client *cliClient) nodes(ctx context.Context) ([]map[string]any, error) {
	return client.filteredNodes(ctx, false, "", "", nil)
}

func (client *cliClient) filteredNodes(ctx context.Context, summary bool, capability, status string, labels []string) ([]map[string]any, error) {
	var response struct {
		Data []map[string]any `json:"data"`
	}
	query := url.Values{}
	if summary {
		query.Set("view", "summary")
	}
	if capability != "" {
		query.Set("capability", capability)
	}
	if status != "" {
		query.Set("status", status)
	}
	for _, label := range labels {
		query.Add("label", label)
	}
	route := "/v1/nodes"
	if encoded := query.Encode(); encoded != "" {
		route += "?" + encoded
	}
	err := client.request(ctx, http.MethodGet, route, nil, &response)
	if err == nil && summary {
		for index, node := range response.Data {
			response.Data[index] = summarizeNode(node)
		}
	}
	if err == nil && (capability != "" || status != "" || len(labels) > 0) {
		filtered := make([]map[string]any, 0, len(response.Data))
		for _, node := range response.Data {
			capabilities, _ := node["capabilities"].(map[string]any)
			enabled, _ := capabilities[capability].(bool)
			if (capability == "" || enabled) && (status == "" || selectorValue(node, "status") == status) && nodeMatchesLabels(node, labels) {
				filtered = append(filtered, node)
			}
		}
		response.Data = filtered
	}
	return response.Data, err
}

func nodeMatchesLabels(node map[string]any, filters []string) bool {
	labels, _ := node["labels"].(map[string]any)
	for _, filter := range filters {
		parts := strings.SplitN(filter, "=", 2)
		if len(parts) != 2 || fmt.Sprint(labels[parts[0]]) != parts[1] {
			return false
		}
	}
	return true
}

func summarizeNode(node map[string]any) map[string]any {
	aliases := node["aliases"]
	if aliases == nil {
		aliases = []string{}
	}
	labels := node["labels"]
	if labels == nil {
		labels = map[string]any{}
	}
	capabilities := map[string]any{}
	if reported, ok := node["capabilities"].(map[string]any); ok {
		for name, value := range reported {
			if enabled, ok := value.(bool); ok && enabled {
				capabilities[name] = true
			}
		}
	}
	appServerStatus := selectorValue(node, "appServerStatus")
	if appServerStatus == "" {
		if enabled, _ := capabilities["appServer"].(bool); enabled {
			appServerStatus = nodeAppServerStatus(node)
		} else {
			appServerStatus = "unsupported"
		}
	}
	return map[string]any{
		"nodeId": node["nodeId"], "nodeKey": node["nodeKey"], "displayName": node["displayName"],
		"aliases": aliases, "labels": labels, "hostname": node["hostname"],
		"platform": node["platform"], "architecture": node["architecture"], "nodeMode": node["nodeMode"],
		"status": node["status"], "capabilities": capabilities,
		"appServerStatus": appServerStatus, "lastSeenAt": node["lastSeenAt"],
	}
}

func selectorValue(node map[string]any, key string) string {
	value, _ := node[key].(string)
	return value
}

func (client *cliClient) resolveNode(ctx context.Context, selector string) (map[string]any, error) {
	if selector == "" {
		return nil, fmt.Errorf("--node is required")
	}
	var resolved struct {
		FileTransfer bool           `json:"fileTransferV1"`
		Node         map[string]any `json:"node"`
	}
	err := client.request(ctx, http.MethodGet, "/v1/nodes/resolve?"+url.Values{"selector": []string{selector}}.Encode(), nil, &resolved)
	if err == nil {
		if resolved.FileTransfer && resolved.Node != nil {
			resolved.Node["fileTransferV1"] = true
		}
		return resolved.Node, nil
	}
	var httpError *cliHTTPError
	if !errors.As(err, &httpError) || httpError.Status != http.StatusNotFound {
		return nil, err
	}
	// Older Servers do not expose the resolver endpoint. Retain the original
	// list-based resolution so a newer CLI can still operate during upgrades.
	nodes, err := client.nodes(ctx)
	if err != nil {
		return nil, err
	}
	matches := []map[string]any{}
	bestRank := 5
	for _, item := range nodes {
		rank := 5
		switch {
		case selector == selectorValue(item, "nodeId"):
			rank = 1
		case selector == selectorValue(item, "nodeKey"):
			rank = 2
		case nodeHasAlias(item, selector):
			rank = 3
		case selector == selectorValue(item, "hostname"):
			rank = 4
		}
		if rank < bestRank {
			bestRank, matches = rank, []map[string]any{item}
		} else if rank == bestRank && rank < 5 {
			matches = append(matches, item)
		}
	}
	if len(matches) == 0 {
		return nil, &cliHTTPError{Status: 404, Code: "not_found", Message: "no Node matches selector " + selector}
	}
	if len(matches) > 1 {
		return nil, &cliHTTPError{Status: 409, Code: "ambiguous_selector", Message: "Node selector is ambiguous: " + selector}
	}
	return matches[0], nil
}

func nodeHasAlias(node map[string]any, selector string) bool {
	switch aliases := node["aliases"].(type) {
	case []any:
		for _, raw := range aliases {
			if alias, ok := raw.(string); ok && strings.EqualFold(alias, selector) {
				return true
			}
		}
	case []string:
		for _, alias := range aliases {
			if strings.EqualFold(alias, selector) {
				return true
			}
		}
	}
	return false
}

func (client *cliClient) invoke(ctx context.Context, selector, capability string, params map[string]any) (any, map[string]any, error) {
	node, err := client.resolveNode(ctx, selector)
	if err != nil {
		return nil, nil, err
	}
	result, err := client.invokeNode(ctx, selectorValue(node, "nodeId"), capability, params)
	return result, node, err
}

func (client *cliClient) invokeNode(ctx context.Context, nodeID, capability string, params map[string]any) (any, error) {
	var response struct {
		Result any `json:"result"`
	}
	body := map[string]any{"capability": capability, "params": params, "timeoutMs": client.options.Timeout.Milliseconds()}
	err := client.request(ctx, http.MethodPost, "/v1/nodes/"+nodeID+"/invoke", body, &response)
	return response.Result, err
}

func flagSet(name string) *flag.FlagSet {
	set := flag.NewFlagSet(name, flag.ContinueOnError)
	set.SetOutput(io.Discard)
	return set
}

func parseSubcommandFlags(set *flag.FlagSet, command string, args []string) error {
	if err := set.Parse(args); err != nil {
		return fmt.Errorf("%w (run 'mira %s --help')", err, command)
	}
	return nil
}

const (
	maxScreenTextBytes = 4096
	maxScreenAfterMS   = 30000
	autoScreenMaxFiles = 32
	autoScreenMaxAge   = time.Hour
)

func readBoundedStdin(ctx context.Context, stdin io.Reader, limit int, label string) ([]byte, error) {
	if stdin == nil {
		return nil, fmt.Errorf("stdin is unavailable")
	}
	if closer, ok := stdin.(io.ReadCloser); ok {
		stop := context.AfterFunc(ctx, func() { _ = closer.Close() })
		defer stop()
	}
	data, err := io.ReadAll(io.LimitReader(stdin, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", label, limit)
	}
	return data, nil
}

func printResult(writer io.Writer, options cliOptions, value any) error {
	if options.JSON {
		return json.NewEncoder(writer).Encode(map[string]any{"schemaVersion": 1, "data": value})
	}
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(writer, string(encoded))
	return err
}

// notEnrolledError names the installation and identity file that were used.
// The installation's own Node worker enrolls it, so the message never tells a
// caller (often an Agent) to start another worker, which would request a
// second, unrelated Node.
func notEnrolledError(options cliOptions, pending bool) error {
	where := fmt.Sprintf("identity file %s, chosen by %s", options.Identity, options.Installation.IdentitySource)
	if options.Installation.StateDir != "" {
		where = "state directory " + options.Installation.StateDir + ", " + where
	}
	message := "This Mira installation has no Node identity yet (" + where + "). Its own Node worker enrolls it once the Mira service runs; check `mira status`. Do not start another node-worker or request a new enrollment."
	if pending {
		message = "This Mira installation's Node is waiting for administrator approval (" + where + "). Approve it in the Mira console; check `mira status`. Do not request a new enrollment."
	}
	return &cliHTTPError{Status: 428, Code: "not_enrolled", Message: message}
}

func identityView(state *persistedNodeState, identityFile string) map[string]any {
	return map[string]any{"identityFile": identityFile, "serverUrl": state.ServerURL, "nodeId": state.NodeID,
		"nodeKey": state.NodeKey, "credentialId": state.CredentialID, "credentialFingerprint": state.fingerprint(),
		"approvedAt": state.ApprovedAt, "status": state.Enrollment.Status}
}

func parseNodeOnly(name string, args []string) (string, error) {
	set := flagSet(name)
	node := set.String("node", "", "target Node")
	if err := set.Parse(args); err != nil {
		return "", err
	}
	if set.NArg() != 0 || *node == "" {
		return "", fmt.Errorf("%s requires --node", name)
	}
	return *node, nil
}

func (client *cliClient) runNodes(ctx context.Context, args []string) (any, error) {
	if len(args) == 0 || args[0] == "list" {
		listArgs := args
		if len(args) > 0 {
			listArgs = args[1:]
		}
		set := flagSet("nodes list")
		summary := set.Bool("summary", false, "return only fields used to identify and select Nodes")
		full := set.Bool("full", false, "return the complete Node records")
		capability := set.String("capability", "", "include only Nodes advertising this capability")
		online := set.Bool("online", false, "include only online Nodes")
		var labels stringList
		set.Var(&labels, "label", "include only Nodes with this key=value label; repeatable")
		if err := set.Parse(listArgs); err != nil {
			return nil, err
		}
		if set.NArg() != 0 || (*summary && *full) {
			return nil, fmt.Errorf("nodes list accepts --summary or --full, --capability <name>, repeated --label key=value, and --online")
		}
		useSummary := *summary || (!client.options.JSON && !*full)
		status := ""
		if *online {
			status = "online"
		}
		for _, label := range labels {
			parts := strings.SplitN(label, "=", 2)
			if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
				return nil, fmt.Errorf("--label must be key=value")
			}
		}
		return client.filteredNodes(ctx, useSummary, *capability, status, labels)
	}
	if len(args) >= 1 && args[0] == "get" {
		selector, err := parseNodeOnly("nodes get", args[1:])
		if err != nil {
			return nil, err
		}
		return client.resolveNode(ctx, selector)
	}
	return nil, fmt.Errorf("usage: mira nodes [list] [--summary|--full] [--capability <name>] [--label key=value] [--online] | mira nodes get --node <selector>")
}

func (client *cliClient) runFile(ctx context.Context, args []string, stdin io.Reader, progress io.Writer) (any, error) {
	if len(args) < 1 {
		return nil, fmt.Errorf("file action is required (run 'mira file --help')")
	}
	action := args[0]
	set := flagSet("file " + action)
	node := set.String("node", "", "target Node")
	filePath := set.String("path", "", "remote path")
	destination := set.String("destination", "", "remote destination")
	offset := set.Int64("offset", 0, "read offset in bytes")
	length := set.Int64("length", 0, "total bytes to read; default reads to EOF with --output")
	output := set.String("output", "", "local output")
	input := set.String("input", "", "local input")
	useStdin := set.Bool("stdin", false, "read stdin")
	overwrite := set.Bool("overwrite", false, "overwrite")
	recursive := set.Bool("recursive", false, "recursive")
	executionContext := set.String("execution-context", "", "Windows execution identity: user or system")
	userSessionID := set.Uint("user-session-id", 0, "specific active Windows user session")
	if err := parseSubcommandFlags(set, "file", args[1:]); err != nil {
		return nil, err
	}
	if set.NArg() != 0 || *offset < 0 || *length < 0 {
		return nil, fmt.Errorf("file accepts named options with non-negative --offset and --length (run 'mira file --help')")
	}
	if client.options.JSON {
		progress = nil
	}
	params := map[string]any{"action": action}
	if *executionContext != "" {
		params["executionContext"] = *executionContext
	}
	if *userSessionID > 0 {
		params["userSessionId"] = *userSessionID
	}
	if *filePath != "" {
		params["path"] = *filePath
	}
	if *destination != "" {
		params["destination"] = *destination
	}
	if *offset > 0 {
		params["offset"] = *offset
	}
	if *length > 0 {
		params["length"] = *length
	}
	if *recursive {
		params["recursive"] = true
	}
	if *overwrite {
		params["overwrite"] = true
	}
	if action == "write" {
		if (*input == "") == !*useStdin {
			return nil, fmt.Errorf("file write requires exactly one of --input or --stdin")
		}
		source := stdin
		if !*useStdin {
			file, err := os.Open(*input)
			if err != nil {
				return nil, err
			}
			defer file.Close()
			source = file
		}
		if source == nil {
			return nil, fmt.Errorf("stdin is unavailable")
		}
		if closer, ok := source.(io.ReadCloser); ok {
			// SIGINT must also release a read blocked on a pipe or stdin.
			stop := context.AfterFunc(ctx, func() { _ = closer.Close() })
			defer stop()
		}
		params["overwrite"] = *overwrite
		return client.writeFileChunks(ctx, *node, params, source, progress)
	}
	if action == "read" && *output != "" {
		return client.readFileChunks(ctx, *node, params, *output, *offset, *length, progress)
	}
	result, _, err := client.invoke(ctx, *node, "file", params)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func commandFlags(set *flag.FlagSet) (*string, *string, *string, *int64) {
	return set.String("node", "", "target Node"), set.String("cwd", "", "working directory"), set.String("process-id", "", "process ID"), set.Int64("cursor", 0, "output cursor")
}

func (client *cliClient) runProcess(ctx context.Context, args []string, stdout io.Writer) (any, error) {
	if len(args) < 1 {
		return nil, fmt.Errorf("process action is required (run 'mira process --help')")
	}
	action := args[0]
	set := flagSet("process " + action)
	node, cwd, processID, cursor := commandFlags(set)
	system := set.Bool("system", false, "list system processes")
	signal := set.String("signal", "", "signal")
	executionContext := set.String("execution-context", "", "Windows execution identity: user or system")
	userSessionID := set.Uint("user-session-id", 0, "specific active Windows user session")
	var env stringList
	set.Var(&env, "env", "KEY=VALUE")
	if err := parseSubcommandFlags(set, "process", args[1:]); err != nil {
		return nil, err
	}
	params := map[string]any{"action": map[string]string{"run": "start"}[action]}
	if params["action"] == "" {
		params["action"] = action
	}
	if *cwd != "" {
		params["cwd"] = *cwd
	}
	if *processID != "" {
		params["processId"] = *processID
	}
	if *cursor > 0 {
		params["cursor"] = *cursor
	}
	if *system {
		params["system"] = true
	}
	if *signal != "" {
		params["signal"] = *signal
	}
	if *executionContext != "" {
		params["executionContext"] = *executionContext
	}
	if *userSessionID > 0 {
		params["userSessionId"] = *userSessionID
	}
	if action == "start" || action == "run" {
		commandArgs := set.Args()
		if len(commandArgs) == 0 {
			return nil, fmt.Errorf("process %s requires -- <executable> [args...]", action)
		}
		params["command"], params["args"] = commandArgs[0], commandArgs[1:]
		values := map[string]string{}
		for _, item := range env {
			pair := strings.SplitN(item, "=", 2)
			if len(pair) != 2 {
				return nil, fmt.Errorf("--env must be KEY=VALUE")
			}
			values[pair[0]] = pair[1]
		}
		if len(values) > 0 {
			params["env"] = values
		}
	}
	result, selected, err := client.invoke(ctx, *node, "process", params)
	if err != nil || action != "run" {
		return result, err
	}
	view, ok := result.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected process response")
	}
	id := selectorValue(view, "processId")
	nextCursor := int64(0)
	deadline := time.Now().Add(client.options.Timeout)
	for {
		if output, ok := view["output"].(map[string]any); ok {
			if raw, ok := output["cursor"].(float64); ok {
				nextCursor = int64(raw)
			}
			if !client.options.JSON {
				printChunks(stdout, output)
			}
		}
		running, _ := view["running"].(bool)
		if !running {
			return view, nil
		}
		if time.Now().After(deadline) {
			return nil, &cliHTTPError{Status: 504, Code: "timeout", Message: "process run timed out; process remains managed on target Node"}
		}
		time.Sleep(250 * time.Millisecond)
		poll, err := client.invokeNode(ctx, selectorValue(selected, "nodeId"), "process", map[string]any{"action": "poll", "processId": id, "cursor": nextCursor})
		if err != nil {
			return nil, err
		}
		view, ok = poll.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("unexpected process poll response")
		}
	}
}

func printChunks(writer io.Writer, output map[string]any) {
	chunks, _ := output["chunks"].([]any)
	for _, raw := range chunks {
		if chunk, ok := raw.(map[string]any); ok {
			fmt.Fprint(writer, selectorValue(chunk, "text"))
		}
	}
}

func (client *cliClient) runPTY(ctx context.Context, args []string, stdin io.Reader) (any, error) {
	if len(args) < 1 {
		return nil, fmt.Errorf("PTY action is required (run 'mira pty --help')")
	}
	action := args[0]
	set := flagSet("pty " + action)
	node := set.String("node", "", "target Node")
	sessionID := set.String("session-id", "", "session ID")
	cwd := set.String("cwd", "", "working directory")
	input := set.String("input", "", "input text")
	useStdin := set.Bool("stdin", false, "read input text from stdin")
	cursor := set.Int64("cursor", 0, "output cursor")
	rows := set.Int("rows", 0, "rows")
	cols := set.Int("cols", 0, "columns")
	if err := parseSubcommandFlags(set, "pty", args[1:]); err != nil {
		return nil, err
	}
	if *useStdin && action != "write" {
		return nil, fmt.Errorf("--stdin is only valid with pty write (run 'mira pty --help')")
	}
	params := map[string]any{"action": action}
	if *sessionID != "" {
		params["sessionId"] = *sessionID
	}
	if *cwd != "" {
		params["cwd"] = *cwd
	}
	if action == "write" {
		if *useStdin && *input != "" {
			return nil, fmt.Errorf("pty write accepts either --input or --stdin, not both")
		}
		if *useStdin {
			data, err := readBoundedStdin(ctx, stdin, maxPTYInputBytes, "pty write input")
			if err != nil {
				return nil, err
			}
			if !utf8.Valid(data) {
				return nil, fmt.Errorf("pty write input must be valid UTF-8")
			}
			params["input"] = string(data)
		} else if *input != "" {
			params["input"] = *input
		} else {
			return nil, fmt.Errorf("pty write requires --input or --stdin (run 'mira pty --help')")
		}
	} else if *input != "" {
		params["input"] = *input
	}
	if *cursor > 0 {
		params["cursor"] = *cursor
	}
	if *rows > 0 {
		params["rows"] = *rows
	}
	if *cols > 0 {
		params["cols"] = *cols
	}
	if action == "open" {
		commandArgs := set.Args()
		if len(commandArgs) > 0 {
			params["command"], params["args"] = commandArgs[0], commandArgs[1:]
		}
	}
	result, _, err := client.invoke(ctx, *node, "pty", params)
	return result, err
}

func (client *cliClient) runScreen(ctx context.Context, args []string, stdin io.Reader) (any, error) {
	if len(args) < 1 {
		return nil, fmt.Errorf("screen action is required (run 'mira screen --help')")
	}
	action := args[0]
	set := flagSet("screen " + action)
	node := set.String("node", "", "target Node")
	output := set.String("output", "", "local screenshot path")
	x := set.Int("x", -1, "x")
	y := set.Int("y", -1, "y")
	startX := set.Int("start-x", -1, "start x")
	startY := set.Int("start-y", -1, "start y")
	endX := set.Int("end-x", -1, "end x")
	endY := set.Int("end-y", -1, "end y")
	duration := set.Int("duration-ms", 0, "duration")
	key := set.String("key-code", "", "key code")
	textValue := set.String("text", "", "text")
	useStdin := set.Bool("stdin", false, "read text from stdin")
	takeScreenshot := set.Bool("screenshot", false, "capture a screenshot after tap, swipe, key or text")
	afterMS := set.Int("after-ms", 0, "milliseconds to wait before --screenshot")
	if err := parseSubcommandFlags(set, "screen", args[1:]); err != nil {
		return nil, err
	}
	isInputAction := action == "tap" || action == "swipe" || action == "key" || action == "text"
	if *useStdin && action != "text" {
		return nil, fmt.Errorf("--stdin is only valid with screen text (run 'mira screen --help')")
	}
	if *takeScreenshot && !isInputAction {
		return nil, fmt.Errorf("--screenshot is only valid with tap, swipe, key or text (run 'mira screen --help')")
	}
	if *afterMS < 0 || *afterMS > maxScreenAfterMS {
		return nil, fmt.Errorf("--after-ms must be between 0 and %d", maxScreenAfterMS)
	}
	if *afterMS > 0 && !*takeScreenshot {
		return nil, fmt.Errorf("--after-ms requires --screenshot")
	}
	if *output != "" && action != "screenshot" && !*takeScreenshot {
		return nil, fmt.Errorf("--output is only valid with screenshot or --screenshot")
	}
	params := map[string]any{"action": action}
	for name, value := range map[string]int{"x": *x, "y": *y, "startX": *startX, "startY": *startY, "endX": *endX, "endY": *endY} {
		if value >= 0 {
			params[name] = value
		}
	}
	if *duration > 0 {
		params["durationMs"] = *duration
	}
	if *key != "" {
		if number, err := strconv.Atoi(*key); err == nil {
			params["keyCode"] = number
		} else {
			params["keyCode"] = *key
		}
	}
	if action == "text" {
		if *useStdin && *textValue != "" {
			return nil, fmt.Errorf("screen text accepts either --text or --stdin, not both")
		}
		if *useStdin {
			data, err := readBoundedStdin(ctx, stdin, maxScreenTextBytes, "screen text")
			if err != nil {
				return nil, err
			}
			if len(data) == 0 {
				return nil, fmt.Errorf("screen text must not be empty")
			}
			if !utf8.Valid(data) {
				return nil, fmt.Errorf("screen text must be valid UTF-8")
			}
			params["text"] = string(data)
		} else if *textValue != "" {
			if len(*textValue) > maxScreenTextBytes {
				return nil, fmt.Errorf("screen text exceeds %d bytes", maxScreenTextBytes)
			}
			params["text"] = *textValue
		} else {
			return nil, fmt.Errorf("screen text requires --text or --stdin (run 'mira screen --help')")
		}
	} else if *textValue != "" {
		params["text"] = *textValue
	}
	result, selected, err := client.invoke(ctx, *node, "screen", params)
	if err != nil {
		return nil, err
	}
	if action == "screenshot" {
		return saveScreenScreenshot(result, *output, selected)
	}
	if *takeScreenshot {
		if *afterMS > 0 {
			timer := time.NewTimer(time.Duration(*afterMS) * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			}
		}
		shot, err := client.invokeNode(ctx, selectorValue(selected, "nodeId"), "screen", map[string]any{"action": "screenshot"})
		if err != nil {
			return nil, err
		}
		saved, err := saveScreenScreenshot(shot, *output, selected)
		if err != nil {
			return nil, err
		}
		if view, ok := result.(map[string]any); ok {
			view["screenshot"] = saved
			return view, nil
		}
		return map[string]any{"result": result, "screenshot": saved}, nil
	}
	return result, nil
}

func saveScreenScreenshot(result any, output string, selected map[string]any) (map[string]any, error) {
	view, ok := result.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected screenshot response")
	}
	content, err := base64.StdEncoding.DecodeString(selectorValue(view, "content"))
	if err != nil {
		return nil, err
	}
	var absolute string
	auto := output == ""
	if auto {
		dir := filepath.Join(os.TempDir(), "mira-screens")
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		now := time.Now()
		absolute = autoScreenshotPath(dir, selected, now)
		file, err := os.OpenFile(absolute, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		_, writeErr := file.Write(content)
		closeErr := file.Close()
		if writeErr != nil {
			_ = os.Remove(absolute)
			return nil, writeErr
		}
		if closeErr != nil {
			_ = os.Remove(absolute)
			return nil, closeErr
		}
		pruneAutoScreenshots(dir, now, autoScreenMaxFiles, autoScreenMaxAge)
	} else {
		absolute, err = filepath.Abs(output)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(absolute, content, 0600); err != nil {
			return nil, err
		}
	}
	delete(view, "content")
	view["localPath"] = absolute
	view["sourceNodeId"] = selectorValue(selected, "nodeId")
	if auto {
		view["autoOutput"] = true
	}
	return view, nil
}

func sanitizeScreenshotLabel(selected map[string]any) string {
	raw := selectorValue(selected, "hostname")
	if raw == "" {
		raw = selectorValue(selected, "nodeKey")
	}
	if raw == "" {
		raw = selectorValue(selected, "nodeId")
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
			if b.Len() >= 32 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return "android"
	}
	return b.String()
}

func autoScreenshotPath(dir string, selected map[string]any, now time.Time) string {
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	name := fmt.Sprintf("%s-%s-%s.png", sanitizeScreenshotLabel(selected), now.UTC().Format("20060102-150405.000"), hex.EncodeToString(suffix[:]))
	return filepath.Join(dir, name)
}

func pruneAutoScreenshots(dir string, now time.Time, maxFiles int, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		path    string
		modTime time.Time
	}
	var kept []item
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".png") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		full := filepath.Join(dir, entry.Name())
		if maxAge > 0 && now.Sub(info.ModTime()) > maxAge {
			_ = os.Remove(full)
			continue
		}
		kept = append(kept, item{path: full, modTime: info.ModTime()})
	}
	if maxFiles <= 0 || len(kept) <= maxFiles {
		return
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].modTime.After(kept[j].modTime) })
	for _, stale := range kept[maxFiles:] {
		_ = os.Remove(stale.path)
	}
}

func (client *cliClient) runAppServer(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) (any, error) {
	if len(args) < 1 {
		return nil, fmt.Errorf("app-server action is required")
	}
	action := args[0]
	selector, err := parseNodeOnly("app-server "+action, args[1:])
	if err != nil {
		return nil, err
	}
	selected, err := client.resolveNode(ctx, selector)
	if err != nil {
		return nil, err
	}
	nodeID := selectorValue(selected, "nodeId")
	if action == "status" {
		return map[string]any{"nodeId": nodeID, "desired": selected["desiredAppServer"], "reported": selected["reportedAppServer"]}, nil
	}
	if action == "start" || action == "stop" {
		var response any
		err = client.request(ctx, http.MethodPut, "/v1/nodes/"+nodeID+"/desired-app-server", map[string]any{"running": action == "start"}, &response)
		return response, err
	}
	if action != "connect" {
		return nil, fmt.Errorf("unknown app-server action %s", action)
	}
	endpoint, err := url.Parse(client.identity.ServerURL)
	if err != nil {
		return nil, err
	}
	if endpoint.Scheme == "https" {
		endpoint.Scheme = "wss"
	} else {
		endpoint.Scheme = "ws"
	}
	endpoint.Path = "/v1/nodes/" + nodeID + "/app-server"
	endpoint.RawQuery = ""
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = client.options.Timeout
	dialer.Subprotocols = []string{"mira-client-v1", "auth." + base64.RawURLEncoding.EncodeToString([]byte(client.identity.Token))}
	connection, response, err := transport.Dial(ctx, &dialer, endpoint.String(), nil, "")
	if err != nil {
		if response != nil {
			return nil, &cliHTTPError{Status: response.StatusCode, Message: "App Server connection rejected"}
		}
		return nil, err
	}
	defer connection.Close()
	done := make(chan error, 1)
	go func() {
		for {
			_, payload, err := connection.ReadMessage()
			if err != nil {
				done <- err
				return
			}
			fmt.Fprintln(stdout, string(payload))
		}
	}()
	scanner := bufio.NewScanner(stdin)
	for scanner.Scan() {
		if err := connection.WriteMessage(websocket.TextMessage, scanner.Bytes()); err != nil {
			return nil, err
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	_ = connection.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-done:
		return map[string]any{"status": "closed", "nodeId": nodeID}, nil
	}
}

func requestedCLIHelp(args []string) ([]string, bool) {
	if len(args) > 0 && args[0] == "help" {
		return args[1:], true
	}
	if len(args) > 0 && (args[0] == "codex" || args[0] == "claude" || args[0] == "agy") {
		// Engine arguments keep their own --help; only a leading one is Mira's.
		launch, err := parseLauncherArgs(args[1:], true)
		separated := false
		for _, arg := range args[1:] {
			if arg == "--" {
				separated = true
				break
			}
		}
		if err == nil && !separated && len(launch.args) > 0 && (launch.args[0] == "--help" || launch.args[0] == "-h") {
			return args[:1], true
		}
		return nil, false
	}
	for index, arg := range args {
		if arg == "--help" || arg == "-h" {
			return args[:index], true
		}
	}
	return nil, false
}

func cliHelpText(topic []string) (string, bool) {
	if len(topic) == 0 {
		return `Mira connects trusted personal devices and runs Codex close to their workspaces.

Usage:
  mira [global options] <command> [arguments]

Commands:
  install        Install Supervisor and choose system-service ownership
  doctor         Check installation ownership, release and service drift
  repair         Repair only the declared service owner's configuration
  uninstall      Remove a Mira-owned service or show Nix removal guidance
  setup          Enroll or install this Mira Node
  status         Show this Node's local and Server connection state
  version        Show build information
  update         Check for or install a Mira update
  identity       Inspect this Node's non-secret identity metadata
  nodes          Discover Nodes and resolve selectors
  file           Inspect or change files through a Node capability
  process        Count, list, start, poll or signal managed processes
  pty            Open and operate managed terminal sessions
  screen         Inspect or control an Android display
  schedule       Manage scheduled scripts and execution history
  site           Register persistent public sites for Node loopback ports
  notify         Send a system alert to Android devices with notifications on
  bot            Manage Bots, views, conversations, items, decisions, inbox, automations and costs
  agent          List available agents or team presets
  template       List prompt templates
  conversation   Search, read, create, send, wait, cancel or show current session
  app-server     Inspect, start, stop or connect to Codex App Server
  accounts       List this Node's Agent accounts (offline)
  codex          Choose a Codex account and run Codex CLI
  claude         Choose a Claude account and run Claude Code (offline)
  agy            Choose an Antigravity account and run the native CLI
  codex-runtime  Inspect or prepare the pinned Codex runtime
  ssh/scp/sftp   Use native OpenSSH over Mira's relay

Global options:
  --json          Emit one stable JSON result envelope
  --timeout 30s   Bound requests between 100ms and 10m
  -h, --help      Show local help without contacting Mira Server
  --version       Show version information

Run "mira <command> --help" for command-specific help.`, true
	}
	key := topic[0]
	if len(topic) > 1 && !strings.HasPrefix(topic[1], "-") {
		key += " " + topic[1]
	}
	help := map[string]string{
		"schedule": `Usage:
  mira schedule list [--limit 50] [--after UUID]
  mira schedule create --file task.json
  mira schedule get <UUID>
  mira schedule update <UUID> --file task.json --expected-revision N
  mira schedule run <UUID> [--request-id UUID]
  mira schedule runs <UUID> [--limit 50] [--before run-UUID]
  mira schedule pause|resume|delete <UUID> --expected-revision N
  mira schedule acknowledge <UUID> --run-id UUID --confirm-stopped

Task JSON: {"name":"Daily job","nodeId":"node alias or UUID","cron":"30 6 * * *",
"timezone":"Asia/Shanghai","command":"/usr/bin/python3","args":["job.py"],"cwd":"/home/user/jobs","enabled":true}
Credentials belong in files on the target Node. Use a stable taskId/request-id
when retrying after a lost response. Pausing leaves existing executions running.
Uncertain execution blocks future runs until the operator confirms it stopped.`,
		"notify": `Usage:
  mira notify --title <text> [--body <text>] [--level critical|warning|info] [--url https://...]

Queues a system alert for every Android device whose administrator enabled
native notifications in the Mira app. Levels map to separate Android channels
(系统故障 / 系统提醒 / 系统消息) so their sound can be tuned on the phone.
Delivery retries every 30 seconds for up to 12 hours; the command returns once
the alert is queued. It fails with no_notification_device when no device has
notifications enabled. Authenticates with this Node's credential.`,
		"bot":       botHelp,
		"template":  "Usage: mira template list [--json]\n\nList prompt templates for --template.",
		"templates": "Usage: mira templates list [--json]",
		"agent": `Usage:
  mira agent list [--json]
  mira agent presets [--json]

List selected or available account targets, or team presets for --preset.`,
		"conversation": `Usage:
  mira conversation self [--json]
  mira conversation wake [--conversation UUID] [--after 4h | --at RFC3339] [--every 6h]
      [--message TEXT | --stdin] [--request-id UUID] [--json]
  mira conversation wake [--conversation UUID] (--list | --pause ID | --resume ID | --now ID | --cancel ID)
      Times require a timezone. Repeats start after each finished turn (minimum 1m).
      Without --conversation, use the current managed conversation. Reuse the same
      --request-id and input after a lost reply. Already dispatched turns continue.
  mira conversation create --agent <id> [--cwd <absolute-path>] (--original <topic-id> | --message <text> | --stdin)
      [--notify-on-complete] [--request-id <uuid>] [--json]
  mira conversation send <conversation-id> [--steer] (--message <text> | --stdin)
      [--notify-on-complete] [--request-id <uuid>] [--json]
  mira conversation wait <request-id>... [--timeout 30m] [--json]
  mira conversation cancel <request-id> [--json]

Use mira agent list for selectors. The caller is the managed main conversation.
--original <topic-id> uses the task and attachment references for the UUID in the host instructions.
Retry the same command for the same topic and slot to recover its receipt.
For other messages, retry with the same --request-id and exact input.
send queues a new turn by default. --steer adds input only to the current
running turn and returns its turnId on acceptance. It never starts a turn.
wait and cancel take request IDs. Cancelling a steer leaves its turn running.
Notifications are opt-in. A completed wait by the sender consumes pending notices.

  mira conversation search <terms...> [--any] [--engine codex|claude|antigravity] [--since YYYY-MM-DD]
      [--archived include|exclude|only] [--limit 20] [--json]
  mira conversation read <conversation-id> [--tail N] [--max N] [--after SEQ]
      [--kind user,assistant,tool,compaction,error,notice] [--tool-output-limit BYTES] [--no-tools] [--json]

search finds Codex, Claude and Antigravity conversations (subagents and archived ones
included) whose title or user/assistant messages contain every term, or any
term with --any; terms are case-insensitive substrings, at most 8. Each result
shows the conversation ID, its root conversation, the hit count and up to three
matching messages with their sequence. Tool calls, tool output and compaction
summaries are not searched. Read a hit with read <thread> --after SEQ-1.

read reads one Codex thread, Claude or Antigravity session, or subagent conversation
from Mira Server by its UUID, whichever Node ran it. Output is the title, engine, cwd,
parent and subagent IDs, then every user message, assistant message and tool
call (name, status, input and output) and every context compaction with the
summary that replaced the earlier context, in order with its sequence and time.
Reasoning is not included; --no-tools also omits compactions. Each tool input/output keeps the first 8192 bytes
by default; --tool-output-limit sets the bound (0 = the 1 MiB maximum) and
truncated fields report their full size. --no-tools reads only prose from the
conversation index, which is faster for very long conversations.
--after SEQ continues after a sequence; --tail N keeps the last N items;
--max N stops after N items; --kind filters item kinds. --json emits the same
data. Authenticates with this Node's credential.`,
		"site": `Usage:
  mira site list [--limit 50] [--after <name>] [--json]
  mira site get <name|UUID> [--json]
  mira site create --name <name> --node <selector> --port <port> [--scheme http|https] [--json]
  mira site update <name|UUID> --expected-revision <revision> [--enabled=true|false] [--node <selector>] [--port <port>] [--scheme http|https] [--json]
  mira site delete <name|UUID> --expected-revision <revision> [--json]

Registers persistent public HTTP sites that proxy to a Node loopback port.
--name is a unique lowercase DNS label (up to 60 chars); --port is 1..65535.
Sites are public; the upstream service owns authentication.
Deleted names remain reserved to protect existing browser origins.`,
		"nodes": `Discover trusted Nodes and resolve stable selectors.

Usage:
  mira nodes [list] [--summary|--full] [--capability <name>] [--label key=value] [--online] [--json]
  mira nodes get --node <UUID|nodeKey|alias|hostname> [--json]

The list command prints a compact table for people. --json retains the full
versioned record for compatibility; combine --summary --json for Agent use.
Aliases are exact, user-defined selectors. Hostnames must resolve uniquely.

Examples:
  mira nodes list --summary --online --json
  mira nodes list --summary --capability screen --json
  mira nodes get --node <alias> --json`,
		"nodes list": `Usage: mira nodes [list] [options]

Options:
  --summary             Return identification, aliases, status and capabilities
  --full                Return complete registry records
  --capability <name>   Include only Nodes advertising a capability (files|process|pty|screen|ssh)
  --label key=value     Include only Nodes with this label; may be repeated
  --online              Include only currently online Nodes
  --json                Emit a versioned JSON envelope`,
		"nodes get": `Usage: mira nodes get --node <selector> [--json]

The selector may be a Node UUID, exact nodeKey, user-defined alias, or a unique hostname.`,
		"file": `Usage:
  mira file <roots|stat|list|read|write|mkdir|move|remove> --node <selector> [options] [--json]

Actions:
  roots     List configured absolute roots on the target Node
  stat      Inspect one path (--path)
  list      List directory entries (--path)
  read      Read one chunk (--path [--offset N] [--length N]) or stream to --output PATH
  write     Upload from --input PATH or --stdin to --path [--overwrite]
  mkdir     Create a directory (--path)
  move      Move/rename (--path --destination [--overwrite])
  remove    Delete a file or directory (--path [--recursive])

Options:
  --node <selector>               Target Node UUID, nodeKey, alias or unique hostname (required)
  --path <abs-path>               Absolute remote path inside allowed roots
  --destination <abs-path>        Absolute remote destination path (for move)
  --offset <bytes>                Non-negative byte offset (default 0)
  --length <bytes>                Byte count (default reads to EOF with --output; max 4 MiB without)
  --output <local-path>           Stream download into a local file (no total size limit)
  --input <local-path>            Stream upload from a local file (no total size limit)
  --stdin                         Stream upload from stdin (mutually exclusive with --input)
  --overwrite                     Allow overwriting an existing destination
  --recursive                     Remove directories recursively
  --execution-context user|system Windows execution identity (defaults to active interactive user)
  --user-session-id <id>          Specific Windows interactive session ID when multiple users are active

--timeout bounds each chunk request, not total transfer duration.

Examples:
  mira file list --node <node> --path /var/log --json
  mira file read --node <node> --path /remote/big.tar.gz --output ./big.tar.gz
  mira file write --node <node> --path /remote/app.conf --stdin --overwrite < ./app.conf`,
		"process": `Usage:
  mira process <count|list|start|run|poll|signal> --node <selector> [options] [-- <executable> [args...]]

Actions:
  count     Count processes (--system for OS processes, else managed)
  list      List processes (--system for OS processes, else managed)
  run       Start a process, wait and stream output until exit or --timeout (-- <executable> [args...])
  start     Start a managed background process and return processId (-- <executable> [args...])
  poll      Read new output for --process-id from --cursor
  signal    Send --signal SIGINT|SIGTERM|SIGKILL to --process-id

Options:
  --node <selector>               Target Node (required)
  --cwd <abs-path>                Working directory for start/run
  --env KEY=VALUE                 Environment entry for start/run (repeatable)
  --process-id <id>               Managed process ID (for poll/signal)
  --cursor <n>                    Output cursor offset (for poll)
  --signal SIGINT|SIGTERM|SIGKILL Signal name (for signal)
  --system                        Count/list system processes instead of managed ones
  --execution-context user|system Windows identity for start/run (defaults to active interactive user)
  --user-session-id <id>          Specific Windows interactive session ID

Examples:
  mira process run --node <node> --cwd /tmp -- /bin/sh -c "uname -a"
  mira process start --node <node> -- /usr/bin/python3 worker.py --json
  mira process poll --node <node> --process-id <id> --cursor 0 --json`,
		"pty": `Usage:
  mira pty <list|open|poll|write|resize|close> --node <selector> [options] [-- <executable> [args...]]

Actions:
  list      List managed PTY sessions
  open      Open a PTY session ([--cwd DIR] [--rows N] [--cols N] [-- <executable> [args...]])
  poll      Read PTY output (--session-id [--cursor N])
  write     Send UTF-8 input (--session-id and exactly one of --input TEXT or --stdin)
  resize    Resize terminal (--session-id --rows N --cols N)
  close     Close terminal (--session-id)

Options:
  --node <selector>       Target Node (required)
  --session-id <id>       Managed PTY session ID
  --cwd <abs-path>        Working directory for open
  --input <text>          Input text for write
  --stdin                 Read UTF-8 input for write from stdin (max 1 MiB; avoids shell escaping)
  --cursor <n>            Output cursor for poll
  --rows <n>              Terminal rows (1..500)
  --cols <n>              Terminal columns (1..1000)

Examples:
  mira pty open --node <node> --rows 30 --cols 120 --json
  printf 'ls -la\n' | mira pty write --node <node> --session-id <id> --stdin`,
		"screen": `Usage:
  mira screen <display|screenshot|hierarchy|tap|swipe|key|text> --node <selector> [options] [--json]

Actions:
  display     Inspect display dimensions, density and rotation
  screenshot  Capture PNG to --output PATH (or auto-cleaned temp file) and print localPath
  hierarchy   Dump the Android UI accessibility tree as text (fast, no image needed)
  tap         Tap at --x X --y Y
  swipe       Swipe --start-x X1 --start-y Y1 --end-x X2 --end-y Y2 [--duration-ms MS]
  key         Press --key-code <int|KEYCODE_*> (e.g. KEYCODE_HOME, KEYCODE_BACK, KEYCODE_ENTER)
  text        Input UTF-8 text via --text TEXT or --stdin (max 4096 bytes)

Options:
  --node <selector>       Target Android Node (required)
  --output <local-path>   Save screenshot PNG here (optional; default creates an auto-cleaned temp PNG)
  --x, --y <px>           Tap coordinates
  --start-x, --start-y    Swipe start coordinates
  --end-x, --end-y        Swipe end coordinates
  --duration-ms <ms>      Swipe duration (1..60000)
  --key-code <code|name>  Android keycode integer (0..999) or KEYCODE_* name
  --text <text>           Text to input (Unicode/app-mode sets focused field; root ASCII types at cursor)
  --stdin                 Read UTF-8 text for screen text from stdin (avoids shell escaping)
  --screenshot            For tap/swipe/key/text: also capture a screenshot and include it in the result
  --after-ms <ms>         Wait 0..30000 ms after tap/swipe/key/text before taking --screenshot

Open the returned localPath with your native file/image viewer to inspect a screenshot.

Examples:
  mira screen hierarchy --node <phone> --json
  mira screen screenshot --node <phone> --json
  mira screen tap --node <phone> --x 540 --y 1200 --screenshot --after-ms 600 --json
  printf '你好世界' | mira screen text --node <phone> --stdin`,
		"app-server": `Usage: mira app-server <status|start|stop|connect> --node <selector>`,
		"identity": `Usage: mira identity show [--json]

Shows non-secret identity metadata. The Node credential itself is never printed.`,
		"setup": `Usage: mira setup [options]

Configure or enroll this machine. Run this command's platform-specific setup before starting mira node-worker.`,
		"install": `Usage: mira install [--role node|server] [--service-owner nix|mira] [--service-manager auto|systemd|procd|builtin] [--state-dir DIR] [--server-url URL] [--dry-run]

On NixOS, an interactive install asks who owns the system service. Non-interactive
installs must pass --service-owner explicitly. Nix and Mira ownership are mutually exclusive.`,
		"doctor":    `Usage: mira doctor [--state-dir DIR]`,
		"repair":    `Usage: mira repair [--state-dir DIR] [--dry-run]`,
		"uninstall": `Usage: mira uninstall [--state-dir DIR] [--dry-run]`,
		"start": `Usage: mira start [--state-dir DIR]

Start the installed builtin Supervisor in the background.`,
		"stop": `Usage: mira stop [--state-dir DIR]

Gracefully stop the installed builtin Supervisor and its workers.`,
		"restart": `Usage: mira restart [--state-dir DIR]

Restart the installed builtin Supervisor, inheriting the current environment.`,
		"status":  `Usage: mira status [--state-dir DIR] [--json]`,
		"version": `Usage: mira version [--json]`,
		"update": `Usage: mira update [--check] [--version VERSION] [--state-dir DIR] [--no-wait] [--json]

The installed executable discovers its own state directory. --state-dir is
available for diagnostics or nonstandard launchers. The old local Supervisor
continues an accepted update if this CLI, SSH session, Node, or Server exits.`,
		"accounts": `Usage: mira accounts [list] [--json]

Lists the Codex, Claude and Antigravity accounts configured on this Node from local files,
without contacting Mira Server. The selector column is accepted by --account.`,
		"codex": `Usage: mira codex [--account SELECTOR] [--offline|--online] [--no-mira-instructions] [--] [Codex arguments...]

Runs Codex CLI with one of this Node's Codex accounts: its Codex home, managed
API profile, environment and account proxy. Without --account an interactive
menu opens; Enter repeats the last choice. A selector is a Node account UUID or
unique prefix, "local" or an exact account name.

When Mira Server is reachable the session uses Mira's PostgreSQL ThreadStore.
Otherwise (or with --offline) Codex keeps its rollouts in the account's local
Codex home. --online fails instead of falling back. Launcher defaults
(approval_policy="never", sandbox_mode="danger-full-access") precede your
arguments, so explicit -c options still win.

Online sessions also receive the Developer instructions that Mira-managed
conversations on this Node get (Mira CLI usage, including conversation read,
and the Node's Developer instructions file), merged after the account's own
developer_instructions. An explicit -c developer_instructions=... replaces
them; --no-mira-instructions skips them. Offline sessions receive none.`,
		"agy": `Usage: mira agy [--account SELECTOR] [--] [Antigravity arguments...]

Run the native Antigravity CLI with the selected local account, model and proxy.
Use --continue to reopen a native conversation in the same workspace. Use
mira agy -- --help for Google's flags. Account selection works offline.`,
		"claude": `Usage: mira claude [--account SELECTOR] [--no-mira-instructions] [--] [Claude Code arguments...]

Runs Claude Code with one of this Node's Claude accounts: its private config
directory (subscription login or API key), model, effort and account proxy.
Sessions stay in that account's local Claude transcripts and are not mirrored
to Mira. A selector is a Node account UUID, unique prefix or the subscription's
login email. Without --account an interactive menu opens; Enter repeats the
last choice.

When Mira Server answers within 3 seconds, the session's system prompt is
appended (--append-system-prompt, merged with yours) with the instructions
Mira-managed conversations on this Node get: Mira CLI usage, including
conversation read, and the Node's Developer instructions file. Otherwise, or
with --no-mira-instructions, Claude Code starts without them.`,
		"codex-runtime": `Usage: mira codex-runtime <status|install [--release-directory DIR]> [--json]`,
		"ssh": `Usage: mira ssh [OpenSSH options] <node-id|nodeKey|alias> [-- command...]

Direct non-PTY commands on a Windows cmd.exe target are normalized to UTF-8.
Pass -o SetEnv=MIRA_SSH_TEXT=0 when the command intentionally emits raw bytes.`,
		"scp": `Usage: mira scp [OpenSSH options] <source> <destination>

Remote operands use <node-selector>::<absolute-path>.`,
		"sftp": `Usage: mira sftp [OpenSSH options] <node-id|nodeKey|alias>`,
	}
	value, ok := help[key]
	if !ok && len(topic) > 1 {
		value, ok = help[topic[0]]
	}
	return value, ok
}

func nodeStringValues(node map[string]any, name string) []string {
	result := []string{}
	switch values := node[name].(type) {
	case []any:
		for _, raw := range values {
			if value, ok := raw.(string); ok {
				result = append(result, value)
			}
		}
	case []string:
		result = append(result, values...)
	}
	return result
}

func nodeDisplayName(node map[string]any) string {
	if value := selectorValue(node, "displayName"); value != "" {
		return value
	}
	return selectorValue(node, "hostname")
}

func nodeAppServerStatus(node map[string]any) string {
	if value := selectorValue(node, "appServerStatus"); value != "" {
		return value
	}
	if reported, ok := node["reportedAppServer"].(map[string]any); ok {
		if value := selectorValue(reported, "status"); value != "" {
			return value
		}
	}
	return "unsupported"
}

func printNodesHuman(writer io.Writer, value any, get bool) error {
	if get {
		node, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("unexpected Node response")
		}
		fmt.Fprintf(writer, "Name:       %s\nHostname:   %s\nAliases:    %s\nNode key:   %s\nNode ID:    %s\nStatus:     %s\nPlatform:   %s/%s (%s)\nApp Server: %s\n",
			nodeDisplayName(node), selectorValue(node, "hostname"), strings.Join(nodeStringValues(node, "aliases"), ", "),
			selectorValue(node, "nodeKey"), selectorValue(node, "nodeId"), selectorValue(node, "status"),
			selectorValue(node, "platform"), selectorValue(node, "architecture"), selectorValue(node, "nodeMode"), nodeAppServerStatus(node))
		if labels, ok := node["labels"].(map[string]any); ok && len(labels) > 0 {
			keys := make([]string, 0, len(labels))
			for key := range labels {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, key := range keys {
				parts = append(parts, key+"="+fmt.Sprint(labels[key]))
			}
			fmt.Fprintf(writer, "Labels:     %s\n", strings.Join(parts, ", "))
		}
		return nil
	}
	nodes, ok := value.([]map[string]any)
	if !ok {
		return fmt.Errorf("unexpected Node list response")
	}
	table := tabwriter.NewWriter(writer, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tALIASES\tSTATUS\tPLATFORM\tMODE\tAPP SERVER\tNODE KEY")
	for _, node := range nodes {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s/%s\t%s\t%s\t%s\n",
			nodeDisplayName(node), strings.Join(nodeStringValues(node, "aliases"), ","), selectorValue(node, "status"),
			selectorValue(node, "platform"), selectorValue(node, "architecture"), selectorValue(node, "nodeMode"),
			nodeAppServerStatus(node), selectorValue(node, "nodeKey"))
	}
	return table.Flush()
}

func cliUsage() string {
	return "usage: mira [--json] [--timeout 30s] <install|doctor|repair|uninstall|setup|start|stop|restart|status|version|update|identity|nodes|agent|template|bot|conversation|file|process|pty|screen|site|schedule|notify|app-server|codex|claude|agy|codex-runtime|ssh|scp|sftp> ..."
}

func cliExitCode(err error) int {
	var httpError *cliHTTPError
	if errors.As(err, &httpError) {
		switch httpError.Status {
		case 428:
			return 2
		case 401, 403:
			return 3
		case 404:
			return 4
		case 409:
			return 5
		case 503:
			return 6
		case 504:
			return 7
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return 7
	}
	return 1
}

func printCLIError(writer io.Writer, options cliOptions, err error) {
	if !options.JSON {
		fmt.Fprintln(writer, err)
		return
	}
	code, status := "command_failed", 0
	var httpError *cliHTTPError
	if errors.As(err, &httpError) {
		code, status = httpError.Code, httpError.Status
	}
	detail := map[string]any{"code": code, "message": err.Error(), "httpStatus": status}
	if status == http.StatusConflict && code == "decision_conflict" && len(httpError.Current) != 0 {
		detail["current"] = httpError.Current
	}
	_ = json.NewEncoder(writer).Encode(map[string]any{"schemaVersion": 1, "error": detail})
}

func RunCLI(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	options, remaining, err := parseGlobalCLI(args)
	if err != nil {
		fmt.Fprintln(stderr, err)
		fmt.Fprintln(stderr, cliUsage())
		return 64
	}
	if topic, requested := requestedCLIHelp(remaining); requested {
		help, ok := cliHelpText(topic)
		if !ok {
			fmt.Fprintf(stderr, "unknown help topic %s\n", strings.Join(topic, " "))
			return 64
		}
		fmt.Fprintln(stdout, help)
		return 0
	}
	if len(remaining) == 0 {
		printCLIError(stderr, options, fmt.Errorf("command is required"))
		fmt.Fprintln(stderr, cliUsage())
		return 64
	}
	if remaining[0] == "version" && len(remaining) == 1 {
		if !options.JSON {
			fmt.Fprintf(stdout, "mira %s (%s, %s/%s)\n", Version, Commit, CurrentBuild().Platform, CurrentBuild().Architecture)
			return 0
		}
		value := map[string]any{"program": "mira", "build": CurrentBuild()}
		if err := printResult(stdout, options, value); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if remaining[0] == "start" || remaining[0] == "stop" || remaining[0] == "restart" || remaining[0] == "install" || remaining[0] == "doctor" || remaining[0] == "repair" || remaining[0] == "uninstall" || remaining[0] == "setup" || remaining[0] == "status" || remaining[0] == "update" || remaining[0] == "codex-runtime" {
		var value any
		var localErr error
		switch remaining[0] {
		case "start", "stop", "restart":
			value, localErr = runLocalService(ctx, remaining[0], remaining[1:])
		case "install":
			value, localErr = runSystemInstall(ctx, remaining[1:], stdin, stdout)
		case "doctor":
			value, localErr = runDoctor(remaining[1:])
		case "repair":
			value, localErr = runRepair(ctx, remaining[1:])
		case "uninstall":
			value, localErr = runUninstall(ctx, remaining[1:])
		case "setup":
			value, localErr = runSetup(remaining[1:])
		case "status":
			stateDir, _ := defaultSupervisorStateDir()
			installed, _ := installation.LoadState(nil, stateDir)
			if len(remaining) > 1 || installed.ServiceManager == installation.ServiceManagerBuiltin {
				value, localErr = runLocalService(ctx, "status", remaining[1:])
			} else {
				value, localErr = localStatus(ctx, options)
			}
		case "update":
			value, localErr = runUpdate(ctx, options, remaining[1:], stdin, stdout, stderr)
		case "codex-runtime":
			value, localErr = runCodexRuntime(ctx, options, remaining[1:], stderr)
		}
		if localErr != nil {
			printCLIError(stderr, options, localErr)
			return cliExitCode(localErr)
		}
		if !options.JSON && remaining[0] == "status" {
			view, _ := value.(map[string]any)
			if view["serviceManager"] == "builtin" {
				fmt.Fprintf(stdout, "Mira Supervisor: %v\nState: %v\n", view["status"], view["stateDir"])
				if pid := view["pid"]; pid != nil {
					fmt.Fprintf(stdout, "PID: %v\nVersion: %v\n", pid, view["version"])
				}
				return 0
			}
			fmt.Fprintf(stdout, "Mira %s\nServer: %v\nEnrollment: %v\n", Version, view["serverUrl"], view["status"])
			if code, ok := view["verificationCode"].(string); ok && code != "" {
				fmt.Fprintf(stdout, "Verification code: %s\n", code)
			}
			if state, ok := view["connectionStatus"]; ok {
				fmt.Fprintf(stdout, "Connection: %v\n", state)
			}
			if hint, ok := view["hint"]; ok {
				fmt.Fprintln(stdout, hint)
			}
			if connectionError, ok := view["connectionError"]; ok {
				fmt.Fprintf(stdout, "Server error: %v\n", connectionError)
			}
			return 0
		}
		if value != nil {
			if err := printResult(stdout, options, value); err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		}
		return 0
	}
	if remaining[0] == "codex" || remaining[0] == "claude" || remaining[0] == "agy" {
		// Account launchers read Node-local files and work without Mira Server.
		if options.JSON {
			printCLIError(stderr, options, fmt.Errorf("--json is not supported by the interactive %s launcher", remaining[0]))
			return 64
		}
		launcher := runCodexLauncher
		if remaining[0] == "claude" {
			launcher = runClaudeLauncher
		} else if remaining[0] == "agy" {
			launcher = runAGYLauncher
		}
		if err := launcher(ctx, options, remaining[1:], stdin, stdout, stderr); err != nil {
			var exitError *exec.ExitError
			if errors.As(err, &exitError) {
				return exitError.ExitCode()
			}
			fmt.Fprintln(stderr, "mira:", err)
			return 1
		}
		return 0
	}
	if remaining[0] == "accounts" {
		value, err := runLocalAccounts(options, remaining[1:])
		if err != nil {
			printCLIError(stderr, options, err)
			return cliExitCode(err)
		}
		if !options.JSON {
			printLocalAccounts(stdout, value)
			return 0
		}
		if err := printResult(stdout, options, value); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if remaining[0] == "identity" && len(remaining) == 2 && remaining[1] == "show" {
		state, err := loadIdentity(options.Identity)
		if err != nil {
			if os.IsNotExist(err) {
				err = notEnrolledError(options, false)
			}
			printCLIError(stderr, options, err)
			return cliExitCode(err)
		}
		view := identityView(state, options.Identity)
		view["stateDir"], view["identitySource"] = options.Installation.StateDir, options.Installation.IdentitySource
		if err := printResult(stdout, options, view); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	client, err := newCLIClient(options)
	if err != nil {
		printCLIError(stderr, options, err)
		return cliExitCode(err)
	}
	if remaining[0] == "ssh-proxy" {
		if err := client.runSSHProxy(ctx, remaining[1:], stdin, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if remaining[0] == "ssh" || remaining[0] == "scp" || remaining[0] == "sftp" {
		if options.JSON {
			fmt.Fprintln(stderr, "SSH commands use native streams, not --json")
			return 64
		}
		if err := client.runSSHCommands(ctx, remaining[0], remaining[1:], stdin, stdout, stderr); err != nil {
			var localExit *exec.ExitError
			if errors.As(err, &localExit) {
				return localExit.ExitCode()
			}
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	commandCtx, cancel := context.WithTimeout(ctx, options.Timeout)
	defer cancel()
	var result any
	switch remaining[0] {
	case "schedule":
		result, err = client.runSchedule(commandCtx, remaining[1:])
	case "site":
		result, err = client.runSite(commandCtx, remaining[1:])
	case "notify":
		result, err = client.runNotify(commandCtx, remaining[1:])
	case "template", "templates":
		if len(remaining) != 2 || remaining[1] != "list" {
			err = errors.New("usage: mira template list")
		} else {
			result, err = client.runCollaboration(commandCtx, []string{"templates"}, stdin)
		}
	case "bot":
		result, err = client.runBot(commandCtx, remaining[1:], stdin)
	case "agent":
		if len(remaining) == 2 && remaining[1] == "list" {
			result, err = client.runCollaboration(commandCtx, []string{"agents"}, stdin)
		} else if len(remaining) == 2 && remaining[1] == "presets" {
			result, err = client.runCollaboration(commandCtx, []string{"presets"}, stdin)
		} else {
			err = errors.New("usage: mira agent list|presets")
		}
	case "conversation", "conversations":
		if len(remaining) > 1 && remaining[1] != "search" && remaining[1] != "read" {
			result, err = client.runCollaboration(commandCtx, remaining[1:], stdin)
		} else {
			result, err = client.runConversation(commandCtx, remaining[1:], options.JSON)
		}
	case "nodes":
		result, err = client.runNodes(commandCtx, remaining[1:])
	case "file":
		// Transfers have no total size or duration ceiling. The HTTP client and
		// capability timeout bound each chunk; caller cancellation still applies.
		result, err = client.runFile(ctx, remaining[1:], stdin, stderr)
	case "process":
		result, err = client.runProcess(commandCtx, remaining[1:], stdout)
	case "pty":
		result, err = client.runPTY(commandCtx, remaining[1:], stdin)
	case "screen":
		result, err = client.runScreen(commandCtx, remaining[1:], stdin)
	case "app-server":
		result, err = client.runAppServer(commandCtx, remaining[1:], stdin, stdout)
	default:
		err = fmt.Errorf("unknown command %s", remaining[0])
	}
	if err != nil {
		printCLIError(stderr, options, err)
		return cliExitCode(err)
	}
	if result != nil {
		if text, ok := result.(conversationSearchText); ok {
			if err := printConversationSearch(stdout, text.conversationSearch); err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
			return 0
		}
		if text, ok := result.(conversationText); ok {
			if err := printConversation(stdout, text.conversationRead); err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
			return 0
		}
		if remaining[0] == "nodes" && !options.JSON {
			if err := printNodesHuman(stdout, result, len(remaining) > 1 && remaining[1] == "get"); err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
			return 0
		}
		if err := printResult(stdout, options, result); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	return 0
}
