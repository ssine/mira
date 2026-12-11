// Package accountegress owns account-scoped local proxy gateways.
package accountegress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"

	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ProfileGoogle = "google"
	ProfileClaude = "claude"
	ProfileMafia  = "mafia"
	ProfileOpenAI = "openai"
)

var (
	accountIDPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	usernamePattern  = regexp.MustCompile(`^[^\s:@]{1,256}$`)
)

// Spec is the secret account-local remote proxy configuration.
type Spec struct {
	Enforcement string `json:"enforcement,omitempty"`
	Type        string `json:"type"`
	Server      string `json:"server"`
	Port        int    `json:"port"`
	Username    string `json:"username,omitempty"`
	Password    string `json:"password,omitempty"`
	Profile     string `json:"profile"`
}

// PublicSpec is safe to persist in Server metadata and render in the Web UI.
type PublicSpec struct {
	Enforcement string `json:"enforcement,omitempty"`
	Type        string `json:"type"`
	Server      string `json:"server"`
	Port        int    `json:"port"`
	Username    string `json:"username,omitempty"`
	Profile     string `json:"profile"`
	HasPassword bool   `json:"hasPassword"`
}

func (spec Spec) Validate() error {
	if spec.Enforcement != "" && spec.Enforcement != "auto" && spec.Enforcement != "required" {
		return errors.New("unknown account egress enforcement mode")
	}
	if spec.Type != "socks5" && spec.Type != "http" {
		return errors.New("egress type must be socks5 or http")
	}
	if spec.Server == "" || len(spec.Server) > 253 || strings.ContainsAny(spec.Server, "\r\n\t /") {
		return errors.New("egress server is invalid")
	}
	if spec.Port < 1 || spec.Port > 65535 {
		return errors.New("egress port is invalid")
	}
	if spec.Username != "" && !usernamePattern.MatchString(spec.Username) {
		return errors.New("egress username is invalid")
	}
	if spec.Username == "" && spec.Password != "" {
		return errors.New("egress password requires a username")
	}
	if len(spec.Username) > 256 || len(spec.Password) > 1024 || strings.ContainsAny(spec.Password, "\r\n\x00") {
		return errors.New("egress credentials are invalid")
	}
	if profileFor(spec.Profile) == nil {
		return errors.New("unknown egress route profile")
	}
	return nil
}

func (spec Spec) Public() PublicSpec {
	return PublicSpec{
		Enforcement: spec.Enforcement, Type: spec.Type, Server: spec.Server, Port: spec.Port,
		Username: spec.Username, Profile: spec.Profile, HasPassword: spec.Password != "",
	}
}

type routeProfile struct {
	exactDomains   []string
	domainSuffixes []string
	domainKeywords []string
	ipCIDRs        []string
	healthURL      string
	expected       map[int]bool
}

func profileFor(name string) *routeProfile {
	switch name {
	case ProfileGoogle:
		return &routeProfile{
			exactDomains:   []string{"accounts.google.com", "oauth2.googleapis.com", "generativelanguage.googleapis.com", "cloudcode-pa.googleapis.com", "daily-cloudcode-pa.googleapis.com", "antigravity.google"},
			domainSuffixes: []string{"googleapis.com", "gstatic.com", "antigravity.google"},
			healthURL:      "https://generativelanguage.googleapis.com/v1beta/models",
			expected:       map[int]bool{http.StatusOK: true, http.StatusForbidden: true, http.StatusUnauthorized: true},
		}
	case ProfileClaude:
		return &routeProfile{
			exactDomains: []string{
				"anthropic-com.ghost.io",
				"anthropic.com.cdn.cloudflare.net",
				"servd-anthropic-website.b-cdn.net",
			},
			domainSuffixes: []string{
				"anthropic.com",
				"claude.ai",
				"claude.com",
				"claude.app",
				"clau.de",
				"claudeusercontent.com",
				"claudemcpcontent.com",
				"claudemcpclient.com",
				"challenges.cloudflare.com",
				"sentry.io",
				"statsigapi.net",
				"intercom.io",
				"intercomcdn.com",
			},
			domainKeywords: []string{"datadog", "sentry", "sift"},
			ipCIDRs: []string{
				"160.79.104.0/23",
				"153.61.224.0/22",
				"2607:6bc0::/48",
			},
			healthURL: "https://api.anthropic.com/",
			expected:  map[int]bool{http.StatusNotFound: true},
		}
	case ProfileMafia:
		return &routeProfile{
			exactDomains: []string{"api.appintheloop.com"},
			healthURL:    "https://api.appintheloop.com/v1/models",
			expected:     map[int]bool{http.StatusOK: true, http.StatusUnauthorized: true, http.StatusForbidden: true},
		}
	case ProfileOpenAI:
		return &routeProfile{
			domainSuffixes: []string{
				"openai.com",
				"chatgpt.com",
				"oaistatic.com",
				"oaiusercontent.com",
				"sora.com",
				"livekit.cloud",
				"challenges.cloudflare.com",
				"statsig.com",
				"statsigapi.net",
				"featuregates.org",
				"sentry.io",
				"intercom.io",
				"intercomcdn.com",
				"browser-intake-datadoghq.com",
			},
			healthURL: "https://api.openai.com/v1/models",
			expected:  map[int]bool{http.StatusUnauthorized: true, http.StatusForbidden: true},
		}
	default:
		return nil
	}
}

