package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ssine/mira/node/internal/miraserver/channel"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
	"github.com/ssine/mira/node/internal/miraserver/nodes"
)

const transferNodeID = "123e4567-e89b-12d3-a456-426614174000"

type transferRegistry struct {
	channel.NodeRegistry
	channel.Authenticator
	channel.Database
}

func (transferRegistry) Get(context.Context, string, bool) (*nodes.Node, error) {
	return &nodes.Node{NodeID: transferNodeID, Capabilities: map[string]any{"files": true, "fileChunkedWrite": true}}, nil
}
func (r transferRegistry) Resolve(ctx context.Context, id string, _ bool) (nodes.Result, error) {
	n, _ := r.Get(ctx, id, false)
	return nodes.Result{Status: 200, Body: map[string]any{"node": *n}}, nil
}
func (transferRegistry) SetChannelStatus(context.Context, string, any) error { return nil }
func (transferRegistry) AuthenticateNodeToken(_ context.Context, token, _ string) (*foundation.Principal, error) {
	if token != "test-only-token" {
		return nil, fmt.Errorf("invalid token")
	}
	return &foundation.Principal{Kind: "node", NodeID: transferNodeID, CredentialID: "test-only-id"}, nil
}
func (transferRegistry) Permits(*foundation.Principal, string) bool { return true }

// Real CLI, capability validation, control link and both binary transports.
// Stall the reverse file handshake, then require the control link to answer
// before the file can move a single byte.
func TestBinaryFileIsolation(t *testing.T) {
	for _, mode := range []string{"websocket", "https"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MIRA_NODE_TRANSPORT", mode)
			root := t.TempDir()
			registry := transferRegistry{}
			var audits, opens, batches atomic.Int32
			ch, err := channel.New(channel.Options{Database: registry, Auth: registry, Nodes: registry, Audit: func(_ context.Context, e foundation.AuditEvent) error {
				if e.Metadata.(map[string]any)["capability"] == "file" {
					audits.Add(1)
				}
				return nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			paused, resume := make(chan struct{}), make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/nodes/resolve" {
					result, _ := registry.Resolve(ctx, transferNodeID, false)
					result.Body.(map[string]any)["fileTransferV1"] = ch.FileTransferAvailable(transferNodeID)
					_ = json.NewEncoder(w).Encode(result.Body)
					return
				}
				if strings.HasPrefix(r.URL.Path, "/v1/file-streams/") && opens.Add(1) == 1 {
					close(paused)
					select {
					case <-resume:
					case <-ctx.Done():
						return
					}
				}
				if strings.HasSuffix(r.URL.Path, "/send") && r.ContentLength > 128*1024 {
					batches.Add(1)
				}
				ch.ServeHTTP(w, r)
			}))
			defer server.Close()
			defer ch.Close()
			defer cancel()
			cfg := config{AllowedRoots: []string{root}, HeartbeatInterval: time.Hour, ServerURL: server.URL, Transport: mode, IdentityFile: filepath.Join(root, "test-node")}
			runtime, err := newCapabilityRuntime(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer runtime.close()
			client := newControlClient(cfg, runtime)
			client.nodeID, client.token = transferNodeID, "test-only-token"
			done := make(chan struct{})
			go func() { defer close(done); _ = client.serve(ctx, heartbeatTelemetry{}) }()
			defer func() { cancel(); <-done }()
			for !ch.FileTransferAvailable(transferNodeID) {
				select {
				case <-ctx.Done():
					t.Fatal("missing hello")
				case <-time.After(time.Millisecond):
				}
			}
			cli := &cliClient{options: cliOptions{Timeout: 5 * time.Second}, identity: &persistedNodeState{Token: client.token, ServerURL: server.URL}, http: server.Client()}
			remote := filepath.Join(root, "received")
			data := fileTransferTestBytes(maxFileBytes*2 + 119)
			finished := make(chan error, 1)
			go func() {
				_, err := cli.writeFileChunks(ctx, transferNodeID, map[string]any{"action": "write", "path": remote}, bytes.NewReader(data), nil)
				finished <- err
			}()
			select {
			case <-paused:
			case err := <-finished:
				t.Fatalf("upload did not open stream: %v", err)
			case <-ctx.Done():
				t.Fatal("stream not opened")
			}
			if _, err = ch.Invoke(ctx, transferNodeID, "file", map[string]any{"action": "stat", "path": root}, time.Second); err != nil {
				t.Fatal(err)
			}
			close(resume)
			if err = <-finished; err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(root, "download")
			if _, err = cli.readFileChunks(ctx, transferNodeID, map[string]any{"action": "read", "path": remote}, dest, 0, 0, nil); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(dest); err != nil || !bytes.Equal(b, data) {
				t.Fatalf("corrupt transfer: %v", err)
			}
			if opens.Load() != 2 || audits.Load() != 6 {
				t.Fatalf("opens=%d audits=%d", opens.Load(), audits.Load())
			}
			if mode == "https" && batches.Load() < 2 {
				t.Fatal("did not batch HTTPS records")
			}
			res, err := ch.Invoke(ctx, transferNodeID, "file", map[string]any{"action": "read", "path": remote, "length": 99, "encoding": "base64"}, time.Second)
			if err != nil || res.(map[string]any)["content"] != base64.StdEncoding.EncodeToString(data[:99]) {
				t.Fatalf("legacy read failed: %v", err)
			}
			if _, err = cli.writeFileChunks(ctx, transferNodeID, map[string]any{"action": "write", "path": remote, "overwrite": false}, bytes.NewReader(nil), nil); err == nil {
				t.Fatal("overwrote file")
			}
			if _, err = cli.readFileChunks(ctx, transferNodeID, map[string]any{"action": "read", "path": filepath.Dir(root)}, dest, 0, 0, nil); err == nil {
				t.Fatal("read outside root")
			}
			if b, err := os.ReadFile(dest); err != nil || !bytes.Equal(b, data) {
				t.Fatal("failed download replaced previous file")
			}
		})
	}
}
