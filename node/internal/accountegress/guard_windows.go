package accountegress

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
)

func winGuardID(value string) windows.GUID {
	h := sha256.Sum256([]byte("mira-account-guard-v2/" + strings.ToLower(value)))
	return windows.GUID{Data1: binary.BigEndian.Uint32(h[0:4]), Data2: binary.BigEndian.Uint16(h[4:6]), Data3: binary.BigEndian.Uint16(h[6:8]), Data4: [8]byte(h[8:16])}
}
func windowsBinding(root, id, user string, port int) string {
	return fmt.Sprintf("%s/%s/%s/%d", brokerName(root), id, user, port)
}
func markerSID(binding string) string {
	h := sha256.Sum256([]byte("Mira restricted egress SID/" + binding))
	return fmt.Sprintf("S-1-5-21-%d-%d-%d-%d", binary.BigEndian.Uint32(h[:4]), binary.BigEndian.Uint32(h[4:8]), binary.BigEndian.Uint32(h[8:12]), binary.BigEndian.Uint32(h[12:16]))
}

// Add only restricting SIDs. The original account identity, group deny ACEs,
// desktop, credentials, and privileges still participate in access checks.
func restrictNetworkToken(base windows.Token, marker string) (windows.Token, error) {
	groups, e := base.GetTokenGroups()
	if e != nil {
		return 0, e
	}
	user, e := base.GetTokenUser()
	if e != nil {
		return 0, e
	}
	sid, e := windows.StringToSid(marker)
	if e != nil {
		return 0, e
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
	runtime.KeepAlive(restrict)
	if ok == 0 {
		return 0, err
	}
	return child, nil
}

func windowsTools() []string {
	system, e := windows.GetSystemDirectory()
	if e != nil {
		return nil
	}
	pf, e := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if e != nil {
		return nil
	}
	return []string{filepath.Join(system, "cmd.exe"), filepath.Join(system, "curl.exe"), filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"), filepath.Join(system, "OpenSSH", "ssh.exe"), filepath.Join(pf, "Git", "mingw64", "bin", "git.exe"), filepath.Join(pf, "Git", "cmd", "git.exe"), filepath.Join(pf, "PowerShell", "7", "pwsh.exe")}
}

// Each account owns a sublayer. The two descriptors differ only in the account
// marker. An unrelated restricted token that fails both tests never hits the
// block. An ordinary token that passes both receives a soft permit within this
// sublayer, preserving block decisions from other providers.
func installAccountRules(s *wf.Session, binding, user string, port int, scope [](*wf.Match), persistent bool) (wf.SublayerID, []wf.RuleID, error) {
	sub := wf.SublayerID(winGuardID(binding))
	baseline, e := windows.SecurityDescriptorFromString("O:SYG:SYD:(A;;CC;;;" + user + ")")
	if e != nil {
		return sub, nil, e
	}
	unmarked, e := windows.SecurityDescriptorFromString("O:SYG:SYD:(D;;CC;;;" + markerSID(binding) + ")(A;;CC;;;" + user + ")")
	if e != nil {
		return sub, nil, e
	}
	e = s.AddSublayer(&wf.Sublayer{ID: sub, Name: "Mira account network", Weight: 0x0800, Persistent: persistent})
	if e != nil && !errors.Is(e, syscall.Errno(windows.FWP_E_ALREADY_EXISTS)) {
		if errors.Is(e, windows.ERROR_ACCESS_DENIED) {
			e = errGuardPermission
		}
		return sub, nil, e
	}
	var ids []wf.RuleID
	add := func(name string, layer wf.LayerID, weight uint64, action wf.Action, cond ...*wf.Match) error {
		id := wf.RuleID(winGuardID(binding + "/" + layer.String() + "/" + name))
		ids = append(ids, id)
		conditions := append(append([]*wf.Match(nil), scope...), cond...)
		err := s.AddRule(&wf.Rule{ID: id, Name: "Mira account " + name, Sublayer: sub, Layer: layer, Conditions: conditions, Weight: weight, Action: action, HardAction: action == wf.ActionBlock, Persistent: persistent})
		if errors.Is(err, syscall.Errno(windows.FWP_E_ALREADY_EXISTS)) {
			return nil
		}
		return err
	}
	equal := func(f wf.FieldID, v any) *wf.Match { return &wf.Match{Field: f, Op: wf.MatchTypeEqual, Value: v} }
	for _, layer := range []wf.LayerID{wf.LayerALEAuthConnectV4, wf.LayerALEAuthConnectV6} {
		if e = add("other processes", layer, 100, wf.ActionPermit, equal(wf.FieldALEUserID, unmarked)); e != nil {
			return sub, ids, e
		}
		if len(scope) == 0 {
			for _, path := range windowsTools() {
				if _, e := os.Stat(path); e != nil {
					continue
				}
				app, e := wf.AppID(path)
				if e != nil {
					return sub, ids, e
				}
				if e = add("tool "+filepath.Base(path)+" "+fmt.Sprintf("%x", winGuardID(path).Data1), layer, 90, wf.ActionPermit, equal(wf.FieldALEAppID, app)); e != nil {
					return sub, ids, e
				}
			}
		}
		if layer == wf.LayerALEAuthConnectV4 {
			if e = add("bound gateway", layer, 80, wf.ActionPermit, equal(wf.FieldIPRemoteAddress, netip.MustParseAddr("127.0.0.1")), equal(wf.FieldIPRemotePort, uint16(port)), equal(wf.FieldIPProtocol, uint8(6))); e != nil {
				return sub, ids, e
			}
		}
		if e = add("deny direct", layer, 10, wf.ActionBlock, equal(wf.FieldALEUserID, baseline)); e != nil {
			return sub, ids, e
		}
	}
	return sub, ids, nil
}
func prepareBrokerGuard(c net.Conn, root, id string, port int) error {
	fd, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("cannot identify gateway client")
	}
	var pid uint32
	if e := windows.GetNamedPipeClientProcessId(windows.Handle(fd.Fd()), &pid); e != nil {
		return e
	}
	h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		return e
	}
	defer windows.CloseHandle(h)
	var token windows.Token
	if e = windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token); e != nil {
		return e
	}
	defer token.Close()
	u, e := token.GetTokenUser()
	if e != nil {
		return e
	}
	e = prepareWindows(root, id, u.User.Sid.String(), port)
	if errors.Is(e, errGuardPermission) {
		return nil
	} // The actual launch applies the selected fallback policy.
	return e
}
func prepareWindows(root, id, user string, port int) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errGuardPermission
	}
	s, e := wf.New(nil)
	if e != nil {
		if errors.Is(e, windows.ERROR_ACCESS_DENIED) {
			return errGuardPermission
		}
		return e
	}
	defer s.Close()
	_, _, e = installAccountRules(s, windowsBinding(root, id, user, port), user, port, nil, true)
	if e != nil {
		return e
	}
	return writeAtomic(filepath.Join(root, id, fmt.Sprintf("guard-user-%x.sid", sha256.Sum256([]byte(user)))), []byte(user), 0600)
}
func usePreparedPort(root, id string) bool { return false }

