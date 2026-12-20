package channel

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"
)

// A failed write must retire the current socket even if its reader is
// permanently blocked. Do not let stale cleanup touch the replacement.
func TestControlWriteFailureAndReplacement(t *testing.T) {
	ch := newTestChannel(t)
	server := httptest.NewServer(ch)
	defer server.Close()
	defer ch.Close()
	conn := dial(t, server.URL, "/v1/nodes/"+testNodeA+"/connect", "mira-node-v1", "token-a")
	defer conn.Close()
	waitConnected(t, ch, testNodeA)
	old := ch.NodeConnectionEpoch(testNodeA).(*socket)
	// Inject a write error while the real socket reader is still healthy.
	old.writeMu.Lock()
	old.internalWrite = func([]byte) error { return errors.New("injected write timeout") }
	old.writeMu.Unlock()
	pending := make(chan invocationResult, 1)
	ch.mu.Lock()
	ch.pending["test"] = pendingCall{nodeID: testNodeA, done: pending}
	ch.mu.Unlock()
	if ch.SendToNode(testNodeA, map[string]string{"type": "request"}) == nil || ch.IsConnected(testNodeA) {
		t.Fatal("failed writer retained")
	}
	select {
	case result := <-pending:
		if result.err == nil {
			t.Fatal("unexpected success")
		}
	case <-time.After(time.Second):
		t.Fatal("pending call leaked")
	}
	replacement := dial(t, server.URL, "/v1/nodes/"+testNodeA+"/connect", "mira-node-v1", "token-a")
	defer replacement.Close()
	waitConnected(t, ch, testNodeA)
	ch.detach(testNodeA, old, "late_failure")
	if !ch.IsConnected(testNodeA) {
		t.Fatal("replacement lost")
	}
	view := ch.LinkStatus(testNodeA, true)
	if view["lastDisconnect"] != "write_failed" || view["reconnects"] != 1 {
		t.Fatal(view)
	}
}

func TestControlHeartbeatAndSilentPeer(t *testing.T) {
	ch := newTestChannel(t)
	server := httptest.NewServer(ch)
	defer server.Close()
	defer ch.Close()
	c := dial(t, server.URL, "/v1/nodes/"+testNodeA+"/connect", "mira-node-v1", "token-a")
	defer c.Close()
	waitConnected(t, ch, testNodeA)
	if err := c.WriteJSON(map[string]any{"type": "hello", "sessionId": testNodeB, "fileTransferV1": true}); err != nil {
		t.Fatal(err)
	}
	wait := func(test func() bool) {
		t.Helper()
		until := time.Now().Add(2 * time.Second)
		for !test() {
			if time.Now().After(until) {
				t.Fatal("condition not met")
			}
			time.Sleep(time.Millisecond)
		}
	}
	wait(func() bool { return ch.FileTransferAvailable(testNodeA) })
	if ch.CheckControl(testNodeA, testNodeA, false, 0) || !ch.CheckControl(testNodeA, testNodeB, false, 1) {
		t.Fatal("session mismatch")
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	var ping map[string]any
	if c.ReadJSON(&ping) != nil || ping["type"] != "control.ping" {
		t.Fatal("expected probe")
	}
	if err := c.WriteJSON(map[string]any{"type": "control.pong", "requestId": ping["requestId"]}); err != nil {
		t.Fatal(err)
	}
	s := ch.NodeConnectionEpoch(testNodeA).(*socket)
	wait(func() bool { ch.mu.Lock(); defer ch.mu.Unlock(); return s.health.probe == "" })
	if !ch.CheckControl(testNodeA, testNodeB, true, 2) || c.ReadJSON(&ping) != nil {
		t.Fatal("missing network change probe")
	}
	ch.mu.Lock()
	s.health.timer.Reset(20 * time.Millisecond)
	ch.mu.Unlock()
	wait(func() bool { return !ch.IsConnected(testNodeA) })
	if ch.CheckControl(testNodeA, testNodeB, false, 1) || ch.LinkStatus(testNodeA, true)["lastDisconnect"] != "probe_timeout" {
		t.Fatal("expired link still healthy")
	}
}

func TestFileStreamAdmissionAndEpoch(t *testing.T) {
	ch := newTestChannel(t)
	defer ch.Close()
	server := httptest.NewServer(ch)
	defer server.Close()
	c := dial(t, server.URL, "/v1/nodes/"+testNodeA+"/connect", "mira-node-v1", "token-a")
	defer c.Close()
	waitConnected(t, ch, testNodeA)
	s := ch.NodeConnectionEpoch(testNodeA).(*socket)
	ch.observeControl(testNodeA, s, map[string]any{"type": "hello", "sessionId": testNodeB, "fileTransferV1": true})
	var streams []*fileStream
	for i := 0; i < 4; i++ {
		f, err := ch.reserveFileStream(testNodeA, testNodeB, true)
		if err != nil {
			t.Fatal(err)
		}
		streams = append(streams, f)
	}
	if _, err := ch.reserveFileStream(testNodeA, testNodeB, true); errorCode(err) != "resource_busy" {
		t.Fatalf("unexpected admission: %v", err)
	}
	ch.detach(testNodeA, s, "disconnected")
	for _, f := range streams {
		select {
		case <-f.done:
		default:
			t.Fatal("file operation survived control epoch")
		}
	}
}
