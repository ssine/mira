package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ssine/mira/node/internal/accountegress"
)

type codexInstallation struct {
	Path                       string `json:"path"`
	Version                    string `json:"version,omitempty"`
	SHA256                     string `json:"sha256,omitempty"`
	AppServerSupported         bool   `json:"appServerSupported"`
	RemoteThreadStoreSupported bool   `json:"remoteThreadStoreSupported"`
	ValidationError            string `json:"validationError,omitempty"`
	ValidatedAt                string `json:"validatedAt"`
}

type desiredAppServer struct {
	Running          bool     `json:"running"`
	ListenURL        string   `json:"listenUrl"`
	CodexPath        string   `json:"codexPath"`
	CodexHome        string   `json:"codexHome"`
	PlaintextContext *bool    `json:"plaintextContext,omitempty"`
	ConfigOverrides  []string `json:"configOverrides"`
	EnvironmentFiles []string `json:"environmentFiles"`
	InheritEnv       []string `json:"inheritEnv"`
	Revision         int64    `json:"revision"`
}

type appServerInstance struct {
	runtimeID          string
	command            *exec.Cmd
	codex              codexInstallation
	requestedListenURL string
	listenURL          string
	codexHome          string
	configOverrides    []string
	environmentFiles   []string
	inheritEnv         []string
	startedAt          time.Time
	ready              bool
	done               chan struct{}
	output             outputBuffer
	releaseEgress      func()
	releaseEgressOnce  sync.Once
}

type appServerManager struct {
	residencyStatus      codexResidencyStatus
	residencyEvicting    bool
	residencyUnsupported *appServerInstance

	configuration     config
	egress            *accountegress.Manager
	mu                sync.Mutex
	nodeToken         string
	bindingID         string // actual binding, including the legacy default profile
	discovered        bool
	installations     []codexInstallation
	instance          *appServerInstance
	lastError         string
	activeThreads     map[string]bool
	threadManagement  map[string]string // thread ID -> handoff session; guarded by mu
	pendingTurns      map[string]accountPendingRequest
	managementSession string
	loginPending      bool
	transitioning     bool
	activityChecking  bool
	providerView      map[string]any
	plaintextContext  bool
	accountHome       string // latest desired Codex home; empty uses Codex's default
	subscription      codexSubscriptionCache
	runtimePreparing  bool
	runtimeCancel     context.CancelFunc
	runtimeRetryAt    time.Time
	runtimeInstall    func(context.Context) (string, error) // injectable preparation for tests
}

func (manager *appServerManager) setNodeCredential(token string) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	manager.nodeToken = token
}

func newAppServerManager(configuration config) *appServerManager {
	return &appServerManager{configuration: configuration}
}

func supportsAppServer() bool {
	return runtime.GOOS != "android"
}

func (manager *appServerManager) discover(ctx context.Context) error {
	manager.mu.Lock()
	if manager.discovered {
		manager.mu.Unlock()
		return nil
	}
	manager.discovered = true
	manager.mu.Unlock()
	if !supportsAppServer() {
		return nil
	}
	paths := managedCodexCandidates(manager.configuration.CodexBinary, manager.configuration.IdentityFile)
	seen := map[string]bool{}
	installations := []codexInstallation{}
	for _, candidate := range paths {
		absolute, err := filepath.Abs(candidate)
		if err != nil || seen[absolute] {
			continue
		}
		seen[absolute] = true
		installation := inspectCodex(ctx, absolute)
		installations = append(installations, installation)
		Log("inspected Codex installation", map[string]any{
			"path": absolute, "version": installation.Version,
			"appServerSupported":         installation.AppServerSupported,
			"remoteThreadStoreSupported": installation.RemoteThreadStoreSupported,
		})
	}
	manager.mu.Lock()
	manager.installations = installations
	manager.mu.Unlock()
	return nil
}

