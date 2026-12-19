package androidshell

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pgaskin/go-adb/adb/adbpair"
	"github.com/pgaskin/go-adb/adb/adbproto/aproto"
	"github.com/pgaskin/go-adb/adb/adbproto/shellproto2"
)

func endpoint(t *testing.T) (net.Listener, Endpoint) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, Endpoint{Port: l.Addr().(*net.TCPAddr).Port}
}

// This stand-in for adbd implements the device side of exactly one STLS
// and shell-v2 launch. No actual device, app data or system settings.
func receiveLaunch(l net.Listener, key *rsa.PrivateKey, dropExit bool) (Bootstrap, error) {
	var boot Bootstrap
	conn, err := l.Accept()
	if err != nil {
		return boot, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(6 * time.Second))
	c := aproto.New(conn)
	hello, _, ok := c.Read()
	if !ok || hello.Command != aproto.A_CNXN || !c.Write(aproto.A_STLS, aproto.STLSVersionMin, 0, nil) {
		return boot, errors.New("no ADB hello")
	}
	msg, _, ok := c.Read()
	if !ok || msg.Command != aproto.A_STLS {
		return boot, errors.New("no STLS")
	}
	device, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return boot, err
	}
	cert, err := aproto.GenerateCertificate(device)
	if err != nil {
		return boot, err
	}
	verified := false
	if !c.Handshake(&tls.Certificate{Certificate: [][]byte{cert}, PrivateKey: device}, func(cert *x509.Certificate) {
		verified = key.PublicKey.Equal(cert.PublicKey)
	}) || !verified {
		return boot, fmt.Errorf("unexpected TLS peer: %v", c.Error())
	}
	c.Write(aproto.A_CNXN, aproto.VersionMax, aproto.MaxPayloadSize, []byte("device::features=shell_v2;"))
	open, data, ok := c.Read()
	if !ok || open.Command != aproto.A_OPEN || !strings.HasPrefix(string(data), "shell,v2,raw:") || !strings.Contains(string(data), "android-shell-launch") || !strings.Contains(string(data), "libmira_node.so") {
		return boot, fmt.Errorf("unexpected shell service %q", data)
	}
	c.Write(aproto.A_OKAY, 1, open.Arg0, nil)
	var packets bytes.Buffer
	for {
		frame, body, ok := c.Read()
		if !ok || frame.Command != aproto.A_WRTE {
			return boot, fmt.Errorf("stdin: %v", c.Error())
		}
		packets.Write(body)
		c.Write(aproto.A_OKAY, 1, open.Arg0, nil)
		if len(body) > 0 && body[0] == byte(shellproto2.PacketCloseStdin) {
			break
		}
	}
	shell := shellproto2.New(&packets)
	kind, payload, ok := shell.Read()
	if kind != shellproto2.PacketStdin || !ok {
		return boot, errors.New("missing stdin")
	}
	if err = json.Unmarshal(payload, &boot); err != nil {
		return boot, err
	}
	if dropExit {
		return boot, nil
	}
	packets.Reset()
	shell.Write(shellproto2.PacketExit, []byte{0})
	c.Write(aproto.A_WRTE, 1, open.Arg0, packets.Bytes())
	c.Read()
	return boot, nil
}

func TestPairAndDetachedWorker(t *testing.T) {
	t.Run("normal", func(t *testing.T) { testDetachedWorker(t, false) })
	t.Run("debugging_disabled_before_exit", func(t *testing.T) { testDetachedWorker(t, true) })
}

