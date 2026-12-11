//go:build (!linux && !windows) || android

package accountegress

import "net"

func verifiedToolPeer(net.Conn, string) bool { return false }