func inspectCodex(parent context.Context, path string) codexInstallation {
	installation := codexInstallation{Path: path, ValidatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	versionOutput, versionErr := backgroundCommand(exec.CommandContext(ctx, path, "--version")).CombinedOutput()
	helpOutput, helpErr := backgroundCommand(exec.CommandContext(ctx, path, "app-server", "--help")).CombinedOutput()
	if versionErr != nil || helpErr != nil {
		installation.ValidationError = strings.TrimSpace(fmt.Sprintf("version: %v; app-server help: %v", versionErr, helpErr))
		return installation
	}
	installation.Version = strings.TrimSpace(string(versionOutput))
	help := string(helpOutput)
	installation.AppServerSupported = strings.Contains(help, "--listen") && strings.Contains(help, "generate-json-schema")
	installation.RemoteThreadStoreSupported = supportsRemoteThreadStore(ctx, path)
	file, err := os.Open(path)
	if err == nil {
		defer file.Close()
		hash := sha256.New()
		if _, err := io.Copy(hash, file); err == nil {
			installation.SHA256 = hex.EncodeToString(hash.Sum(nil))
		}
	}
	return installation
}

func supportsRemoteThreadStore(ctx context.Context, path string) bool {
	return remoteStoreProbe(ctx, path).Run() == nil
}

func remoteStoreProbe(ctx context.Context, path string) *exec.Cmd {
	probe := exec.CommandContext(ctx, path,
		"-c", `experimental_thread_store.type="remote_http"`,
		"-c", `experimental_thread_store.endpoint="http://127.0.0.1:9"`,
		"-c", `experimental_thread_store.store_id="mira-probe"`,
		"features", "list",
	)
	return backgroundCommand(probe)
}

func (manager *appServerManager) installationsView() []codexInstallation {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return append([]codexInstallation(nil), manager.installations...)
}

func (manager *appServerManager) selectCodex(ctx context.Context, desired desiredAppServer) *codexInstallation {
	requiresRemoteStore := false
	for _, override := range desired.ConfigOverrides {
		if strings.HasPrefix(override, `experimental_thread_store.type="remote_http"`) {
			requiresRemoteStore = true
			break
		}
	}
	eligible := func(installation *codexInstallation) bool {
		return installation.AppServerSupported && (!requiresRemoteStore || installation.RemoteThreadStoreSupported)
	}
	if desired.CodexPath != "" {
		absolute, err := filepath.Abs(desired.CodexPath)
		if err == nil {
			for index := range manager.installations {
				if manager.installations[index].Path == absolute {
					if eligible(&manager.installations[index]) {
						return &manager.installations[index]
					}
					return nil
				}
			}
			installation := inspectCodex(ctx, absolute)
			manager.installations = append(manager.installations, installation)
			for index := range manager.installations {
				if manager.installations[index].Path == absolute {
					if eligible(&manager.installations[index]) {
						return &manager.installations[index]
					}
					return nil
				}
			}
		}
		return nil
	}
	for index := range manager.installations {
		if eligible(&manager.installations[index]) {
			return &manager.installations[index]
		}
	}
	return nil
}

func (manager *appServerManager) effectiveDesired(desired desiredAppServer) desiredAppServer {
	if desired.ListenURL == "" {
		desired.ListenURL = manager.configuration.AppServerListenURL
	}
	if desired.CodexHome == "" {
		desired.CodexHome = manager.configuration.AppServerCodexHome
	}
	// Server-provided overrides are deliberately non-secret. Local overrides
	// are appended after them so credentials stay on the Node and cannot be
	// replaced by central desired state.
	desired.ConfigOverrides = append(
		append([]string(nil), desired.ConfigOverrides...),
		manager.configuration.ConfigOverrides...,
	)
	return desired
}

type resolvedAppServerRuntime struct {
	environment      []string
	providerView     map[string]any
	configOverrides  []string
	plaintextContext bool
}

// resolveRuntimeConfig merges account provider files, managed credentials, and
// conditional Mira compatibility defaults. Official OpenAI accounts receive no
// plaintext/subagent overrides unless explicitly opted in.
func (manager *appServerManager) resolveRuntimeConfig(desired desiredAppServer) (resolvedAppServerRuntime, error) {
	managed, err := managedAccountOverrides(manager.configuration)
	if err != nil {
		return resolvedAppServerRuntime{}, err
	}
	probe := desired
	probe.ConfigOverrides = append(append([]string(nil), desired.ConfigOverrides...), managed...)
	environment, provider, envErr := prepareAccountEnvironment(manager.configuration, probe)
	providerID, _ := provider["id"].(string)
	home, _ := effectiveAccountHome(desired.CodexHome)
	defaults, plaintext := codexLauncherDefaultOverrides(providerID, home, desired.PlaintextContext)
	finalOverrides := make([]string, 0, len(defaults)+len(desired.ConfigOverrides)+len(managed))
	finalOverrides = append(finalOverrides, defaults...)
	finalOverrides = append(finalOverrides, desired.ConfigOverrides...)
	finalOverrides = append(finalOverrides, managed...)
	return resolvedAppServerRuntime{
		environment:      environment,
		providerView:     provider,
		configOverrides:  finalOverrides,
		plaintextContext: plaintext,
	}, envErr
}

func (manager *appServerManager) reconcile(ctx context.Context, desired desiredAppServer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !supportsAppServer() {
		return nil
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	desired = manager.effectiveDesired(desired)
	manager.accountHome = desired.CodexHome
	if manager.transitioning || manager.activityChecking || (manager.managementSession != "" && manager.instance == nil) {
		return nil
	}
	if !desired.Running {
		if err := manager.confirmAccountIdleLocked(ctx); err != nil {
			manager.lastError = err.Error()
			return err
		}
		if manager.runtimeCancel != nil {
			manager.runtimeCancel()
		}
		if err := manager.stopLocked(); err != nil {
			return err
		}
		// Stopped profiles expose provenance and missing variable names before
		// starting Codex. Parsing never exports configuration values.
		resolved, err := manager.resolveRuntimeConfig(desired)
		manager.providerView = resolved.providerView
		manager.plaintextContext = resolved.plaintextContext
		manager.lastError = ""
		if err != nil {
			manager.lastError = err.Error()
		}
		return nil
	}
	if desired.CodexPath == "" && manager.configuration.CodexBinary == "" {
		// Unconfigured managed execution always uses the pinned Mira runtime, not
		// whichever unrelated Codex happens to sort first on PATH.
		store, err := newCodexRuntimeStore(manager.configuration.IdentityFile)
		if err != nil {
			manager.lastError = err.Error()
			return err
		}
		binary, err := store.cached()
		if err != nil {
			manager.prepareRuntimeLocked(ctx, store)
			return nil
		}
		desired.CodexPath = binary
	}
	selected := manager.selectCodex(ctx, desired)
	if selected == nil || !selected.AppServerSupported {
		manager.lastError = "no validated Codex App Server installation found"
		return fmt.Errorf("%s", manager.lastError)
	}
	resolved, resolveErr := manager.resolveRuntimeConfig(desired)
	if manager.instance != nil && !channelClosed(manager.instance.done) {
		current := manager.instance
		if current.requestedListenURL == desired.ListenURL && current.codex.Path == selected.Path && current.codexHome == desired.CodexHome && stringSlicesEqual(current.configOverrides, resolved.configOverrides) && stringSlicesEqual(current.environmentFiles, desired.EnvironmentFiles) && stringSlicesEqual(current.inheritEnv, desired.InheritEnv) {
			return nil
		}
		if err := manager.confirmAccountIdleLocked(ctx); err != nil {
			manager.lastError = "配置变更等待账号空闲：" + err.Error()
			return fmt.Errorf("%s", manager.lastError)
		}
		if err := manager.stopLocked(); err != nil {
			return err
		}
	}
	return manager.startLocked(ctx, desired, *selected, resolved, resolveErr)
}

// Do not hold the manager lock or delay the reverse-channel heartbeat while a
// large optional runtime downloads. A later reconciliation starts the process.
func (manager *appServerManager) prepareRuntimeLocked(parent context.Context, store *codexRuntimeStore) {
	if manager.runtimePreparing || time.Now().Before(manager.runtimeRetryAt) {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	manager.runtimePreparing, manager.runtimeCancel = true, cancel
	manager.lastError = "preparing Codex runtime " + store.identity.Version
	install := manager.runtimeInstall
	if install == nil {
		install = func(ctx context.Context) (string, error) { return store.ensure(ctx, io.Discard) }
	}
	go func() {
		defer cancel()
		binary, err := install(ctx)
		var installation codexInstallation
		if err == nil {
			installation = inspectCodex(ctx, binary)
			if !installation.AppServerSupported || !installation.RemoteThreadStoreSupported {
				err = fmt.Errorf("downloaded Codex failed App Server/remote ThreadStore validation: %s", installation.ValidationError)
			}
		}
		manager.mu.Lock()
		defer manager.mu.Unlock()
		manager.runtimePreparing, manager.runtimeCancel = false, nil
		if err != nil {
			manager.lastError = "Codex runtime: " + err.Error()
			if ctx.Err() == nil {
				manager.runtimeRetryAt = time.Now().Add(time.Minute)
			}
			return
		}
		manager.runtimeRetryAt, manager.lastError = time.Time{}, ""
		manager.installations = append([]codexInstallation{installation}, manager.installations...)
	}()
}

func channelClosed(channel <-chan struct{}) bool {
	select {
	case <-channel:
		return true
	default:
		return false
	}
}

func stringSlicesEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func validateAppServerListenURL(value string) error {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "ws" || parsed.Port() == "" {
		return fmt.Errorf("App Server listen URL must be ws://loopback:PORT")
	}
	hostname := parsed.Hostname()
	if hostname != "localhost" {
		ip := net.ParseIP(hostname)
		if ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("App Server must listen on loopback")
		}
	}
	return nil
}

func availableAppServerListenURL(value string) (string, error) {
	if err := validateAppServerListenURL(value); err != nil {
		return "", err
	}
	parsed, _ := url.Parse(value)
	listener, err := net.Listen("tcp", parsed.Host)
	if err == nil {
		defer listener.Close()
		if parsed.Port() != "0" {
			return value, nil
		}
	} else if !appServerAddressInUse(err) {
		return "", fmt.Errorf("probe App Server listen URL: %w", err)
	}
	if listener == nil {
		listener, err = net.Listen("tcp", net.JoinHostPort(parsed.Hostname(), "0"))
		if err != nil {
			return "", fmt.Errorf("allocate App Server loopback port: %w", err)
		}
		defer listener.Close()
	}
	port := listener.Addr().(*net.TCPAddr).Port
	parsed.Host = net.JoinHostPort(parsed.Hostname(), strconv.Itoa(port))
	return parsed.String(), nil
}

func appServerAddressInUse(err error) bool {
	// Winsock reports WSAEADDRINUSE (10048), not the POSIX EADDRINUSE
	// value exported by syscall on Windows.
	return errors.Is(err, syscall.EADDRINUSE) ||
		(runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(10048)))
}

func appServerFailureMessage(instance *appServerInstance, fallback string) string {
	// Startup diagnostics can quote TOML credentials. Keep them in the bounded
	// local buffer rather than sending them into PostgreSQL.
	return fallback
}

func (manager *appServerManager) startLocked(ctx context.Context, desired desiredAppServer, codex codexInstallation, resolved resolvedAppServerRuntime, resolveErr error) error {
	manager.providerView = resolved.providerView
	manager.plaintextContext = resolved.plaintextContext
	if resolveErr != nil {
		manager.lastError = resolveErr.Error()
		return resolveErr
	}
	var egressEnvironment map[string]string
	var releaseEgress func()
	runtimeID, err := randomUUID()
	if err != nil {
		return err
	}
	if manager.bindingID != "" && manager.egress != nil {
		binding := managedStoreBinding(resolved.configOverrides, manager.nodeToken, runtimeID)
		if binding != nil {
			egressEnvironment, releaseEgress, err = manager.egress.AcquireCodex(manager.bindingID, *binding)
		} else {
			egressEnvironment, releaseEgress, err = manager.egress.Acquire(manager.bindingID)
		}
		if err != nil {
			manager.lastError = err.Error()
			return err
		}
	}
	releaseOnError := func() {
		if releaseEgress != nil {
			releaseEgress()
		}
	}
	environment := append([]string(nil), resolved.environment...)
	for key, value := range egressEnvironment {
		environment = append(environment, key+"="+value)
	}
	listenURL, err := availableAppServerListenURL(desired.ListenURL)
	if err != nil {
		manager.lastError = err.Error()
		releaseOnError()
		return err
	}
	arguments := []string{"app-server", "--listen", listenURL}
	if codex.RemoteThreadStoreSupported {
		override, err := codexAccountSQLiteOverride(manager.configuration.IdentityFile, codex.Path, manager.configuration.CodexAccountID, resolved.configOverrides)
		if err != nil {
			manager.lastError = err.Error()
			releaseOnError()
			return err
		}
		hasEnvironmentOverride := false
		for _, value := range environment {
			if strings.HasPrefix(value, "CODEX_SQLITE_HOME=") && value != "CODEX_SQLITE_HOME=" {
				hasEnvironmentOverride = true
			}
		}
		if override != "" && !hasEnvironmentOverride {
			arguments = append(arguments, "-c", override)
		}
	}
	for _, override := range resolved.configOverrides {
		arguments = append(arguments, "-c", override)
	}
	if egressEnvironment["MIRA_NODE_TOKEN"] != "" {
		arguments = append(arguments, "-c", "experimental_thread_store.endpoint="+strconv.Quote(accountegress.StoreEndpoint))
	}
	command := backgroundCommand(exec.Command(codex.Path, arguments...))
	command.WaitDelay = 3 * time.Second
	// The managed app-server normally has no terminal, while the official TUI
	// runs with one. Its terminal token is part of the User-Agent.
	hasTerm := false
	for _, value := range environment {
		if strings.HasPrefix(value, "TERM=") {
			hasTerm = true
			break
		}
	}
	if !hasTerm {
		environment = append(environment, "TERM=xterm-256color")
	}
	command.Env = environment
	if manager.nodeToken != "" && egressEnvironment["MIRA_NODE_TOKEN"] == "" {
		// The patched ThreadStore reads this environment variable when
		// bearer_token is omitted. It intentionally never appears in argv.
		command.Env = append(command.Env, "MIRA_NODE_TOKEN="+manager.nodeToken)
	}
	if desired.CodexHome != "" {
		if err := os.MkdirAll(desired.CodexHome, 0700); err != nil {
			releaseOnError()
			manager.lastError = fmt.Sprintf("create Codex home: %v", err)
			return fmt.Errorf("%s", manager.lastError)
		}
		command.Env = append(command.Env, "CODEX_HOME="+desired.CodexHome)
	}
	if manager.bindingID != "" {
		command.Env = append(command.Env, "MIRA_NODE_CODEX_ACCOUNT_ID="+manager.bindingID, "MIRA_NODE_CODEX_RUNTIME_ID="+runtimeID)
	}
	manager.activeThreads = map[string]bool{}
	manager.pendingTurns = map[string]accountPendingRequest{}
	instance := &appServerInstance{
		runtimeID:        runtimeID,
		environmentFiles: append([]string(nil), desired.EnvironmentFiles...), inheritEnv: append([]string(nil), desired.InheritEnv...),
		command: command, codex: codex, requestedListenURL: desired.ListenURL, listenURL: listenURL,
		codexHome: desired.CodexHome, configOverrides: append([]string(nil), resolved.configOverrides...),
		startedAt: time.Now().UTC(), done: make(chan struct{}), releaseEgress: releaseEgress,
	}
	command.Stdout = streamWriter{buffer: &instance.output, stream: "stdout"}
	command.Stderr = streamWriter{buffer: &instance.output, stream: "stderr"}
	releaseGuard, err := manager.egress.BindCommand(manager.bindingID, command, command.Stderr)
	if err != nil {
		manager.lastError = err.Error()
		releaseOnError()
		return err
	}
	defer releaseGuard()
	if err := command.Start(); err != nil {
		manager.lastError = err.Error()
		releaseOnError()
		return err
	}
	manager.instance = instance
	go func() {
		_ = command.Wait()
		if instance.releaseEgress != nil {
			instance.releaseEgressOnce.Do(instance.releaseEgress)
		}
		instance.output.flush()
		close(instance.done)
		manager.mu.Lock()
		if manager.instance == instance {
			manager.clearAccountActivityLocked()
		}
		manager.mu.Unlock()
	}()
	manager.mu.Unlock()
	err = waitForAppServer(ctx, instance)
	manager.mu.Lock()
	if err != nil {
		manager.lastError = appServerFailureMessage(instance, err.Error())
		_ = terminateProcess(command.Process, "SIGTERM")
		return fmt.Errorf("%s", manager.lastError)
	}
	instance.ready = true
	manager.lastError = ""
	Log("started Codex App Server", map[string]any{"listenUrl": listenURL, "requestedListenUrl": desired.ListenURL, "codexPath": codex.Path, "pid": command.Process.Pid})
	return nil
}

func appServerHealthURL(listenURL string) string {
	parsed, _ := url.Parse(listenURL)
	parsed.Scheme = "http"
	parsed.Path = "/healthz"
	parsed.RawQuery = ""
	return parsed.String()
}

// appServerReadyTimeout bounds startup of a live App Server. A cold derived
// SQLite migration/backfill for a large history can take well over 20 seconds;
// killing it then restarts the work from scratch in a loop. Exits are still
// detected immediately through instance.done.
var appServerReadyTimeout = 3 * time.Minute

func waitForAppServer(ctx context.Context, instance *appServerInstance) error {
	deadline := time.NewTimer(appServerReadyTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	healthURL := appServerHealthURL(instance.listenURL)
	client := &http.Client{Timeout: time.Second}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-instance.done:
			return fmt.Errorf("App Server exited before becoming ready")
		case <-deadline.C:
			return fmt.Errorf("App Server did not become ready at %s", healthURL)
		case <-ticker.C:
			response, err := client.Get(healthURL)
			if err == nil {
				response.Body.Close()
				if response.StatusCode >= 200 && response.StatusCode < 300 {
					return nil
				}
			}
		}
	}
}

