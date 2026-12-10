package accountegress

import (
	"context"
	"errors"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func brokerPipe(root string) string { return `\\.\pipe\` + brokerName(root) }
func listenBroker(root string) (net.Listener, error) {
	return winio.ListenPipe(brokerPipe(root), &winio.PipeConfig{SecurityDescriptor: "D:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x12019b;;;AU)"})
}
func dialBroker(ctx context.Context, root string) (net.Conn, error) {
	return winio.DialPipeAccessImpLevel(ctx, brokerPipe(root), 0x12019b, winio.PipeImpLevelAnonymous)
}
func brokerAbsent(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}
