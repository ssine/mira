//go:build !windows

package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ssine/mira/node/internal/privilegedworker"
)

type fakeRootdShell struct {
	mu        sync.Mutex
	bootstrap []byte
	cancel    context.CancelFunc
}

func (s *fakeRootdShell) Start(context.Context) {}
func (s *fakeRootdShell) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
func (s *fakeRootdShell) State() string { return "ready" }

func (s *fakeRootdShell) Request(ctx context.Context, op string, raw json.RawMessage) (*http.Response, error) {
	switch op {
	case "file":
		var params fileParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		switch params.Action {
		case "write":
			data, err := base64.StdEncoding.DecodeString(params.Content)
			if err != nil {
				return nil, err
			}
			s.mu.Lock()
			s.bootstrap = append([]byte(nil), data...)
			s.mu.Unlock()
			return jsonResponse(map[string]any{"path": params.Path}), nil
		case "remove":
			return jsonResponse(map[string]any{"removed": true}), nil
		}
	case "process":
		var params processParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		switch params.Action {
		case "list":
			if params.System {
				return jsonResponse(map[string]any{
					"format": "android-ps",
					"output": "PID USER NAME ARGS\n123 root mira-rootd /data/local/tmp/mira-rootd\n",
				}), nil
			}
		case "start":
			s.mu.Lock()
			bootstrap := append([]byte(nil), s.bootstrap...)
			workerCtx, cancel := context.WithCancel(context.Background())
			s.cancel = cancel
			s.mu.Unlock()
			var boot privilegedworker.Bootstrap
			if err := json.Unmarshal(bootstrap, &boot); err != nil {
				return nil, err
			}
			go func() {
				_ = privilegedworker.Serve(workerCtx, boot, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := json.Marshal(map[string]any{"path": r.URL.Path})
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(body)
				}))
			}()
			return jsonResponse(map[string]any{"processId": "fake-rootdctl", "running": true}), nil
		case "signal":
			s.Stop()
			return jsonResponse(map[string]any{"ok": true}), nil
		}
	}
	return nil, errors.New("unexpected fake shell request")
}

func jsonResponse(value any) *http.Response {
	data, _ := json.Marshal(value)
	recorder := httptest.NewRecorder()
	recorder.Header().Set("Content-Type", "application/json")
	recorder.WriteHeader(http.StatusOK)
	_, _ = recorder.Write(data)
	return recorder.Result()
}

func TestRootdBackendStartsAndStopsWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	provider := &fakeRootdShell{}
	runtime, err := newCapabilityRuntime(config{AllowedRoots: []string{"/"}})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.close()
	backend, err := newRootdBackend(runtime, provider)
	if err != nil {
		t.Fatal(err)
	}
	backend.Start(ctx)
	defer backend.Stop()
	deadline := time.Now().Add(8 * time.Second)
	for backend.State() != "ready" {
		if time.Now().After(deadline) {
			t.Fatalf("root worker did not become ready: %s", backend.State())
		}
		time.Sleep(20 * time.Millisecond)
	}
	response, err := backend.Request(ctx, "file", json.RawMessage(`{"action":"roots"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body bytes.Buffer
	if _, err := body.ReadFrom(response.Body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body.String(), `"/file"`) {
		t.Fatalf("worker did not receive request: %s", body.String())
	}
	backend.Stop()
}
