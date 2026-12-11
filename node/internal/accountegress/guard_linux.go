//go:build linux && !android

package accountegress

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/rlimit"
	"golang.org/x/sys/unix"
)

//go:generate sh guardbpf/build.sh
//go:embed guardbpf/guard.bpf
var guardObject []byte

type linuxAdmission struct {
	Group  string
	Inode  uint64
	Port   int
	Pins   string
	Policy string `json:"Policy,omitempty"`
}

type linuxImageKey struct {
	Inode    uint64
	Dev, Pad uint32
}

var guardPolicyDigest = sync.OnceValue(func() string {
	sum := sha256.Sum256(guardObject)
	return hex.EncodeToString(sum[:])
})

var ordinaryToolPaths = func() []string {
	paths := []string{"/bin/sh", "/bin/bash", "/bin/zsh", "/usr/bin/fish", "/usr/bin/curl", "/usr/bin/wget", "/usr/bin/git", "/usr/bin/ssh", "/usr/bin/scp", "/usr/bin/rsync", "/usr/bin/make"}
	// NixOS exposes its administrator-selected system tools through this profile.
	for _, path := range paths {
		paths = append(paths, filepath.Join("/run/current-system/sw/bin", filepath.Base(path)))
	}
	return paths
}()

var toolPaths = sync.OnceValue(func() map[string]bool {
	paths := map[string]bool{}
	for _, tool := range ordinaryToolPaths {
		if real, e := filepath.EvalSymlinks(tool); e == nil {
			paths[real] = true
		}
	}
	return paths
})

func isKnownTool(path string) bool { return toolPaths()[path] }

func admissionDir(root string) string     { return filepath.Join("/run/mira-egress", brokerName(root)) }
func bindingState(root, id string) string { return filepath.Join(admissionDir(root), id+".json") }
func readAdmission(root, id string) (linuxAdmission, error) {
	var a linuxAdmission
	raw, e := os.ReadFile(bindingState(root, id))
	if e == nil {
		e = json.Unmarshal(raw, &a)
	}
	return a, e
}

// Older AGY installations used an exec-only shell launcher to pin the runtime.
var agyExecLine = regexp.MustCompile(`^exec "\$\{0%/\*\}/(agy-[0-9]+\.[0-9]+\.[0-9]+)" "\$@"$`)

func isELFFile(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	var header [4]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return false, nil
	}
	return string(header[:]) == "\x7fELF", nil
}

// resolveLinuxEngineImage verifies that path executes a native ELF image
// (directly or via Mira's exec-only pinned AGY wrapper) and returns the real
// ELF image path.
func resolveLinuxEngineImage(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	f, err := os.Open(real)
	if err != nil {
		return "", err
	}
	var header [4]byte
	_, readErr := io.ReadFull(f, header[:])
	if readErr != nil {
		f.Close()
		return "", fmt.Errorf("%w: a native engine image is required", errGuardUnsupported)
	}
	if string(header[:]) == "\x7fELF" {
		f.Close()
		return real, nil
	}
	if string(header[:]) != "#!/b" {
		f.Close()
		return "", fmt.Errorf("%w: a native engine image is required", errGuardUnsupported)
	}
	rest, err := io.ReadAll(io.LimitReader(f, 1024))
	f.Close()
	if err != nil || len(rest) >= 1024 {
		return "", fmt.Errorf("%w: a native engine image is required", errGuardUnsupported)
	}
	lines := strings.Split(strings.TrimSpace(string(header[:])+string(rest)), "\n")
	if len(lines) < 2 || lines[0] != "#!/bin/sh" {
		return "", fmt.Errorf("%w: a native engine image is required", errGuardUnsupported)
	}
	match := agyExecLine.FindStringSubmatch(lines[len(lines)-1])
	if len(match) != 2 {
		return "", fmt.Errorf("%w: a native engine image is required", errGuardUnsupported)
	}
	for _, line := range lines[1 : len(lines)-1] {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") && line != "export AGY_CLI_DISABLE_AUTO_UPDATE=true" && line != "export AGY_CLI_DISABLE_AUTO_UPDATE=1" {
			return "", fmt.Errorf("%w: a native engine image is required", errGuardUnsupported)
		}
	}
	target, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(real), match[1]))
	if err != nil {
		return "", err
	}
	ok, err := isELFFile(target)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%w: a native engine image is required", errGuardUnsupported)
	}
	return target, nil
}

