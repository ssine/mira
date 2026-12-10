package accountegress

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win64 public SDK layouts from evntrace.h and evntcons.h. EVENT_TRACE_LOGFILEW
// contains output-only fields between ProcessTraceMode and EventRecordCallback.
type etwLogfile struct {
	File, Name        *uint16
	CurrentTime       int64
	BuffersRead, Mode uint32
	_                 [392]byte
	Callback          uintptr
	IsKernel          uint32
	Context           uintptr
}
type traceProperties struct {
	Size                                                                          uint32
	_                                                                             [36]byte
	Clock, Flags, BufferKB, MinBuffers, MaxBuffers, FileSize, Mode, Flush, Enable uint32
	AgeLimit                                                                      int32
	NumBuffers, FreeBuffers, Lost, BuffersWritten, LogLost, RealtimeLost          uint32
	LoggerThread                                                                  uintptr
	FileOffset, NameOffset                                                        uint32
	Name                                                                          [128]uint16
}
type traceFilter struct {
	Data       uint64
	Size, Kind uint32
}
type traceParameters struct {
	Version, Property, Flags uint32
	Source                   windows.GUID
	Filters                  *traceFilter
	Count                    uint32
}
type dnsEventRecord struct {
	_         [12]byte
	PID       uint32
	Timestamp windows.Filetime
	Provider  windows.GUID
	ID        uint16
	Version   byte
	_         [43]byte
	Length    uint16
	_         [8]byte
	Data      unsafe.Pointer
	Context   uintptr
}

var etwAPI = windows.NewLazySystemDLL("advapi32.dll")
var startTrace = etwAPI.NewProc("StartTraceW")
var controlTrace = etwAPI.NewProc("ControlTraceW")
var enableTrace = etwAPI.NewProc("EnableTraceEx2")
var openTrace = etwAPI.NewProc("OpenTraceW")
var processTrace = etwAPI.NewProc("ProcessTrace")
var closeTrace = etwAPI.NewProc("CloseTrace")
var dnsProvider = windows.GUID{Data1: 0x1c95126e, Data2: 0x7eea, Data3: 0x49a9, Data4: [8]byte{0xa3, 0xfe, 0xa3, 0x78, 0xb0, 0x3d, 0xdb, 0x4d}}

type tracedProcess struct {
	pid    uint32
	born   uint64
	handle windows.Handle
}
type dnsSession struct {
	trace, reader uintptr
	props         *traceProperties
	log           *etwLogfile
	name          *uint16
	id            string
	mu            sync.RWMutex
	owners        map[uint32]tracedProcess
	records       chan Connection
	lost          atomic.Uint64
	done          chan struct{}
}

var dnsSessions sync.Map
var nextDNSContext atomic.Uint64
var dnsCallback = syscall.NewCallback(func(event *dnsEventRecord) uintptr {
	if event == nil || event.Provider != dnsProvider || event.ID != 3008 || event.Version != 0 || event.Data == nil || event.Length > 8192 {
		return 0
	}
	raw, ok := dnsSessions.Load(event.Context)
	if !ok {
		return 0
	}
	s := raw.(*dnsSession)
	s.mu.RLock()
	p, ok := s.owners[event.PID]
	s.mu.RUnlock()
	if !ok {
		return 0
	}
	at := time.Unix(0, event.Timestamp.Nanoseconds()).UTC()
	// Query completion has no DNS TTL. Keep the timestamped query separate from
	// WFP denial evidence; an address match does not establish a destination name.
	b := unsafe.Slice((*byte)(event.Data), int(event.Length))
	str := func(max int) (string, bool) {
		var v []uint16
		for len(b) >= 2 && len(v) <= max {
			c := binary.LittleEndian.Uint16(b)
			b = b[2:]
			if c == 0 {
				return windows.UTF16ToString(v), true
			}
			v = append(v, c)
		}
		return "", false
	}
	name, ok := str(254)
	if !ok || len(b) < 16 {
		return 0
	}
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if name == "" || !validHost(name) {
		return 0
	}
	// Only A/AAAA answers carry address evidence. Never persist the raw results.
	typ := binary.LittleEndian.Uint32(b)
	status := binary.LittleEndian.Uint32(b[12:])
	b = b[16:]
	results, ok := str(3072)
	if !ok {
		return 0
	}
	c := Connection{Account: s.id, Scope: "dns-query", Host: name, Source: "dns-client", Start: at, End: at, Role: "engine", PID: p.pid, Instance: fmt.Sprintf("%d-%x", p.pid, p.born)}
	var ips []string
	if (typ == 1 || typ == 28) && status == 0 {
		for _, v := range strings.FieldsFunc(results, func(r rune) bool { return r == ' ' || r == ';' || r == ',' }) {
			if ip, e := netip.ParseAddr(v); e == nil && ip.Zone() == "" && !slices.Contains(ips, ip.String()) {
				ips = append(ips, ip.String())
				if len(ips) == 8 {
					break
				}
			}
		}
	}
	if len(ips) == 0 {
		ips = []string{""}
	}
	for _, ip := range ips {
		c.Address = ip
		select {
		case s.records <- c:
		default:
			s.lost.Add(1)
		}
	}
	return 0
})

