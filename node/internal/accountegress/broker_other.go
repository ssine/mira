//go:build !linux && !windows

package accountegress

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

func listenBroker(root string) (net.Listener, error) {
	path := filepath.Join(root, "gateway.sock")
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return net.Listen("unix", path)
}
func dialBroker(ctx context.Context, root string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(root, "gateway.sock"))
}
func brokerAbsent(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

func prepareBrokerGuard(net.Conn, string, string, int, []string, string) error { return nil }
