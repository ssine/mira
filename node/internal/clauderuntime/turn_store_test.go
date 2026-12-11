package clauderuntime

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ssine/mira/node/internal/procgroup"
)

// Exercise the same inherited stream types as a real Node.js turn, including
// concurrent reads and writes larger than an HTTP/2 flow-control window.
func TestNodeTurnStoreOverPipes(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("requires Node.js")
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
			io.WriteString(w, large)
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
	dir := t.TempDir()
	asset, _ := assets.ReadFile("assets/node-store.mjs")
	if err = os.WriteFile(filepath.Join(dir, "node-store.mjs"), asset, 0600); err != nil {
		t.Fatal(err)
	}
	const script = `import {openNodeStore} from "./node-store.mjs";
import {createInterface} from "node:readline";
const pipe=openNodeStore();
const lines=createInterface({input:pipe.control});
let spec;
for await(const line of lines) {
  const value=JSON.parse(line);
  if(!spec){
    spec=value;
    if("credential" in spec)throw Error("credential exposed");
    const body="one line\n".repeat(160000);
    const [events,entries,blocked]=await Promise.all([
      pipe.request("/events",{method:"POST",body}),
      pipe.request("/entries?cache=1",{method:"GET"}),
      pipe.request("/control-plane",{method:"GET"}),
    ]);
    await events.body?.cancel();
    const subkeys=await (await pipe.request("/subkeys",{method:"GET"})).json();
    if(subkeys.subkeys.length!==0)throw Error("invalid subkeys");
    if(events.status!==200||entries.headers.get("X-Mira-Claude-Cache-Version")!=="1"||await entries.text()!==body||blocked.status!==404)throw Error("invalid response");
    pipe.control.write(JSON.stringify({steerId:"ready",accepted:true})+"\n");
  }else if(value.action==="interrupt"){
    break;
  }
}
pipe.close();`
	if err = os.WriteFile(filepath.Join(dir, "test.mjs"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, filepath.Join(dir, "test.mjs"))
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
