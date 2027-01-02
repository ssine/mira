package antigravity

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ssine/mira/node/internal/accountegress"
	"github.com/ssine/mira/node/internal/installation"
	"github.com/ssine/mira/node/internal/procgroup"
)

var uuid = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func str(m map[string]any, k string) string { v, _ := m[k].(string); return v }

type account struct {
	AuthType string `json:"authType"`
	APIKey   string `json:"apiKey,omitempty"`
	BaseURL  string `json:"baseUrl,omitempty"`
	Model    string `json:"model,omitempty"`
	LoginID  string `json:"loginId,omitempty"`
	LoggedIn bool   `json:"loggedIn,omitempty"`
}
type process struct {
	account string
	in      io.WriteCloser
	short   bool
	timeout time.Duration
	mu      sync.Mutex
	wait    map[string]chan map[string]any
	done    chan struct{}
}
type Manager struct {
	mu                                                sync.Mutex
	cacheMu                                           sync.Mutex
	root, accounts, runtimeID, binary, state, problem string
	workerExe                                         string
	workerArgs                                        []string
	cancel                                            context.CancelFunc
	ctx                                               context.Context
	lastPrepare                                       time.Time
	preparation                                       chan struct{}
	closed                                            bool
	egress                                            *accountegress.Manager
	running                                           map[string]*process
	activeSessions                                    map[string]string
	unreaped                                          bool
	logins                                            map[string]*login
	wg                                                sync.WaitGroup
}

func New(identity string, egress *accountegress.Manager) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{root: filepath.Join(identity, "runtimes", "antigravity"), accounts: filepath.Join(identity, "accounts"), runtimeID: rand.Text(), state: "stopped", ctx: ctx, cancel: cancel, egress: egress, running: map[string]*process{}, activeSessions: map[string]string{}, logins: map[string]*login{}}
}

