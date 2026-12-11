package accountegress

import (
	"context"
	"net"
	"path/filepath"
	"slices"
	"testing"
)

func TestAccountEngineRegistration(t *testing.T) {
	dir := t.TempDir()
	if known, match := isRegisteredEngine(dir, "/usr/bin/python3"); known || match {
		t.Fatalf("empty directory must report unknown, got known=%v match=%v", known, match)
	}
	engine := filepath.Join(dir, "agy-1.5.25")
	tool := filepath.Join(dir, "mira")
	if err := recordAccountEngines(dir, engine, engine, ""); err != nil {
		t.Fatal(err)
	}
	if known, match := isRegisteredEngine(dir, engine); !known || !match {
		t.Fatalf("registered engine must match: known=%v match=%v", known, match)
	}
	if known, match := isRegisteredEngine(dir, tool); !known || match {
		t.Fatalf("unregistered tool binary must be classified as non-engine: known=%v match=%v", known, match)
	}
}

func TestBrokerGuardEngineRegistration(t *testing.T) {
	id := "00000000-0000-4000-8000-000000000042"
	m, _ := testManager(t)
	defer m.Close()
	if _, err := m.Configure(id, Spec{Type: "http", Server: "127.0.0.1", Port: 18080, Profile: ProfileGoogle}); err != nil {
		t.Fatal(err)
	}
	var gotID, gotProbe string
	var gotPort int
	var gotEngines []string
	m.preparePeer = func(_ net.Conn, _ string, accountID string, port int, engines []string, probe string) error {
		gotID = accountID
		gotPort = port
		gotEngines = append([]string(nil), engines...)
		gotProbe = probe
		return nil
	}
	stop, err := m.ServeLocal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	wantEngines := []string{filepath.Join(t.TempDir(), "claude")}
	wantProbe := filepath.Join(t.TempDir(), "mira")
	if err := registerBrokerEngines(m.root, id, wantEngines, wantProbe); err != nil {
		t.Fatal(err)
	}
	if gotID != id || gotPort <= 0 || gotProbe != wantProbe || !slices.Equal(gotEngines, wantEngines) {
		t.Fatalf("broker received id=%q port=%d engines=%v probe=%q", gotID, gotPort, gotEngines, gotProbe)
	}
}
