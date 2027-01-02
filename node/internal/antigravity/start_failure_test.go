//go:build !android

package antigravity

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ssine/mira/node/internal/accountegress"
)

func TestGatewayConflictFinishesBeforeWorkerStart(t *testing.T) {
	const accountID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	const turnID = "11111111-2222-3333-4444-555555555555"
	const sessionID = "11111111-2222-3333-4444-555555555556"
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	root := t.TempDir()
	dir := filepath.Join(root, "account-egress", accountID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`{"listenPort":%d,"spec":{"type":"http","server":"proxy.example","port":8080,"profile":"google","username":"example","password":"private"}}`, port)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	finished := make(chan map[string]string, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/antigravity/storage/"+turnID+"/finish" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		var receipt map[string]string
		if err := json.NewDecoder(r.Body).Decode(&receipt); err != nil {
			t.Error(err)
		}
		finished <- receipt
	}))
	defer srv.Close()
	egress := accountegress.New(root)
	defer egress.Close()
	m := New(root, egress)
	defer m.Close()
	m.state = "ready"
	if err := m.write(accountID, account{AuthType: "api_key", APIKey: "sensitive"}); err != nil {
		t.Fatal(err)
	}
	_, err = m.Call(context.Background(), map[string]any{"action": "start", "session": sessionID, "turn": turnID, "account": accountID, "runtimeId": m.runtimeID, "endpoint": srv.URL, "credential": "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("Antigravity account gateway could not start: loopback port %d is already in use", port)
	select {
	case receipt := <-finished:
		if len(receipt) != 1 || receipt["error"] != want {
			t.Fatal("missing or unsafe failure receipt")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("startup failure left turn waiting for reconciliation")
	}
	_, err = m.Call(context.Background(), map[string]any{"action": "describe", "account": accountID})
	if err == nil || err.Error() != want {
		t.Fatalf("account read: %v", err)
	}
	m.wg.Wait()
	if len(finished) != 0 {
		t.Fatal("unexpected duplicate finish")
	}
}
