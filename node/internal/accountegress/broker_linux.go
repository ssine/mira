package accountegress

import (
	"context"
	"errors"
	"net"
	"os"
	"syscall"
)

func listenBroker(root string) (net.Listener, error) { return net.Listen("unix", "@"+brokerName(root)) }
func dialBroker(ctx context.Context, root string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", "@"+brokerName(root))
}
func brokerAbsent(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist)
}

func prepareBrokerGuard(net.Conn, string, string, int, []string, string) error { return nil }