// gatewayReadyTimeout covers one failed attempt, the retry pause and a full
// health check of the next attempt.
const gatewayReadyTimeout = 30 * time.Second

type storedConfig struct {
	Spec       Spec `json:"spec"`
	ListenPort int  `json:"listenPort"`
}

// gatewayReady broadcasts one startup result to every current and future caller.
// A channel carrying a single error would let only one Acquire observe it.
type gatewayReady struct {
	done chan struct{}
	once sync.Once
	err  error
}

func newGatewayReady() *gatewayReady {
	return &gatewayReady{done: make(chan struct{})}
}

func (ready *gatewayReady) complete(err error) {
	ready.once.Do(func() {
		ready.err = err
		close(ready.done)
	})
}

type entry struct {
	lostFlows atomic.Uint64
	idle      *time.Timer
	config    storedConfig
	refs      int
	stopping  bool
	lastErr   string
	ready     *gatewayReady
	done      chan struct{}
	cancel    context.CancelFunc
}

// Manager owns the local proxy process for every configured account.
type Manager struct {
	stores                         storeRelay
	storeEndpoint, storeCredential string
	preparePeer                    func(net.Conn, string, string, int, []string, string) error
	upstreams                      map[Spec]*upstream
	idleTimeout                    time.Duration
	changing                       map[string]bool
	root, binary                   string
	checkHealth                    func(context.Context, storedConfig) error
	mu                             sync.Mutex
	entries                        map[string]*entry
	closed                         bool
	closeOnce                      sync.Once
	// exitHook runs before an exiting gateway is marked stopped (tests only).
	exitHook func()
	// sourceRoot is set for a foreground CLI manager. It reads the Node's
	// account configurations there but runs private gateways under root.
	sourceRoot string
}

// New creates a manager rooted in one Node identity directory.
func New(identityDir string) *Manager {
	binary := os.Getenv("MIRA_NODE_SING_BOX")
	if binary == "" {
		binary = "sing-box"
	}
	return &Manager{preparePeer: prepareBrokerGuard, idleTimeout: time.Minute, changing: map[string]bool{}, root: filepath.Join(identityDir, "account-egress"), binary: binary, checkHealth: checkGatewayHealth, entries: map[string]*entry{}}
}

// NewOffline borrows a gateway lease from the local Node when available.
// A standalone CLI stages a private gateway when the Node is absent.
func NewOffline(identityDir, binary string) (*Manager, error) {
	source := filepath.Join(identityDir, "account-egress")
	if err := os.MkdirAll(source, 0700); err != nil {
		return nil, err
	}
	private, err := os.MkdirTemp(source, ".cli-")
	if err != nil {
		return nil, err
	}
	manager := New(identityDir)
	manager.root, manager.sourceRoot = private, source
	manager.idleTimeout = 0
	if binary != "" {
		manager.binary = binary
	}
	return manager, nil
}

