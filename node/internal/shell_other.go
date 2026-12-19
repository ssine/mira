//go:build !android

package node

import (
	"context"
	"errors"
	"io"
)

func newShellBackend(*capabilityRuntime) (shellBackend, error) {
	return nil, errors.New("shell mode is only available on Android")
}
func runAndroidShell(context.Context, []string, io.Reader) error {
	return errors.New("shell worker is only available on Android")
}
