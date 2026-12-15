//go:build !windows

package clauderuntime

import (
	"errors"

	"golang.org/x/sys/unix"
)

func cacheProcessDead(pid int) bool { return errors.Is(unix.Kill(pid, 0), unix.ESRCH) }
