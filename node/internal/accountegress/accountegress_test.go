package accountegress

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "egress-guard-probe" {
		if ProbeGuard(os.Args[2:]) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("GO_WANT_EGRESS_HELPER") == "1" && len(os.Args) > 1 && os.Args[1] == "run" {
		runEgressHelper()
		return
	}
	os.Exit(m.Run())
}

func TestAcquireSharesReadyGateway(t *testing.T) {
	manager, id := testManager(t)
	spec := Spec{Type: "http", Server: "proxy.example", Port: 9000, Profile: ProfileClaude}
	if _, err := manager.Configure(id, spec); err != nil {
		t.Fatal(err)
	}
	first, releaseFirst, err := manager.Acquire(id)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseFirst()
	started := time.Now()
	second, releaseSecond, err := manager.Acquire(id)
	if err != nil {
		t.Fatalf("reusing a healthy account gateway failed after %s: %v", time.Since(started), err)
	}
	defer releaseSecond()
	if second["HTTPS_PROXY"] != first["HTTPS_PROXY"] {
		t.Fatalf("acquisitions did not share a gateway: %v != %v", second, first)
	}
	status, err := manager.Status(id)
	if err != nil || status["refs"] != 2 || status["running"] != true {
		t.Fatalf("shared gateway status: %#v %v", status, err)
	}
	releaseSecond()
	releaseSecond() // Releasing one acquisition is idempotent.
	status, err = manager.Status(id)
	if err != nil || status["refs"] != 1 || status["running"] != true {
		t.Fatalf("releasing one caller stopped another caller's gateway: %#v %v", status, err)
	}
}

func TestConcurrentAcquireSharesGateway(t *testing.T) {
	manager, id := testManager(t)
	spec := Spec{Type: "http", Server: "proxy.example", Port: 9000, Profile: ProfileClaude}
	if _, err := manager.Configure(id, spec); err != nil {
		t.Fatal(err)
	}
	const callers = 8
	type result struct {
		env     map[string]string
		release func()
		err     error
	}
	results := make(chan result, callers)
	start := make(chan struct{})
	for range callers {
		go func() {
			<-start
			env, release, err := manager.Acquire(id)
			results <- result{env, release, err}
		}()
	}
	close(start)
	proxy := ""
	for range callers {
		value := <-results
		if value.err != nil {
			t.Errorf("concurrent acquire: %v", value.err)
			continue
		}
		defer value.release()
		if proxy == "" {
			proxy = value.env["HTTPS_PROXY"]
		} else if value.env["HTTPS_PROXY"] != proxy {
			t.Errorf("concurrent callers received different gateways")
		}
	}
	status, err := manager.Status(id)
	if err != nil || status["refs"] != callers || status["running"] != true {
		t.Fatalf("concurrent gateway status: %#v %v", status, err)
	}
}

func TestAcquireCanRetryAfterStartFailure(t *testing.T) {
	manager, id := testManager(t)
	spec := Spec{Type: "http", Server: "proxy.example", Port: 9000, Profile: ProfileClaude}
	binary := manager.binary
	manager.binary = filepath.Join(t.TempDir(), "missing-sing-box")
	if _, err := manager.Configure(id, spec); err == nil || !strings.Contains(err.Error(), "start account egress:") {
		t.Fatalf("missing executable error: %v", err)
	}
	status, err := manager.Status(id)
	if err != nil || status["refs"] != 0 || status["running"] != false {
		t.Fatalf("failed startup left an active gateway: %#v %v", status, err)
	}
	manager.binary = binary
	_, release, err := manager.Acquire(id)
	if err != nil {
		t.Fatalf("retry after restoring executable: %v", err)
	}
	defer release()
}