func (manager *Manager) configRoot() string {
	if manager.sourceRoot != "" {
		return manager.sourceRoot
	}
	return manager.root
}

// Configured reports whether an account has a local egress configuration.
func (manager *Manager) Configured(id string) bool {
	if !accountIDPattern.MatchString(id) {
		return false
	}
	_, err := readStored(filepath.Join(manager.configRoot(), id, "config.json"))
	return err == nil
}

// PublicConfig returns the redacted local configuration, if any.
func (manager *Manager) PublicConfig(id string) (*PublicSpec, error) {
	if !accountIDPattern.MatchString(id) {
		return nil, errors.New("invalid account ID")
	}
	stored, err := readStored(filepath.Join(manager.configRoot(), id, "config.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	public := stored.Spec.Public()
	return &public, nil
}

// stageLocked copies one account's Node configuration into the private root
// with its own listener. It never modifies the Node's files.
func (manager *Manager) stageLocked(id string) error {
	root, err := manager.accountRoot(id)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(root, "config.json")); err == nil {
		return nil
	}
	stored, err := readStored(filepath.Join(manager.sourceRoot, id, "config.json"))
	if err != nil {
		return err
	}
	if !usePreparedPort(manager.sourceRoot, id) {
		if stored.ListenPort, err = freeLoopbackPort(); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	encoded, _ := json.Marshal(stored)
	if err := writeAtomic(filepath.Join(root, "config.json"), encoded, 0600); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(root, "sing-box.json"), manager.singBoxConfig(stored), 0600)
}

func (manager *Manager) accountRoot(id string) (string, error) {
	if !accountIDPattern.MatchString(id) {
		return "", errors.New("invalid account ID")
	}
	return filepath.Join(manager.root, id), nil
}

func readStored(path string) (storedConfig, error) {
	var value storedConfig
	data, err := os.ReadFile(path)
	if err != nil {
		return value, err
	}
	if len(data) > 32*1024 || json.Unmarshal(data, &value) != nil {
		return value, errors.New("invalid account egress config")
	}
	if err := value.Spec.Validate(); err != nil {
		return value, err
	}
	if value.ListenPort < 1 || value.ListenPort > 65535 {
		return value, errors.New("invalid account egress listener")
	}
	return value, nil
}

func (manager *Manager) loadLocked(id string) (*entry, error) {
	if value := manager.entries[id]; value != nil {
		return value, nil
	}
	root, err := manager.accountRoot(id)
	if err != nil {
		return nil, err
	}
	stored, err := readStored(filepath.Join(root, "config.json"))
	if err != nil {
		return nil, err
	}
	value := &entry{config: stored}
	manager.entries[id] = value
	return value, nil
}

// Configure atomically replaces an account's remote proxy and verifies it.
func (manager *Manager) Configure(id string, spec Spec) (PublicSpec, error) {
	if err := spec.Validate(); err != nil {
		return PublicSpec{}, err
	}
	root, err := manager.accountRoot(id)
	if err != nil {
		return PublicSpec{}, err
	}
	if err := manager.beginChange(id); err != nil {
		return PublicSpec{}, err
	}
	defer manager.endChange(id)

	if err := os.MkdirAll(root, 0700); err != nil {
		return PublicSpec{}, err
	}
	previous, readErr := readStored(filepath.Join(root, "config.json"))
	if readErr != nil && !os.IsNotExist(readErr) {
		return PublicSpec{}, readErr
	}
	if readErr == nil && spec.Password == "" && previous.Spec.Type == spec.Type && previous.Spec.Server == spec.Server && previous.Spec.Port == spec.Port && previous.Spec.Username == spec.Username {
		spec.Password = previous.Spec.Password
	}
	if spec.Username == "" && spec.Password != "" || spec.Username != "" && spec.Password == "" {
		return PublicSpec{}, errors.New("egress username and password must be supplied together")
	}
	port := previous.ListenPort
	if port == 0 {
		port, err = freeLoopbackPort()
		if err != nil {
			return PublicSpec{}, err
		}
	}
	stored := storedConfig{Spec: spec, ListenPort: port}
	encoded, _ := json.Marshal(stored)
	if err := writeAtomic(filepath.Join(root, "config.json"), encoded, 0600); err != nil {
		return PublicSpec{}, err
	}
	if err := writeAtomic(filepath.Join(root, "sing-box.json"), manager.singBoxConfig(stored), 0600); err != nil {
		return PublicSpec{}, err
	}
	environment := strings.Join(EnvList(manager.environment(valueFor(stored))), "\n") + "\n"
	if err := writeAtomic(filepath.Join(root, "environment"), []byte(environment), 0600); err != nil {
		return PublicSpec{}, err
	}

	manager.mu.Lock()
	if manager.entries[id] != nil {
		manager.entries[id].config = stored
	}
	manager.mu.Unlock()
	_, release, err := manager.acquire(id, true)
	if err != nil {
		return PublicSpec{}, err
	}
	release()
	_ = writeAtomic(filepath.Join(manager.configRoot(), "guard-request"), []byte("prepare\n"), 0600)
	return spec.Public(), nil
}

func valueFor(value storedConfig) *entry { return &entry{config: value} }

// Delete removes one account's configuration and stops it when idle.
func (manager *Manager) Delete(id string) error {
	root, err := manager.accountRoot(id)
	if err != nil {
		return err
	}
	if err := manager.beginChange(id); err != nil {
		return err
	}
	defer manager.endChange(id)
	manager.mu.Lock()
	delete(manager.entries, id)
	manager.mu.Unlock()
	for _, name := range []string{"config.json", "sing-box.json", "environment"} {
		if err := os.Remove(filepath.Join(root, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	_ = writeAtomic(filepath.Join(manager.configRoot(), "guard-request"), []byte("prepare\n"), 0600)
	return nil
}

// Serialize changes for one account and retire its idle listener before replacing
// the configuration. Other accounts can still start while this one is verified.
func (manager *Manager) beginChange(id string) error {
	manager.mu.Lock()
	if manager.closed {
		manager.mu.Unlock()
		return errors.New("account egress manager is closed")
	}
	value := manager.entries[id]
	if manager.changing[id] || (value != nil && value.refs != 0) {
		manager.mu.Unlock()
		return errors.New("account egress is in use")
	}
	manager.changing[id] = true
	var done chan struct{}
	if value != nil {
		value.cancelIdle()
		if value.cancel != nil {
			value.stopping = true
			value.cancel()
			done = value.done
		}
	}
	manager.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(gatewayReadyTimeout):
			manager.endChange(id)
			return errors.New("account egress did not stop in time")
		}
	}
	return nil
}

func (manager *Manager) endChange(id string) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	delete(manager.changing, id)
}

func (value *entry) cancelIdle() {
	if value.idle != nil {
		value.idle.Stop()
		value.idle = nil
	}
}

// Acquire starts or references one account's local gateway.
func (manager *Manager) Acquire(id string) (map[string]string, func(), error) {
	return manager.acquireWithStore(id, nil)
}

// AcquireCodex lends the same gateway as Acquire and binds its ThreadStore
// capability to the lifetime of this one process.
func (manager *Manager) AcquireCodex(id string, store StoreBinding) (map[string]string, func(), error) {
	return manager.acquireWithStore(id, &store)
}

func (manager *Manager) SetStoreServer(endpoint, credential string) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	manager.storeEndpoint, manager.storeCredential = endpoint, credential
}