// Mark a start before it reaches ACP. Reconciliation can mark a delayed
// start first; an exclusive create then prevents it from sampling. These
// receipts contain only UUIDs and last for this runtime incarnation.
func (m *Manager) markTurn(id string, exclusive bool) error {
	dir := filepath.Join(m.root, "receipts", m.runtimeID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	flags := os.O_CREATE | os.O_WRONLY
	if exclusive {
		flags |= os.O_EXCL
	}
	f, err := os.OpenFile(filepath.Join(dir, id), flags, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}
func (m *Manager) profile(id string) string { return filepath.Join(m.accounts, id, "antigravity") }
func (m *Manager) read(id string) (account, error) {
	var a account
	if !uuid.MatchString(id) {
		return a, errors.New("Invalid Antigravity account")
	}
	b, e := os.ReadFile(filepath.Join(m.profile(id), "account.json"))
	if e != nil {
		return a, e
	}
	e = json.Unmarshal(b, &a)
	return a, e
}
func (m *Manager) write(id string, a account) error {
	dir := m.profile(id)
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	b, e := json.Marshal(a)
	if e != nil {
		return e
	}
	return (installation.OSFileSystem{}).AtomicWrite(filepath.Join(dir, "account.json"), b, 0600)
}
func (m *Manager) busy(id string) bool {
	for _, p := range m.running {
		if p.account == id {
			return true
		}
	}
	return false
}
func (m *Manager) prepareLocked() {
	m.lastPrepare = time.Now()
	m.preparation = make(chan struct{})
	m.state = "preparing"
	m.problem = ""
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ctx, cancel := context.WithTimeout(m.ctx, 10*time.Minute)
		defer cancel()
		bin, e := m.install(ctx)
		m.mu.Lock()
		defer m.mu.Unlock()
		defer close(m.preparation)
		if e != nil {
			m.state = "error"
			m.problem = e.Error()
			return
		}
		m.binary, m.state = bin, "ready"
	}()
}

func (m *Manager) Call(ctx context.Context, b map[string]any) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("Antigravity runtime is shutting down")
	}
	action, id, acct := str(b, "action"), str(b, "turn"), str(b, "account")
	switch action {
	case "prepare", "status":
		if action == "prepare" && (m.state == "stopped" || m.state == "error") {
			m.prepareLocked()
		}
		return map[string]any{"status": m.state, "error": m.problem, "runtimeId": m.runtimeID}, nil
	case "cache-status", "cache-configure":
		m.mu.Unlock()
		val, e := m.cacheMaintenance(action, b["maxBytes"])
		m.mu.Lock()
		return val, e
	case "cache-session":
		sessionID := str(b, "sessionId")
		m.mu.Unlock()
		val, e := m.sessionCacheStatus(sessionID)
		m.mu.Lock()
		return val, e
	case "reconcile":
		if !uuid.MatchString(id) {
			return nil, errors.New("Invalid turn")
		}
		state := "unknown"
		rid := str(b, "runtimeId")
		if rid == m.runtimeID {
			if m.running[id] != nil {
				state = "running"
			} else if !m.unreaped && m.markTurn(id, false) == nil {
				state = "stopped"
			}
		} else if regexp.MustCompile(`^[A-Za-z0-9]{20,64}$`).MatchString(rid) {
			if _, e := os.Stat(filepath.Join(m.root, "closed", rid)); e == nil {
				state = "stopped"
			}
		}
		return map[string]string{"state": state}, nil
	case "interrupt", "answer", "steer":
		p := m.running[id]
		if str(b, "runtimeId") != m.runtimeID || p == nil {
			return nil, errors.New("Antigravity turn is no longer running")
		}
		// Do not hold the manager lock while waiting for worker acknowledgement.
		m.mu.Unlock()
		val, e := p.control(ctx, b)
		m.mu.Lock()
		return val, e
	}
	if !uuid.MatchString(acct) {
		return nil, errors.New("Choose an Antigravity account")
	}
	if strings.HasPrefix(action, "account/") {
		if m.busy(acct) {
			return nil, errors.New("Account is in use")
		}
		if action != "account/configure" {
			return m.loginCall(acct, action, b)
		}
		if l := m.logins[acct]; l != nil && l.pending() {
			return nil, errors.New("Login in progress")
		}
		a, e := m.read(acct)
		if e != nil && !os.IsNotExist(e) {
			return nil, e
		}
		a.AuthType = str(b, "authType")
		if a.AuthType != "api_key" && a.AuthType != "google" {
			return nil, errors.New("Unknown authentication type")
		}
		a.Model = str(b, "model")
		if u, ok := b["baseUrl"].(string); ok {
			if u != "" {
				v, e := url.Parse(u)
				if e != nil || v.Host == "" || (v.Scheme != "https" && v.Scheme != "http") || v.User != nil || v.RawQuery != "" || v.Fragment != "" {
					return nil, errors.New("Invalid Gemini API base URL")
				}
			}
			a.BaseURL = u
		}
		if k, ok := b["apiKey"].(string); ok {
			a.APIKey = k
		}
		if a.AuthType == "google" {
			a.APIKey = ""
			a.BaseURL = ""
		}
		if e = m.write(acct, a); e != nil {
			return nil, e
		}
		return map[string]bool{"configured": a.APIKey != "" || a.LoggedIn}, nil
	}
	if action == "usage" && m.state != "ready" {
		if m.state == "stopped" || (m.state == "error" && time.Since(m.lastPrepare) >= 30*time.Minute) {
			m.prepareLocked()
		}
		if m.state == "preparing" {
			prepared := m.preparation
			m.mu.Unlock()
			select {
			case <-prepared:
			case <-ctx.Done():
			case <-time.After(8 * time.Second):
			}
			m.mu.Lock()
			if m.closed || ctx.Err() != nil {
				return nil, errors.New("Antigravity usage read cancelled")
			}
		}
	}
	if m.state != "ready" {
		return nil, errors.New("Prepare Antigravity first")
	}
	a, e := m.read(acct)
	if e != nil {
		return nil, e
	}
	if (a.AuthType == "google" && !a.LoggedIn) || (a.AuthType == "api_key" && a.APIKey == "") {
		return nil, errors.New("Antigravity account is not configured")
	}
	if action != "start" && action != "describe" && action != "usage" && action != "title" {
		return nil, errors.New("Unknown Antigravity action")
	}
	if action == "title" {
		prompt, model := str(b, "prompt"), str(b, "model")
		if prompt == "" || len(prompt) > 64*1024 || len(model) > 256 {
			return nil, errors.New("A title prompt of at most 64 KiB is required")
		}
	}
	if action == "usage" && a.AuthType != "google" {
		return nil, errors.New("Plan usage requires a Google subscription login")
	}
	if action == "start" {
		sessionID := str(b, "session")
		if str(b, "runtimeId") != m.runtimeID || !uuid.MatchString(id) || !uuid.MatchString(sessionID) {
			return nil, errors.New("Stale or invalid Antigravity turn")
		}
		if p := m.running[id]; p != nil {
			return map[string]bool{"accepted": true}, nil
		}
		if activeTurn := m.activeSessions[sessionID]; activeTurn != "" && activeTurn != id {
			return nil, errors.New("An Antigravity turn is already running for this session")
		}
	} else {
		id = action + "-" + rand.Text()
	}
	if len(m.running) >= 8 || (action == "usage" || action == "title") && len(m.running) >= 7 {
		return nil, errors.New("Antigravity process limit reached")
	}
	if s := m.logins[acct]; s != nil && s.pending() {
		return nil, errors.New("Finish Google login first")
	}
	if m.unreaped {
		return nil, errors.New("Antigravity could not confirm worker cleanup")
	}
	if action == "start" {
		if err := m.markTurn(id, true); err != nil {
			return nil, errors.New("Antigravity turn is already fenced or cannot be recorded")
		}
	}
	waitTimeout, workerTimeout := 35*time.Second, 40*time.Second
	if action == "title" {
		waitTimeout, workerTimeout = 80*time.Second, 85*time.Second
	}
	p := &process{short: action != "start", timeout: workerTimeout, account: acct, done: make(chan struct{}), wait: map[string]chan map[string]any{}}
	result := make(chan map[string]any, 1)
	m.running[id] = p
	if action == "start" {
		m.activeSessions[str(b, "session")] = id
	}
	m.wg.Add(1)
	go m.run(id, p, b, a, result)
	if action == "start" {
		return map[string]bool{"accepted": true}, nil
	}
	m.mu.Unlock()
	defer m.mu.Lock()
	select {
	case v := <-result:
		if v == nil {
			return nil, errors.New("Antigravity account read failed")
		}
		if reason := str(v, "error"); reason != "" {
			return nil, errors.New(reason)
		}
		if action == "usage" {
			delete(v, "kind")
			v["loginId"] = a.LoginID
		} else if action == "title" {
			delete(v, "kind")
		}
		return v, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(waitTimeout):
		return nil, errors.New("Antigravity account read timed out")
	}
}
func (p *process) control(ctx context.Context, b map[string]any) (any, error) {
	p.mu.Lock()
	if p.in == nil {
		p.mu.Unlock()
		return nil, errors.New("Antigravity worker is starting")
	}
	id := rand.Text()
	ch := make(chan map[string]any, 1)
	p.wait[id] = ch
	// Only control fields reach the worker; no endpoint or credential is echoed to ACP.
	msg := map[string]any{"control": str(b, "action"), "id": id}
	for _, k := range []string{"requestId", "text", "attachments", "questionId", "answers"} {
		if v, ok := b[k]; ok {
			msg[k] = v
		}
	}
	e := json.NewEncoder(p.in).Encode(msg)
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.wait, id); p.mu.Unlock() }()
	if e != nil {
		return nil, e
	}
	select {
	case reply := <-ch:
		if x := str(reply, "error"); x != "" {
			return nil, errors.New(x)
		}
		return reply, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.done:
		return nil, errors.New("Worker exited")
	case <-time.After(25 * time.Second):
		return nil, errors.New("Antigravity control acknowledgement timed out")
	}
}

