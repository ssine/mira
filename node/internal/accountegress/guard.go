package accountegress

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var errGuardUnsupported = errors.New("system egress guard is unavailable")
var errGuardPermission = errors.New("insufficient permission for system egress guard")

// BindCommand is called after configuring stdio/process groups and before
// starting the account executable. The returned release covers its lifetime.
func (m *Manager) BindCommand(id string, cmd *exec.Cmd, notice io.Writer, companions ...string) (func(), error) {
	noop := func() {}
	if m == nil || id == "" {
		return noop, nil
	}
	if !accountIDPattern.MatchString(id) {
		return nil, errors.New("invalid account binding for network guard")
	}
	root := m.configRoot()
	stored, e := readStored(filepath.Join(root, id, "config.json"))
	if os.IsNotExist(e) {
		for _, pair := range cmd.Env {
			if pair == "MIRA_NODE_ACCOUNT_GATEWAY="+id {
				return nil, errors.New("leased egress configuration disappeared")
			}
		}
		return noop, nil
	}
	if e != nil {
		return nil, e
	}
	lease := stored
	if m.sourceRoot != "" {
		private, err := readStored(filepath.Join(m.root, id, "config.json"))
		if err == nil {
			lease = private
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	port := lease.ListenPort
	expected := fmt.Sprintf("http://127.0.0.1:%d", port)
	env := cmd.Environ()
	var proxy, lower string
	for _, pair := range env {
		key, value, _ := strings.Cut(pair, "=")
		switch key {
		case "HTTPS_PROXY":
			proxy = value
		case "https_proxy":
			lower = value
		default:
			if strings.EqualFold(key, "HTTPS_PROXY") {
				lower = value
			}
		}
	}
	if proxy == "" {
		proxy = lower
	}
	if proxy != expected {
		return nil, errors.New("engine proxy does not match its leased account gateway")
	}
	// Replace inherited proxy aliases, including stale bypass lists, together.
	cmd.Env = env[:0]
	for _, pair := range env {
		key, _, _ := strings.Cut(pair, "=")
		switch strings.ToUpper(key) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
			continue
		}
		cmd.Env = append(cmd.Env, pair)
	}
	cmd.Env = append(cmd.Env, EnvList(m.environment(valueFor(lease)))...)
	release, e := bindPlatform(root, id, port, cmd, companions, m.sourceRoot != "")
	mode, reason := "enforced", ""
	if e != nil {
		mode = "blocked"
		reason = "guard_setup_failed"
		switch {
		case errors.Is(e, errGuardPermission):
			reason = "permission_denied"
		case errors.Is(e, errGuardUnsupported):
			reason = "guard_unavailable"
		}
		if reason != "guard_setup_failed" && stored.Spec.Enforcement != "required" {
			mode = "proxy_only"
			release = noop
		}
	}
	now := time.Now().UTC()
	record := Connection{Account: id, Start: now, End: now, Scope: "launch", Source: "unknown", Mode: mode, Role: "engine", Error: reason}
	if raw, err := json.Marshal(record); err == nil {
		_ = writeAtomic(filepath.Join(root, id, "last-launch.json"), raw, 0600)
	}
	if logErr := appendFlows(filepath.Join(root, id), []Connection{record}); logErr != nil && notice != nil {
		fmt.Fprintln(notice, "mira: local egress history could not record the launch")
	}
	if notice != nil {
		if mode == "enforced" {
			fmt.Fprintln(notice, "mira: system egress guard enabled")
		} else if mode == "proxy_only" {
			fmt.Fprintf(notice, "mira: proxy configuration only (%v); direct connections can bypass the gateway and its history\n", e)
		}
	}
	if mode == "blocked" {
		return nil, fmt.Errorf("account network guard prevented launch: %w", e)
	}
	return release, nil
}
