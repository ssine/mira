package resourcewire

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ssine/mira/node/internal/transport"
)

const (
	TransferProtocol = "mira-file-transfer-v1"
	MaxOperation     = 4 << 20
	MaxHeader        = 256 << 10
)

// Transfer carries one bounded file call or result. Content is always binary.
// A progress message reports transport activity only, never a committed write.
type Transfer struct {
	Params    map[string]any `json:"params,omitempty"`
	Result    map[string]any `json:"result,omitempty"`
	TimeoutMS int64          `json:"timeoutMs,omitempty"`
	Error     string         `json:"error,omitempty"`
	Code      string         `json:"code,omitempty"`
	Status    int            `json:"status,omitempty"`
	Size      int            `json:"size,omitempty"`
	Progress  int            `json:"progress,omitempty"`
	Data      []byte         `json:"-"`
}

// A Wire has a single owner. TCP controls bytes in flight, and the application
// waits for one result per operation, never for an acknowledgement per frame.
type Wire struct {
	Conn    transport.Conn
	Timeout time.Duration
	// Activity is synchronous so backpressure propagates through the relay.
	Activity func(int) error
	batch    int
}

func (w *Wire) header(m Transfer) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(b) > MaxHeader {
		return fmt.Errorf("file metadata too large")
	}
	if err = w.Conn.SetWriteDeadline(time.Now().Add(w.Timeout)); err != nil {
		return err
	}
	return w.Conn.WriteMessage(websocket.TextMessage, b)
}

func (w *Wire) Report(sequence int) error { return w.header(Transfer{Progress: sequence}) }

func (w *Wire) Send(m Transfer) error {
	m.Size = len(m.Data)
	if m.Size > MaxOperation {
		return fmt.Errorf("file operation exceeds 4 MiB")
	}
	if err := w.header(m); err != nil {
		return err
	}
	if w.batch == 0 {
		w.batch = 4 * FrameBytes
	}
	for pos := 0; pos < m.Size; {
		if err := w.Conn.SetWriteDeadline(time.Now().Add(w.Timeout)); err != nil {
			return err
		}
		start := time.Now()
		end := min(pos+FrameBytes, m.Size)
		if batch, ok := w.Conn.(interface{ WriteBinaryBatch([]byte, int) error }); ok {
			end = min(pos+w.batch, m.Size)
			if err := batch.WriteBinaryBatch(m.Data[pos:end], FrameBytes); err != nil {
				return err
			}
			// Bound the duration of a single HTTPS request on slow links.
			if elapsed := time.Since(start); elapsed > w.Timeout/8 {
				w.batch = max(FrameBytes, w.batch/2)
			} else if elapsed < time.Second && end-pos == w.batch {
				w.batch = min(1<<20, 2*w.batch)
			}
		} else if err := w.Conn.WriteMessage(websocket.BinaryMessage, m.Data[pos:end]); err != nil {
			return err
		}
		pos = end
		if w.Activity != nil {
			if err := w.Activity(pos); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *Wire) read() (int, []byte, error) {
	var deadline time.Time
	if w.Timeout > 0 {
		deadline = time.Now().Add(w.Timeout)
	}
	if err := w.Conn.SetReadDeadline(deadline); err != nil {
		return 0, nil, err
	}
	return w.Conn.ReadMessage()
}

// Receive accepts strictly increasing progress only while awaiting a result.
func (w *Wire) Receive(response bool) (Transfer, error) {
	m, err := w.ReceiveHeader(response)
	if err != nil {
		return Transfer{}, err
	}
	return w.ReceiveData(m)
}

// ReceiveHeader may be used for one header of lookahead to detect a caller
// disconnect while a remote write is in progress. It never reads file data.
func (w *Wire) ReceiveHeader(response bool) (Transfer, error) {
	var m Transfer
	last := 0
	for {
		kind, b, err := w.read()
		if err != nil {
			return Transfer{}, err
		}
		m = Transfer{}
		if kind != websocket.TextMessage || len(b) > MaxHeader || json.Unmarshal(b, &m) != nil || m.Size < 0 || m.Size > MaxOperation {
			return Transfer{}, fmt.Errorf("invalid file header")
		}
		if m.Progress == 0 {
			break
		}
		if !response || m.Size != 0 || m.Progress <= last || m.Progress > MaxOperation {
			return Transfer{}, fmt.Errorf("invalid file progress")
		}
		last = m.Progress
		if w.Activity != nil {
			if err = w.Activity(last); err != nil {
				return Transfer{}, err
			}
		}
	}
	if response {
		if m.Result == nil && m.Error == "" {
			return Transfer{}, fmt.Errorf("missing file result")
		}
	} else if m.Params == nil || (m.Params["action"] != "read" && m.Params["action"] != "write") || m.Params["content"] != nil || m.Params["action"] == "read" && m.Size != 0 {
		return Transfer{}, fmt.Errorf("invalid file request")
	}
	if !response {
		w.Timeout = time.Duration(max(100, min(120000, m.TimeoutMS))) * time.Millisecond
	}
	return m, nil
}

func (w *Wire) ReceiveData(m Transfer) (Transfer, error) {
	if m.Size < 0 || m.Size > MaxOperation {
		return Transfer{}, fmt.Errorf("invalid file size")
	}
	m.Data = make([]byte, m.Size)
	for pos := 0; pos < m.Size; {
		if err := w.Conn.SetReadDeadline(time.Now().Add(w.Timeout)); err != nil {
			return Transfer{}, err
		}
		kind, r, err := w.Conn.NextReader()
		if err != nil {
			return Transfer{}, err
		}
		if kind != websocket.BinaryMessage {
			return Transfer{}, fmt.Errorf("missing binary file frame")
		}
		// Read directly into the bounded operation buffer. Each frame is exactly
		// FrameBytes except the final remainder. Reject truncation and trailing data.
		end := min(pos+FrameBytes, m.Size)
		if _, err = io.ReadFull(r, m.Data[pos:end]); err != nil {
			return Transfer{}, err
		}
		var extra [1]byte
		if n, err := r.Read(extra[:]); n != 0 || err != io.EOF {
			return Transfer{}, fmt.Errorf("invalid binary file frame")
		}
		pos = end
		if w.Activity != nil {
			if err = w.Activity(pos); err != nil {
				return Transfer{}, err
			}
		}
	}
	return m, nil
}
