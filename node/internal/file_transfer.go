package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ssine/mira/node/internal/resourcewire"
	"github.com/ssine/mira/node/internal/transport"
)

// Each request is a complete bounded operation. A partial or canceled message
// never reaches the filesystem. Commit acknowledgement follows the actual write.
func (runtime *capabilityRuntime) serveTransfer(ctx context.Context, conn transport.Conn) {
	conn.SetReadLimit(resourcewire.MaxHeader)
	wire := resourcewire.Wire{Conn: conn, Timeout: 2 * time.Minute}
	for {
		last := time.Now()
		wire.Activity = func(n int) error {
			if time.Since(last) < min(time.Second, wire.Timeout/3) {
				return nil
			}
			last = time.Now()
			return wire.Report(n)
		}
		request, err := wire.Receive(false)
		if err != nil || ctx.Err() != nil {
			return
		}
		wire.Activity = nil

		result, err := runtime.transferFile(ctx, request)
		if err != nil {
			result = resourcewire.Transfer{Error: err.Error(), Code: "node_request_failed", Status: 400}
		}
		if wire.Send(result) != nil || err != nil {
			return
		}
		wire.Timeout = 2 * time.Minute
	}
}

func (runtime *capabilityRuntime) transferFile(ctx context.Context, m resourcewire.Transfer) (resourcewire.Transfer, error) {
	var reply resourcewire.Transfer
	raw, err := json.Marshal(m.Params)
	if err != nil {
		return reply, err
	}
	var p fileParams
	if err = json.Unmarshal(raw, &p); err != nil {
		return reply, err
	}
	if p.Action != "read" && p.Action != "write" || len(m.Data) > maxFileBytes {
		return reply, fmt.Errorf("invalid file transfer")
	}
	// Keep the existing Android worker RPC and archive handling, including their
	// execution identity and validation. Base64 stays local to that adapter.
	if runtime.capabilityBackend() != nil || p.Archive {
		m.Params["encoding"] = "base64"
		if p.Action == "write" {
			m.Params["content"] = base64.StdEncoding.EncodeToString(m.Data)
		}
		raw, err = json.Marshal(m.Params)
		if err != nil {
			return reply, err
		}
		result, err := runtime.execute(ctx, "file", raw)
		if err != nil {
			return reply, err
		}
		switch v := result.(type) {
		case json.RawMessage:
			if err = json.Unmarshal(v, &reply.Result); err != nil {
				return reply, err
			}
		case map[string]any:
			reply.Result = v
		}
		if reply.Result == nil {
			return reply, fmt.Errorf("invalid file response")
		}
		if p.Action == "read" {
			content, ok := reply.Result["content"].(string)
			if !ok {
				return reply, fmt.Errorf("missing file content")
			}
			if reply.Data, err = base64.StdEncoding.DecodeString(content); err != nil {
				return reply, err
			}
			delete(reply.Result, "content")
		}
		return reply, nil
	}
	p.binaryTransfer = true
	p.binaryContent = m.Data
	p.operationContext = ctx
	result, err := runtime.fileWithExecutionContext(p)
	if err != nil {
		return reply, err
	}
	reply.Result = result.(map[string]any)
	if p.Action == "read" {
		reply.Data = reply.Result["content"].([]byte)
		delete(reply.Result, "content")
	}
	return reply, nil
}
