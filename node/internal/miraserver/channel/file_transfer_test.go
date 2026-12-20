package channel

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ssine/mira/node/internal/resourcewire"
)

// Hold the target after the first binary frame. A command and cancellation
// must both make progress without waiting for that socket's write deadline.
func TestTransferBackpressureAndCancellation(t *testing.T) {
	ch := newTestChannel(t)
	srv := httptest.NewServer(ch)
	defer srv.Close()
	defer ch.Close()
	ctrl := dial(t, srv.URL, "/v1/nodes/"+testNodeA+"/connect", "mira-node-v1", "token-a")
	defer ctrl.Close()
	waitConnected(t, ch, testNodeA)
	epoch := ch.NodeConnectionEpoch(testNodeA).(*socket)
	ch.observeControl(testNodeA, epoch, map[string]any{"type": "hello", "sessionId": testNodeA, "fileTransferV1": true})
	src := dial(t, srv.URL, "/v1/nodes/"+testNodeA+"/file-transfer", resourcewire.TransferProtocol, "token-b")
	defer src.Close()
	wire := resourcewire.Wire{Conn: src, Timeout: 5 * time.Second}
	if err := wire.Send(resourcewire.Transfer{Params: map[string]any{"action": "write", "path": "/test.bin"}, TimeoutMS: 30000, Data: make([]byte, resourcewire.MaxOperation)}); err != nil {
		t.Fatal(err)
	}
	next := func(kind string) map[string]any {
		t.Helper()
		ctrl.SetReadDeadline(time.Now().Add(3 * time.Second))
		var msg map[string]any
		if err := ctrl.ReadJSON(&msg); err != nil || msg["type"] != kind {
			t.Fatalf("want %s, got %v (%v)", kind, msg["type"], err)
		}
		return msg
	}
	open := next("file.transfer")
	if open["params"] != nil {
		t.Fatal("file payload on control link")
	}
	id := open["sessionId"].(string)
	target := dial(t, srv.URL, "/v1/file-streams/"+id, resourcewire.TransferProtocol, "token-a")
	defer target.Close()
	target.SetReadDeadline(time.Now().Add(3 * time.Second))
	var header resourcewire.Transfer
	if err := target.ReadJSON(&header); err != nil || header.Size != resourcewire.MaxOperation {
		t.Fatal("missing file metadata", err)
	}
	if kind, data, err := target.ReadMessage(); err != nil || kind != websocket.BinaryMessage || len(data) != resourcewire.FrameBytes {
		t.Fatal("invalid first frame", err)
	}
	finished := make(chan error, 1)
	go func() {
		_, err := ch.Invoke(context.Background(), testNodeA, "process", map[string]any{"action": "count"}, time.Second)
		finished <- err
	}()
	cmd := next("request")
	if cmd["capability"] != "process" {
		t.Fatal("expected control request")
	}
	if err := ctrl.WriteJSON(map[string]any{"type": "response", "requestId": cmd["requestId"], "ok": true}); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	src.Close()
	if next("file.close")["sessionId"] != id || !ch.IsConnected(testNodeA) {
		t.Fatal("wrong link closed")
	}
}