func (manager *Manager) acquireWithStore(id string, store *StoreBinding) (map[string]string, func(), error) {
	if manager.sourceRoot != "" && accountIDPattern.MatchString(id) {
		stored, err := readStored(filepath.Join(manager.sourceRoot, id, "config.json"))
		if err == nil {
			if env, release, found, e := manager.borrow(id, stored, store); found {
				return env, release, e
			}
		} else if !os.IsNotExist(err) {
			return nil, nil, err
		}
	}
	env, release, err := manager.acquire(id, false)
	if err != nil || store == nil || len(env) == 0 {
		return env, release, err
	}
	token, revoke, err := manager.stores.grant(id, *store)
	if err != nil {
		release()
		return nil, nil, err
	}
	env["MIRA_NODE_TOKEN"] = token
	return env, func() { revoke(); release() }, nil
}

func (manager *Manager) acquire(id string, configuring bool) (map[string]string, func(), error) {
	manager.mu.Lock()
	if manager.closed {
		manager.mu.Unlock()
		return nil, nil, errors.New("account egress manager is closed")
	}
	if manager.changing[id] && !configuring {
		manager.mu.Unlock()
		return nil, nil, errors.New("account egress configuration is changing")
	}
	root, err := manager.accountRoot(id)
	if err != nil {
		manager.mu.Unlock()
		return nil, nil, err
	}
	if manager.sourceRoot != "" {
		if _, err := os.Stat(filepath.Join(manager.sourceRoot, id, "config.json")); os.IsNotExist(err) {
			manager.mu.Unlock()
			return nil, func() {}, nil
		}
		if err := manager.stageLocked(id); err != nil {
			manager.mu.Unlock()
			return nil, nil, err
		}
	}
	if _, err := os.Stat(filepath.Join(root, "config.json")); os.IsNotExist(err) {
		manager.mu.Unlock()
		return nil, func() {}, nil
	}
	value, err := manager.loadLocked(id)
	if err != nil {
		manager.mu.Unlock()
		return nil, nil, err
	}
	// The last caller released this gateway and its process is still exiting.
	// Joining it would return a listener that is about to disappear, or wait on
	// a startup that will never complete; wait for the exit and start afresh.
	for value.cancel != nil && value.stopping {
		done := value.done
		manager.mu.Unlock()
		select {
		case <-done:
		case <-time.After(gatewayReadyTimeout):
			return nil, nil, errors.New("account egress did not stop in time")
		}
		manager.mu.Lock()
		if manager.closed {
			manager.mu.Unlock()
			return nil, nil, errors.New("account egress manager is closed")
		}
		if manager.changing[id] && !configuring {
			manager.mu.Unlock()
			return nil, nil, errors.New("account egress configuration is changing")
		}
		if value, err = manager.loadLocked(id); err != nil {
			manager.mu.Unlock()
			return nil, nil, err
		}
	}
	value.cancelIdle()
	value.refs++
	if value.cancel == nil {
		if err := manager.startLocked(id, value); err != nil {
			value.refs--
			manager.mu.Unlock()
			return nil, nil, err
		}
	}
	ready := value.ready
	manager.mu.Unlock()
	if ready != nil {
		select {
		case <-ready.done:
			if ready.err != nil {
				manager.Release(id)
				return nil, nil, ready.err
			}
		case <-time.After(gatewayReadyTimeout):
			manager.Release(id)
			return nil, nil, errors.New("account egress did not become ready")
		}
	}
	manager.mu.Lock()
	value = manager.entries[id]
	if value == nil {
		manager.mu.Unlock()
		return nil, nil, errors.New("account egress disappeared")
	}
	env := manager.environment(value)
	env["MIRA_NODE_ACCOUNT_GATEWAY"] = id
	manager.mu.Unlock()
	var once sync.Once
	return env, func() { once.Do(func() { manager.release(id, !configuring) }) }, nil
}

