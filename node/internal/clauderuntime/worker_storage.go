package clauderuntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/http2"
)

// One private inherited connection carries control and all the per-turn
// storage streams. The account's proxy and credentials never enter this path.
type workerChannel struct {
	Commands io.ReadCloser
	Ack      io.WriteCloser
	conn     *http2.ClientConn
}

func openWorkerChannel(ctx context.Context, in, out *os.File) (*workerChannel, error) {
	transport := &http2.Transport{}
	conn, err := transport.NewClientConn(turnConn{in: in, out: out})
	if err != nil {
		return nil, err
	}
	input, ack := io.Pipe()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://mira-node/control", input)
	if err == nil {
		var resp *http.Response
		resp, err = conn.RoundTrip(req)
		if err == nil {
			if resp.StatusCode == http.StatusOK {
				return &workerChannel{Commands: resp.Body, Ack: ack, conn: conn}, nil
			}
			resp.Body.Close()
			err = fmt.Errorf("Claude control stream HTTP %d", resp.StatusCode)
		}
	}
	ack.Close()
	conn.Close()
	return nil, err
}

func (c *workerChannel) Close() error {
	return errors.Join(c.Ack.Close(), c.Commands.Close(), c.conn.Close())
}

type workerStorage struct {
	ctx                                         context.Context
	cancel                                      context.CancelFunc
	request                                     func(*http.Request) (*http.Response, error)
	endpoint, sessionID, cacheRoot, cacheConfig string
	batched                                     bool
	mu                                          sync.Mutex
	cond                                        *sync.Cond
	queue                                       []workerEvent
	queuedBytes                                 int
	failure                                     error
	closed                                      bool
	wake                                        chan struct{}
	done                                        chan struct{}
}

type workerEvent struct {
	wire json.RawMessage
	ack  chan error
}

func newWorkerStorage(ctx context.Context, channel *workerChannel, spec map[string]any) *workerStorage {
	ctx, cancel := context.WithCancel(ctx)
	s := &workerStorage{ctx: ctx, cancel: cancel, request: channel.conn.RoundTrip, wake: make(chan struct{}, 1), done: make(chan struct{})}
	s.endpoint, _ = spec["endpoint"].(string)
	s.sessionID, _ = spec["sessionId"].(string)
	s.batched, _ = spec["eventBatchV1"].(bool)
	if cache, ok := spec["cache"].(map[string]any); ok {
		s.cacheRoot, _ = cache["root"].(string)
		s.cacheConfig, _ = cache["config"].(string)
	}
	s.cond = sync.NewCond(&s.mu)
	go s.runEvents()
	return s
}

func (s *workerStorage) get(path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, "http://mira-node"+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.request(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, fmt.Errorf("Claude storage read HTTP %d", resp.StatusCode)
	}
	return resp, nil
}

// The operation ID and frozen bytes belong to the caller. Lost acknowledgements
// resend precisely the same operation and never rerun a tool or sample a model.
func (s *workerStorage) post(path string, body []byte) error {
	ctx, cancel := context.WithTimeout(s.ctx, 45*time.Second)
	defer cancel()
	delay := 250 * time.Millisecond
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://mira-node"+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		resp, err := s.request(req)
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
			err = fmt.Errorf("Claude storage write HTTP %d", resp.StatusCode)
			switch resp.StatusCode {
			case 408, 429, 500, 502, 503, 504:
			default:
				return err
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %v", ctx.Err(), err)
		case <-time.After(delay):
		}
		delay = min(2*time.Second, delay*2)
	}
}

func (s *workerStorage) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *workerStorage) enqueue(raw json.RawMessage, wait bool) error {
	item := workerEvent{wire: raw}
	if wait {
		item.ack = make(chan error, 1)
	}
	s.mu.Lock()
	for !s.closed && s.queuedBytes > 0 && (s.queuedBytes+len(raw) > 4<<20 || len(s.queue) >= 4096) {
		s.cond.Wait()
	}
	if s.closed || !wait && s.failure != nil {
		err := s.failure
		s.mu.Unlock()
		if err == nil {
			err = errors.New("Claude event stream closed")
		}
		return err
	}
	s.queue = append(s.queue, item)
	s.queuedBytes += len(raw)
	s.mu.Unlock()
	s.signal()
	if wait {
		return <-item.ack
	}
	return nil
}

type workerEnvelope struct {
	EventID   string          `json:"eventId,omitempty"`
	Payload   json.RawMessage `json:"payload"`
	Ephemeral bool            `json:"ephemeral,omitempty"`
}

func (s *workerStorage) Event(payload any, eventID string) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if eventID == "" {
		var question struct{ Type, QuestionID string }
		_ = json.Unmarshal(raw, &question)
		if question.Type == "mira_question" {
			eventID = question.QuestionID
		}
		if eventID == "" {
			eventID = uuid.NewString()
		}
	}
	body, err := json.Marshal(workerEnvelope{EventID: eventID, Payload: raw})
	if err != nil {
		return err
	}
	return s.enqueue(body, true)
}

func (s *workerStorage) Emit(payload json.RawMessage) error {
	var kind struct{ Type, Subtype string }
	if err := json.Unmarshal(payload, &kind); err != nil {
		return err
	}
	env := workerEnvelope{Payload: payload}
	if s.batched && (kind.Type == "stream_event" || kind.Type == "system" && kind.Subtype == "thinking_tokens") {
		env.Ephemeral = true
	} else {
		env.EventID = uuid.NewString()
	}
	body, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return s.enqueue(body, false)
}

func (s *workerStorage) Flush() error { return s.enqueue(nil, true) }

func (s *workerStorage) Close() {
	s.mu.Lock()
	s.closed = true
	s.cond.Broadcast()
	s.mu.Unlock()
	s.signal()
	<-s.done
	s.cancel()
}

func (s *workerStorage) runEvents() {
	defer close(s.done)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		s.mu.Lock()
		if len(s.queue) == 0 {
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return
			}
			select {
			case <-s.wake:
				continue
			case <-timer.C:
				if s.batched {
					_ = s.post("/events", []byte(`{"items":[]}`))
				}
				timer.Reset(5 * time.Second)
				continue
			}
		}
		n, size := 0, 0
		for _, it := range s.queue {
			if n > 0 && (!s.batched || size+len(it.wire) > 2<<20) {
				break
			}
			size += len(it.wire)
			n++
		}
		items := s.queue[:n:n]
		s.queue = s.queue[n:]
		s.queuedBytes -= size
		s.cond.Broadcast()
		prior := s.failure
		s.mu.Unlock()
		var err error
		var batch bytes.Buffer
		if s.batched {
			batch.WriteString(`{"items":[`)
		}
		count := 0
		for _, it := range items {
			if len(it.wire) == 0 {
				continue
			}
			if count > 0 {
				batch.WriteByte(',')
			}
			batch.Write(it.wire)
			count++
		}
		if s.batched {
			batch.WriteString("]}")
		}
		if count > 0 {
			err = s.post("/events", batch.Bytes())
		}
		if err != nil {
			s.mu.Lock()
			if s.failure == nil {
				s.failure = err
			}
			s.cond.Broadcast()
			s.mu.Unlock()
		}
		for _, it := range items {
			if it.ack != nil {
				if len(it.wire) == 0 && prior != nil {
					it.ack <- prior
				} else {
					it.ack <- err
				}
			}
		}
		clear(items)
		timer.Reset(5 * time.Second)
	}
}