func bindPlatform(root, id string, port int, cmd *exec.Cmd, companions []string, foreground bool) (func(), error) {
	for _, tool := range windowsTools() {
		if strings.EqualFold(tool, cmd.Path) {
			return nil, errors.New("ordinary tool image cannot serve as a protected engine")
		}
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	base := windows.Token(cmd.SysProcAttr.Token)
	if base == 0 {
		if e := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &base); e != nil {
			return nil, e
		}
		defer base.Close()
	}
	u, e := base.GetTokenUser()
	if e != nil {
		return nil, e
	}
	user := u.User.Sid.String()
	setup := prepareWindows(root, id, user, port)
	if setup != nil && !errors.Is(setup, errGuardPermission) {
		return nil, setup
	}
	token, e := restrictNetworkToken(base, markerSID(windowsBinding(root, id, user, port)))
	if e != nil {
		return nil, e
	}
	exe, e := os.Executable()
	if e != nil {
		token.Close()
		return nil, e
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, exe, "egress-guard-probe", strconv.Itoa(port))
	probe.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), HideWindow: true}
	if e = probe.Run(); e != nil {
		token.Close()
		manifest := filepath.Join(root, id, fmt.Sprintf("guard-user-%x.sid", sha256.Sum256([]byte(user))))
		if _, statErr := os.Stat(manifest); errors.Is(setup, errGuardPermission) && os.IsNotExist(statErr) {
			return nil, errGuardPermission
		}
		return nil, fmt.Errorf("live Windows guard check failed: %w", e)
	}
	cmd.SysProcAttr.Token = syscall.Token(token)
	return func() { token.Close() }, nil
}
func ProbeGuard(args []string) error {
	if len(args) != 1 {
		return errors.New("expected gateway port")
	}
	n, e := strconv.Atoi(args[0])
	if e != nil || n < 1 || n > 65535 {
		return errors.New("invalid gateway")
	}
	other := 1
	if other == n {
		other = 2
	}
	for _, host := range []string{"127.0.0.1", "::1"} {
		c, e := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(other)), 250*time.Millisecond)
		if c != nil {
			c.Close()
		}
		if !errors.Is(e, windows.WSAEACCES) {
			return errors.New("direct TCP was not denied by the kernel")
		}
	}
	return nil
}
