package androidshell

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sync"
	"time"
)

// Settings is read from the authenticated local Android bridge. It is never
// constructed from an Agent request, a WebView message or a Server response.
type Settings struct {
	Endpoint
	AppID     string `json:"appId"`
	PairPort  int    `json:"pairPort"`
	Code      string `json:"code"`
	Confirmed bool   `json:"confirmed"`
}

type Bridge func(ctx context.Context, state, proof string) (Settings, error)

type Manager struct {
	Bridge           Bridge
	Image, Directory string
	Roots            []string
	mu               sync.Mutex
	cancel           context.CancelFunc
	done             chan struct{}
	session          *Session
	state            string
}

func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		return
	}
	ctx, m.cancel = context.WithCancel(ctx)
	m.done = make(chan struct{})
	go func() {
		defer close(m.done)
		m.run(ctx)
		// The service can remain alive after explicit credential denial.
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_, _ = m.report(stopCtx, "stopped", "")
	}()
}

func (m *Manager) Stop() {
	m.mu.Lock()
	if m.cancel == nil {
		m.mu.Unlock()
		return
	}
	m.cancel()
	done := m.done
	m.mu.Unlock()
	<-done
	m.mu.Lock()
	if m.done == done {
		m.cancel = nil
	}
	m.mu.Unlock()
}

func (m *Manager) State() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == "" {
		return "waiting_for_approval"
	}
	return m.state
}

func (m *Manager) Request(ctx context.Context, op string, raw json.RawMessage) (*http.Response, error) {
	m.mu.Lock()
	session := m.session
	m.mu.Unlock()
	if session == nil {
		return nil, errors.New("Android shell unavailable (" + m.State() + ") — check Wireless debugging in Mira device settings")
	}
	return session.Request(ctx, op, raw)
}

func (m *Manager) report(ctx context.Context, state, proof string) (Settings, error) {
	m.mu.Lock()
	m.state = state
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return m.Bridge(ctx, state, proof)
}

func (m *Manager) run(ctx context.Context) {
	state := "pair_required"
	if _, err := loadKey(m.Directory); err == nil {
		state = "waiting_for_debugging"
	}
	var tried Endpoint
	var retry time.Time
	delay := time.Second
	for ctx.Err() == nil {
		settings, err := m.report(ctx, state, "")
		if err == nil {
			if settings.Code != "" {
				_, _ = m.report(ctx, "pairing", "")
				endpoint := Endpoint{Port: settings.PairPort, IP: settings.IP}
				if pair(ctx, m.Directory, endpoint, settings.Code) != nil {
					state = "pair_failed"
				} else {
					state = "waiting_for_debugging"
					retry = time.Time{}
				}
				continue
			}
			if state != "pair_required" && state != "pair_failed" && settings.Port != 0 && (settings.Endpoint != tried || time.Now().After(retry)) {
				key, err := loadKey(m.Directory)
				if err != nil {
					state = "pair_required"
					continue
				}
				_, _ = m.report(ctx, "starting", "")
				boot := Bootstrap{Roots: m.Roots, AppID: settings.AppID, User: os.Getuid() / 100000}
				session, err := startSession(ctx, boot, func(ctx context.Context, b Bootstrap) error {
					return launchADB(ctx, settings.Endpoint, key, m.Image, b)
				}, func(ctx context.Context, proof string) bool {
					reply, err := m.report(ctx, "starting", proof)
					return err == nil && reply.Confirmed
				})
				if err == nil {
					m.hold(ctx, session)
					state = "waiting_for_debugging"
					delay = time.Second
					retry = time.Time{}
				} else {
					tried = settings.Endpoint
					retry = time.Now().Add(delay)
					delay = min(2*delay, 30*time.Second)
					state = "start_failed"
				}
				continue
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// Wireless debugging and mDNS can disappear completely while we hold this
// session. Only loss of the authenticated local connection needs a new launch.
func (m *Manager) hold(ctx context.Context, session *Session) {
	m.mu.Lock()
	m.session = session
	m.state = "ready"
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.session = nil
		m.state = "waiting_for_debugging"
		m.mu.Unlock()
		session.Close()
	}()
	_, reportErr := m.report(ctx, "ready", "")
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-session.lost:
			return
		case <-ticker.C:
			if session.ping(ctx) != nil {
				return
			}
			if reportErr != nil {
				_, reportErr = m.report(ctx, "ready", "")
			}
		}
	}
}
