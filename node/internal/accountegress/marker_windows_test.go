package accountegress

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"unsafe"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
)

// This synthetic capability test uses a dynamic filter limited to the test
// image and one loopback port. No other executable is in scope.
func TestWindowsRestrictedMarker(t *testing.T) {
	if os.Getenv("MIRA_TEST_NATIVE_WFP") != "1" {
		t.Skip("requires native WFP")
	}
	f, err := wf.New(&wf.Options{Dynamic: true})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	guid, err := windows.GenerateGUID()
	if err != nil {
		t.Fatal(err)
	}
	sub := wf.SublayerID(guid)
	if e := f.AddSublayer(&wf.Sublayer{ID: sub, Name: "Mira isolated fixture"}); e != nil {
		t.Fatal(e)
	}
	path, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	app, e := wf.AppID(path)
	if e != nil {
		t.Fatal(e)
	}
	marker := "S-1-5-21-123-567-890-4321"
	sd, e := windows.SecurityDescriptorFromString("O:SYG:SYD:(D;;CC;;;" + marker + ")(A;;CC;;;WD)")
	if e != nil {
		t.Fatal(e)
	}
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	other, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	rkey, e := windows.GenerateGUID()
	if e != nil {
		t.Fatal(e)
	}
	e = f.AddRule(&wf.Rule{ID: wf.RuleID(rkey), Name: "Mira fixture marker", Sublayer: sub, Layer: wf.LayerALEAuthConnectV4, Action: wf.ActionBlock, Conditions: []*wf.Match{
		{Field: wf.FieldALEAppID, Op: wf.MatchTypeEqual, Value: app}, {Field: wf.FieldIPRemotePort, Op: wf.MatchTypeEqual, Value: uint16(ln.Addr().(*net.TCPAddr).Port)}, {Field: wf.FieldALEUserID, Op: wf.MatchTypeNotEqual, Value: sd},
	}})
	if e != nil {
		t.Fatal(e)
	}
	c, e := net.Dial("tcp4", ln.Addr().String())
	if e != nil {
		t.Fatalf("unrestricted control: %v", e)
	}
	c.Close()
	var base windows.Token
	if e = windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &base); e != nil {
		t.Fatal(e)
	}
	defer base.Close()
	groups, e := base.GetTokenGroups()
	if e != nil {
		t.Fatal(e)
	}
	user, e := base.GetTokenUser()
	if e != nil {
		t.Fatal(e)
	}
	sid, e := windows.StringToSid(marker)
	if e != nil {
		t.Fatal(e)
	}
	restrict := []windows.SIDAndAttributes{{Sid: user.User.Sid}, {Sid: sid}}
	for _, g := range groups.AllGroups() {
		if g.Attributes&windows.SE_GROUP_ENABLED != 0 && g.Attributes&windows.SE_GROUP_INTEGRITY == 0 {
			restrict = append(restrict, windows.SIDAndAttributes{Sid: g.Sid})
		}
	}
	var child windows.Token
	api := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")
	ok, _, err := api.Call(uintptr(base), 0, 0, 0, 0, 0, uintptr(len(restrict)), uintptr(unsafe.Pointer(&restrict[0])), uintptr(unsafe.Pointer(&child)))
	runtime.KeepAlive(groups)
	runtime.KeepAlive(user)
	runtime.KeepAlive(sid)
	if ok == 0 {
		t.Fatal(err)
	}
	defer child.Close()
	cmd := exec.Command(path, "-test.run=^TestWindowsGuardFixtureClient$", "-test.v")
	cmd.Env = append(os.Environ(), "MIRA_TEST_GUARD_CLIENT=1", "MIRA_TEST_allowed="+other.Addr().String(), "MIRA_TEST_denied="+ln.Addr().String())
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(child)}
	raw, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatal(fmt.Sprintf("marked control %v %s", e, raw))
	}
}