func startDNSSession(root, id string) (*dnsSession, error) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return nil, errGuardUnsupported
	}
	name, _ := windows.UTF16PtrFromString("MiraDNS-" + brokerName(root)[13:29] + "-" + id)
	s := &dnsSession{name: name, id: id, props: &traceProperties{}, log: &etwLogfile{}, records: make(chan Connection, 256), done: make(chan struct{}), owners: map[uint32]tracedProcess{}}
	p := s.props
	p.Size = uint32(unsafe.Sizeof(*p))
	p.Flags = 0x20000
	p.Clock = 2
	p.BufferKB = 16
	p.MinBuffers = 4
	p.MaxBuffers = 16
	p.Mode = 0x10000100
	p.Flush = 1
	p.NameOffset = uint32(unsafe.Offsetof(p.Name))
	rc, _, _ := startTrace.Call(uintptr(unsafe.Pointer(&s.trace)), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(p)))
	if rc != 0 {
		return nil, windows.Errno(rc)
	}
	s.log.Context = uintptr(nextDNSContext.Add(1))
	s.log.Callback = dnsCallback
	s.log.Mode = 0x10000100
	s.log.Name = name
	s.reader, _, _ = openTrace.Call(uintptr(unsafe.Pointer(s.log)))
	if s.reader == ^uintptr(0) {
		controlTrace.Call(s.trace, 0, uintptr(unsafe.Pointer(p)), 1)
		return nil, errors.New("cannot open process-scoped DNS trace")
	}
	dnsSessions.Store(s.log.Context, s)
	go func() { defer close(s.done); processTrace.Call(uintptr(unsafe.Pointer(&s.reader)), 1, 0, 0) }()
	return s, nil
}
func (s *dnsSession) control(owners map[uint32]tracedProcess) error {
	ids := make([]uint32, 0, len(owners))
	for k := range owners {
		ids = append(ids, k)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) > 8 {
		return errors.New("DNS trace PID capacity exceeded")
	}
	var rc uintptr
	if len(ids) == 0 {
		rc, _, _ = enableTrace.Call(s.trace, uintptr(unsafe.Pointer(&dnsProvider)), 0, 0, 0, 0, 1000, 0)
	} else {
		filter := traceFilter{Data: uint64(uintptr(unsafe.Pointer(&ids[0]))), Size: uint32(len(ids) * 4), Kind: 0x80000004}
		params := traceParameters{Version: 2, Filters: &filter, Count: 1}
		rc, _, _ = enableTrace.Call(s.trace, uintptr(unsafe.Pointer(&dnsProvider)), 1, 5, 0, 0, 1000, uintptr(unsafe.Pointer(&params)))
		runtime.KeepAlive(ids)
	}
	if rc != 0 {
		return windows.Errno(rc)
	}
	s.mu.Lock()
	old := s.owners
	s.owners = owners
	s.mu.Unlock()
	for _, p := range old {
		windows.CloseHandle(p.handle)
	}
	return nil
}
func (s *dnsSession) close() {
	controlTrace.Call(s.trace, 0, uintptr(unsafe.Pointer(s.props)), 1)
	closeTrace.Call(s.reader)
	<-s.done
	dnsSessions.Delete(s.log.Context)
	for _, p := range s.owners {
		windows.CloseHandle(p.handle)
	}
}
func processMarker(h windows.Handle, markers map[string]bool) bool {
	var tok windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok) != nil {
		return false
	}
	defer tok.Close()
	var size uint32
	windows.GetTokenInformation(tok, windows.TokenRestrictedSids, nil, 0, &size)
	if size < 8 || size > 64<<10 {
		return false
	}
	raw := make([]byte, size)
	if windows.GetTokenInformation(tok, windows.TokenRestrictedSids, &raw[0], size, &size) != nil {
		return false
	}
	g := (*windows.Tokengroups)(unsafe.Pointer(&raw[0]))
	for _, sid := range g.AllGroups() {
		if markers[sid.Sid.String()] {
			return true
		}
	}
	return false
}
func dnsProcesses(markers map[string]bool) (map[uint32]tracedProcess, error) {
	snap, e := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if e != nil {
		return nil, e
	}
	defer windows.CloseHandle(snap)
	p := windows.ProcessEntry32{}
	p.Size = uint32(unsafe.Sizeof(p))
	found := map[uint32]tracedProcess{}
	for e = windows.Process32First(snap, &p); e == nil; e = windows.Process32Next(snap, &p) {
		h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, p.ProcessID)
		if e != nil {
			continue
		}
		if !processMarker(h, markers) {
			windows.CloseHandle(h)
			continue
		}
		var exe [32768]uint16
		l := uint32(len(exe))
		if windows.QueryFullProcessImageName(h, 0, &exe[0], &l) != nil {
			windows.CloseHandle(h)
			continue
		}
		path := windows.UTF16ToString(exe[:l])
		ordinary := false
		for _, tool := range windowsTools() {
			if strings.EqualFold(path, tool) {
				ordinary = true
				break
			}
		}
		var born, x, y, z windows.Filetime
		if ordinary || windows.GetProcessTimes(h, &born, &x, &y, &z) != nil {
			windows.CloseHandle(h)
			continue
		}
		found[p.ProcessID] = tracedProcess{p.ProcessID, uint64(born.HighDateTime)<<32 | uint64(born.LowDateTime), h}
	}
	return found, nil
}
func watchDNS(ctx context.Context, root, id string, port int) {
	dir := filepath.Join(root, id)
	gap := func() {
		now := time.Now().UTC()
		_ = appendFlows(dir, []Connection{{Account: id, Start: now, End: now, Scope: "coverage-gap", Source: "unknown", Error: "dns_unavailable"}})
	}
	s, e := startDNSSession(root, id)
	if e != nil {
		gap()
		return
	}
	defer s.close()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var ids []uint32
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-s.records:
			batch := []Connection{c}
			for len(s.records) > 0 && len(batch) < 64 {
				batch = append(batch, <-s.records)
			}
			_ = appendFlows(dir, batch)
		case <-ticker.C:
			if s.lost.Swap(0) > 0 {
				gap()
			}
			files, _ := filepath.Glob(filepath.Join(dir, "guard-user-*.sid"))
			markers := map[string]bool{}
			for _, path := range files {
				if len(markers) >= 32 {
					break
				}
				raw, e := os.ReadFile(path)
				if e != nil || len(raw) > 192 {
					continue
				}
				sid, e := windows.StringToSid(string(raw))
				if e == nil {
					markers[markerSID(windowsBinding(root, id, sid.String(), port))] = true
				}
			}
			if len(markers) == 0 {
				continue
			}
			owners, e := dnsProcesses(markers)
			if e != nil {
				gap()
				return
			}
			fresh := make([]uint32, 0, len(owners))
			for pid := range owners {
				fresh = append(fresh, pid)
			}
			sort.Slice(fresh, func(i, j int) bool { return fresh[i] < fresh[j] })
			if !slices.Equal(ids, fresh) {
				if e = s.control(owners); e == nil {
					ids = fresh
					continue
				}
				gap()
			}
			for _, p := range owners {
				windows.CloseHandle(p.handle)
			}
			if e != nil {
				return
			}
		}
	}
}
