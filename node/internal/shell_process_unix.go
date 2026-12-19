//go:build !windows

package node

import (
	"os/exec"
	"syscall"
	"time"
)

func configureShellProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// The worker has no supervisor or server credential of its own. Stop all
// live managed jobs before exiting when the local session ends.
func (h *shellHandler) shutdown() {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	h.runtime.processMu.Lock()
	var groups []int
	for _, p := range h.runtime.processes {
		p.mu.Lock()
		if p.running && p.command.Process != nil && p.command.SysProcAttr != nil && p.command.SysProcAttr.Setpgid {
			pid := p.command.Process.Pid
			if syscall.Kill(-pid, syscall.SIGTERM) == nil {
				groups = append(groups, pid)
			}
		}
		p.mu.Unlock()
	}
	h.runtime.processMu.Unlock()
	if len(groups) > 0 {
		time.Sleep(500 * time.Millisecond)
		for _, pid := range groups {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}
}