func (manager *Manager) startLocked(id string, value *entry) error {
	ctx, cancel := context.WithCancel(context.Background())
	listener, err := net.Listen("tcp4", localAddress(value.config.ListenPort))
	if err != nil {
		cancel()
		return fmt.Errorf("open account egress listener: %w", err)
	}
	u, err := manager.takeUpstream(value.config.Spec)
	if err != nil {
		cancel()
		listener.Close()
		return err
	}
	relay := &flowRelay{classifyPeer: !usePreparedPort(manager.configRoot(), id), role: "engine", listener: listener, backend: localAddress(u.remote), toolBackend: localAddress(u.tools[value.config.Spec.Profile]), account: id, logDir: filepath.Join(manager.configRoot(), id), lost: &value.lostFlows, records: make(chan flowRecord, 512), done: make(chan struct{})}
	tool, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.2:%d", value.config.ListenPort))
	if err != nil {
		listener.Close()
		cancel()
		go manager.releaseUpstream(u)
		return fmt.Errorf("open account tool listener: %w", err)
	}
	toolRelay := &flowRelay{listener: tool, backend: relay.toolBackend, role: "tool", account: id, logDir: relay.logDir, lost: relay.lost, records: make(chan flowRecord, 512), done: make(chan struct{})}
	go toolRelay.serve(ctx)
	go relay.serve(ctx)
	value.cancel = cancel
	value.ready = newGatewayReady()
	value.done = make(chan struct{})
	value.stopping = false
	value.lastErr = ""
	go manager.run(ctx, id, value, u, relay, toolRelay)
	return nil
}

