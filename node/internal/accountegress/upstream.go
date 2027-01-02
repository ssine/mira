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
	"sync"
	"time"

	"github.com/ssine/mira/node/internal/procgroup"
)

// One upstream serves independent account listeners with the same configuration. The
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
	ctx, cancel := context.WithCancel(context.Background())
	u := &upstream{key: key, tools: map[string]int{}, refs: 1, done: make(chan struct{}), cancel: cancel}
	ports := make(map[string]net.Listener)
	success := false
	defer func() {
		if !success {
			cancel()
			for _, l := range ports {
				l.Close()
			}
			if u.dir != "" {
				os.RemoveAll(u.dir)
			}
		}
	}()
	reserved := m.reservedPortsLocked()
	for _, name := range []string{"engine", ProfileGoogle, ProfileOpenAI, ProfileClaude, ProfileMafia} {
		l, err := reserved.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		ports[name] = l
		port := l.Addr().(*net.TCPAddr).Port
		if name == "engine" {
			u.remote = port
		} else {
			u.tools[name] = port
		}
	}
	port, err := m.stores.listen(ctx, reserved)
	if err != nil {
		return nil, err
	}
	if m.binary == "" {
		var serving sync.WaitGroup
		// Bound reply buffers and outbound UDP sockets across all five listeners.
		udpFlows := make(chan struct{}, 128)
		for name, l := range ports {
			gateway := nativeGateway{spec: spec, profile: profileFor(name), storePort: port, udpFlows: udpFlows}
			serving.Go(func() { gateway.serve(ctx, l) })
		}
		go func() { serving.Wait(); close(u.done) }()
	} else if err = m.startExternalUpstream(ctx, u, spec, ports, port); err != nil {
		return nil, err
	}
	if m.upstreams == nil {
		m.upstreams = map[Spec]*upstream{}
	}
	m.upstreams[key] = u
	success = true
	return u, nil
}

func (m *Manager) startExternalUpstream(ctx context.Context, u *upstream, spec Spec, ports map[string]net.Listener, port int) error {
	dir, e := os.MkdirTemp(m.root, ".upstream-")
	if e != nil {
		return e
	}
	u.dir = dir
	var config map[string]any
	if e = json.Unmarshal(m.singBoxConfig(storedConfig{Spec: spec, ListenPort: u.remote}), &config); e != nil {
		return e
	}
	inbounds := []any{map[string]any{"type": "mixed", "tag": "engine", "listen": "127.0.0.1", "listen_port": u.remote}}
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
			return e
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
		return e
	}
	path := filepath.Join(dir, "gateway.json")
	if e = writeAtomic(path, data, 0600); e != nil {
		return e
	}
	for _, l := range ports {
		l.Close()
	}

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
		return fmt.Errorf("start account egress: %w", e)
	}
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
	return nil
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
	if u.dir != "" {
		os.RemoveAll(u.dir)
	}
}
