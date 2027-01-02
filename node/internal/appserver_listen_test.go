//go:build !android

package node

import (
	"fmt"
	"net"
	"net/url"
	"testing"

	"github.com/ssine/mira/node/internal/accountegress"
)

func TestAppServerSkipsIdleAccountPort(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	requested := "ws://" + listener.Addr().String()
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	selected, err := availableAppServerListenURL(requested, accountegress.ReservedPorts{port: true})
	if err != nil || selected == requested {
		t.Fatalf("reserved %s, selected %s: %v", requested, selected, err)
	}
}

func TestAvailableAppServerListenURLFallsBackWhenRequestedPortIsBusy(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	requested := "ws://" + occupied.Addr().String()
	selected, err := availableAppServerListenURL(requested, nil)
	if err != nil {
		t.Fatal(err)
	}
	if selected == requested {
		t.Fatal("busy App Server port was not replaced")
	}
	parsed, err := url.Parse(selected)
	if err != nil {
		t.Fatal(err)
	}
	probe, err := net.Listen("tcp", parsed.Host)
	if err != nil {
		t.Fatalf("selected fallback is unavailable: %v (%s)", err, selected)
	}
	probe.Close()
	t.Log(fmt.Sprintf("requested %s, selected %s", requested, selected))
}
