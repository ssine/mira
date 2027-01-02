package accountegress

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
)

// ReservedPorts is a snapshot of account listeners, including idle accounts
// that have never been loaded by this process. Guard rules refer to these
// fixed ports even while the corresponding gateways are stopped.
type ReservedPorts map[int]bool

// AddressInUse also recognizes Winsock's WSAEADDRINUSE.
func AddressInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE) ||
		(runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(10048)))
}

func AccountPorts(identityDir string) ReservedPorts {
	ports := make(ReservedPorts)
	if identityDir != "" {
		ports.collect(filepath.Join(identityDir, "account-egress"))
	}
	return ports
}

func (ports ReservedPorts) collect(root string) {
	dirs, _ := os.ReadDir(root)
	for _, dir := range dirs {
		if !dir.IsDir() || !accountIDPattern.MatchString(dir.Name()) {
			continue
		}
		var cfg struct {
			ListenPort int `json:"listenPort"`
		}
		f, err := os.Open(filepath.Join(root, dir.Name(), "config.json"))
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, 32*1024+1))
		f.Close()
		if err == nil && len(data) <= 32*1024 && json.Unmarshal(data, &cfg) == nil && cfg.ListenPort > 0 && cfg.ListenPort <= 65535 {
			ports[cfg.ListenPort] = true
		}
	}
}

func (m *Manager) reservedPortsLocked() ReservedPorts {
	ports := make(ReservedPorts)
	ports.collect(m.root)
	if m.sourceRoot != "" {
		ports.collect(m.sourceRoot)
	}
	for _, entry := range m.entries {
		ports[entry.config.ListenPort] = true
	}
	// sing-box can be between bind attempts during startup or a restart.
	for _, u := range m.upstreams {
		ports[u.remote] = true
		for _, port := range u.tools {
			ports[port] = true
		}
	}
	return ports
}

// Listen is for temporary Node listeners. Fixed account listeners themselves
// always bind their configured addresses directly.
func (ports ReservedPorts) Listen(network, address string) (net.Listener, error) {
	_, raw, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if port, _ := strconv.Atoi(raw); port != 0 {
		if ports[port] {
			return nil, syscall.EADDRINUSE
		}
		return net.Listen(network, address)
	}
	return ports.allocate(network, address, false, net.Listen)
}

func (ports ReservedPorts) allocate(network, address string, account bool, listen func(string, string) (net.Listener, error)) (net.Listener, error) {
	// Keep rejected candidates bound until the next selection so the kernel
	// cannot repeatedly hand out the same port. Bound descriptor use on exhaustion.
	for range 64 {
		ln, err := listen(network, address)
		if err != nil {
			return nil, err
		}
		port := ln.Addr().(*net.TCPAddr).Port
		if !ports[port] {
			if !account {
				return ln, nil
			}
			// Account gateways need the same port for the tool relay.
			tool, err := listen("tcp4", net.JoinHostPort("127.0.0.2", strconv.Itoa(port)))
			if err == nil {
				tool.Close()
				return ln, nil
			}
			if !AddressInUse(err) {
				ln.Close()
				return nil, err
			}
		}
		defer ln.Close()
	}
	return nil, errors.New("no available loopback port outside reserved account listeners")
}

// Serialize selection through publication, including concurrent setup of
// different accounts. Existing account ports must stay stable across edits.
func (m *Manager) writeConfigLocked(root string, stored *storedConfig) error {
	if stored.ListenPort == 0 {
		ln, err := m.reservedPortsLocked().allocate("tcp4", "127.0.0.1:0", true, net.Listen)
		if err != nil {
			return err
		}
		defer ln.Close()
		stored.ListenPort = ln.Addr().(*net.TCPAddr).Port
	}
	encoded, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(root, "config.json"), encoded, 0600)
}
