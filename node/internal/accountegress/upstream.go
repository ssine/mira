package accountegress

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/ssine/mira/node/internal/procgroup"
)

// One running sing-box may serve many independent account listeners. The
// upstream key includes credentials, but never goes in a path, status or log.
type upstream struct {
	key    Spec
	remote int
	tools  map[string]int
	dir    string
	refs   int
	done   chan struct{}
	cancel context.CancelFunc
}

func localAddress(port int) string { return fmt.Sprintf("127.0.0.1:%d", port) }

func (m *Manager) takeUpstream(spec Spec) (*upstream, error) {
	key := spec
	key.Profile = ""
	key.Enforcement = ""
	if u := m.upstreams[key]; u != nil {
		u.refs++
		return u, nil
	}
	dir, e := os.MkdirTemp(m.root, ".upstream-")
	if e != nil {
		return nil, e
	}
	success := false
	defer func() {
		if !success {
			os.RemoveAll(dir)
		}
	}()
	u := &upstream{key: key, dir: dir, tools: map[string]int{}, refs: 1, done: make(chan struct{})}
	// Reserve all five distinct ephemeral ports until the configuration is complete.
	var ports []net.Listener
	defer func() {
		for _, l := range ports {
			l.Close()
		}
	}()
	for _, name := range []string{"engine", ProfileGoogle, ProfileOpenAI, ProfileClaude, ProfileMafia} {
		l, e := net.Listen("tcp4", "127.0.0.1:0")
		if e != nil {
			return nil, e
		}
		ports = append(ports, l)
		p := l.Addr().(*net.TCPAddr).Port
		if name == "engine" {
			u.remote = p
		} else {
			u.tools[name] = p
		}
	}
	var config map[string]any
	if e = json.Unmarshal(m.singBoxConfig(storedConfig{Spec: spec, ListenPort: u.remote}), &config); e != nil {
		return nil, e
	}
	inbounds := []any{map[string]any{"type": "mixed", "tag": "engine", "listen": "127.0.0.1", "listen_port": u.remote}}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		if !success {
			cancel()
		}
	}()
	port, e := m.stores.listen(ctx)
	if e != nil {
		return nil, e
	}
	rules := []any{
		map[string]any{"domain": storeHost, "port": 80, "network": "tcp", "action": "route", "outbound": "direct", "override_address": "127.0.0.1", "override_port": port},
		map[string]any{"domain": storeHost, "action": "reject"},
		map[string]any{"inbound": "engine", "outbound": "remote"},
	}
	for _, profile := range []string{ProfileGoogle, ProfileOpenAI, ProfileClaude, ProfileMafia} {
		p := spec
		p.Profile = profile
		var template struct {
			Route struct{ Rules []map[string]any }
		}
		if e = json.Unmarshal(m.singBoxConfig(storedConfig{Spec: p, ListenPort: u.tools[profile]}), &template); e != nil {
			return nil, e
		}
		inbounds = append(inbounds, map[string]any{"type": "mixed", "tag": profile, "listen": "127.0.0.1", "listen_port": u.tools[profile]})
		for _, r := range template.Route.Rules {
			r["inbound"] = profile
			rules = append(rules, r)
		}
	}
	config["inbounds"] = inbounds
	config["route"].(map[string]any)["rules"] = rules
	data, e := json.Marshal(config)
	if e != nil {
		return nil, e
	}
	path := filepath.Join(dir, "gateway.json")
	if e = writeAtomic(path, data, 0600); e != nil {
		return nil, e
	}
	for _, l := range ports {
		l.Close()
	}
	ports = nil
	u.cancel = cancel
	start := func() (*exec.Cmd, func() bool, error) {
		cmd := exec.CommandContext(ctx, m.binary, "run", "-c", path)
		cmd.WaitDelay = 2 * time.Second
		if runtime.GOOS == "windows" {
			procgroup.Configure(cmd)
		}
		if err := cmd.Start(); err != nil {
			return nil, nil, err
		}
		if runtime.GOOS != "windows" {
			return cmd, nil, nil
		}
		release, err := procgroup.Guard(cmd)
		if err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, nil, err
		}
		return cmd, release, nil
	}
	cmd, release, e := start()
	if e != nil {
		cancel()
		return nil, fmt.Errorf("start account egress: %w", e)
	}
	if m.upstreams == nil {
		m.upstreams = map[Spec]*upstream{}
	}
	m.upstreams[key] = u
	go func() {
		defer close(u.done)
		for {
			if cmd != nil {
				_ = cmd.Wait()
				if release != nil {
					release()
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			cmd, release, _ = start()
		}
	}()
	success = true
	return u, nil
}
func (m *Manager) releaseUpstream(u *upstream) {
	m.mu.Lock()
	u.refs--
	if u.refs > 0 {
		m.mu.Unlock()
		return
	}
	if m.upstreams[u.key] == u {
		delete(m.upstreams, u.key)
	}
	m.mu.Unlock()
	u.cancel()
	<-u.done
	os.RemoveAll(u.dir)
}
