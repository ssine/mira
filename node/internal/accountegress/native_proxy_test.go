package accountegress

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"golang.org/x/net/proxy"
)

func startNativeProxy(t *testing.T, g nativeGateway) *net.TCPAddr {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g.udpFlows = make(chan struct{}, 8)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); g.serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("native proxy did not close active connections")
		}
	})
	return ln.Addr().(*net.TCPAddr)
}

func TestNativeToolProfiles(t *testing.T) {
	for _, tc := range []struct {
		profile, host, network string
		port                   uint16
		remote                 bool
	}{
		{ProfileGoogle, "API.GOOGLEAPIS.COM.", "tcp", 443, true},
		{ProfileGoogle, "notgoogleapis.com", "tcp", 443, false},
		{ProfileMafia, "api.appintheloop.com", "tcp", 443, true},
		{ProfileMafia, "sub.api.appintheloop.com", "tcp", 443, false},
		{ProfileClaude, "other-datadog.example", "tcp", 80, true},
		{ProfileClaude, "160.79.105.23", "tcp", 65535, true},
		{ProfileClaude, "2607:6bc0::dead", "tcp", 80, true},
		{ProfileClaude, "127.0.0.1", "udp", 123, true},
		{ProfileClaude, "127.0.0.1", "tcp", 123, false},
	} {
		g := nativeGateway{profile: profileFor(tc.profile)}
		if got := g.useUpstream(tc.host, tc.network, tc.port); got != tc.remote {
			t.Errorf("%s / %s:%d %s remote=%v", tc.profile, tc.host, tc.port, tc.network, got)
		}
	}
}

// A hostname known only by the upstream must survive HTTP CONNECT, including
// payload that arrived in the same TCP frame as the client handshake.
func TestNativeConnectThroughAuthenticatedSOCKS(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	errors := make(chan error, 1)
	go func() {
		c, e := ln.Accept()
		if e != nil {
			errors <- e
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(4 * time.Second))
		expect := func(want []byte) bool {
			b := make([]byte, len(want))
			_, err := io.ReadFull(c, b)
			if err != nil || !bytes.Equal(b, want) {
				errors <- fmt.Errorf("unexpected upstream handshake or payload: %x (%v)", b, err)
				return false
			}
			return true
		}
		if !expect([]byte{5, 1, 2}) {
			return
		}
		c.Write([]byte{5, 2})
		if !expect([]byte{1, 1, 'u', 1, 'p'}) {
			return
		}
		c.Write([]byte{1, 0})
		target, _ := (socksAddr{"no-local-dns.test", 443}).appendTo([]byte{5, 1, 0})
		if !expect(target) {
			return
		}
		c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		if !expect([]byte("ping")) {
			return
		}
		_, e = c.Write([]byte("pong"))
		errors <- e
	}()
	addr := startNativeProxy(t, nativeGateway{spec: Spec{Type: "socks5", Server: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, Username: "u", Password: "p"}})
	client, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(client, "CONNECT no-local-dns.test:443 HTTP/1.1\r\nHost: no-local-dns.test:443\r\n\r\nping")
	reader := bufio.NewReader(client)
	resp, err := http.ReadResponse(reader, &http.Request{Method: "CONNECT"})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT failed: %v %v", resp, err)
	}
	b := make([]byte, 4)
	_, err = io.ReadFull(reader, b)
	if err != nil || string(b) != "pong" {
		t.Fatalf("tunnel response %q, error %v", b, err)
	}
	if err = <-errors; err != nil {
		t.Fatal(err)
	}
}

func TestNativeSOCKSConnectAndReservedPort(t *testing.T) {
	echo, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		c, err := echo.Accept()
		if err == nil {
			defer c.Close()
			io.Copy(c, c)
		}
	}()
	addr := startNativeProxy(t, nativeGateway{profile: profileFor(ProfileGoogle)})
	d, err := proxy.SOCKS5("tcp", addr.String(), nil, proxy.Direct)
	if err != nil {
		t.Fatal(err)
	}
	c, err := d.Dial("tcp", echo.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(3 * time.Second))
	defer c.Close()
	c.Write([]byte("data"))
	var b [4]byte
	if _, err = io.ReadFull(c, b[:]); err != nil || string(b[:]) != "data" {
		t.Fatalf("SOCKS stream %q: %v", b, err)
	}
	if c, err := d.Dial("tcp", storeHost+":443"); err == nil {
		c.Close()
		t.Fatal("reserved port was allowed")
	}
}

func TestNativeSOCKSUDPThroughUpstream(t *testing.T) {
	echo, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		var b [16]byte
		n, peer, err := echo.ReadFromUDP(b[:])
		if err == nil {
			echo.WriteToUDP(b[:n], peer)
		}
	}()
	// Use the tool listener as an independent SOCKS5 upstream with a direct route.
	upstream := startNativeProxy(t, nativeGateway{profile: profileFor(ProfileClaude)})
	engine := startNativeProxy(t, nativeGateway{spec: Spec{Type: "socks5", Server: "127.0.0.1", Port: upstream.Port}})
	g := nativeGateway{spec: Spec{Type: "socks5", Server: "127.0.0.1", Port: engine.Port}}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	control, local, err := g.socksUpstream(ctx, 3, "0.0.0.0", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	c, err := net.Dial("udp4", local.String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(4 * time.Second))
	msg, _ := (socksAddr{"127.0.0.1", uint16(echo.LocalAddr().(*net.UDPAddr).Port)}).appendTo([]byte{0, 0, 0})
	msg = append(msg, "hello"...)
	if _, err = c.Write(msg); err != nil {
		t.Fatal(err)
	}
	var response [64]byte
	n, err := c.Read(response[:])
	if err != nil || !bytes.Equal(msg, response[:n]) {
		t.Fatalf("UDP response %x, error %v", response[:n], err)
	}
}
