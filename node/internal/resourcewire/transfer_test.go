package resourcewire

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ssine/mira/node/internal/transport"
)

// An in-memory connection records deadline renewals without sleeping.
type wireFixture struct {
	transport.Conn
	headers  []Transfer
	frames   [][]byte
	renewals int
}

func (f *wireFixture) SetReadDeadline(time.Time) error { f.renewals++; return nil }
func (f *wireFixture) ReadMessage() (int, []byte, error) {
	if len(f.headers) == 0 {
		return 0, nil, io.EOF
	}
	b, err := json.Marshal(f.headers[0])
	f.headers = f.headers[1:]
	return websocket.TextMessage, b, err
}
func (f *wireFixture) NextReader() (int, io.Reader, error) {
	if len(f.frames) == 0 {
		return 0, nil, io.EOF
	}
	b := f.frames[0]
	f.frames = f.frames[1:]
	return websocket.BinaryMessage, bytes.NewReader(b), nil
}

func TestWireProgressAndFrameValidation(t *testing.T) {
	reply := Transfer{Result: map[string]any{"eof": true}, Size: FrameBytes + 1}
	frame := make([]byte, FrameBytes)
	f := &wireFixture{headers: []Transfer{{Progress: 1}, {Progress: 2}, reply}, frames: [][]byte{frame, {42}}}
	w := Wire{Conn: f, Timeout: time.Second}
	got, err := w.Receive(true)
	if err != nil || f.renewals != 5 || got.Data[FrameBytes] != 42 {
		t.Fatal("missing deadline renewal or corrupt data", err)
	}
	for _, bad := range []*wireFixture{
		{headers: []Transfer{{Progress: 1}, {Progress: 1}, reply}, frames: [][]byte{frame, {42}}},
		{headers: []Transfer{{Size: MaxOperation + 1, Result: reply.Result}}},
		{headers: []Transfer{reply}, frames: [][]byte{frame}},
		{headers: []Transfer{reply}, frames: [][]byte{frame, {42, 43}}},
		{headers: []Transfer{reply}, frames: [][]byte{frame[:1], frame}},
	} {
		w.Conn = bad
		if _, err := w.Receive(true); err == nil {
			t.Fatal("accepted invalid transfer")
		}
	}
}

func TestWireOnlyFileOperations(t *testing.T) {
	for _, m := range []Transfer{
		{Params: map[string]any{"action": "remove"}},
		{Params: map[string]any{"action": "write", "content": "inline"}},
		{Params: map[string]any{"action": "read"}, Size: 1},
		{Progress: 1},
	} {
		w := Wire{Conn: &wireFixture{headers: []Transfer{m}, frames: [][]byte{{42}}}, Timeout: time.Second}
		if _, err := w.Receive(false); err == nil {
			t.Fatal("accepted invalid request")
		}
	}
}
