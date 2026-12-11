package accountegress

import (
	"net"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

var tcpOwners = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

func verifiedToolPeer(c net.Conn, accountDir string) bool {
	if len(loadAccountEngines(accountDir)) == 0 {
		return false
	}
	remote, ok := c.RemoteAddr().(*net.TCPAddr)
	if !ok || !remote.IP.IsLoopback() {
		return false
	}
	local, ok := c.LocalAddr().(*net.TCPAddr)
	if !ok {
		return false
	}
	var size uint32
	rc, _, _ := tcpOwners.Call(0, uintptr(unsafe.Pointer(&size)), 0, windows.AF_INET, 5, 0)
	if rc != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) || size < 4 || size > 4<<20 {
		return false
	}
	buf := make([]byte, size)
	rc, _, _ = tcpOwners.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, windows.AF_INET, 5, 0)
	if rc != 0 {
		return false
	}
	count := int(*(*uint32)(unsafe.Pointer(&buf[0])))
	if count > (len(buf)-4)/24 {
		return false
	}
	for i := range count {
		row := buf[4+i*24:][:24]
		if row[0] != 5 || !net.IP(row[4:8]).Equal(remote.IP) || !net.IP(row[12:16]).Equal(local.IP) || int(row[8])<<8|int(row[9]) != remote.Port || int(row[16])<<8|int(row[17]) != local.Port {
			continue
		}
		pid := *(*uint32)(unsafe.Pointer(&row[20]))
		h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if e != nil {
			return false
		}
		defer windows.CloseHandle(h)
		var name [32768]uint16
		length := uint32(len(name))
		if windows.QueryFullProcessImageName(h, 0, &name[0], &length) != nil {
			return false
		}
		exe := filepath.Clean(windows.UTF16ToString(name[:length]))
		known, match := isRegisteredEngine(accountDir, exe)
		return known && !match
	}
	return false
}