func statLinuxImage(path string) (linuxImageKey, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return linuxImageKey{}, err
	}
	return linuxImageKey{Inode: st.Ino, Dev: unix.Major(st.Dev)<<20 | unix.Minor(st.Dev)}, nil
}

func registerLinuxEngines(pins string, always, rootOnly []string) error {
	pinPath := filepath.Join(pins, "engines")
	if _, err := os.Stat(pinPath); errors.Is(err, os.ErrNotExist) {
		// Keep launching if an older pinned policy has not been refreshed yet.
		return nil
	}
	m, err := ebpf.LoadPinnedMap(pinPath, nil)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOENT) {
		// Keep launching if an older pinned policy has not been refreshed yet.
		return nil
	}
	if err != nil {
		return err
	}
	defer m.Close()
	for _, path := range always {
		if path == "" {
			continue
		}
		key, err := statLinuxImage(path)
		if err != nil {
			return err
		}
		if err := m.Put(key, uint32(1)); err != nil {
			return err
		}
	}
	for _, path := range rootOnly {
		if path == "" {
			continue
		}
		key, err := statLinuxImage(path)
		if err != nil {
			return err
		}
		var existing uint32
		if err := m.Lookup(key, &existing); err == nil && existing == 1 {
			continue
		}
		if err := m.Put(key, uint32(2)); err != nil {
			return err
		}
	}
	return nil
}

func bindPlatform(root, id string, port int, cmd *exec.Cmd, companions []string, foreground bool) (func(), error) {
	raw, err := os.ReadFile(bindingState(root, id))
	var a linuxAdmission
	parsed := err == nil && json.Unmarshal(raw, &a) == nil
	wantPolicy := guardPolicyDigest()
	if os.IsNotExist(err) || (parsed && a.Policy != wantPolicy) {
		if _, e := os.Stat(filepath.Join(admissionDir(root), "managed")); e == nil {
			_ = writeAtomic(filepath.Join(root, "guard-request"), []byte("prepare\n"), 0600)
			wait := 2 * time.Second
			if !os.IsNotExist(err) {
				wait = 500 * time.Millisecond
			}
			until := time.Now().Add(wait)
			for time.Now().Before(until) {
				time.Sleep(50 * time.Millisecond)
				raw, err = os.ReadFile(bindingState(root, id))
				a = linuxAdmission{}
				parsed = err == nil && json.Unmarshal(raw, &a) == nil
				if parsed && a.Policy == wantPolicy {
					break
				}
			}
		}
	}
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("%w: no prepared Linux cgroup for this account", errGuardUnsupported)
	}
	if err != nil {
		return nil, err
	}
	if !parsed || a.Port != port {
		return nil, errors.New("prepared Linux rule does not match the account gateway")
	}
	image, err := resolveLinuxEngineImage(cmd.Path)
	if err != nil {
		return nil, err
	}
	if isKnownTool(image) {
		return nil, errors.New("ordinary tool image cannot serve as a protected engine")
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	realExe := exe
	if resolved, e := filepath.EvalSymlinks(exe); e == nil {
		realExe = resolved
	}
	var companionImages []string
	for _, comp := range companions {
		if comp == "" {
			continue
		}
		resolved, err := resolveLinuxEngineImage(comp)
		if err != nil {
			return nil, err
		}
		if isKnownTool(resolved) {
			return nil, errors.New("ordinary tool image cannot serve as a protected engine")
		}
		companionImages = append(companionImages, resolved)
	}
	var always, rootOnly []string
	if len(companionImages) > 0 {
		always = companionImages
		rootOnly = []string{image, realExe}
	} else if image == realExe {
		rootOnly = []string{realExe}
	} else {
		always = []string{image}
		rootOnly = []string{realExe}
	}
	if err := registerLinuxEngines(a.Pins, always, rootOnly); err != nil {
		return nil, fmt.Errorf("register Linux engine policy: %w", err)
	}
	isProbeCmd := len(cmd.Args) >= 2 && cmd.Args[1] == "egress-guard-probe"
	if !isProbeCmd {
		recorded := always
		if len(recorded) == 0 {
			recorded = []string{image}
		}
		_ = recordAccountEngines(filepath.Join(root, id), recorded...)
	}
	group, err := os.Open(a.Group)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err = unix.Fstat(int(group.Fd()), &st); err != nil || st.Ino != a.Inode {
		group.Close()
		return nil, errors.New("prepared Linux cgroup changed")
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if cmd.SysProcAttr.UseCgroupFD {
		group.Close()
		return nil, errors.New("conflicting launch cgroup")
	}
	// The same clone operation checks the caller's delegation before the engine
	// receives any credentials. Probe actual denial on warm and cold launches.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	probe := func() error {
		check := exec.CommandContext(ctx, exe, "egress-guard-probe", strconv.Itoa(port))
		check.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(group.Fd())}
		return check.Run()
	}
	err = probe()
	if foreground && (errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES)) && enterWSLUserScope(ctx, a.Group) {
		err = probe()
	}
	if err != nil {
		group.Close()
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
			return nil, fmt.Errorf("%w: cgroup admission", errGuardPermission)
		}
		return nil, fmt.Errorf("live Linux guard check failed: %w", err)
	}
	cmd.SysProcAttr.UseCgroupFD = true
	cmd.SysProcAttr.CgroupFD = int(group.Fd())
	return func() { group.Close() }, nil
}

