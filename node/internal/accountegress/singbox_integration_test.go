package accountegress

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNativeSameDestinationEngineAndTool(t *testing.T) {
	t.Setenv("MIRA_NODE_SING_BOX", "")
	checkEngineAndTool(t, "")
}

func TestSingBoxSameDestinationEngineAndTool(t *testing.T) {
	binary, e := exec.LookPath("sing-box")
	if e != nil {
		t.Skip("native sing-box required")
	}
	checkEngineAndTool(t, binary)
}

func checkEngineAndTool(t *testing.T, binary string) {
	var received, proxied atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { received.Add(1); io.WriteString(w, "fixture") }))
	defer origin.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != origin.Listener.Addr().String() || r.Header.Get("Proxy-Authorization") != "Basic dXNlcjpwYXNz" {
			http.Error(w, "fixture target required", 403)
			return
		}
		c, _, e := w.(http.Hijacker).Hijack()
		if e != nil {
			return
		}
		defer c.Close()
		dst, e := net.DialTimeout("tcp4", r.Host, time.Second)
		if e != nil {
			return
		}
		defer dst.Close()
		proxied.Add(1)
		fmt.Fprint(c, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { io.Copy(dst, c); dst.(*net.TCPConn).CloseWrite() }()
		io.Copy(c, dst)
	}))
	defer upstream.Close()
	m := New(t.TempDir())
	if binary != "" {
		m.binary = binary
	}
	defer m.Close()
	m.checkHealth = func(ctx context.Context, c storedConfig) error {
		return waitHealthy(ctx, c, &routeProfile{healthURL: origin.URL, expected: map[int]bool{200: true}})
	}
	id := "00000000-0000-4000-8000-000000000001"
	_, e := m.Configure(id, Spec{Type: "http", Username: "user", Password: "pass", Server: "127.0.0.1", Port: upstream.Listener.Addr().(*net.TCPAddr).Port, Profile: ProfileClaude})
	if e != nil {
		t.Fatal(e)
	}
	env, release, e := m.Acquire(id)
	if e != nil {
		t.Fatal(e)
	}
	defer release()
	send := func(proxy string) bool {
		u, e := url.Parse(proxy)
		if e != nil {
			t.Fatal(e)
		}
		tr := &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		res, e := (&http.Client{Transport: tr, Timeout: 2 * time.Second}).Get(origin.URL)
		if e != nil {
			return false
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b) == "fixture"
	}
	engine := env["HTTPS_PROXY"]
	tool := strings.Replace(engine, "127.0.0.1", "127.0.0.2", 1)
	start := proxied.Load()
	if !send(engine) || proxied.Load() != start+1 {
		t.Fatal("engine missed upstream")
	}
	if !send(tool) || proxied.Load() != start+1 {
		t.Fatal("local tool did not use its direct route")
	}
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/stores/test" || r.Header.Get("Authorization") != "Bearer fixture-node" || r.Header.Get("X-Mira-Codex-Account") != id {
			http.Error(w, "unexpected request", 400)
			return
		}
		io.WriteString(w, "stored")
	}))
	defer store.Close()
	binding := StoreBinding{Endpoint: store.URL, Credential: "fixture-node", StoreID: "test", RuntimeID: "00000000-0000-4000-8000-000000000093"}
	storeEnv, endStore, err := m.AcquireCodex(id, binding)
	if err != nil {
		t.Fatal(err)
	}
	readStore := func() (int, string) {
		p, err := url.Parse(storeEnv["HTTP_PROXY"])
		if err != nil {
			t.Fatal(err)
		}
		tr := &http.Transport{Proxy: http.ProxyURL(p), DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		req, err := http.NewRequest("GET", StoreEndpoint+"/v2/stores/test", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+storeEnv["MIRA_NODE_TOKEN"])
		res, err := (&http.Client{Transport: tr, Timeout: 2 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, string(data)
	}
	upstream.Close()
	if code, body := readStore(); code != 200 || body != "stored" {
		t.Fatalf("leased storage with provider down: status %d, body %.80q", code, body)
	}
	endStore()
	if code, _ := readStore(); code != 401 {
		t.Fatalf("released lease status %d", code)
	}
	before := received.Load()
	if send(engine) || received.Load() != before {
		t.Fatal("engine reached origin after upstream loss")
	}
	if !send(tool) {
		t.Fatal("tool lost direct connectivity")
	}
}
