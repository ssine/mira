package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ssine/mira/node/internal/privilegedworker"
)

// rootdBackend keeps the app-UID Node in charge of the control connection and
// starts the root capability worker through the already-authenticated ADB shell
// worker. rootd is only the local privilege provider; it never joins Mira as a
// second Node.
type rootdBackend struct {
	provider shellBackend
	image    string
	roots    []string

	mu            sync.Mutex
	cancel        context.CancelFunc
	done          chan struct{}
	session       *privilegedworker.Session
	processID     string
	bootstrapPath string
	state         string
	lastError     string
}

func newRootdBackend(runtime *capabilityRuntime, provider shellBackend) (*rootdBackend, error) {
	if provider == nil {
		return nil, errors.New("rootd mode requires an ADB shell provider")
	}
	image, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &rootdBackend{
		provider: provider,
		image:    image,
		roots:    append([]string(nil), runtime.roots...),
		state:    "waiting_for_rootd",
	}, nil
}

func (b *rootdBackend) Start(ctx context.Context) {
	b.mu.Lock()
	if b.cancel != nil {
		b.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	b.cancel = cancel
	b.done = make(chan struct{})
	done := b.done
	b.mu.Unlock()
	go func() {
		defer close(done)
		b.run(runCtx)
	}()
}

func (b *rootdBackend) Stop() {
	b.mu.Lock()
	cancel, done, session := b.cancel, b.done, b.session
	b.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	if session != nil {
		session.Close()
	}
	<-done
	b.mu.Lock()
	processID, bootstrapPath := b.processID, b.bootstrapPath
	b.cancel = nil
	b.done = nil
	b.session = nil
	b.processID = ""
	b.bootstrapPath = ""
	b.state = "stopped"
	b.mu.Unlock()
	b.stopProcess(processID)
	b.removeBootstrap(bootstrapPath)
}

func (b *rootdBackend) State() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == "" {
		return "waiting_for_rootd"
	}
	return b.state
}

func (b *rootdBackend) LastError() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastError
}

func (b *rootdBackend) Request(ctx context.Context, operation string, data json.RawMessage) (*http.Response, error) {
	b.mu.Lock()
	session, state := b.session, b.state
	b.mu.Unlock()
	if session == nil {
		return nil, fmt.Errorf("root worker unavailable (%s)", state)
	}
	return session.Request(ctx, operation, data)
}

func (b *rootdBackend) run(ctx context.Context) {
	for ctx.Err() == nil {
		if b.provider.State() != "ready" {
			b.setState("waiting_for_rootd", nil)
			if !sleepContext(ctx, time.Second) {
				return
			}
			continue
		}
		running, err := b.rootdRunning(ctx)
		if err != nil || !running {
			b.setState("waiting_for_rootd", nil)
			if !sleepContext(ctx, time.Second) {
				return
			}
			continue
		}
		b.setState("starting_root_worker", nil)
		session, processID, bootstrapPath, err := b.startWorker(ctx)
		if err != nil {
			b.stopProcess(processID)
			b.removeBootstrap(bootstrapPath)
			b.setState("root_worker_unavailable", err)
			if !sleepContext(ctx, 10*time.Second) {
				return
			}
			continue
		}
		b.mu.Lock()
		b.session = session
		b.processID = processID
		b.bootstrapPath = bootstrapPath
		b.state = "ready"
		b.lastError = ""
		b.mu.Unlock()
		b.wait(ctx, session)
		session.Close()
		b.stopProcess(processID)
		b.removeBootstrap(bootstrapPath)
		b.mu.Lock()
		if b.session == session {
			b.session = nil
			b.processID = ""
			b.bootstrapPath = ""
		}
		b.mu.Unlock()
		if ctx.Err() == nil {
			b.setState("waiting_for_rootd", nil)
		}
	}
}

func (b *rootdBackend) startWorker(ctx context.Context) (*privilegedworker.Session, string, string, error) {
	var launchMu sync.Mutex
	var processID, bootstrapPath string
	startCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	session, err := privilegedworker.Start(startCtx, privilegedworker.Bootstrap{
		Roots: append([]string(nil), b.roots...),
	}, func(launchCtx context.Context, boot privilegedworker.Bootstrap) error {
		path := fmt.Sprintf("/data/local/tmp/mira-rootd-bootstrap-%d.json", time.Now().UnixNano())
		payload, err := json.Marshal(boot)
		if err != nil {
			return err
		}
		if err := b.writeBootstrap(launchCtx, path, payload); err != nil {
			return fmt.Errorf("write root worker bootstrap: %w", err)
		}
		view, err := b.startProcess(launchCtx, processParams{
			Action:  "start",
			Command: b.image,
			Args: []string{
				"android-rootd-launch", "--bootstrap-file", path,
			},
			CWD: "/",
		})
		if err != nil {
			b.removeBootstrap(path)
			return fmt.Errorf("start rootd launcher: %w", err)
		}
		id, _ := view["processId"].(string)
		if id == "" {
			b.removeBootstrap(path)
			return errors.New("rootd launcher process id missing")
		}
		launchMu.Lock()
		processID, bootstrapPath = id, path
		launchMu.Unlock()
		return nil
	})
	launchMu.Lock()
	defer launchMu.Unlock()
	return session, processID, bootstrapPath, err
}

func (b *rootdBackend) wait(ctx context.Context, session *privilegedworker.Session) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-session.Lost():
			return
		case <-ticker.C:
			if session.Ping(ctx) != nil {
				return
			}
		}
	}
}

func (b *rootdBackend) rootdRunning(ctx context.Context) (bool, error) {
	raw, err := b.providerCall(ctx, "process", processParams{Action: "list", System: true})
	if err != nil {
		return false, err
	}
	var value struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, err
	}
	for _, line := range strings.Split(value.Output, "\n") {
		for _, field := range strings.Fields(line) {
			if field == "mira-rootd" {
				return true, nil
			}
		}
	}
	return false, nil
}

func (b *rootdBackend) writeBootstrap(ctx context.Context, path string, payload []byte) error {
	overwrite := true
	_, err := b.providerCall(ctx, "file", fileParams{
		Action:    "write",
		Path:      path,
		Content:   base64.StdEncoding.EncodeToString(payload),
		Encoding:  "base64",
		Overwrite: &overwrite,
	})
	return err
}

func (b *rootdBackend) startProcess(ctx context.Context, params processParams) (map[string]any, error) {
	raw, err := b.providerCall(ctx, "process", params)
	if err != nil {
		return nil, err
	}
	var view map[string]any
	if err := json.Unmarshal(raw, &view); err != nil {
		return nil, err
	}
	return view, nil
}

func (b *rootdBackend) stopProcess(processID string) {
	if processID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = b.providerCall(ctx, "process", processParams{
		Action: "signal", ProcessID: processID, Signal: "SIGTERM",
	})
}

func (b *rootdBackend) removeBootstrap(path string) {
	if path == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = b.providerCall(ctx, "file", fileParams{Action: "remove", Path: path})
}

func (b *rootdBackend) providerCall(ctx context.Context, operation string, value any) (json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return shellCallBackend(ctx, b.provider, operation, raw)
}

func (b *rootdBackend) setState(state string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state = state
	if err == nil {
		b.lastError = ""
	} else {
		b.lastError = err.Error()
	}
}