func (manager *appServerManager) stopLocked() error {
	manager.transitioning = true
	defer func() { manager.transitioning = false }()
	instance := manager.instance
	if instance == nil {
		manager.clearAccountActivityLocked()
		return nil
	}
	manager.instance = nil
	if channelClosed(instance.done) {
		manager.clearAccountActivityLocked()
		return nil
	}
	if err := terminateProcess(instance.command.Process, "SIGTERM"); err != nil {
		if !channelClosed(instance.done) {
			manager.instance = instance
			return err
		}
	}
	manager.mu.Unlock()
	select {
	case <-instance.done:
	case <-time.After(5 * time.Second):
		_ = terminateProcess(instance.command.Process, "SIGKILL")
		<-instance.done
	}
	manager.mu.Lock()
	manager.clearAccountActivityLocked()
	Log("stopped Codex App Server", nil)
	return nil
}

func (manager *appServerManager) report() map[string]any {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if !supportsAppServer() {
		return map[string]any{"status": "unsupported"}
	}
	miraCLIPath := localMiraCLIPath()
	subscription := manager.subscription.read(manager.accountHome, time.Now())
	instance := manager.instance
	if instance == nil || channelClosed(instance.done) {
		status := "stopped"
		if manager.runtimePreparing {
			status = "starting"
		}
		return map[string]any{
			"status": status, "lastError": manager.lastError,
			"provider":         manager.providerView,
			"plaintextContext": manager.plaintextContext,
			"subscription":     subscription,
			"runtimePreparing": manager.runtimePreparing,
			"miraCliPath":      miraCLIPath,
		}
	}
	status := "starting"
	if instance.ready {
		status = "running"
	}
	return map[string]any{
		"status": status, "pid": instance.command.Process.Pid, "listenUrl": instance.listenURL,
		"runtimeId": instance.runtimeID, "busy": len(manager.activeThreads) > 0 || len(manager.pendingTurns) > 0 || manager.managementSession != "" || len(manager.threadManagement) > 0,
		"provider":         manager.providerView,
		"plaintextContext": manager.plaintextContext,
		"codexPath":        instance.codex.Path, "codexVersion": instance.codex.Version,
		"miraCliPath": miraCLIPath,
		"codexHome":   instance.codexHome, "configOverrideCount": len(instance.configOverrides),
		"startedAt": instance.startedAt.Format(time.RFC3339Nano), "lastError": manager.lastError,
		"memoryResidency": manager.residencyStatus,
		"subscription":    subscription,
	}
}

func (manager *appServerManager) readyListenURL() (string, bool) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.instance == nil || !manager.instance.ready || channelClosed(manager.instance.done) {
		return "", false
	}
	return manager.instance.listenURL, true
}

func (manager *appServerManager) close() {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.runtimeCancel != nil {
		manager.runtimeCancel()
	}
	_ = manager.stopLocked()
}