func testDetachedWorker(t *testing.T, dropExit bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	pl, pairEP := endpoint(t)
	server := adbpair.Server{GUID: "test", Code: "008621"}
	paired := make(chan error, 1)
	go func() { _, err := server.Serve(ctx, pl); paired <- err }()
	if err := pair(ctx, dir, pairEP, server.Code); err != nil {
		t.Fatal(err)
	}
	if err := <-paired; err != nil {
		t.Fatal(err)
	}
	pl.Close()
	info, err := os.Stat(filepath.Join(dir, KeyFile))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		t.Fatal("private key permissions", err)
	}
	key, err := loadKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if pair(ctx, dir, pairEP, "123456") == nil {
		t.Fatal("paired with a closed port")
	}
	same, err := loadKey(dir)
	if err != nil || !key.Equal(same) {
		t.Fatal("failed pairing lost key")
	}
	proof := make(chan string, 1)
	result := make(chan error, 1)
	var calls, port atomic.Int32
	debug := func(l net.Listener) {
		boot, err := receiveLaunch(l, key, dropExit)
		// Shut off debugging before allowing the worker to attach.
		l.Close()
		if err != nil {
			result <- err
			return
		}
		if boot.AppID != "test.app" || boot.Roots[0] != "/" {
			result <- errors.New("invalid launch")
			return
		}
		result <- Serve(ctx, boot, func(_ context.Context, s string) error { proof <- s; return nil }, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			io.Copy(w, r.Body)
		}))
	}
	l, ep := endpoint(t)
	go debug(l)
	port.Store(int32(ep.Port))
	ready := make(chan struct{}, 1)
	m := Manager{Image: "/data/app/test/lib/arm64/libmira_node.so", Directory: dir, Roots: []string{"/"},
		Bridge: func(ctx context.Context, state, expected string) (Settings, error) {
			s := Settings{Endpoint: Endpoint{Port: int(port.Load())}, AppID: "test.app"}
			if expected != "" {
				select {
				case digest := <-proof:
					s.Confirmed = digest == expected
				case <-ctx.Done():
					return s, ctx.Err()
				}
			}
			if state == "ready" {
				ready <- struct{}{}
			}
			return s, nil
		}}
	m.Start(ctx)
	defer m.Stop()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("worker: %v", err)
	case <-ctx.Done():
		t.Fatal("not ready", m.State())
	}
	// Re-registering after the control connection drops must be idempotent.
	m.Start(ctx)
	for i := 0; i < 2; i++ {
		body := json.RawMessage(`{"action":"poll"}`)
		res, err := m.Request(ctx, "process", body)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || !bytes.Equal(got, body) {
			t.Fatal("worker RPC", string(got), err)
		}
	}
	if dropExit {
		// Lose the local worker after debugging has returned on a new port.
		// The failed operation must never reach its replacement.
		next, nextEP := endpoint(t)
		go debug(next)
		port.Store(int32(nextEP.Port))
		m.mu.Lock()
		old := m.session
		m.mu.Unlock()
		old.Close()
		if _, err := m.Request(ctx, "process", json.RawMessage(`{"action":"start"}`)); err == nil {
			t.Fatal("accepted operation on dead session")
		}
		select {
		case err := <-result:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("previous worker did not stop")
		}
		select {
		case <-ready:
		case <-time.After(4 * time.Second):
			t.Fatal("new debugging port did not restore worker", m.State())
		}
	}
	m.Stop()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("worker outlived Node")
	}
	if _, err := m.Request(ctx, "process", nil); err == nil || calls.Load() != 2 {
		t.Fatal("request replayed or accepted after stop")
	}
}

func TestShellRejectsUnverifiedPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var requests atomic.Int32
	done := make(chan error, 1)
	_, err := startSession(ctx, Bootstrap{}, func(_ context.Context, b Bootstrap) error {
		go func() {
			done <- Serve(ctx, b, func(context.Context, string) error { return nil }, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
		}()
		return nil
	}, func(context.Context, string) bool { cancel(); return false })
	if err == nil || <-done == nil || requests.Load() != 0 {
		t.Fatal("unverified worker")
	}
}

func TestNoLegacyTransport(t *testing.T) {
	l, ep := endpoint(t)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		c := aproto.New(conn)
		c.Read()
		c.Write(aproto.A_CNXN, aproto.VersionMax, aproto.MaxPayloadSize, []byte("device::features=shell_v2;"))
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := launchADB(ctx, ep, nil, "/system/bin/false", Bootstrap{}); err == nil || ctx.Err() != nil {
		t.Fatal("expected immediate rejection of plaintext")
	}
}
