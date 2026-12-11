package accountegress

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCLILeasesAndAccountUpstreamIsolation(t *testing.T) {
	node, id := testManager(t)
	spec := Spec{Type: "http", Server: "fixture.example", Port: 8555, Username: "one", Password: "one", Profile: ProfileClaude}
	other := "00000000-0000-4000-8000-000000000002"
	separate := "00000000-0000-4000-8000-000000000003"
	for _, item := range []string{id, other, separate} {
		if item == other {
			spec.Profile = ProfileGoogle
		}
		if item == separate {
			spec.Password = "different"
		}
		if _, err := node.Configure(item, spec); err != nil {
			t.Fatal(err)
		}
	}
	stop, err := node.ServeLocal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	cli, err := NewOffline(filepath.Dir(node.root), "no-private-gateway-for-this-test")
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	first, release, err := node.Acquire(id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, item := range []string{id, other, separate} {
		env, end, err := cli.Acquire(item)
		if err != nil {
			t.Fatal(err)
		}
		defer end()
		if (first["HTTPS_PROXY"] == env["HTTPS_PROXY"]) != (id == item) {
			t.Fatal("unexpected shared account listener")
		}
	}
	node.SetStoreServer("https://server.example.test", "fixture-owner")
	borrowed, finish, err := cli.AcquireCodex(id, StoreBinding{Endpoint: "https://ignored.example.test", Credential: "fixture-caller", StoreID: "personal", RuntimeID: other})
	if err != nil {
		t.Fatal(err)
	}
	key := borrowed["MIRA_NODE_TOKEN"]
	node.stores.mu.RLock()
	r := node.stores.routes[key]
	node.stores.mu.RUnlock()
	if key == "" || key == r.Credential || r.account != id || r.RuntimeID != other || r.Endpoint != "https://server.example.test" || r.Credential != "fixture-owner" {
		t.Fatal("borrowed lease did not use owner binding")
	}
	finish()
	deadline := time.Now().Add(time.Second)
	for {
		node.stores.mu.RLock()
		_, ok := node.stores.routes[key]
		node.stores.mu.RUnlock()
		node.mu.Lock()
		refs := node.entries[id].refs
		node.mu.Unlock()
		if !ok && refs == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("broker did not release store binding")
		}
		time.Sleep(time.Millisecond)
	}
	node.mu.Lock()
	n := len(node.upstreams)
	refs := node.entries[id].refs
	node.mu.Unlock()
	if n != 2 || refs != 2 {
		t.Fatalf("upstream processes = %d, first account leases = %d", n, refs)
	}
	if err = os.WriteFile(filepath.Join(node.root, brokerKeyFile), make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = cli.Acquire(id); err == nil {
		t.Fatal("invalid broker accepted")
	}
	if len(cli.entries) != 0 {
		t.Fatal("authentication failure launched a private gateway")
	}
}

func TestOfflineHistoryRetryAndRemoval(t *testing.T) {
	m, id := testManager(t)
	root, _ := m.accountRoot(id)
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	conn := Connection{Account: id, Start: now, End: now, Scope: "account-gateway", Role: "engine", Source: "http-connect", Host: "example.test", Port: 443, Transport: "tcp", Sent: 1, Received: 2}
	if e := appendFlows(root, []Connection{conn}); e != nil {
		t.Fatal(e)
	}
	var token string
	if e := m.SyncHistory(func(_ string, r []Connection) error { token = r[0].ID; return errors.New("offline") }); e == nil {
		t.Fatal("lost failure")
	}
	if e := m.Delete(id); e != nil {
		t.Fatal(e)
	}
	if e := m.SyncHistory(func(_ string, r []Connection) error {
		if len(r) != 1 || r[0].ID != token || len(token) != 64 {
			t.Fatal("unstable history id")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if e := m.SyncHistory(func(_ string, _ []Connection) error { t.Fatal("resent acknowledged page"); return nil }); e != nil {
		t.Fatal(e)
	}
}
