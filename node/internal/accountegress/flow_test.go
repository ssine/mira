package accountegress

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFlowHostPrivacy(t *testing.T) {
	cases := []struct {
		line, host, source string
		port               uint16
	}{
		{"CONNECT example.test:443 HTTP/1.1\r\nProxy-Authorization: secret\r\n", "example.test", "http-connect", 443},
		{"GET https://name:secret@example.test:8443/private?token=secret HTTP/1.1\r\n", "example.test", "http-proxy", 8443},
		{"CONNECT [2001:db8::12]:443 HTTP/1.1\r\n", "2001:db8::12", "http-connect", 443},
		{"CONNECT user:secret@example.test:443 HTTP/1.1\r\n", "", "", 0},
		{"CONNECT [fe80::1%private-zone]:443 HTTP/1.1\r\n", "", "", 0},
		{"GET /private?token=secret HTTP/1.1\r\n", "", "", 0},
		{"GET " + strings.Repeat("s", 4200) + " HTTP/1.1\r\n", "", "", 0},
		{"\x05\x02\x00\x01", "", "", 0},
	}
	for _, tc := range cases {
		var first firstProxyLine
		for i := range len(tc.line) {
			first.Write([]byte{tc.line[i]})
		}
		if first.host != tc.host || first.source != tc.source || first.port != tc.port {
			t.Fatalf("unexpected observed destination %q %q %d", first.host, first.source, first.port)
		}
	}
}

func TestFlowRelayCountsAndCloses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backend, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	frontend, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relay := &flowRelay{listener: frontend, backend: backend.Addr().String(), account: "test", logDir: t.TempDir(), records: make(chan flowRecord, 4), done: make(chan struct{}), lost: new(atomic.Uint64)}
	go relay.serve(ctx)
	go func() {
		peer, e := backend.Accept()
		if e != nil {
			return
		}
		defer peer.Close()
		_, _ = io.Copy(io.Discard, peer)
		_, _ = io.WriteString(peer, "fixture-response")
	}()
	client, err := net.Dial("tcp4", frontend.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	request := "CONNECT model.example:443 HTTP/1.1\r\nauthorization: private-fixture-value\r\n\r\n"
	if _, err := io.WriteString(client, request); err != nil {
		t.Fatal(err)
	}
	client.(*net.TCPConn).CloseWrite()
	reply, err := io.ReadAll(client)
	client.Close()
	if err != nil || string(reply) != "fixture-response" {
		t.Fatalf("incomplete reply %v", err)
	}
	cancel()
	<-relay.done
	data, err := os.ReadFile(filepath.Join(relay.logDir, "connections.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var r flowRecord
	if json.Unmarshal(data, &r) != nil || r.Host != "model.example" || r.Sent != int64(len(request)) || r.Received != int64(len(reply)) || r.End.Before(r.Start) || strings.Contains(string(data), "private-fixture") {
		t.Fatal("flow counters, timestamp or redaction failed")
	}
}
