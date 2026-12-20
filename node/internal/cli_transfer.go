package node

import (
	"context"
	"encoding/base64"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ssine/mira/node/internal/resourcewire"
	"github.com/ssine/mira/node/internal/transport"
)

// Negotiate at resolution time. Once an operation is submitted, never switch
// transports or retry it, even if the acknowledgement was lost.
type cliTransfer struct {
	client *cliClient
	node   map[string]any
	wire   resourcewire.Wire
	stop   func() bool
}

func (t *cliTransfer) close() {
	if t.stop != nil {
		t.stop()
		_ = t.wire.Conn.Close()
	}
}

func (t *cliTransfer) call(ctx context.Context, params map[string]any, data []byte) (any, []byte, error) {
	id := selectorValue(t.node, "nodeId")
	if t.node["fileTransferV1"] != true {
		if params["action"] == "write" {
			params["content"] = base64.StdEncoding.EncodeToString(data)
		}
		value, err := t.client.invokeNode(ctx, id, "file", params)
		return value, nil, err
	}
	if t.wire.Conn == nil {
		endpoint, err := serverWebSocketURL(t.client.identity.ServerURL, "/v1/nodes/"+id+"/file-transfer")
		if err != nil {
			return nil, nil, err
		}
		timeout := t.client.options.Timeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		dialer := websocket.Dialer{
			HandshakeTimeout: min(timeout, 15*time.Second),
			ReadBufferSize:   resourcewire.FrameBytes, WriteBufferSize: resourcewire.FrameBytes,
			Subprotocols: []string{resourcewire.TransferProtocol, "auth." + base64.RawURLEncoding.EncodeToString([]byte(t.client.identity.Token))},
		}
		conn, _, err := transport.Dial(ctx, &dialer, endpoint, nil, "")
		if err != nil {
			return nil, nil, err
		}
		t.stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
		conn.SetReadLimit(resourcewire.MaxHeader)
		t.wire = resourcewire.Wire{Conn: conn, Timeout: timeout}
	}
	if err := t.wire.Send(resourcewire.Transfer{Params: params, Data: data, TimeoutMS: t.wire.Timeout.Milliseconds()}); err != nil {
		return nil, nil, err
	}
	reply, err := t.wire.Receive(true)
	if err != nil {
		return nil, nil, err
	}
	if reply.Error != "" {
		return nil, nil, &cliHTTPError{Status: reply.Status, Code: reply.Code, Message: reply.Error}
	}
	return reply.Result, reply.Data, nil
}
