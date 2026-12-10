package accountegress

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
)

func TestWindowsGuardFixtureClient(t *testing.T) {
	if os.Getenv("MIRA_TEST_GUARD_CLIENT") != "1" {
		t.Skip("child process")
	}
	for _, name := range []string{"allowed", "denied"} {
		c, e := net.DialTimeout("tcp4", os.Getenv("MIRA_TEST_"+name), time.Second)
		if c != nil {
			c.Close()
		}
		if name == "allowed" && e != nil {
			t.Fatal(e)
		}
		if name == "denied" && !errors.Is(e, windows.WSAEACCES) {
			t.Fatalf("direct connection error = %v", e)
		}
	}
	if os.Getenv("MIRA_TEST_GUARD_DESCENDANT") == "1" {
		exe, _ := os.Executable()
		child := exec.Command(exe, "-test.run=^TestWindowsGuardFixtureClient$")
		child.Env = append(os.Environ(), "MIRA_TEST_GUARD_DESCENDANT=0")
		if raw, e := child.CombinedOutput(); e != nil {
			t.Fatalf("unknown child: %v %s", e, raw)
		}
	}
}

// Limit the test filters to this disposable image, exercising the real
// account rules on a machine running unrelated production applications.
func TestWindowsGuardAccountImages(t *testing.T) {
	if os.Getenv("MIRA_TEST_NATIVE_WFP") != "1" {
		t.Skip("requires native WFP")
	}
	path, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	app, e := wf.AppID(path)
	if e != nil {
		t.Fatal(e)
	}
	scope := []*wf.Match{{Field: wf.FieldALEAppID, Op: wf.MatchTypeEqual, Value: app}}
	f, e := wf.New(&wf.Options{Dynamic: true})
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	var base windows.Token
	if e = windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &base); e != nil {
		t.Fatal(e)
	}
	defer base.Close()
	u, e := base.GetTokenUser()
	if e != nil {
		t.Fatal(e)
	}
	user := u.User.Sid.String()
	var ln [2]net.Listener
	var token [2]windows.Token
	since := time.Now().Add(-time.Second)
	owned := map[uint64]bool{}
	audit, ae := openAuditEngine()
	if ae == nil {
		defer audit.close()
	}
	for i := range ln {
		ln[i], e = net.Listen("tcp4", "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		defer ln[i].Close()
		binding := filepath.Join(t.TempDir(), user)
		_, rules, e := installAccountRules(f, binding, user, ln[i].Addr().(*net.TCPAddr).Port, scope, false)
		if e != nil {
			t.Fatal(e)
		}
		if ae == nil {
			n, e := audit.kernelID(rules[len(rules)-1])
			if e != nil {
				t.Fatal(e)
			}
			owned[n] = true
			for _, r := range rules {
				if n, e = audit.kernelID(r); e == nil {
					owned[n] = true
				}
			}
		}
		token[i], e = restrictNetworkToken(base, markerSID(binding))
		if e != nil {
			t.Fatal(e)
		}
		defer token[i].Close()
	}
	for i := range token {
		c, e := net.DialTimeout("tcp4", ln[i].Addr().String(), time.Second)
		if e != nil {
			t.Fatalf("unrestricted account: %v", e)
		}
		c.Close()
		cmd := exec.Command(path, "-test.run=^TestWindowsGuardFixtureClient$")
		cmd.Env = append(os.Environ(), "MIRA_TEST_GUARD_CLIENT=1", "MIRA_TEST_GUARD_DESCENDANT=1", "MIRA_TEST_allowed="+ln[i].Addr().String(), "MIRA_TEST_denied="+ln[1-i].Addr().String())
		cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token[i])}
		if raw, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("account %d isolation: %v %s", i, e, raw)
		}
	}
	if ae != nil {
		t.Logf("drop observation disabled: %v", ae)
		return
	}
	var n int
	for j := 0; j < 5 && n == 0; j++ {
		time.Sleep(300 * time.Millisecond)
		_, e = audit.drops(since, time.Now(), owned, func(_ time.Time, _ uint8, _, _ netip.AddrPort) { n++ })
		if e != nil {
			t.Fatal(e)
		}
	}
	t.Logf("attributed WFP drop events = %d", n)

}

func TestWindowsPIDFilteredDNS(t *testing.T) {
	if os.Getenv("MIRA_TEST_NATIVE_WFP") != "1" {
		t.Skip("requires native ETW")
	}
	s, e := startDNSSession(t.TempDir(), "00000000-0000-4000-8000-000000000001")
	if e != nil {
		t.Fatal(e)
	}
	defer s.close()
	pid := uint32(os.Getpid())
	h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.control(map[uint32]tracedProcess{pid: {pid: pid, handle: h, born: 1}}); e != nil {
		windows.CloseHandle(h)
		t.Fatal(e)
	}
	// DnsQuery_W with DNS_QUERY_CACHE_ONLY cannot send a packet.
	dns := windows.NewLazySystemDLL("dnsapi.dll")
	var result uintptr
	name, _ := windows.UTF16PtrFromString("mira-egress-fixture.invalid")
	dns.NewProc("DnsQuery_W").Call(uintptr(unsafe.Pointer(name)), 1, 0x10, 0, uintptr(unsafe.Pointer(&result)), 0)
	if result != 0 {
		dns.NewProc("DnsRecordListFree").Call(result, 1)
	}
	select {
	case c := <-s.records:
		if c.Host != "mira-egress-fixture.invalid" || c.PID != pid || c.Scope != "dns-query" {
			t.Fatal("incorrect DNS attribution")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no scoped DNS completion event")
	}
}
