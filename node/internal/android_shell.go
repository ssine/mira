package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/ssine/mira/node/internal/resourcewire"
)

// Only Android creates a backend. Tests exercise the same capability and
// preview boundaries with a private in-process worker.
type shellBackend interface {
	Start(context.Context)
	Stop()
	State() string
	Request(context.Context, string, json.RawMessage) (*http.Response, error)
}

const shellFrameLimit = 16 << 20

func (r *capabilityRuntime) shellCall(ctx context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
	return shellCallBackend(ctx, r.capabilityBackend(), op, raw)
}

func (r *capabilityRuntime) providerCall(ctx context.Context, op string, value any) (json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return shellCallBackend(ctx, r.shell, op, raw)
}

func shellCallBackend(ctx context.Context, backend shellBackend, op string, raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) > shellFrameLimit {
		return nil, errors.New("shell request too large")
	}
	if backend == nil {
		return nil, errors.New("Android shell is not ready")
	}
	res, err := backend.Request(ctx, op, raw)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, shellFrameLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > shellFrameLimit {
		return nil, errors.New("shell response too large")
	}
	if res.StatusCode != http.StatusOK {
		return nil, errors.New(strings.TrimSpace(string(data)))
	}
	if !json.Valid(data) {
		return nil, errors.New("invalid shell response")
	}
	return json.RawMessage(data), nil
}

func (r *capabilityRuntime) shellContent(ctx context.Context, w http.ResponseWriter, p resourcewire.Request) error {
	return shellContentBackend(ctx, r.capabilityBackend(), w, p)
}

func shellContentBackend(ctx context.Context, backend shellBackend, w http.ResponseWriter, p resourcewire.Request) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if backend == nil {
		return errors.New("Android shell is not ready")
	}
	res, err := backend.Request(ctx, "content", raw)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	for key, v := range res.Header {
		w.Header()[key] = v
	}
	if n := w.Header().Get("X-Mira-Content-Length"); n != "" {
		w.Header().Del("X-Mira-Content-Length")
		w.Header().Set("Content-Length", n)
	}
	w.WriteHeader(res.StatusCode)
	_, err = io.Copy(w, res.Body)
	return err
}

func (r *capabilityRuntime) capabilityBackend() shellBackend {
	if r.rootd != nil {
		return r.rootd
	}
	return r.shell
}

type shellHandler struct {
	runtime *capabilityRuntime
	mu      sync.Mutex
	closed  bool
}

func (h *shellHandler) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.NotFound(w, req)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, req.Body, shellFrameLimit))
	if err != nil || !json.Valid(data) {
		http.Error(w, "invalid shell request", 400)
		return
	}
	op := strings.TrimPrefix(req.URL.Path, "/")
	switch op {
	case "content":
		var p resourcewire.Request
		if json.Unmarshal(data, &p) != nil || p.ExecutionContext != "" || p.UserSessionID != nil {
			http.Error(w, "invalid shell preview", 400)
			return
		}
		p.CacheIdentity = "shell"
		p.CacheDirectory = os.TempDir()
		wrapped := &shellContentWriter{ResponseWriter: w}
		if err := h.runtime.serveFileContent(req.Context(), wrapped, p); err != nil {
			if wrapped.started {
				panic(http.ErrAbortHandler)
			}
			status := 400
			if os.IsNotExist(err) {
				status = 404
			} else if os.IsPermission(err) {
				status = 403
			}
			http.Error(w, err.Error(), status)
		}
		return
	case "screen", "process", "file":
		// No registration, account, SSH, Android bridge or control-plane RPC.
	default:
		http.NotFound(w, req)
		return
	}
	result, err := h.execute(req.Context(), op, data)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	reply, err := json.Marshal(result)
	if err != nil || len(reply) > shellFrameLimit {
		http.Error(w, "invalid or oversized shell result", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(reply)
}

func (h *shellHandler) execute(ctx context.Context, op string, data json.RawMessage) (any, error) {
	if op == "process" {
		// Serialize slot allocation and fence new starts during shutdown.
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.closed || ctx.Err() != nil {
			return nil, errors.New("shell stopped")
		}
	}
	return h.runtime.execute(ctx, op, data)
}

type shellContentWriter struct {
	http.ResponseWriter
	started bool
}

func (w *shellContentWriter) WriteHeader(status int) {
	// The enclosing worker RPC is POST. A HEAD preview has a content length
	// but no body. Carry its size as metadata, not an HTTP/2 body obligation.
	if n := w.Header().Get("Content-Length"); n != "" {
		w.Header().Set("X-Mira-Content-Length", n)
		w.Header().Del("Content-Length")
	}
	w.started = true
	w.ResponseWriter.WriteHeader(status)
}
func (w *shellContentWriter) Write(data []byte) (int, error) {
	if !w.started {
		w.WriteHeader(200)
	}
	return w.ResponseWriter.Write(data)
}
