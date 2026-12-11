//go:build linux && !android

package accountegress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cilium/ebpf"
	"golang.org/x/net/dns/dnsmessage"
)

func dnsReply(question dnsmessage.Question, ttl uint32) ([]byte, error) {
	m := dnsmessage.Message{Header: dnsmessage.Header{Response: true}, Questions: []dnsmessage.Question{question}, Answers: []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: question.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: ttl}, Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, 11}}}}}
	return m.Pack()
}
func TestLinuxGuardBPFSpecAndEngineResolution(t *testing.T) {
	spec, err := ebpf.LoadCollectionSpecFromReader(bytes.NewReader(guardObject))
	if err != nil {
		t.Fatalf("load embedded guard.bpf: %v", err)
	}
	if spec.Maps["engines"] == nil || spec.Maps["config"] == nil || spec.Maps["events"] == nil || spec.Maps["lost"] == nil || spec.Maps["resolvers"] == nil {
		t.Fatalf("missing expected maps in guard.bpf: %v", spec.Maps)
	}
	if spec.Maps["images"] != nil {
		t.Fatal("legacy tool-allowlist images map must not remain in guard.bpf")
	}
	for _, prog := range []string{"connect4", "connect6", "send4", "send6", "local_connect", "local_send", "family", "dns_answer"} {
		if spec.Programs[prog] == nil {
			t.Fatalf("missing BPF program %s", prog)
		}
	}
	if guardPolicyDigest() == "" {
		t.Fatal("empty guard policy digest")
	}

	dir := t.TempDir()
	elfPath := filepath.Join(dir, "agy-1.5.25")
	if err := os.WriteFile(elfPath, []byte("\x7fELFfixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(dir, "agy")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\n# pinned\nexport AGY_CLI_DISABLE_AUTO_UPDATE=true\nexec \"${0%/*}/agy-1.5.25\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := resolveLinuxEngineImage(wrapper)
	if err != nil || got != elfPath {
		t.Fatalf("resolveLinuxEngineImage(wrapper) = %q, %v; want %q", got, err, elfPath)
	}
	linkPath := filepath.Join(dir, "agy-link")
	if err := os.Symlink(elfPath, linkPath); err != nil {
		t.Fatal(err)
	}
	got, err = resolveLinuxEngineImage(linkPath)
	if err != nil || got != elfPath {
		t.Fatalf("resolveLinuxEngineImage(symlink) = %q, %v; want %q", got, err, elfPath)
	}
	badScript := filepath.Join(dir, "bad.sh")
	if err := os.WriteFile(badScript, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveLinuxEngineImage(badScript); !errors.Is(err, errGuardUnsupported) {
		t.Fatalf("arbitrary script error = %v, want errGuardUnsupported", err)
	}
	if err := registerLinuxEngines(dir, []string{elfPath}, nil); err != nil {
		t.Fatalf("registerLinuxEngines with missing legacy engines pin = %v, want nil", err)
	}
}

func TestScopedDNSEvidence(t *testing.T) {
	cache := dnsAnswers{}
	at := time.Now()
	ip := netip.MustParseAddr("192.0.2.11")
	for _, n := range []string{"one.example.", "two.example."} {
		p, _ := dnsReply(dnsmessage.Question{Name: dnsmessage.MustNewName(n), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}, 2)
		cache.observe("process-A", at, p)
	}
	if len(cache.candidates("process-A", ip, at)) != 2 || len(cache.candidates("other", ip, at)) != 0 || len(cache.candidates("process-A", ip, at.Add(3*time.Second))) != 0 {
		t.Fatal("PID lifetime / TTL isolation failed")
	}
}
func TestKernelAdmissionAndDNS(t *testing.T) {
	dir := os.Getenv("MIRA_TEST_LINUX_GUARD")
	if dir == "" {
		t.Skip("isolated cgroup/network fixture only")
	}
	id := "20000000-0000-4000-8000-000000000001"
	m := New(dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	end := make(chan struct{})
	go func() { defer close(end); watchAccountAudit(ctx, m.root, id, 43371) }()
	dns, e := net.ListenPacket("udp4", "127.0.0.53:53")
	if e != nil {
		t.Fatal(e)
	}
	defer dns.Close()
	go func() {
		var b [512]byte
		for {
			n, a, e := dns.ReadFrom(b[:])
			if e != nil {
				return
			}
			var msg dnsmessage.Message
			if msg.Unpack(b[:n]) != nil || len(msg.Questions) != 1 {
				continue
			}
			reply, _ := dnsReply(msg.Questions[0], 15)
			copy(reply[:2], b[:2])
			dns.WriteTo(reply, a)
		}
	}()
	ln, e := net.Listen("tcp4", "127.0.0.1:43371")
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLinuxFixtureEngine$", "-test.v")
	cmd.Env = append(os.Environ(), "MIRA_TEST_ENGINE_CHILD=1", "HTTPS_PROXY=http://127.0.0.1:43371")
	release, e := m.BindCommand(id, cmd, os.Stderr)
	if e != nil {
		t.Fatal(e)
	}
	defer release()
	out, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatalf("child: %v %s", e, out)
	}
	deadline := time.Now().Add(4 * time.Second)
	found := false
	for time.Now().Before(deadline) && !found {
		time.Sleep(100 * time.Millisecond)
		batch, e := m.readJournal(id, JournalCursor{})
		if e != nil {
			t.Fatal(e)
		}
		for _, c := range batch.Records {
			if c.Scope == "guard-denied" && c.Address == "192.0.2.11" && c.Source == "dns" && len(c.Candidates) == 1 && c.Candidates[0] == "fixture.example" {
				found = true
			}
		}
	}
	cancel()
	<-end
	if !found {
		t.Errorf("no process-scoped DNS association in %s", filepath.Join(m.root, id, "connections.jsonl"))
	}
}
func TestLinuxFixtureEngine(t *testing.T) {
	if os.Getenv("MIRA_TEST_ENGINE_CHILD") != "1" {
		t.Skip("child only")
	}
	dns, e := net.DialTimeout("udp4", "127.0.0.53:53", time.Second)
	if e != nil {
		t.Fatal(e)
	}
	defer dns.Close()
	q := dnsmessage.Message{Header: dnsmessage.Header{ID: 1}, Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName("fixture.example."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}}}
	packet, _ := q.Pack()
	dns.SetDeadline(time.Now().Add(time.Second))
	if _, e = dns.Write(packet); e != nil {
		t.Fatal(e)
	}
	var buf [512]byte
	if _, e = dns.Read(buf[:]); e != nil {
		t.Fatal(e)
	}
	c, e := net.DialTimeout("tcp4", "127.0.0.1:43371", time.Second)
	if e != nil {
		t.Fatal(e)
	}
	c.Close()
	for _, addr := range []string{"192.0.2.11:443", "127.0.0.1:" + strconv.Itoa(43372), "[::1]:443"} {
		c, e = net.DialTimeout("tcp", addr, time.Second)
		if c != nil {
			c.Close()
		}
		if !errors.Is(e, syscall.EPERM) {
			t.Fatalf("destination %s error = %v", addr, e)
		}
	}
}

// Run the packaged engine against a synthetic endpoint in an isolated network.
func TestNativeLinuxEngineCommand(t *testing.T) {
	root := os.Getenv("MIRA_TEST_NATIVE_DIR")
	if root == "" {
		t.Skip("isolated native acceptance")
	}
	var args []string
	if e := json.Unmarshal([]byte(os.Getenv("MIRA_TEST_NATIVE_ARGS")), &args); e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command(os.Getenv("MIRA_TEST_NATIVE_IMAGE"), args...)
	cmd.Env = os.Environ()
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cleanup, e := New(root).BindCommand("20000000-0000-4000-8000-000000000001", cmd, os.Stderr)
	if e != nil {
		t.Fatal(e)
	}
	defer cleanup()
	if e = cmd.Run(); e != nil {
		t.Fatal(e)
	}
}

// Invoked from an ordinary WSL terminal against a disposable prepared account.
func TestWSLTerminalGuard(t *testing.T) {
	root := os.Getenv("MIRA_TEST_WSL_TERMINAL_DIR")
	if root == "" {
		t.Skip("requires the WSL terminal outside the user manager and a prepared cgroup")
	}
	raw, err := os.ReadFile("/proc/self/cgroup")
	if err != nil || strings.TrimSpace(string(raw)) != "0::/non-systemd" {
		t.Fatal("expected the ordinary WSL terminal cgroup")
	}
	m, err := NewOffline(root, "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	const id = "20000000-0000-4000-8000-000000000001"
	cfg, err := readStored(filepath.Join(m.configRoot(), id, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "egress-guard-probe", strconv.Itoa(cfg.ListenPort))
	cmd.Env = append(os.Environ(), EnvList(m.environment(valueFor(cfg)))...)
	release, err := m.BindCommand(id, cmd, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err = cmd.Run(); err != nil {
		t.Fatal(err)
	}
}