func TestConcurrentAcquireReceivesStartupFailure(t *testing.T) {
	manager, id := testManager(t)
	if _, err := manager.Configure(id, Spec{Type: "http", Server: "proxy.example", Port: 9000, Profile: ProfileClaude}); err != nil {
		t.Fatal(err)
	}
	probe := manager.checkHealth
	failure := errors.New("upstream health failed")
	gate := make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(gate) })
	manager.checkHealth = func(ctx context.Context, _ storedConfig) error {
		select {
		case <-gate:
			return failure
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	const callers = 8
	results := make(chan error, callers)
	for range callers {
		go func() {
			_, release, err := manager.Acquire(id)
			if release != nil {
				release()
			}
			results <- err
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, err := manager.Status(id)
		if err != nil {
			t.Fatal(err)
		}
		if status["refs"] == callers {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("callers did not all wait for startup: %#v", status)
		}
		time.Sleep(time.Millisecond)
	}
	unblock.Do(func() { close(gate) })
	for range callers {
		if err := <-results; !errors.Is(err, failure) {
			t.Errorf("startup failure was not shared: %v", err)
		}
	}
	manager.checkHealth = probe
	_, release, err := manager.Acquire(id)
	if err != nil {
		t.Fatalf("retry after failed health check: %v", err)
	}
	defer release()
}

func TestConfigureAcquireReleaseAndDelete(t *testing.T) {
	manager, id := testManager(t)
	spec := Spec{Type: "socks5", Server: "proxy.example", Port: 8022, Username: "user", Password: "secret", Profile: ProfileClaude}
	public, err := manager.Configure(id, spec)
	if err != nil {
		t.Fatal(err)
	}
	if public.HasPassword != true || public.Profile != ProfileClaude {
		t.Fatalf("unexpected public spec: %#v", public)
	}
	withoutPassword := spec
	withoutPassword.Password = ""
	if _, err := manager.Configure(id, withoutPassword); err != nil {
		t.Fatal(err)
	}
	root, _ := manager.accountRoot(id)
	info, err := os.Stat(filepath.Join(root, "config.json"))
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("private config permissions: %v %v", info, err)
	}
	stored, err := readStored(filepath.Join(root, "config.json"))
	if err != nil || stored.Spec.Password != "secret" {
		t.Fatalf("password was not preserved: %#v %v", stored, err)
	}
	env, release, err := manager.Acquire(id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(env["HTTPS_PROXY"], "http://127.0.0.1:") || env["NO_PROXY"] != "" || env["ALL_PROXY"] != env["HTTPS_PROXY"] {
		t.Fatalf("unexpected environment: %#v", env)
	}
	status, err := manager.Status(id)
	if err != nil || status["running"] != true {
		t.Fatalf("status: %#v %v", status, err)
	}
	release()
	status, err = manager.Status(id)
	if err != nil || status["running"] != false {
		t.Fatalf("released status: %#v %v", status, err)
	}
	if err := manager.Delete(id); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Status(id); !os.IsNotExist(err) {
		t.Fatalf("deleted config remains: %v", err)
	}
}

func TestGeneratedConfigRoutesOnlyProfileAndFallsBackDirect(t *testing.T) {
	manager, id := testManager(t)
	spec := Spec{Type: "http", Server: "proxy.example", Port: 9000, Profile: ProfileMafia}
	if _, err := manager.Configure(id, spec); err != nil {
		t.Fatal(err)
	}
	root, _ := manager.accountRoot(id)
	data, err := os.ReadFile(filepath.Join(root, "sing-box.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	route := config["route"].(map[string]any)
	if route["final"] != "direct" {
		t.Fatalf("final route = %#v", route["final"])
	}
	rules := route["rules"].([]any)
	first := rules[0].(map[string]any)
	if first["domain"].([]any)[0] != "api.appintheloop.com" || first["outbound"] != "remote" {
		t.Fatalf("unexpected first rule: %#v", first)
	}
}

func TestGeneratedOpenAIConfigRoutesChatGPTAndFallsBackDirect(t *testing.T) {
	manager, id := testManager(t)
	spec := Spec{Type: "http", Server: "proxy.example", Port: 9000, Profile: ProfileOpenAI}
	if _, err := manager.Configure(id, spec); err != nil {
		t.Fatal(err)
	}
	root, _ := manager.accountRoot(id)
	data, err := os.ReadFile(filepath.Join(root, "sing-box.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	route := config["route"].(map[string]any)
	if route["final"] != "direct" {
		t.Fatalf("final route = %#v", route["final"])
	}
	rules := route["rules"].([]any)
	first := rules[0].(map[string]any)
	suffixes := first["domain_suffix"].([]any)
	if !containsString(suffixes, "openai.com") || !containsString(suffixes, "chatgpt.com") || first["outbound"] != "remote" {
		t.Fatalf("unexpected first rule: %#v", first)
	}
}

func containsString(values []any, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func TestValidation(t *testing.T) {
	base := Spec{Type: "socks5", Server: "proxy.example", Port: 1, Username: "u", Password: "p", Profile: ProfileClaude}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Spec){
		func(value *Spec) { value.Type = "socks" },
		func(value *Spec) { value.Port = 0 },
		func(value *Spec) { value.Username = "" },
		func(value *Spec) { value.Profile = "unknown" },
	} {
		value := base
		mutate(&value)
		if value.Validate() == nil {
			t.Fatalf("accepted %#v", value)
		}
	}
}

func testManager(t *testing.T) (*Manager, string) {
	t.Helper()
	// Run a native helper on every platform, including Windows without a shell.
	t.Setenv("MIRA_NODE_SING_BOX", os.Args[0])
	t.Setenv("GO_WANT_EGRESS_HELPER", "1")
	manager := New(t.TempDir())
	manager.preparePeer = nil // shared unit tests never install host policy
	manager.idleTimeout = 0
	manager.checkHealth = func(ctx context.Context, config storedConfig) error {
		// Exercise the real proxy health loop without depending on public APIs.
		return waitHealthy(ctx, config, &routeProfile{
			healthURL: "http://account-egress.test/health",
			expected:  map[int]bool{http.StatusNotFound: true},
		})
	}
	t.Cleanup(manager.Close)
	return manager, "00000000-0000-4000-8000-000000000001"
}

func runEgressHelper() {
	configPath := ""
	for index, value := range os.Args {
		if value == "-c" && index+1 < len(os.Args) {
			configPath = os.Args[index+1]
		}
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		os.Exit(2)
	}
	var config struct {
		Inbounds []struct {
			ListenPort int `json:"listen_port"`
		} `json:"inbounds"`
	}
	if json.Unmarshal(data, &config) != nil || len(config.Inbounds) == 0 {
		os.Exit(2)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(config.Inbounds[0].ListenPort))
	if err != nil {
		os.Exit(2)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusNotFound)
	})}
	_ = server.Serve(listener)
}

func TestOfflineManagerRunsPrivateGatewayIndependentOfNode(t *testing.T) {
	node, id := testManager(t)
	spec := Spec{Type: "http", Server: "proxy.example", Port: 9000, Username: "u", Password: "secret", Profile: ProfileClaude}
	if _, err := node.Configure(id, spec); err != nil {
		t.Fatal(err)
	}
	nodeEnv, releaseNode, err := node.Acquire(id)
	if err != nil {
		t.Fatal(err)
	}
	offline, err := NewOffline(filepath.Dir(node.root), "")
	if err != nil {
		t.Fatal(err)
	}
	offline.checkHealth = node.checkHealth
	if !offline.Configured(id) {
		t.Fatal("offline manager did not see the Node's egress configuration")
	}
	public, err := offline.PublicConfig(id)
	if err != nil || public == nil || public.Server != "proxy.example" || !public.HasPassword {
		t.Fatalf("public config: %#v %v", public, err)
	}
	own, releaseOwn, err := offline.Acquire(id)
	if err != nil {
		t.Fatalf("offline gateway: %v", err)
	}
	if own["HTTPS_PROXY"] == nodeEnv["HTTPS_PROXY"] {
		t.Fatalf("offline gateway borrowed the Node listener %v", own)
	}
	// The Node stopping its idle gateway must not affect the CLI's gateway.
	releaseNode()
	if status, _ := node.Status(id); status["running"] != false {
		t.Fatalf("Node gateway still running: %#v", status)
	}
	proxyURL := strings.TrimPrefix(own["HTTPS_PROXY"], "http://")
	connection, err := net.DialTimeout("tcp", proxyURL, time.Second)
	if err != nil {
		t.Fatalf("CLI gateway stopped with the Node's: %v", err)
	}
	connection.Close()
	stored, err := readStored(filepath.Join(node.root, id, "config.json"))
	if err != nil || "http://127.0.0.1:"+strconv.Itoa(stored.ListenPort) != nodeEnv["HTTPS_PROXY"] || stored.Spec.Password != "secret" {
		t.Fatalf("Node configuration was modified: %#v %v", stored, err)
	}
	private := offline.root
	releaseOwn()
	offline.Close()
	if _, err := os.Stat(private); !os.IsNotExist(err) {
		t.Fatalf("private gateway directory remains: %v", err)
	}
	if _, err := net.DialTimeout("tcp", proxyURL, 200*time.Millisecond); err == nil {
		t.Fatal("CLI gateway still listening after Close")
	}
}

// A caller arriving while the last holder's gateway is still exiting must get a
// fresh, listening gateway rather than the one about to disappear.
func TestAcquireWhileReleasedGatewayIsExiting(t *testing.T) {
	manager, id := testManager(t)
	spec := Spec{Type: "http", Server: "proxy.example", Port: 9000, Profile: ProfileClaude}
	if _, err := manager.Configure(id, spec); err != nil {
		t.Fatal(err)
	}
	exiting, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	manager.exitHook = func() {
		once.Do(func() {
			close(exiting)
			<-resume
		})
	}
	_, release, err := manager.Acquire(id)
	if err != nil {
		t.Fatal(err)
	}
	go release()
	<-exiting
	type result struct {
		env     map[string]string
		release func()
		err     error
	}
	acquired := make(chan result, 1)
	go func() {
		env, release, err := manager.Acquire(id)
		acquired <- result{env, release, err}
	}()
	select {
	case value := <-acquired:
		if value.err == nil {
			value.release()
		}
		t.Fatalf("acquire joined an exiting gateway: %v", value.err)
	case <-time.After(300 * time.Millisecond):
	}
	close(resume)
	value := <-acquired
	if value.err != nil {
		t.Fatal(value.err)
	}
	defer value.release()
	connection, err := net.DialTimeout("tcp", strings.TrimPrefix(value.env["HTTPS_PROXY"], "http://"), time.Second)
	if err != nil {
		t.Fatalf("acquired gateway is not listening: %v", err)
	}
	connection.Close()
	if status, _ := manager.Status(id); status["running"] != true || status["refs"] != 1 {
		t.Fatalf("status after restart: %#v", status)
	}
}

func TestWarmGatewayReusedThenEvicted(t *testing.T) {
	m, id := testManager(t)
	m.idleTimeout = 350 * time.Millisecond
	spec := Spec{Type: "http", Server: "proxy.example", Port: 9000, Profile: ProfileClaude}
	if _, err := m.Configure(id, spec); err != nil {
		t.Fatal(err)
	}
	_, release, err := m.Acquire(id)
	if err != nil {
		t.Fatal(err)
	}
	done := m.entries[id].done
	release()
	_, release, err = m.Acquire(id)
	if err != nil {
		t.Fatal(err)
	}
	if m.entries[id].done != done {
		t.Fatal("restarted warm gateway")
	}
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("idle gateway still running")
	}
	_, release, err = m.Acquire(id)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err = m.Delete(id); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Status(id); !os.IsNotExist(err) {
		t.Fatal("deleted warm account persisted")
	}
}