func (manager *Manager) run(ctx context.Context, id string, value *entry, u *upstream, relay, toolRelay *flowRelay) {
	auditDone := make(chan struct{})
	go func() {
		defer close(auditDone)
		watchAccountAudit(ctx, manager.configRoot(), id, value.config.ListenPort)
	}()
	defer func() {
		value.cancel()
		<-auditDone
		<-relay.done
		<-toolRelay.done
		manager.releaseUpstream(u)
		if manager.exitHook != nil {
			manager.exitHook()
		}
		manager.mu.Lock()
		value.cancel = nil
		close(value.done)
		manager.mu.Unlock()
	}()
	backend := value.config
	backend.ListenPort = u.remote
	err := manager.checkHealth(ctx, backend)
	manager.mu.Lock()
	if err != nil {
		value.lastErr = err.Error()
		value.stopping = true
	}
	value.ready.complete(err)
	manager.mu.Unlock()
	if err != nil {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-u.done:
	}
	manager.mu.Lock()
	value.lastErr = "account upstream process exited"
	value.stopping = true
	manager.mu.Unlock()
}
func checkGatewayHealth(ctx context.Context, config storedConfig) error {
	return waitHealthy(ctx, config, profileFor(config.Spec.Profile))
}

func waitHealthy(ctx context.Context, config storedConfig, profile *routeProfile) error {
	proxy, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", config.ListenPort))
	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxy),
		},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	deadline := time.NewTimer(12 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var last error
	for {
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, profile.healthURL, nil)
		response, err := client.Do(request)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
			response.Body.Close()
			if profile.expected[response.StatusCode] {
				return nil
			}
			last = fmt.Errorf("account egress health returned HTTP %d", response.StatusCode)
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			if last == nil {
				last = errors.New("account egress health timed out")
			}
			return last
		case <-ticker.C:
		}
	}
}

// Release ends an acquisition immediately (including a failed startup).
func (manager *Manager) Release(id string) { manager.release(id, false) }

