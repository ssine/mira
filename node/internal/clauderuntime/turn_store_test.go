package clauderuntime

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"

	"strings"
	"testing"
	"time"

	"github.com/ssine/mira/node/internal/procgroup"
)

// Exercise the same inherited stream types as a native Claude worker, including
// concurrent reads and writes larger than an HTTP/2 flow-control window.
func TestNodeTurnStoreOverPipes(t *testing.T) {
	if os.Getenv("MIRA_TEST_WORKER_CONTROL") == "1" {
		if err := runTurnStoreFixture(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	session := "12345678-1234-4123-a234-abcdef012345"
	turn := "32345678-1234-4123-a234-abcdef012345"
	large := strings.Repeat("one line\n", 160000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("X-Mira-Claude-Turn") != turn || r.Header.Get("X-Mira-Claude-Revision") != "2" {
			t.Error("invalid storage binding")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/v1/claude/sessions/" + session + "/entries":
			if r.Method != "GET" || r.URL.Query().Get("cache") != "1" {
				t.Error("incorrect transcript request")
			}
			w.Header().Set("X-Mira-Claude-Cache-Version", "1")
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			if _, err := io.WriteString(z, large); err != nil {
				t.Error(err)
			}
			if err := z.Close(); err != nil {
				t.Error(err)
			}
		case "/v1/claude/sessions/" + session + "/subkeys":
			io.WriteString(w, `{"subkeys":[]}`)
		case "/v1/claude/sessions/" + session + "/events":
			body, _ := io.ReadAll(r.Body)
			if string(body) != large {
				t.Error("event body changed")
			}
			io.WriteString(w, `{"ok":true}`)
		default:
			t.Error("unexpected upstream path")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestNodeTurnStoreOverPipes$")
	cmd.Env = append(os.Environ(), "MIRA_TEST_WORKER_CONTROL=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	procgroup.Configure(cmd)
	p := &process{}
	ack := p.acks.wait("ready")
	closeStore, err := startTurnWorker(cmd, p, map[string]any{"endpoint": server.URL, "credential": "fixture", "sessionId": session, "turnId": turn, "revision": 2})
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-ack:
	case err := <-done:
		t.Fatalf("worker stopped: %v %s", err, stderr.String())
	case <-time.After(10 * time.Second):
		p.stop()
		<-done
		t.Fatalf("storage timed out: %s", stderr.String())
	}
	b, _ := json.Marshal(map[string]string{"action": "interrupt"})
	if err = writeProcessControl(p, append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatalf("worker exit: %v %s", err, stderr.String())
		}
	case <-time.After(5 * time.Second):
		p.stop()
		<-done
		t.Fatal("control shutdown timed out")
	}
	p.stop()
}

func runTurnStoreFixture() error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	channel, err := openWorkerChannel(ctx, os.Stdin, os.Stdout)
	if err != nil {
		return err
	}
	defer channel.Close()
	commands := json.NewDecoder(channel.Commands)
	var spec map[string]any
	if err = commands.Decode(&spec); err != nil {
		return err
	}
	if _, ok := spec["credential"]; ok {
		return fmt.Errorf("credential exposed")
	}
	store := newWorkerStorage(ctx, channel, spec)
	defer store.Close()
	large := strings.Repeat("one line\n", 160000)
	done := make(chan error, 1)
	go func() { done <- store.post("/events", []byte(large)) }()
	resp, err := store.get("/entries?cache=1")
	if err != nil {
		return err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(body) != large || resp.Header.Get("X-Mira-Claude-Cache-Version") != "1" {
		return fmt.Errorf("bad streamed response: %v", err)
	}
	if err = <-done; err != nil {
		return err
	}
	if _, err = store.get("/control-plane"); err == nil {
		return fmt.Errorf("restricted endpoint allowed")
	}
	resp, err = store.get("/subkeys")
	if err != nil {
		return err
	}
	body, err = io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(body) != `{"subkeys":[]}` {
		return fmt.Errorf("invalid subkeys")
	}
	if err = json.NewEncoder(channel.Ack).Encode(map[string]any{"steerId": "ready", "accepted": true}); err != nil {
		return err
	}
	var cmd struct{ Action string }
	if err = commands.Decode(&cmd); err != nil {
		return err
	}
	if cmd.Action != "interrupt" {
		return fmt.Errorf("lost interrupt")
	}
	return nil
}
