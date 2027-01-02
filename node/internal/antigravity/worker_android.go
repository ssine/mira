//go:build android

package antigravity

import (
	"context"
	"errors"
	"io"
)

func RunWorker(context.Context, io.Reader, io.Writer) error {
	return errors.New("Antigravity is unsupported on Android")
}

// Android never accepts Antigravity turns.
func finishStartFailure(map[string]any, string, string) {}

func (m *Manager) refreshLocalLogin(context.Context, string, string, []string) error {
	return errors.New("Antigravity is unsupported on Android")
}