func (manager *Manager) release(id string, keepWarm bool) {
	manager.mu.Lock()
	value := manager.entries[id]
	if value == nil || value.refs == 0 {
		manager.mu.Unlock()
		return
	}
	value.refs--
	if value.refs > 0 {
		manager.mu.Unlock()
		return
	}
	if keepWarm && manager.idleTimeout > 0 && !manager.closed && !value.stopping && value.cancel != nil {
		var timer *time.Timer
		timer = time.AfterFunc(manager.idleTimeout, func() {
			manager.mu.Lock()
			defer manager.mu.Unlock()
			if value.idle == timer && value.refs == 0 && value.cancel != nil {
				value.idle = nil
				value.stopping = true
				value.cancel()
			}
		})
		value.idle = timer
		manager.mu.Unlock()
		return
	}
	value.stopping = true
	cancel := value.cancel
	done := value.done
	manager.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

// Status reports public configuration and current process health.
func (manager *Manager) Status(id string) (map[string]any, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	value, err := manager.loadLocked(id)
	if err != nil {
		return nil, err
	}
	var latest *Connection
	if b, e := os.ReadFile(filepath.Join(manager.configRoot(), id, "last-launch.json")); e == nil {
		var r Connection
		if json.Unmarshal(b, &r) == nil && r.Valid() && r.Scope == "launch" && r.Account == id {
			latest = &r
		}
	}
	return map[string]any{
		"configured":      true,
		"lastLaunch":      latest,
		"lostFlowRecords": value.lostFlows.Load(),
		"running":         value.cancel != nil && !value.stopping,
		"refs":            value.refs,
		"error":           value.lastErr,
		"spec":            value.config.Spec.Public(),
	}, nil
}

// Close stops every gateway.
func (manager *Manager) Close() {
	manager.closeOnce.Do(func() {
		manager.mu.Lock()
		manager.closed = true
		values := make([]*entry, 0, len(manager.entries))
		for _, value := range manager.entries {
			values = append(values, value)
			value.cancelIdle()
			value.stopping = true
			if value.cancel != nil {
				value.cancel()
			}
		}
		manager.mu.Unlock()
		for _, value := range values {
			if value.done != nil {
				select {
				case <-value.done:
				case <-time.After(3 * time.Second):
				}
			}
		}
		if manager.sourceRoot != "" {
			_ = os.RemoveAll(manager.root)
		}
	})
}

func (manager *Manager) environment(value *entry) map[string]string {
	proxy := fmt.Sprintf("http://127.0.0.1:%d", value.config.ListenPort)
	return map[string]string{
		"HTTP_PROXY": proxy, "http_proxy": proxy,
		"HTTPS_PROXY": proxy, "https_proxy": proxy,
		"ALL_PROXY": proxy, "all_proxy": proxy,
		"NO_PROXY": "", "no_proxy": "",
	}
}

func (manager *Manager) singBoxConfig(value storedConfig) []byte {
	profile := profileFor(value.Spec.Profile)
	outbound := map[string]any{
		"type": value.Spec.Type, "tag": "remote",
		"server": value.Spec.Server, "server_port": value.Spec.Port,
	}
	if value.Spec.Type == "socks5" {
		outbound["type"] = "socks"
	}
	if value.Spec.Username != "" {
		outbound["username"] = value.Spec.Username
		outbound["password"] = value.Spec.Password
	}
	rules := []any{}
	if len(profile.exactDomains) > 0 {
		rules = append(rules, map[string]any{"domain": profile.exactDomains, "outbound": "remote"})
	}
	if len(profile.domainSuffixes) > 0 {
		rules = append(rules, map[string]any{"domain_suffix": profile.domainSuffixes, "outbound": "remote"})
	}
	if len(profile.domainKeywords) > 0 {
		rules = append(rules, map[string]any{"domain_keyword": profile.domainKeywords, "outbound": "remote"})
	}
	if len(profile.ipCIDRs) > 0 {
		rules = append(rules, map[string]any{"ip_cidr": profile.ipCIDRs, "outbound": "remote"})
	}
	rules = append(rules, map[string]any{"network": "udp", "port": 123, "outbound": "remote"})
	config := map[string]any{
		"log": map[string]any{"level": "error", "timestamp": true},
		"inbounds": []any{map[string]any{
			"type": "mixed", "tag": "local", "listen": "127.0.0.1", "listen_port": value.ListenPort,
		}},
		"outbounds": []any{outbound, map[string]any{"type": "direct", "tag": "direct"}},
		"route":     map[string]any{"default_domain_resolver": "local", "rules": rules, "final": "direct"},
		"dns":       map[string]any{"servers": []any{map[string]any{"type": "local", "tag": "local"}}},
	}
	data, _ := json.MarshalIndent(config, "", "  ")
	return data
}

func freeLoopbackPort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if err = file.Chmod(mode); err == nil {
		_, err = file.Write(data)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}

// ParsePublic validates and redacts one Web request.
func ParsePublic(raw any) (*Spec, *PublicSpec, error) {
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, nil, err
	}
	var spec Spec
	if json.Unmarshal(encoded, &spec) != nil {
		return nil, nil, errors.New("invalid account egress")
	}
	if err := spec.Validate(); err != nil {
		return nil, nil, err
	}
	public := spec.Public()
	return &spec, &public, nil
}

// EnvList converts an environment map into deterministic KEY=VALUE pairs.
func EnvList(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result
}

// PortString is useful in tests and diagnostics.
func (value PublicSpec) PortString() string { return strconv.Itoa(value.Port) }