// Only allow structured local bind details into persisted errors. Other
// gateway diagnostics may contain upstream URLs or account credentials.
func gatewayStartError(err error) string {
	var op *net.OpError
	if accountegress.AddressInUse(err) && errors.As(err, &op) && op.Op == "listen" {
		if addr, ok := op.Addr.(*net.TCPAddr); ok && addr.IP.IsLoopback() && addr.Port > 0 {
			return fmt.Sprintf("Antigravity account gateway could not start: loopback port %d is already in use", addr.Port)
		}
	}
	return "Antigravity account gateway could not start"
}

func (m *Manager) run(id string, p *process, b map[string]any, a account, result chan map[string]any) {
	sessionID := ""
	if !p.short {
		sessionID = str(b, "session")
	}
	cacheEnabled := false
	var dir string
	defer m.wg.Done()
	defer func() {
		m.mu.Lock()
		delete(m.running, id)
		if sessionID != "" && m.activeSessions[sessionID] == id {
			delete(m.activeSessions, sessionID)
		}
		close(p.done)
		m.mu.Unlock()
		close(result)
		if cacheEnabled {
			m.pruneAfterTurn()
		} else if dir != "" {
			_ = removeAllForce(dir)
		}
	}()
	// The Node owns failure reporting until it hands the turn to the worker.
	// If the finish cannot be acknowledged, Server reconciliation still applies.
	failStart := func(reason string) {
		if p.short {
			result <- map[string]any{"error": reason}
			return
		}
		finishStartFailure(b, id, reason)
	}
	var e error
	if sessionID != "" && m.cacheLimit() > 0 {
		m.cacheMu.Lock()
		cacheEnabled = m.cacheLimit() > 0
		if cacheEnabled {
			dir = m.sessionDir(sessionID)
			e = os.MkdirAll(dir, 0700)
		}
		m.cacheMu.Unlock()
	}
	if !cacheEnabled {
		if err := os.MkdirAll(m.root, 0700); err != nil {
			failStart("Could not create the Antigravity runtime directory")
			return
		}
		dir, e = os.MkdirTemp(m.root, "turn-")
	}
	if e != nil {
		failStart("Could not create the Antigravity turn directory")
		return
	}
	b["dir"], b["binary"], b["profile"] = dir, m.binary, m.profile(p.account)
	b["accountId"] = p.account
	b["identityDir"] = filepath.Dir(m.accounts)
	b["cacheEnabled"] = cacheEnabled
	b["config"] = a
	env, release, e := m.egress.Acquire(p.account)
	if e != nil {
		failStart(gatewayStartError(e))
		return
	}
	defer release()
	workerCtx := m.ctx
	if p.short {
		var cancel context.CancelFunc
		limit := p.timeout
		if limit <= 0 {
			limit = 40 * time.Second
		}
		workerCtx, cancel = context.WithTimeout(m.ctx, limit)
		defer cancel()
	}
	workerExe := m.workerExe
	workerArgs := m.workerArgs
	if workerExe == "" {
		workerExe, e = os.Executable()
		if e != nil {
			failStart("Could not locate the Antigravity worker executable")
			return
		}
		workerArgs = []string{"antigravity-worker"}
	}
	cmd := exec.Command(workerExe, workerArgs...)
	// Only the native CLI uses account egress. The Go worker writes turn
	// events and checkpoints with the same network environment as the Node.
	b["egressEnv"] = env
	if p.short {
		delete(b, "credential")
		delete(b, "endpoint")
	}
	procgroup.Configure(cmd)
	in, e := cmd.StdinPipe()
	if e != nil {
		failStart("Could not open Antigravity worker input")
		return
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		in.Close()
		failStart("Could not open Antigravity worker output")
		return
	}
	if e = cmd.Start(); e != nil {
		failStart("Could not start the Antigravity worker process")
		return
	}
	guard, e := procgroup.Guard(cmd)
	if e != nil {
		procgroup.Kill(cmd)
		_ = cmd.Wait()
		failStart("Could not supervise the Antigravity worker process")
		return
	}
	defer func() {
		if !guard() {
			m.mu.Lock()
			m.unreaped = true
			m.mu.Unlock()
		}
	}()
	p.mu.Lock()
	if e = json.NewEncoder(in).Encode(b); e == nil {
		p.in = in
	}
	p.mu.Unlock()
	if e != nil {
		procgroup.Kill(cmd)
	}
	go func() {
		select {
		case <-workerCtx.Done():
			go func() {
				p.mu.Lock()
				defer p.mu.Unlock()
				if p.in != nil {
					_ = json.NewEncoder(p.in).Encode(map[string]string{"control": "interrupt"})
				}
			}()
			select {
			case <-p.done:
			case <-time.After(5 * time.Second):
				procgroup.Kill(cmd)
			}
		case <-p.done:
		}
	}()
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		var v map[string]any
		if json.Unmarshal(scanner.Bytes(), &v) != nil {
			continue
		}
		if p.short && (str(v, "kind") == "description" || str(v, "kind") == "usage" || str(v, "kind") == "title") {
			select {
			case result <- v:
			default:
			}
			continue
		}
		p.mu.Lock()
		if ch := p.wait[str(v, "id")]; ch != nil {
			select {
			case ch <- v:
			default:
			}
		}
		p.mu.Unlock()
	}
	if scanner.Err() != nil {
		procgroup.Kill(cmd)
	}
	_ = cmd.Wait()
	p.mu.Lock()
	p.in = nil
	p.mu.Unlock()
}
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.cancel()
	for _, l := range m.logins {
		if l.cancel != nil {
			l.cancel()
		}
	}
	m.mu.Unlock()
	m.wg.Wait()
	dir := filepath.Join(m.root, "closed")
	if !m.unreaped && os.MkdirAll(dir, 0700) == nil && os.WriteFile(filepath.Join(dir, m.runtimeID), nil, 0600) == nil {
		_ = os.RemoveAll(filepath.Join(m.root, "receipts", m.runtimeID))
	}
}
