package channel

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"time"

	"github.com/ssine/mira/node/internal/miraserver/foundation"
	"github.com/ssine/mira/node/internal/resourcewire"
)

var transferPattern = regexp.MustCompile(`(?i)^/v1/nodes/([0-9a-f-]{36})/file-transfer$`)

// The CLI opens one data connection for a sequence of bounded, audited file
// operations. Only the authenticated target may attach the reverse side.
func (ch *Channel) serveTransfer(w http.ResponseWriter, r *http.Request, id string) {
	token, ok := ProtocolToken(r)
	if !ok || !hasWebSocketProtocol(r, resourcewire.TransferProtocol) {
		http.Error(w, "unauthorized", 401)
		return
	}
	actor, err := ch.auth.AuthenticateNodeToken(r.Context(), token, "cli")
	if err != nil || actor == nil || actor.Kind != "node" || actor.Revoked || !ch.auth.Permits(actor, "trusted") {
		http.Error(w, "forbidden", 403)
		return
	}
	s, err := ch.reserveFileStream(id, actor.NodeID, true)
	if err != nil {
		var typed *Error
		if errors.As(err, &typed) {
			http.Error(w, typed.Code, typed.Status)
		} else {
			http.Error(w, "transfer unavailable", 503)
		}
		return
	}
	source, err := ch.upgradeTransport(w, r, resourcewire.TransferProtocol)
	if err != nil {
		ch.releaseFileStream(s)
		return
	}
	source.SetReadLimit(resourcewire.MaxHeader)
	ch.mu.Lock()
	if ch.fileStreams[s.id] != s {
		ch.mu.Unlock()
		source.Close()
		return
	}
	s.source = source
	ch.mu.Unlock()
	// An HTTPS handshake handler returns immediately, so its request context
	// must not own the lifetime of the authenticated data session.
	go ch.relayFile(s, actor, r.Clone(context.Background()))
	if r.URL.Query().Get("transport") != "https" {
		<-s.done
	}
}

type fileExchange struct {
	stream *fileStream
	target resourcewire.Wire
	data   []byte
}

func (ch *Channel) relayFile(s *fileStream, actor *foundation.Principal, r *http.Request) {
	defer ch.releaseFileStream(s)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := resourcewire.Wire{Conn: s.source}
	x := fileExchange{stream: s}
	// Only one header can be waiting. Never execute another request until
	// validation, audit and the previous reply have all completed.
	headers := make(chan resourcewire.Transfer, 1)
	next := func() {
		in := resourcewire.Wire{Conn: s.source}
		m, err := in.ReceiveHeader(false)
		if err != nil {
			cancel()
			return
		}
		headers <- m
	}
	go next()
	for {
		var header resourcewire.Transfer
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Minute):
			return
		case header = <-headers:
		}
		src.Timeout = time.Duration(max(100, min(120000, header.TimeoutMS))) * time.Millisecond
		request, err := src.ReceiveData(header)
		if err != nil {
			return
		}
		go next()
		x.data = request.Data
		// Keep a slow but advancing relay alive, without treating bytes queued
		// in the kernel or consumed by the Node as a successful file write.
		last, reports := time.Now(), 0
		x.target.Activity = func(_ int) error {
			if time.Since(last) < min(time.Second, src.Timeout/3) {
				return nil
			}
			reports++
			last = time.Now()
			return src.Report(reports)
		}
		result, err := ch.capabilities.Invoke(ctx, actor, s.nodeID, "file", request.Params, InvokeContext{Request: r, Timeout: src.Timeout, transfer: &x})
		if err != nil {
			status := 502
			var typed *Error
			if errors.As(err, &typed) {
				status = typed.Status
			}
			_ = src.Send(resourcewire.Transfer{Error: err.Error(), Status: status, Code: errorCode(err)})
			return
		}
		if src.Send(resourcewire.Transfer{Result: result.(map[string]any), Data: x.data}) != nil {
			return
		}
		x.data = nil

	}
}

func (x *fileExchange) call(ctx context.Context, id string, params map[string]any, timeout time.Duration) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if id != x.stream.nodeID || (params["action"] != "write" && params["action"] != "read") {
		return nil, channelError("invalid transfer target", 400, "invalid_request")
	}
	if x.target.Conn == nil {
		conn, err := x.stream.open(ctx, nil)
		if err != nil {
			return nil, err
		}
		x.target.Conn = conn
	}
	if timeout <= 0 {
		timeout = DefaultCapabilityTimeout
	}
	x.target.Timeout = timeout
	stop := context.AfterFunc(ctx, func() { _ = x.target.Conn.Close() })
	defer stop()
	if err := x.target.Send(resourcewire.Transfer{Params: params, Data: x.data, TimeoutMS: timeout.Milliseconds()}); err != nil {
		return nil, fmt.Errorf("send file request: %w", err)
	}
	reply, err := x.target.Receive(true)
	if err != nil {
		return nil, fmt.Errorf("receive file result: %w", err)
	}
	if reply.Error != "" {
		return nil, channelError(reply.Error, 400, "node_request_failed")
	}
	if params["action"] == "write" {
		if reply.Result["bytesWritten"] != float64(len(x.data)) || len(reply.Data) != 0 {
			return nil, fmt.Errorf("unexpected file write acknowledgement")
		}
		x.stream.confirmed.Add(int64(len(x.data)))
	} else {
		if count, ok := reply.Result["bytesRead"]; ok && count != float64(len(reply.Data)) {
			return nil, fmt.Errorf("unexpected file read length")
		}
		x.stream.confirmed.Add(int64(len(reply.Data)))
	}
	x.data = reply.Data
	return reply.Result, nil
}

// Legacy CLI and tool calls keep their JSON API. Their payloads also bypass
// the shared control socket when the target supports file transfers.
func (ch *Channel) binaryFileCall(ctx context.Context, id string, params map[string]any, timeout time.Duration) (any, error) {
	request := maps.Clone(params)
	content, _ := request["content"].(string)
	delete(request, "content")
	var data []byte
	if request["action"] == "write" {
		if request["encoding"] == "base64" {
			var err error
			data, err = base64.StdEncoding.DecodeString(content)
			if err != nil {
				return nil, channelError("invalid file encoding", 400, "invalid_request")
			}
		} else {
			data = []byte(content)
		}
		if len(data) > resourcewire.MaxOperation {
			return nil, channelError("write exceeds 4 MiB", 400, "invalid_request")
		}
	}
	s, err := ch.reserveFileStream(id, "", true)
	if err != nil {
		return nil, err
	}
	defer ch.releaseFileStream(s)
	x := fileExchange{stream: s, data: data}
	result, err := x.call(ctx, id, request, timeout)
	if err != nil {
		return nil, err
	}
	if params["action"] == "read" {
		m := result.(map[string]any)
		if params["encoding"] == "base64" {
			m["content"] = base64.StdEncoding.EncodeToString(x.data)
		} else {
			m["content"] = string(x.data)
			m["encoding"] = "utf8"
		}
	}
	return result, nil
}
