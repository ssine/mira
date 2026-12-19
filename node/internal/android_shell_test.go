//go:build !windows

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ssine/mira/node/internal/resourcewire"
)

type localShell struct {
	handler *shellHandler
	stopped bool
	calls   int
}

func TestAndroidShellDenial(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		s := &localShell{}
		client := controlClient{runtime: &capabilityRuntime{shell: s}}
		client.stopDeniedShell(context.DeadlineExceeded)
		client.stopDeniedShell(&controlHTTPError{status: http.StatusServiceUnavailable})
		if s.stopped {
			t.Fatal("transient network failure discarded the worker")
		}
		client.stopDeniedShell(&controlHTTPError{status: status})
		if !s.stopped {
			t.Fatal("credential denial left the worker running", status)
		}
	}
}

func TestAndroidShellShutdown(t *testing.T) {
	cmd, err := newExecutionCommand(&executionIdentity{Context: "shell"}, "/bin/sleep", []string{"30"}, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	h := shellHandler{runtime: &capabilityRuntime{processes: map[string]*managedProcess{
		"test": {command: cmd, running: true},
	}}}
	h.shutdown()
	select {
	case err := <-done:
		if processExitSignal(err) != "terminated" {
			t.Fatalf("worker did not stop gracefully: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("job outlived worker")
	}
	if _, err := h.execute(t.Context(), "process", json.RawMessage(`{"action":"count"}`)); err == nil {
		t.Fatal("worker still accepts process requests")
	}
}

func (s *localShell) Start(context.Context) {}
func (s *localShell) Stop()                 { s.stopped = true }
func (s *localShell) State() string {
	if s.stopped {
		return "stopped"
	}
	return "ready"
}
func (s *localShell) Request(ctx context.Context, op string, body json.RawMessage) (*http.Response, error) {
	if s.stopped {
		return nil, errors.New("worker unavailable")
	}
	s.calls++
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", "/"+op, bytes.NewReader(body)))
	return w.Result(), nil
}

func TestAndroidShellDelegation(t *testing.T) {
	local, remote := t.TempDir(), t.TempDir()
	app, err := newCapabilityRuntime(config{AllowedRoots: []string{local}})
	if err != nil {
		t.Fatal(err)
	}
	defer app.close()
	worker, err := newCapabilityRuntime(config{AllowedRoots: []string{remote}})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.close()
	ctx := t.Context()
	shell := &localShell{handler: &shellHandler{runtime: worker}}
	app.shell = shell
	invoke := func(op string, p any) (map[string]any, error) {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		data, err := app.execute(ctx, op, raw)
		if err != nil {
			return nil, err
		}
		var result map[string]any
		if err = json.Unmarshal(data.(json.RawMessage), &result); err != nil {
			t.Fatal(err)
		}
		return result, nil
	}
	file := filepath.Join(remote, "test")
	if _, err := invoke("file", fileParams{Action: "write", Path: file, Content: "sample"}); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke("file", fileParams{Action: "stat", Path: local}); err == nil {
		t.Fatal("worker escaped roots")
	}
	if _, err := invoke("file", fileParams{Action: "remove", Path: remote, Recursive: true}); err == nil {
		t.Fatal("removed root")
	}
	for _, method := range []string{"GET", "HEAD"} {
		response := httptest.NewRecorder()
		err := app.serveFileContent(ctx, response, resourcewire.Request{Path: file, Method: method, Headers: http.Header{"Range": {"bytes=1-3"}}})
		if err != nil || response.Code != 206 || response.Header().Get("Content-Length") != "3" {
			t.Fatal(method, err, response.Code, response.Header())
		}
		if (method == "GET" && response.Body.String() != "amp") || (method == "HEAD" && response.Body.Len() != 0) {
			t.Fatal(method, "preview body")
		}
	}
	p, err := invoke("process", processParams{Action: "start", Command: "/bin/sh", Args: []string{"-c", "printf worker; exit 7"}})
	if err != nil {
		t.Fatal(err)
	}
	id := p["processId"].(string)
	if _, err := app.managedProcess(id); err == nil {
		t.Fatal("process started in app")
	}
	for deadline := time.Now().Add(5 * time.Second); p["running"] == true; {
		if time.Now().After(deadline) {
			t.Fatal("worker timeout")
		}
		time.Sleep(10 * time.Millisecond)
		p, err = invoke("process", processParams{Action: "poll", ProcessID: id})
		if err != nil {
			t.Fatal(err)
		}
	}
	data, _ := json.Marshal(p["output"])
	if !strings.Contains(string(data), "worker") || p["exitCode"] != float64(7) {
		t.Fatal("output/exit code lost", p)
	}
	res, err := shell.Request(ctx, "status", json.RawMessage("{}"))
	if err != nil || res.StatusCode != 404 {
		t.Fatal("worker should have no control plane")
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	n := shell.calls
	if _, err := invoke("screen", screenParams{Action: "text", Text: "中文"}); err == nil || shell.calls != n {
		t.Fatal("unicode must stay on Android bridge")
	}
	if _, err := invoke("screen", screenParams{Action: "tap"}); err == nil || shell.calls != n+1 {
		t.Fatal("screen must route to worker")
	}
	shell.Stop()
	path := filepath.Join(local, "no-fallback")
	if _, err := invoke("file", fileParams{Action: "write", Path: path, Content: "fail"}); err == nil {
		t.Fatal("unexpected app fallback")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("wrote with wrong identity")
	}
	if _, err := invoke("process", processParams{Action: "start", Command: "/bin/true"}); err == nil {
		t.Fatal("unexpected app command")
	}
}
