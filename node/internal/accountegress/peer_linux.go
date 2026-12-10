//go:build linux && !android

package accountegress

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Probe only a local TCP endpoint. If the OS hides the socket owner or the
// caller exits, leave the connection on the account upstream.
func verifiedToolPeer(client net.Conn) bool {
	remote, ok := client.RemoteAddr().(*net.TCPAddr)
	if !ok || !remote.IP.IsLoopback() {
		return false
	}
	local, ok := client.LocalAddr().(*net.TCPAddr)
	if !ok {
		return false
	}
	f, err := os.Open("/proc/net/tcp")
	if err != nil {
		return false
	}
	defer f.Close()
	a := fmt.Sprintf("0100007F:%04X", remote.Port)
	b := fmt.Sprintf("0100007F:%04X", local.Port)
	scan := bufio.NewScanner(f)
	inode := ""
	for scan.Scan() {
		cols := strings.Fields(scan.Text())
		if len(cols) >= 10 && cols[1] == a && cols[2] == b && cols[3] == "01" {
			inode = "socket:[" + cols[9] + "]"
			break
		}
	}
	if inode == "" {
		return false
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, entry := range procs {
		if _, err := strconv.ParseUint(entry.Name(), 10, 32); err != nil {
			continue
		}
		path := filepath.Join("/proc", entry.Name())
		image, err := os.Readlink(filepath.Join(path, "exe"))
		if err != nil {
			continue
		}
		if !isKnownTool(image) {
			continue
		}
		fds, err := os.ReadDir(filepath.Join(path, "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			target, _ := os.Readlink(filepath.Join(path, "fd", fd.Name()))
			if target == inode {
				return true
			}
		}
	}
	return false
}
