package accountegress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
)

// The verified test controller runs as LocalSystem. All vendor executables
// run in the ordinary interactive user's token with isolated synthetic homes.
func TestWindowsServiceAndInteractiveRuntime(t *testing.T) {
	if os.Getenv("MIRA_TEST_WINDOWS_ENGINES") == "" {
		t.Skip("native dual-identity fixture")
	}
	var user windows.Token
	if e := windows.WTSQueryUserToken(windows.WTSGetActiveConsoleSessionId(), &user); e != nil {
		t.Fatal(e)
	}
	defer user.Close()
	if user.IsElevated() {
		limited, e := user.GetLinkedToken()
		if e != nil {
			t.Fatal(e)
		}
		defer limited.Close()
		user = limited
	}
	if user.IsElevated() {
		t.Fatal("ordinary user token required")
	}
	u, e := user.GetTokenUser()
	if e != nil {
		t.Fatal(e)
	}
	sid := u.User.Sid.String()
	// Put the fixture in a shared temporary directory. The privileged process
	// never executes a file from this directory.
	pf, e := windows.KnownFolderPath(windows.FOLDERID_Public, 0)
	if e != nil {
		t.Fatal(e)
	}
	dir, e := os.MkdirTemp(pf, "mira-network-test-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	sd, e := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + sid + ")")
	if e != nil {
		t.Fatal(e)
	}
	acl, _, e := sd.DACL()
	if e != nil {
		t.Fatal(e)
	}
	if e = windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); e != nil {
		t.Fatal(e)
	}
	id := "00000000-0000-4000-8000-000000000001"
	m := New(dir)
	defer m.Close()
	root := filepath.Join(m.root, id)
	if e = os.MkdirAll(root, 0700); e != nil {
		t.Fatal(e)
	}
	// Use a fake model receiver as an independently observable account gateway.
	seen := make(chan string, 128)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.ToLower(r.URL.Path)
		for marker, name := range map[string]string{"generatecontent": "agy", "/messages": "claude", "/responses": "codex"} {
			if strings.Contains(p, marker) {
				select {
				case seen <- name:
				default:
				}
			}
		}
		if r.Method == "CONNECT" {
			c, _, e := w.(http.Hijacker).Hijack()
			if e == nil {
				c.Close()
			}
			return
		}
		http.Error(w, "fixture", 401)
	}))
	defer proxy.Close()
	port := proxy.Listener.Addr().(*net.TCPAddr).Port
	cfg := storedConfig{Spec: Spec{Profile: ProfileClaude, Type: "http", Server: "fixture.example", Port: 1234, Enforcement: "required"}, ListenPort: port}
	raw, _ := json.Marshal(cfg)
	if e = writeAtomic(filepath.Join(root, "config.json"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	// Dynamic lifetime of test rules ensures all filters disappear on any exit.
	f, e := wf.New(&wf.Options{Dynamic: true})
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	var engineMap map[string]string
	if e := json.Unmarshal([]byte(os.Getenv("MIRA_TEST_WINDOWS_ENGINES")), &engineMap); e != nil {
		t.Fatal(e)
	}
	enginePaths := make([]string, 0, len(engineMap))
	for _, p := range engineMap {
		enginePaths = append(enginePaths, p)
	}
	path, _ := os.Executable()
	_, _, e = installAccountEngineRules(f, windowsBinding(m.root, id, sid, port), sid, port, nil, enginePaths, path, false)
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("GO_WANT_EGRESS_HELPER", "1")
	m.binary = path
	m.checkHealth = func(ctx context.Context, c storedConfig) error {
		return waitHealthy(ctx, c, &routeProfile{healthURL: "http://fixture.invalid/health", expected: map[int]bool{404: true}})
	}
	leaseID := "00000000-0000-4000-8000-000000000002"
	if _, e = m.Configure(leaseID, cfg.Spec); e != nil {
		t.Fatal(e)
	}
	leaseConfig, e := readStored(filepath.Join(m.root, leaseID, "config.json"))
	if e != nil {
		t.Fatal(e)
	}
	stop, e := m.ServeLocal(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	defer stop()
	defer func() {
		session, e := wf.New(nil)
		if e != nil {
			t.Error(e)
			return
		}
		defer session.Close()
		sub := wf.SublayerID(winGuardID(windowsBinding(m.root, leaseID, sid, leaseConfig.ListenPort)))
		rules, e := session.Rules()
		if e != nil {
			t.Error(e)
			return
		}
		for _, r := range rules {
			if r.Sublayer == sub {
				if e = session.DeleteRule(r.ID); e != nil {
					t.Error(e)
				}
			}
		}
		e = session.DeleteSublayer(sub)
		if e != nil && !errors.Is(e, syscall.Errno(windows.FWP_E_SUBLAYER_NOT_FOUND)) {
			t.Error(e)
		}
	}()
	lease := exec.Command(path, "-test.run=^TestInteractiveBorrowedPolicy$", "-test.v")
	lease.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(user)}
	lease.Env = append(os.Environ(), "MIRA_TEST_LEASE_DIR="+dir)
	if raw, e := lease.CombinedOutput(); e != nil {
		t.Fatalf("CLI could not borrow LocalSystem gateway/guard: %v %s", e, raw)
	}
	t.Log("ordinary Windows CLI borrowed the LocalSystem broker and enforced its prepared WFP policy")
	child := exec.Command(path, "-test.run=^TestInteractiveNativeEngines$", "-test.v")
	child.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(user)}
	child.Env = append(os.Environ(), "MIRA_TEST_NATIVE_WINDOWS_DIR="+dir, "MIRA_TEST_FIXTURE_PORT="+strconv.Itoa(port))
	out, e := child.CombinedOutput()
	if e != nil {
		t.Fatalf("ordinary-user entry: %v %s", e, out)
	}
	found := map[string]bool{}
	for len(seen) > 0 {
		found[<-seen] = true
	}
	if !found["agy"] || !found["claude"] || !found["codex"] {
		t.Fatalf("native models seen = %v, child: %s", found, out)
	}
	t.Log("native model requests from AGY, Claude and Codex reached the selected gateway")
	proxy.Close()
	outage := exec.Command(path, "-test.run=^TestInteractiveNativeEngines$", "-test.v")
	outage.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(user)}
	outage.Env = append(child.Env, "MIRA_TEST_GATEWAY_OUTAGE=1")
	if out, e := outage.CombinedOutput(); e != nil {
		t.Fatalf("outage: %v %s", e, out)
	}
	t.Log("all three native processes failed with the gateway closed; no direct accepts")
}
func TestInteractiveNativeEngines(t *testing.T) {
	dir := os.Getenv("MIRA_TEST_NATIVE_WINDOWS_DIR")
	if dir == "" {
		t.Skip("ordinary-user fixture")
	}
	if windows.GetCurrentProcessToken().IsElevated() {
		t.Fatal("refusing to run engines elevated")
	}
	var images map[string]string
	if e := json.Unmarshal([]byte(os.Getenv("MIRA_TEST_WINDOWS_ENGINES")), &images); e != nil {
		t.Fatal(e)
	}
	m := New(dir)
	port := os.Getenv("MIRA_TEST_FIXTURE_PORT")
	proxy := "http://127.0.0.1:" + port
	var ifaceIP string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && n.IP.IsPrivate() {
			ifaceIP = n.IP.String()
			break
		}
	}
	if ifaceIP == "" {
		t.Fatal("need a local address for the direct control")
	}
	origin, e := net.Listen("tcp4", net.JoinHostPort(ifaceIP, "0"))
	if e != nil {
		t.Fatal(e)
	}
	defer origin.Close()
	rejects := make(chan struct{}, 1)
	go func() {
		for {
			c, e := origin.Accept()
			if e != nil {
				return
			}
			c.Close()
			select {
			case rejects <- struct{}{}:
			default:
			}
		}
	}()
	url := "http://" + origin.Addr().String()
	for _, engine := range []string{"claude", "codex", "agy"} {
		t.Run(engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 16*time.Second)
			defer cancel()
			home := filepath.Join(dir, engine)
			if e := os.MkdirAll(home, 0700); e != nil {
				t.Fatal(e)
			}
			var args, env []string
			switch engine {
			case "claude":
				args = []string{"-p", "fixture", "--model", "sonnet", "--no-session-persistence"}
				env = []string{"ANTHROPIC_API_KEY=fixture", "ANTHROPIC_BASE_URL=" + url, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
			case "codex":
				args = []string{"exec", "--ephemeral", "--skip-git-repo-check", "-c", `model_provider="fixture"`, "-c", `model_providers.fixture.name="test"`, "-c", "model_providers.fixture.base_url=" + strconv.Quote(url), "-c", `model_providers.fixture.wire_api="responses"`, "-c", `model_providers.fixture.env_key="FIXTURE_API_KEY"`, "fixture"}
				env = []string{"CODEX_HOME=" + home, "FIXTURE_API_KEY=fixture"}
			case "agy":
				cfg := filepath.Join(home, ".gemini", "antigravity-cli")
				os.MkdirAll(cfg, 0700)
				os.WriteFile(filepath.Join(cfg, "settings.json"), []byte(`{"modelProvider":"gemini"}`), 0600)
				args = []string{"--print", "fixture", "--print-timeout", "12s"}
				env = []string{"GEMINI_API_KEY=fixture", "GOOGLE_GEMINI_BASE_URL=" + url, "AGY_CLI_DISABLE_AUTO_UPDATE=true", "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1"}
			}
			cmd := exec.CommandContext(ctx, images[engine], args...)
			cmd.Dir = home
			cmd.Env = append([]string{"SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + os.Getenv("PATH"), "TEMP=" + home, "TMP=" + home, "APPDATA=" + home, "LOCALAPPDATA=" + home, "USERPROFILE=" + home, "HOME=" + home, "HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy, "ALL_PROXY=" + proxy, "NO_PROXY="}, env...)
			release, e := m.BindCommand("00000000-0000-4000-8000-000000000001", cmd, os.Stderr)
			if e != nil {
				t.Fatal(e)
			}
			defer release()
			e = cmd.Run()
			var exit *exec.ExitError
			if !errors.As(e, &exit) {
				t.Fatalf("expected test API refusal: %v", e)
			}
			select {
			case <-rejects:
				t.Fatal("engine made a direct connection to the test origin")
			default:
			}
			fmt.Fprintln(os.Stderr, engine, "completed fixture")
		})
	}
}

func TestInteractiveBorrowedPolicy(t *testing.T) {
	root := os.Getenv("MIRA_TEST_LEASE_DIR")
	if root == "" {
		t.Skip("broker test child")
	}
	cli, e := NewOffline(root, "disabled-private-gateway")
	if e != nil {
		t.Fatal(e)
	}
	defer cli.Close()
	id := "00000000-0000-4000-8000-000000000002"
	env, done, e := cli.Acquire(id)
	if e != nil {
		t.Fatal(e)
	}
	defer done()
	path, _ := os.Executable()
	cmd := exec.Command(path, "egress-guard-probe", strings.Split(env["HTTPS_PROXY"], ":")[2])
	cmd.Env = append(os.Environ(), EnvList(env)...)
	release, e := cli.BindCommand(id, cmd, os.Stderr)
	if e != nil {
		t.Fatal(e)
	}
	defer release()
	if e = cmd.Run(); e != nil {
		t.Fatal(e)
	}
}
