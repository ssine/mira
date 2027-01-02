package accountegress

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestIdleAccountPortSurvivesDynamicAllocation(t *testing.T) {
	root := t.TempDir()
	id := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	dir := filepath.Join(root, "account-egress", id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Force the first ephemeral candidate to be the configured port of
	// another account, before either manager has loaded that account.
	first, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	addr := first.Addr().String()
	port := first.Addr().(*net.TCPAddr).Port
	cfg := fmt.Sprintf(`{"listenPort":%d,"spec":{"type":"http","server":"proxy.example","port":8080,"profile":"google"}}`, port)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	m := New(root)
	defer m.Close()
	cli, err := NewOffline(root, "")
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	reserved := m.reservedPortsLocked()
	if !reserved[port] || !cli.reservedPortsLocked()[port] || !AccountPorts(root)[port] {
		t.Fatal("unloaded account port was missed")
	}
	attempts := 0
	selected, err := reserved.allocate("tcp4", "127.0.0.1:0", false, func(network, address string) (net.Listener, error) {
		attempts++
		if attempts == 1 {
			return first, nil
		}
		if ln, err := net.Listen(network, addr); err == nil {
			ln.Close()
			t.Fatal("rejected candidate was released before retry")
		}
		return net.Listen(network, address)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer selected.Close()
	if attempts != 2 || selected.Addr().String() == addr {
		t.Fatal("dynamic listener took a reserved account port")
	}
	account, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatalf("idle account cannot start alongside dynamic listener: %v", err)
	}
	account.Close()
}

func TestNewAccountRequiresBothRelayAddresses(t *testing.T) {
	first, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	port := first.Addr().(*net.TCPAddr).Port
	tool, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.2:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer tool.Close()
	seed := true
	selected, err := ReservedPorts(nil).allocate("tcp4", "127.0.0.1:0", true, func(network, address string) (net.Listener, error) {
		if seed {
			seed = false
			return first, nil
		}
		return net.Listen(network, address)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer selected.Close()
	if selected.Addr().(*net.TCPAddr).Port == port {
		t.Fatal("selected unavailable tool relay port")
	}
}
