package clauderuntime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func emptyResponse(code int) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(""))}
}

func TestWorkerStorageOutageAndDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, code := range []int{400, 401, 403, 404, 409, 413, 422, 501} {
			calls := 0
			store := workerStorage{ctx: context.Background(), request: func(*http.Request) (*http.Response, error) {
				calls++
				return emptyResponse(code), nil
			}}
			if err := store.post("/events", nil); err == nil || calls != 1 {
				t.Fatalf("HTTP %d: %d attempts, %v", code, calls, err)
			}
		}
		begin := time.Now()
		var times []time.Time
		store := workerStorage{ctx: context.Background(), request: func(r *http.Request) (*http.Response, error) {
			times = append(times, time.Now())
			end, _ := r.Context().Deadline()
			if end != begin.Add(45*time.Second) {
				t.Fatal("retry reset the write deadline")
			}
			if time.Since(begin) >= 12*time.Second {
				return emptyResponse(200), nil
			}
			codes := []int{408, 429, 500, 502, 503, 504}
			return emptyResponse(codes[(len(times)-1)%len(codes)]), nil
		}}
		if err := store.post("/events", nil); err != nil || len(times) < 7 {
			t.Fatalf("outage: %v %v", times, err)
		}
		for i := 1; i < len(times); i++ {
			if times[i].Sub(times[i-1]) > 2*time.Second {
				t.Fatal("excessive backoff")
			}
		}
		for _, hang := range []bool{true, false} {
			calls := 0
			store.request = func(r *http.Request) (*http.Response, error) {
				calls++
				if hang {
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
				return emptyResponse(503), nil
			}
			begin = time.Now()
			if err := store.post("/events", nil); !errors.Is(err, context.DeadlineExceeded) || time.Since(begin) != 45*time.Second || (hang && calls != 1) {
				t.Fatalf("hung=%t calls=%d: %v", hang, calls, err)
			}
		}
	})
}

func TestWorkerBatchesOrderAndHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		writer := newWorkerStorage(context.Background(), &workerChannel{}, map[string]any{"eventBatchV1": true})
		defer writer.Close()
		gate := make(chan struct{})
		var bodies []string
		var mu sync.Mutex
		snapshot := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(bodies) }
		writer.request = func(r *http.Request) (*http.Response, error) {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			bodies = append(bodies, string(b))
			count := len(bodies)
			mu.Unlock()
			switch count {
			case 1:
				<-gate
			case 2:
				return nil, io.ErrUnexpectedEOF
			}
			return emptyResponse(200), nil
		}
		first := make(chan error, 1)
		go func() { first <- writer.Event(map[string]string{"type": "mira_user"}, "") }()
		synctest.Wait()
		for _, event := range []string{`{"type":"stream_event"}`, `{"type":"system","subtype":"thinking_tokens"}`, `{"type":"assistant"}`} {
			if err := writer.Emit(json.RawMessage(event)); err != nil {
				t.Fatal(err)
			}
		}
		close(gate)
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		if err := writer.Flush(); err != nil {
			t.Fatal(err)
		}
		got := snapshot()
		if len(got) != 3 || got[1] != got[2] {
			t.Fatalf("lost response changed event batch: %v", got)
		}
		var batch struct{ Items []workerEnvelope }
		if err := json.Unmarshal([]byte(got[2]), &batch); err != nil || len(batch.Items) != 3 {
			t.Fatal("invalid ordered event batch", err)
		}
		var types []string
		for i, item := range batch.Items {
			var kind struct{ Type string }
			_ = json.Unmarshal(item.Payload, &kind)
			types = append(types, kind.Type)
			if item.Ephemeral != (i < 2) || (item.EventID == "") != (i < 2) {
				t.Fatal(item)
			}
		}
		if !slices.Equal(types, []string{"stream_event", "system", "assistant"}) {
			t.Fatal(types)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		got = snapshot()
		if got[len(got)-1] != `{"items":[]}` {
			t.Fatalf("missing liveness heartbeat: %v", got)
		}
	})
}

func TestLegacyWorkerEventsKeepDeltasDurable(t *testing.T) {
	store := newWorkerStorage(context.Background(), &workerChannel{}, map[string]any{})
	defer store.Close()
	var raw []byte
	store.request = func(r *http.Request) (*http.Response, error) {
		var err error
		raw, err = io.ReadAll(r.Body)
		return emptyResponse(200), err
	}
	if err := store.Emit(json.RawMessage(`{"type":"stream_event"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	var event workerEnvelope
	if err := json.Unmarshal(raw, &event); err != nil || event.EventID == "" || event.Ephemeral || string(event.Payload) != `{"type":"stream_event"}` {
		t.Fatal(string(raw), err)
	}
}
