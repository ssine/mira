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
	h := sha256.Sum256([]byte("mira-account-guard-v3/" + strings.ToLower(value)))
	return windows.GUID{Data1: binary.BigEndian.Uint32(h[0:4]), Data2: binary.BigEndian.Uint16(h[4:6]), Data3: binary.BigEndian.Uint16(h[6:8]), Data4: [8]byte(h[8:16])}
}
func legacyV2GuardID(value string) windows.GUID {
	h := sha256.Sum256([]byte("mira-account-guard-v2/" + strings.ToLower(value)))
	return windows.GUID{Data1: binary.BigEndian.Uint32(h[0:4]), Data2: binary.BigEndian.Uint16(h[4:6]), Data3: binary.BigEndian.Uint16(h[6:8]), Data4: [8]byte(h[8:16])}
}
func windowsBinding(root, id, user string, port int) string {
	return fmt.Sprintf("%s/%s/%s/%d", brokerName(root), id, user, port)
}
func markerSID(binding string) string {
	h := sha256.Sum256([]byte("Mira restricted egress SID v3/" + binding))
	return fmt.Sprintf("S-1-5-21-%d-%d-%d-%d", binary.BigEndian.Uint32(h[:4]), binary.BigEndian.Uint32(h[4:8]), binary.BigEndian.Uint32(h[8:12]), binary.BigEndian.Uint32(h[12:16]))
}
func probeMarkerSID(binding string) string {
	h := sha256.Sum256([]byte("Mira restricted egress probe SID v3/" + binding))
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

func isOrdinaryWindowsTool(path string) bool {
	clean := filepath.Clean(path)
	for _, tool := range windowsTools() {
		if strings.EqualFold(clean, filepath.Clean(tool)) {
			return true
		}
	}
	return false
}

func validateWindowsExecutable(path string, allowTools bool) (string, error) {
	if path == "" {
		return "", errors.New("empty executable path")
	}
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) || strings.HasPrefix(clean, `\\`) {
		return "", errors.New("executable path must be a local absolute path")
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && filepath.IsAbs(resolved) && !strings.HasPrefix(resolved, `\\`) {
		clean = filepath.Clean(resolved)
	}
	info, err := os.Stat(clean)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("executable path is not a regular file")
	}
	if !allowTools && isOrdinaryWindowsTool(clean) {
		return "", errors.New("ordinary tool image cannot serve as a protected engine")
	}
	return clean, nil
}

func cleanupLegacyV2Rules(s *wf.Session, binding string) {
	sub := wf.SublayerID(legacyV2GuardID(binding))
	rules, err := s.Rules()
	if err == nil {
		for _, r := range rules {
			if r.Sublayer == sub {
				_ = s.DeleteRule(r.ID)
			}
		}
	}
	_ = s.DeleteSublayer(sub)
}

// Each account owns a sublayer. Only the bound engine executable(s) carrying
// markerSID (and the guard probe executable carrying probeMarkerSID) are
// blocked from direct connections; all other child tool processes run freely.
func installAccountRules(s *wf.Session, binding, user string, port int, scope [](*wf.Match), persistent bool) (wf.SublayerID, []wf.RuleID, error) {
	return installAccountEngineRules(s, binding, user, port, scope, nil, "", persistent)
}

