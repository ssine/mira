//go:build (!linux && !windows) || android

package accountegress

import "net"

func verifiedToolPeer(net.Conn) bool { return false }
