//go:build !windows && !android

package antigravity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

type osFileLock struct {
	file *os.File
}

func acquireFileLock(ctx context.Context, path string, timeout time.Duration) (*osFileLock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return &osFileLock{file: f}, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			_ = f.Close()
			return nil, err
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, os.ErrDeadlineExceeded
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (l *osFileLock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	uErr := unix.Flock(int(l.file.Fd()), unix.LOCK_UN)
	cErr := l.file.Close()
	l.file = nil
	if uErr != nil {
		return uErr
	}
	return cErr
}