func installAccountEngineRules(s *wf.Session, binding, user string, port int, scope [](*wf.Match), engines []string, probeExe string, persistent bool) (wf.SublayerID, []wf.RuleID, error) {
	sub := wf.SublayerID(winGuardID(binding))
	unmarked, e := windows.SecurityDescriptorFromString("O:SYG:SYD:(D;;CC;;;" + markerSID(binding) + ")(D;;CC;;;" + probeMarkerSID(binding) + ")(A;;CC;;;" + user + ")")
	if e != nil {
		return sub, nil, e
	}
	notProbe, e := windows.SecurityDescriptorFromString("O:SYG:SYD:(D;;CC;;;" + probeMarkerSID(binding) + ")(A;;CC;;;" + user + ")")
	if e != nil {
		return sub, nil, e
	}
	notEngine, e := windows.SecurityDescriptorFromString("O:SYG:SYD:(D;;CC;;;" + markerSID(binding) + ")(A;;CC;;;" + user + ")")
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
		if layer == wf.LayerALEAuthConnectV4 {
			if e = add("bound gateway", layer, 80, wf.ActionPermit, equal(wf.FieldIPRemoteAddress, netip.MustParseAddr("127.0.0.1")), equal(wf.FieldIPRemotePort, uint16(port)), equal(wf.FieldIPProtocol, uint8(6))); e != nil {
				return sub, ids, e
			}
		}
		if len(scope) > 0 {
			if e = add("deny direct", layer, 10, wf.ActionBlock, equal(wf.FieldALEUserID, notProbe)); e != nil {
				return sub, ids, e
			}
		} else {
			for _, enginePath := range engines {
				app, err := wf.AppID(enginePath)
				if err != nil {
					return sub, ids, err
				}
				tag := fmt.Sprintf("deny engine %x", winGuardID(enginePath).Data1)
				if e = add(tag, layer, 10, wf.ActionBlock, equal(wf.FieldALEUserID, notProbe), equal(wf.FieldALEAppID, app)); e != nil {
					return sub, ids, e
				}
			}
		}
		if probeExe != "" {
			app, err := wf.AppID(probeExe)
			if err != nil {
				return sub, ids, err
			}
			tag := fmt.Sprintf("deny probe %x", winGuardID(probeExe).Data1)
			if e = add(tag, layer, 10, wf.ActionBlock, equal(wf.FieldALEUserID, notEngine), equal(wf.FieldALEAppID, app)); e != nil {
				return sub, ids, e
			}
		}
	}
	return sub, ids, nil
}
func prepareBrokerGuard(c net.Conn, root, id string, port int, engines []string, probeExe string) error {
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
	if probeExe == "" {
		var name [32768]uint16
		length := uint32(len(name))
		if windows.QueryFullProcessImageName(h, 0, &name[0], &length) == nil {
			probeExe = windows.UTF16ToString(name[:length])
		}
	}
	var validEngines []string
	for _, engine := range engines {
		clean, err := validateWindowsExecutable(engine, false)
		if err != nil {
			return err
		}
		validEngines = append(validEngines, clean)
	}
	validProbe := ""
	if probeExe != "" {
		clean, err := validateWindowsExecutable(probeExe, true)
		if err != nil {
			return err
		}
		validProbe = clean
	}
	e = prepareWindows(root, id, u.User.Sid.String(), port, validEngines, validProbe)
	if errors.Is(e, errGuardPermission) {
		return nil
	} // The actual launch applies the selected fallback policy.
	return e
}
func prepareWindows(root, id, user string, port int, engines []string, probeExe string) error {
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
	binding := windowsBinding(root, id, user, port)
	cleanupLegacyV2Rules(s, binding)
	_, _, e = installAccountEngineRules(s, binding, user, port, nil, engines, probeExe, true)
	if e != nil {
		return e
	}
	if len(engines) > 0 {
		_ = recordAccountEngines(filepath.Join(root, id), engines...)
	}
	return writeAtomic(filepath.Join(root, id, fmt.Sprintf("guard-user-%x.sid", sha256.Sum256([]byte(user)))), []byte(user), 0600)
}
func usePreparedPort(root, id string) bool { return false }

func bindPlatform(root, id string, port int, cmd *exec.Cmd, companions []string, foreground bool) (func(), error) {
	resolvedCmd := cmd.Path
	if !filepath.IsAbs(resolvedCmd) {
		if found, err := exec.LookPath(resolvedCmd); err == nil {
			resolvedCmd = found
		}
	}
	cmdImage, err := validateWindowsExecutable(resolvedCmd, false)
	if err != nil {
		return nil, err
	}
	exe, e := os.Executable()
	if e != nil {
		return nil, e
	}
	probeExe, err := validateWindowsExecutable(exe, true)
	if err != nil {
		return nil, err
	}
	var companionImages []string
	for _, comp := range companions {
		if comp == "" {
			continue
		}
		resolvedComp := comp
		if !filepath.IsAbs(resolvedComp) {
			if found, err := exec.LookPath(resolvedComp); err == nil {
				resolvedComp = found
			}
		}
		clean, err := validateWindowsExecutable(resolvedComp, false)
		if err != nil {
			return nil, err
		}
		companionImages = append(companionImages, clean)
	}
	isProbeCmd := len(cmd.Args) >= 2 && cmd.Args[1] == "egress-guard-probe"
	var targets []string
	if !isProbeCmd {
		if len(companionImages) > 0 {
			targets = companionImages
		} else {
			targets = []string{cmdImage}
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
	binding := windowsBinding(root, id, user, port)
	setup := prepareWindows(root, id, user, port, targets, probeExe)
	if errors.Is(setup, errGuardPermission) {
		if regErr := registerBrokerEngines(root, id, targets, probeExe); regErr == nil {
			setup = nil
		} else if !brokerAbsent(regErr) {
			setup = regErr
		}
	}
	if setup != nil && !errors.Is(setup, errGuardPermission) {
		return nil, setup
	}
	if len(targets) > 0 {
		_ = recordAccountEngines(filepath.Join(root, id), targets...)
	}
	probeToken, e := restrictNetworkToken(base, probeMarkerSID(binding))
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, exe, "egress-guard-probe", strconv.Itoa(port))
	probe.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(probeToken), HideWindow: true}
	if e = probe.Run(); e != nil {
		probeToken.Close()
		manifest := filepath.Join(root, id, fmt.Sprintf("guard-user-%x.sid", sha256.Sum256([]byte(user))))
		if _, statErr := os.Stat(manifest); errors.Is(setup, errGuardPermission) && os.IsNotExist(statErr) {
			return nil, errGuardPermission
		}
		return nil, fmt.Errorf("live Windows guard check failed: %w", e)
	}
	if isProbeCmd {
		cmd.SysProcAttr.Token = syscall.Token(probeToken)
		return func() { probeToken.Close() }, nil
	}
	probeToken.Close()
	token, e := restrictNetworkToken(base, markerSID(binding))
	if e != nil {
		return nil, e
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
