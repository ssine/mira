package accountegress

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"time"
	"unsafe"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
)

var filterAPI = windows.NewLazySystemDLL("fwpuclnt.dll")
var filterOpen = filterAPI.NewProc("FwpmEngineOpen0")
var filterClose = filterAPI.NewProc("FwpmEngineClose0")
var filterFree = filterAPI.NewProc("FwpmFreeMemory0")
var filterOption = filterAPI.NewProc("FwpmEngineGetOption0")
var filterGet = filterAPI.NewProc("FwpmFilterGetByKey0")
var eventRange = filterAPI.NewProc("FwpmNetEventCreateEnumHandle0")
var eventPage = filterAPI.NewProc("FwpmNetEventEnum1")
var eventEnd = filterAPI.NewProc("FwpmNetEventDestroyEnumHandle0")

type filterEngine windows.Handle

func openAuditEngine() (filterEngine, error) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return 0, errGuardUnsupported
	}
	var h filterEngine
	rc, _, _ := filterOpen.Call(0, 10, 0, 0, uintptr(unsafe.Pointer(&h)))
	if rc != 0 {
		return 0, windows.Errno(rc)
	}
	var option *struct {
		Type  uint32
		Value uintptr
	}
	rc, _, _ = filterOption.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&option)))
	if rc == 0 && option != nil {
		defer filterFree.Call(uintptr(unsafe.Pointer(&option)))
		if option.Value != 0 {
			return h, nil
		}
	}
	h.close()
	return 0, errors.New("Windows WFP drop collection is unavailable")
}
func (h filterEngine) close() { filterClose.Call(uintptr(h)) }
func (h filterEngine) kernelID(id wf.RuleID) (uint64, error) {
	// SDK FWPM_FILTER0.filterId follows the 176-byte prefix on 64-bit Windows.
	var rule *struct {
		_  [176]byte
		ID uint64
	}
	rc, _, _ := filterGet.Call(uintptr(h), uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&rule)))
	if rc != 0 {
		return 0, windows.Errno(rc)
	}
	defer filterFree.Call(uintptr(unsafe.Pointer(&rule)))
	return rule.ID, nil
}

type eventFilter struct {
	Start, End windows.Filetime
	Count      uint32
	Conditions uintptr
}
type dropHeader struct {
	Time                  windows.Filetime
	Flags, IPVersion      uint32
	Protocol              byte
	_                     [3]byte
	Local, Remote         [16]byte
	LocalPort, RemotePort uint16
	_                     [88]byte // remaining SDK FWPM_NET_EVENT_HEADER1 fields (144 bytes total)
	Kind                  uint32
	Detail                *struct{ FilterID uint64 }
}

func (h filterEngine) drops(from, to time.Time, owned map[uint64]bool, visit func(time.Time, uint8, netip.AddrPort, netip.AddrPort)) (bool, error) {
	query := eventFilter{Start: windows.NsecToFiletime(from.UnixNano()), End: windows.NsecToFiletime(to.UnixNano())}
	var enum windows.Handle
	rc, _, _ := eventRange.Call(uintptr(h), uintptr(unsafe.Pointer(&query)), uintptr(unsafe.Pointer(&enum)))
	if rc != 0 {
		return false, windows.Errno(rc)
	}
	defer eventEnd.Call(uintptr(h), uintptr(enum))
	// Enforce a hard work and allocation limit, including unrelated events in a
	// busy interval. Only Mira's two deny-rule IDs reach the callback.
	for pages := 0; pages < 16; pages++ {
		var arr **dropHeader
		var n uint32
		rc, _, _ = eventPage.Call(uintptr(h), uintptr(enum), 128, uintptr(unsafe.Pointer(&arr)), uintptr(unsafe.Pointer(&n)))
		if rc != 0 {
			return false, windows.Errno(rc)
		}
		if n > 128 {
			return false, errors.New("invalid Windows event page")
		}
		for _, ev := range unsafe.Slice(arr, int(n)) {
			if ev == nil || ev.Kind != 3 || ev.Detail == nil || !owned[ev.Detail.FilterID] {
				continue
			}
			addr := func(raw [16]byte, p uint16) netip.AddrPort {
				var ip netip.Addr
				switch ev.IPVersion {
				case 0:
					var b [4]byte
					binary.BigEndian.PutUint32(b[:], binary.LittleEndian.Uint32(raw[:4]))
					ip = netip.AddrFrom4(b)
				case 1:
					ip = netip.AddrFrom16(raw).Unmap()
				}
				return netip.AddrPortFrom(ip, p)
			}
			visit(time.Unix(0, ev.Time.Nanoseconds()).UTC(), ev.Protocol, addr(ev.Local, ev.LocalPort), addr(ev.Remote, ev.RemotePort))
		}
		if arr != nil {
			filterFree.Call(uintptr(unsafe.Pointer(&arr)))
		}
		if n < 128 {
			return false, nil
		}
	}
	return true, nil
}
