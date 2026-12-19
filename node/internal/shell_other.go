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

func runAndroidRootWorker(context.Context, []string, io.Reader) error {
	return errors.New("root worker is only available on Android")
}

func runAndroidRootdLaunch(context.Context, []string, io.Reader) error {
	return errors.New("rootd launcher is only available on Android")
}