// WSL starts ordinary terminal shells outside the systemd user tree. The user
// manager can place this foreground Mira launcher in its own transient scope.
// The terminal and other children keep their original cgroups and file handles.
func enterWSLUserScope(ctx context.Context, group string) bool {
	current, err := os.ReadFile("/proc/self/cgroup")
	if err != nil || strings.TrimSpace(string(current)) != "0::/non-systemd" {
		return false
	}
	uid := strconv.Itoa(os.Getuid())
	userTree := "/sys/fs/cgroup/user.slice/user-" + uid + ".slice/user@" + uid + ".service"
	parent := filepath.Dir(group)
	if parent != userTree && !strings.HasPrefix(parent, userTree+"/") {
		return false
	}
	pid := strconv.Itoa(os.Getpid())
	unit := "mira-launch-" + pid + ".scope"
	bus := "/usr/bin/busctl"
	if _, err := os.Stat(bus); err != nil {
		bus = "/run/current-system/sw/bin/busctl"
	}
	move := exec.CommandContext(ctx, bus, "--user", "call", "org.freedesktop.systemd1",
		"/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager", "StartTransientUnit",
		"ssa(sv)a(sa(sv))", unit, "fail", "2", "PIDs", "au", "1", pid, "CollectMode", "s", "inactive-or-failed", "0")
	if err := move.Run(); err != nil {
		return false
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		now, err := os.ReadFile("/proc/self/cgroup")
		if err == nil && strings.HasSuffix(strings.TrimSpace(string(now)), "/"+unit) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

// ProbeGuard performs no provider traffic. EPERM must be returned even for a
// loopback TCP destination where no server is required.
func ProbeGuard(args []string) error {
	if len(args) != 1 {
		return errors.New("expected gateway port")
	}
	port, e := strconv.Atoi(args[0])
	if e != nil || port < 1 || port > 65535 {
		return errors.New("invalid gateway")
	}
	testPort := 1
	if port == 1 {
		testPort = 2
	}
	for _, destination := range []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(testPort)), net.JoinHostPort("::1", strconv.Itoa(testPort))} {
		c, e := net.DialTimeout("tcp", destination, 200*time.Millisecond)
		if e == nil {
			c.Close()
		}
		if !errors.Is(e, syscall.EPERM) {
			return errors.New("direct loopback TCP was not denied by the kernel")
		}
	}
	fd, e := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM, 0)
	if e == nil {
		unix.Close(fd)
	}
	if !errors.Is(e, unix.EPERM) {
		return errors.New("socket family guard is not active")
	}
	return nil
}

