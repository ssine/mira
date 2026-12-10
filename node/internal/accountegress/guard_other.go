//go:build (!linux && !windows) || android

package accountegress

import (
	"context"
	"os/exec"
)

func bindPlatform(root, id string, port int, cmd *exec.Cmd, companions []string, foreground bool) (func(), error) {
	return nil, errGuardUnsupported
}

func usePreparedPort(root, id string) bool { return false }

func watchAccountAudit(ctx context.Context, root, id string, port int) {}

func ProbeGuard([]string) error { return errGuardUnsupported }
