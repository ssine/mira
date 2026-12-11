package clauderuntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ssine/mira/node/internal/procgroup"
	"golang.org/x/net/http2"
)

// A turn has one private HTTP/2 connection over its inherited standard pipes.
// Flow control and per-stream cancellation apply independently to history reads,
// event writes and the long-lived control stream. There is no network listener.
type turnConn struct{ in, out *os.File }

func (c turnConn) Read(p []byte) (int, error)         { return c.in.Read(p) }
func (c turnConn) Write(p []byte) (int, error)        { return c.out.Write(p) }
func (c turnConn) Close() error                       { return errors.Join(c.in.Close(), c.out.Close()) }
func (c turnConn) LocalAddr() net.Addr                { return &net.UnixAddr{Name: "node", Net: "pipe"} }
func (c turnConn) RemoteAddr() net.Addr               { return &net.UnixAddr{Name: "worker", Net: "pipe"} }
func (c turnConn) SetReadDeadline(t time.Time) error  { return c.in.SetReadDeadline(t) }
func (c turnConn) SetWriteDeadline(t time.Time) error { return c.out.SetWriteDeadline(t) }
func (c turnConn) SetDeadline(t time.Time) error {
	return errors.Join(c.SetReadDeadline(t), c.SetWriteDeadline(t))
}

type turnStore struct {
	endpoint                            *url.URL
	credential, session, turn, revision string
	start                               []byte
	control                             *io.PipeReader
	acks                                *ackReader
	opened                              atomic.Bool
	ready                               chan struct{}
}

func newTurnStore(params map[string]any, acks *ackReader) (*turnStore, error) {
	raw, _ := params["endpoint"].(string)
	base, err := url.Parse(raw)
	credential, _ := params["credential"].(string)
	session, _ := params["sessionId"].(string)
	turn, _ := params["turnId"].(string)
	revision := fmt.Sprint(params["revision"])
	rev, revErr := strconv.ParseInt(revision, 10, 64)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") ||
		base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, errors.New("invalid Claude storage endpoint")
	}
	if credential == "" || !accountIDPattern.MatchString(session) || !accountIDPattern.MatchString(turn) ||
		revErr != nil || rev < 1 {
		return nil, errors.New("invalid Claude turn storage binding")
	}
	body, err := workerCommand(params)
	if err != nil {
		return nil, err
	}
	return &turnStore{endpoint: base, credential: credential, session: session, turn: turn, revision: revision, start: body, ready: make(chan struct{}), acks: acks}, nil
}

// Every control message may carry the Node credential added by its dispatcher.
func workerCommand(params map[string]any) ([]byte, error) {
	command := maps.Clone(params)
	delete(command, "credential")
	body, err := json.Marshal(command)
	if err != nil {
		return nil, err
	}
	return append(body, '\n'), nil
}

// startTurnWorker releases the startup specification only after the process is
// admitted to its job/group. The Node alone owns the Server credential.
func startTurnWorker(cmd *exec.Cmd, p *process, params map[string]any) (func(), error) {
	store, err := newTurnStore(params, &p.acks)
	if err != nil {
		return nil, err
	}
	childIn, parentOut, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer childIn.Close()
	parentIn, childOut, err := os.Pipe()
	if err != nil {
		parentOut.Close()
		return nil, err
	}
	defer childOut.Close()
	wire := turnConn{in: parentIn, out: parentOut}
	cmd.Stdin, cmd.Stdout = childIn, childOut
	if err = cmd.Start(); err != nil {
		wire.Close()
		return nil, err
	}
	stop, err := procgroup.Guard(cmd)
	if err != nil {
		wire.Close()
		procgroup.Kill(cmd)
		_ = cmd.Wait()
		return nil, err
	}
	p.stop = sync.OnceValue(stop)
	control, input := io.Pipe()
	store.control, p.input = control, input
	ctx, cancel := context.WithCancel(context.Background())
	// Do not retain a live turn forever if a broken worker never reads its start.
	go func() {
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		select {
		case <-store.ready:
		case <-ctx.Done():
		case <-timer.C:
			p.stop()
		}
	}()
	go func() {
		server := http2.Server{MaxConcurrentStreams: 16}
		server.ServeConn(wire, &http2.ServeConnOpts{Context: ctx, Handler: store, BaseConfig: &http.Server{MaxHeaderBytes: 32 << 10}})
		_ = control.Close()
	}()
	return func() { cancel(); _ = control.Close(); _ = input.Close(); _ = wire.Close() }, nil
}

type flushedControl struct{ w http.ResponseWriter }

func (output flushedControl) Write(data []byte) (int, error) {
	n, err := output.w.Write(data)
	if err == nil {
		err = http.NewResponseController(output.w).Flush()
	}
	return n, err
}

func (s *turnStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()
	if path == "/control" && r.Method == http.MethodPost {
		if !s.opened.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		defer s.control.Close()
		stop := context.AfterFunc(r.Context(), func() { _ = s.control.Close() })
		defer stop()
		go func() { _, _ = io.Copy(s.acks, r.Body) }()
		output := flushedControl{w}
		if _, err := output.Write(s.start); err == nil {
			close(s.ready)
			_, _ = io.Copy(output, s.control)
		}
		return
	}
	switch path {
	case "/events":
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
	case "/subkeys":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
	case "/entries":
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	target := *s.endpoint
	target.Path = "/v1/claude/sessions/" + s.session + path
	target.RawPath = ""
	target.RawQuery = r.URL.RawQuery
	var body io.Reader
	if r.Method == http.MethodPost {
		body = r.Body
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	req.Header.Set("Authorization", "Bearer "+s.credential)
	req.Header.Set("X-Mira-Claude-Turn", s.turn)
	req.Header.Set("X-Mira-Claude-Revision", s.revision)
	if path == "/entries" && r.Method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-ndjson")
	} else {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := turnStoreClient.Do(req)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	for _, key := range []string{"Content-Type", "X-Mira-Claude-Cache-Version", "X-Mira-Claude-Cache-Start", "X-Mira-Claude-Cache-End", "X-Mira-Claude-Cache-Prefix"} {
		if v := response.Header.Get(key); v != "" {
			w.Header().Set(key, v)
		}
	}
	w.WriteHeader(response.StatusCode)
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		if _, err := io.Copy(w, response.Body); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}

var turnStoreClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