func provisionLinux(root, id, parent string, uid, gid, port int) error {
	if !strings.HasPrefix(filepath.Clean(parent)+"/", "/sys/fs/cgroup/") {
		return errors.New("parent must be a delegated cgroup")
	}
	var stat unix.Statfs_t
	if e := unix.Statfs("/sys/fs/bpf", &stat); e != nil || stat.Type != unix.BPF_FS_MAGIC {
		return errors.New("bpffs is required at /sys/fs/bpf")
	}
	if e := rlimit.RemoveMemlock(); e != nil {
		return e
	}
	meta := bindingState(root, id)
	if _, e := os.Stat(meta); e == nil {
		return errors.New("account guard is already provisioned")
	}
	group := filepath.Join(parent, brokerName(root)[:24]+"-"+id)
	if e := guardDirectory(group, false); e != nil {
		return e
	}
	pins := filepath.Join("/sys/fs/bpf", brokerName(root), id)
	success := false
	var pinned []string
	defer func() {
		if !success {
			for _, path := range pinned {
				os.Remove(path)
			}
			os.Remove(pins)
			os.Remove(group)
		}
	}()
	if e := guardDirectory(filepath.Dir(pins), true); e != nil {
		return e
	}
	if e := guardDirectory(pins, false); e != nil {
		return e
	}
	s, e := os.Stat(group)
	if e != nil {
		return e
	}
	ino := s.Sys().(*syscall.Stat_t).Ino
	spec, e := ebpf.LoadCollectionSpecFromReader(bytes.NewReader(guardObject))
	if e != nil {
		return e
	}
	coll, e := ebpf.NewCollection(spec)
	if e != nil {
		return fmt.Errorf("load egress guard: %w", e)
	}
	defer coll.Close()
	var network [2]byte
	binary.BigEndian.PutUint16(network[:], uint16(port))
	conf := struct {
		Group          uint64
		Port, Reserved uint32
	}{ino, uint32(binary.NativeEndian.Uint16(network[:])), 0}
	if e = coll.Maps["config"].Put(uint32(0), conf); e != nil {
		return e
	}
	resolv, e := os.ReadFile("/etc/resolv.conf")
	if e != nil {
		return e
	}
	for _, line := range strings.Split(string(resolv), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		ip, e := netip.ParseAddr(fields[1])
		if e != nil {
			continue
		}
		var key struct {
			Address [16]byte
			Family  uint32
		}
		key.Family = 6
		if ip.Is4() {
			key.Family = 4
		}
		copy(key.Address[:], ip.AsSlice())
		if e = coll.Maps["resolvers"].Put(key, uint32(1)); e != nil {
			return e
		}
	}
	for name, prog := range coll.Programs {
		var l link.Link
		if spec.Programs[name].Type == ebpf.LSM {
			l, e = link.AttachLSM(link.LSMOptions{Program: prog})
		} else {
			l, e = link.AttachCgroup(link.CgroupOptions{Path: group, Attach: spec.Programs[name].AttachType, Program: prog})
		}
		if e != nil {
			return fmt.Errorf("attach %s: %w", name, e)
		}
		path := filepath.Join(pins, name)
		e = l.Pin(path)
		l.Close()
		if e != nil {
			return e
		}
		pinned = append(pinned, path)
	}
	for _, name := range []string{"events", "lost", "engines"} {
		path := filepath.Join(pins, name)
		if e = coll.Maps[name].Pin(path); e != nil {
			return e
		}
		pinned = append(pinned, path)
		if e = os.Chown(path, uid, gid); e != nil {
			return e
		}
		if e = os.Chmod(path, 0600); e != nil {
			return e
		}
	}
	for _, path := range []string{filepath.Join(group, "cgroup.procs"), filepath.Join(group, "cgroup.threads")} {
		if e = os.Chown(path, uid, gid); e != nil {
			return e
		}
	}
	if e = os.MkdirAll(filepath.Dir(meta), 0755); e != nil {
		return e
	}
	data, _ := json.Marshal(linuxAdmission{group, ino, port, pins, guardPolicyDigest()})
	if e = writeAtomic(meta, data, 0644); e != nil {
		return e
	}
	success = true
	return nil
}

func usePreparedPort(root, id string) bool {
	_, e := os.Stat(bindingState(root, id))
	return !os.IsNotExist(e)
}
