package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type rootdControlRequest struct {
	Action    string `json:"action"`
	Source    string `json:"source"`
	ProcessID string `json:"processId"`
	Cursor    int64  `json:"cursor"`
	Signal    string `json:"signal"`
}

// startRootdControl exposes a small app-private control socket to the Java
// layer. It never accepts a remote connection and never bypasses the shell
// backend: all process/file work is delegated to the authenticated shell
// worker.
func startRootdControl(ctx context.Context, runtime *capabilityRuntime, path string) func() {
	if path == "" {
		return func() {}
	}
	_ = os.Remove(path)
	listener, err := net.Listen("unix", path)
	if err != nil {
		Log("rootd control unavailable", map[string]any{"error": err.Error()})
		return func() {}
	}
	_ = os.Chmod(path, 0600)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go handleRootdControl(ctx, runtime, conn)
		}
	}()
	return func() {
		_ = listener.Close()
		<-done
		_ = os.Remove(path)
	}
}

func handleRootdControl(ctx context.Context, runtime *capabilityRuntime, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Minute))
	var req rootdControlRequest
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		writeRootdResponse(conn, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	result, err := executeRootdControl(ctx, runtime, req)
	if err != nil {
		writeRootdResponse(conn, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	result["ok"] = true
	writeRootdResponse(conn, result)
}

func writeRootdResponse(conn net.Conn, value map[string]any) {
	_ = json.NewEncoder(conn).Encode(value)
}

func executeRootdControl(ctx context.Context, runtime *capabilityRuntime, req rootdControlRequest) (map[string]any, error) {
	if runtime.shell == nil {
		return nil, errors.New("service interface is not ready")
	}
	switch req.Action {
	case "install":
		return installRootdAssets(ctx, runtime, req.Source)
	case "start":
		return prepareAndStartRootd(ctx, runtime)
	case "poll":
		if req.ProcessID == "" {
			return nil, errors.New("processId is required")
		}
		return runRootdProcess(ctx, runtime, processParams{
			Action:    "poll",
			ProcessID: req.ProcessID,
			Cursor:    req.Cursor,
		})
	case "stop":
		if req.ProcessID == "" {
			return nil, errors.New("processId is required")
		}
		signal := req.Signal
		if signal == "" {
			signal = "SIGTERM"
		}
		return runRootdProcess(ctx, runtime, processParams{
			Action:    "signal",
			ProcessID: req.ProcessID,
			Signal:    signal,
		})
	case "status":
		result := map[string]any{"shell": runtime.shell.State()}
		if runtime.rootd != nil {
			result["rootd"] = runtime.rootd.State()
			if detail := runtime.rootd.LastError(); detail != "" {
				result["rootdError"] = detail
			}
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unknown rootd action %q", req.Action)
	}
}

func installRootdAssets(ctx context.Context, runtime *capabilityRuntime, source string) (map[string]any, error) {
	if source == "" || !filepath.IsAbs(source) {
		return nil, errors.New("source must be an absolute directory")
	}
	type stagedAsset struct {
		name  string
		temp  string
		final string
	}
	required := []string{"mira-maintd", "mira-rootd"}
	staged := make([]stagedAsset, 0, len(required))
	success := false
	defer func() {
		if success {
			return
		}
		for _, asset := range staged {
			removeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = runtime.providerCall(removeCtx, "file", fileParams{Action: "remove", Path: asset.temp})
			cancel()
		}
	}()
	for _, name := range required {
		data, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		if len(data) > maxFileBytes {
			return nil, fmt.Errorf("%s exceeds 4 MiB", name)
		}
		temp := fmt.Sprintf("/data/local/tmp/.%s.%d", name, os.Getpid())
		overwrite := true
		if _, err := runtime.providerCall(ctx, "file", fileParams{
			Action:    "write",
			Path:      temp,
			Content:   base64.StdEncoding.EncodeToString(data),
			Encoding:  "base64",
			Overwrite: &overwrite,
		}); err != nil {
			return nil, fmt.Errorf("install %s: %w", name, err)
		}
		staged = append(staged, stagedAsset{
			name: name, temp: temp, final: "/data/local/tmp/" + name,
		})
	}
	if len(staged) == 0 {
		return nil, errors.New("no maintenance assets found")
	}
	args := make([]string, 0, len(staged)+1)
	args = append(args, "755")
	for _, asset := range staged {
		args = append(args, asset.temp)
	}
	chmodView, err := runRootdProcess(ctx, runtime, processParams{
		Action:  "start",
		Command: "/system/bin/chmod",
		Args:    args,
		CWD:     "/",
	})
	if err != nil {
		return nil, fmt.Errorf("chmod assets: %w", err)
	}
	chmodView, err = waitRootdProcess(ctx, runtime, chmodView)
	if err != nil {
		return nil, err
	}
	if exitCodeFromView(chmodView) != 0 {
		return nil, fmt.Errorf("chmod assets failed: %s", processOutput(chmodView))
	}
	for _, asset := range staged {
		moveView, err := runRootdProcess(ctx, runtime, processParams{
			Action:  "start",
			Command: "/system/bin/mv",
			Args:    []string{asset.temp, asset.final},
			CWD:     "/",
		})
		if err != nil {
			return nil, fmt.Errorf("activate %s: %w", asset.name, err)
		}
		moveView, err = waitRootdProcess(ctx, runtime, moveView)
		if err != nil {
			return nil, err
		}
		if exitCodeFromView(moveView) != 0 {
			return nil, fmt.Errorf("activate %s failed: %s", asset.name, processOutput(moveView))
		}
	}
	installed := make([]string, 0, len(staged))
	for _, asset := range staged {
		installed = append(installed, asset.name)
	}
	success = true
	return map[string]any{"installed": installed}, nil
}

func runRootdProcess(ctx context.Context, runtime *capabilityRuntime, params processParams) (map[string]any, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	result, err := shellCallBackend(ctx, runtime.shell, "process", raw)
	if err != nil {
		return nil, err
	}
	var view map[string]any
	if err := json.Unmarshal(result, &view); err != nil {
		return nil, err
	}
	return view, nil
}

func waitRootdProcess(ctx context.Context, runtime *capabilityRuntime, view map[string]any) (map[string]any, error) {
	id, _ := view["processId"].(string)
	if id == "" {
		return nil, errors.New("process id missing")
	}
	for {
		next, err := runRootdProcess(ctx, runtime, processParams{
			Action: "poll", ProcessID: id,
		})
		if err != nil {
			return nil, err
		}
		if running, _ := next["running"].(bool); !running {
			return next, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func prepareAndStartRootd(ctx context.Context, runtime *capabilityRuntime) (map[string]any, error) {
	bootID, err := runShellCommand(ctx, runtime, "/system/bin/cat",
		"/proc/sys/kernel/random/boot_id")
	if err != nil {
		return nil, fmt.Errorf("read boot id: %w", err)
	}
	bootID = strings.TrimSpace(bootID)
	if bootID == "" {
		return nil, errors.New("empty boot id")
	}
	if previous, err := readShellFile(ctx, runtime, "/data/local/tmp/mira-rootd.attempt"); err == nil &&
		strings.TrimSpace(previous) == bootID {
		return nil, errors.New("maintenance service was already attempted in this boot; reboot before retrying")
	}

	check, err := runRootdCommand(ctx, runtime, "check")
	if err != nil {
		return nil, err
	}
	if exitCodeFromView(check) != 0 {
		return nil, fmt.Errorf("maintenance check failed: %s", processOutput(check))
	}

	var scan map[string]any
	for attempt := 0; attempt < 2; attempt++ {
		scan, err = runRootdCommand(ctx, runtime, "scan", "--cpu", "0")
		if err != nil {
			return nil, err
		}
		if exitCodeFromView(scan) == 0 {
			break
		}
		if attempt == 0 {
			continue
		}
		return nil, fmt.Errorf("maintenance scan failed: %s", processOutput(scan))
	}

	if err := writeShellFile(ctx, runtime, "/data/local/tmp/mira-rootd.attempt", bootID+"\n"); err != nil {
		return nil, fmt.Errorf("record rootd attempt: %w", err)
	}
	// Maintenance-session initialization is one full-chain attempt. Never retry
	// it in the same boot after this point.
	return runRootdProcess(ctx, runtime, processParams{
		Action:  "start",
		Command: "/data/local/tmp/mira-maintd",
		Args:    []string{"run-rootd", "--cpu", "0", "--burst", "4096"},
		CWD:     "/",
	})
}

func runShellCommand(ctx context.Context, runtime *capabilityRuntime, command string, args ...string) (string, error) {
	view, err := runRootdProcess(ctx, runtime, processParams{
		Action: "start", Command: command, Args: args, CWD: "/",
	})
	if err != nil {
		return "", err
	}
	view, err = waitRootdProcess(ctx, runtime, view)
	if err != nil {
		return "", err
	}
	if exitCodeFromView(view) != 0 {
		return "", fmt.Errorf("%s failed: %s", command, processOutput(view))
	}
	return processOutput(view), nil
}

func readShellFile(ctx context.Context, runtime *capabilityRuntime, path string) (string, error) {
	payload, err := json.Marshal(fileParams{Action: "read", Path: path})
	if err != nil {
		return "", err
	}
	result, err := shellCallBackend(ctx, runtime.shell, "file", payload)
	if err != nil {
		return "", err
	}
	var value map[string]any
	encoded, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(encoded, &value); err != nil {
		return "", err
	}
	content, _ := value["content"].(string)
	return content, nil
}

func writeShellFile(ctx context.Context, runtime *capabilityRuntime, path, content string) error {
	overwrite := true
	payload, err := json.Marshal(fileParams{
		Action: "write", Path: path, Content: content,
		Encoding: "utf8", Overwrite: &overwrite,
	})
	if err != nil {
		return err
	}
	_, err = shellCallBackend(ctx, runtime.shell, "file", payload)
	return err
}

func runRootdCommand(ctx context.Context, runtime *capabilityRuntime, args ...string) (map[string]any, error) {
	view, err := runRootdProcess(ctx, runtime, processParams{
		Action:  "start",
		Command: "/data/local/tmp/mira-maintd",
		Args:    args,
		CWD:     "/",
	})
	if err != nil {
		return nil, err
	}
	return waitRootdProcess(ctx, runtime, view)
}

func exitCodeFromView(view map[string]any) int {
	switch value := view["exitCode"].(type) {
	case float64:
		return int(value)
	case int:
		return value
	default:
		return -1
	}
}

func processOutput(view map[string]any) string {
	output, _ := view["output"].(map[string]any)
	chunks, _ := output["chunks"].([]any)
	var builder strings.Builder
	for _, raw := range chunks {
		chunk, _ := raw.(map[string]any)
		text, _ := chunk["text"].(string)
		builder.WriteString(text)
	}
	return strings.TrimSpace(builder.String())
}
