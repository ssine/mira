//go:build linux && !android

package accountegress

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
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
	Group string
	Inode uint64
	Port  int
	Pins  string
}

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
var agyExecLine = regexp.MustCompile(`^exec "\$\{0%/\*\}/agy-[0-9]+\.[0-9]+\.[0-9]+" "\$@"$`)

func nativeOrPinnedAGY(f *os.File) bool {
	var header [4]byte
	if _, e := io.ReadFull(f, header[:]); e != nil {
		return false
	}
	if string(header[:]) == "\x7fELF" {
		return true
	}
	if string(header[:]) != "#!/b" {
		return false
	}
	rest, e := io.ReadAll(io.LimitReader(f, 1024))
	if e != nil || len(rest) >= 1024 {
		return false
	}
	lines := strings.Split(strings.TrimSpace(string(header[:])+string(rest)), "\n")
	if len(lines) < 2 || lines[0] != "#!/bin/sh" || !agyExecLine.MatchString(lines[len(lines)-1]) {
		return false
	}
	for _, line := range lines[1 : len(lines)-1] {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") && line != "export AGY_CLI_DISABLE_AUTO_UPDATE=true" && line != "export AGY_CLI_DISABLE_AUTO_UPDATE=1" {
			return false
		}
	}
	return true
}

func bindPlatform(root, id string, port int, cmd *exec.Cmd, companions []string, foreground bool) (func(), error) {
	raw, err := os.ReadFile(bindingState(root, id))
	if os.IsNotExist(err) {
		if _, e := os.Stat(filepath.Join(admissionDir(root), "managed")); e == nil {
			_ = writeAtomic(filepath.Join(root, "guard-request"), []byte("prepare\n"), 0600)
			until := time.Now().Add(2 * time.Second)
			for os.IsNotExist(err) && time.Now().Before(until) {
				time.Sleep(50 * time.Millisecond)
				raw, err = os.ReadFile(bindingState(root, id))
			}
		}
	}
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("%w: no prepared Linux cgroup for this account", errGuardUnsupported)
	}
	if err != nil {
		return nil, err
	}
	var a linuxAdmission
	if json.Unmarshal(raw, &a) != nil || a.Port != port {
		return nil, errors.New("prepared Linux rule does not match the account gateway")
	}
	image, err := filepath.EvalSymlinks(cmd.Path)
	if err != nil {
		return nil, err
	}
	if isKnownTool(image) {
		return nil, errors.New("ordinary tool image cannot serve as a protected engine")
	}
	f, err := os.Open(image)
	if err != nil {
		return nil, err
	}
	valid := nativeOrPinnedAGY(f)
	f.Close()
	if !valid {
		return nil, fmt.Errorf("%w: a native engine image is required", errGuardUnsupported)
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
	exe, err := os.Executable()
	if err != nil {
		group.Close()
		return nil, err
	}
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
	// Interpret only known command entry points as ordinary tools. Interpreters
	// such as node may themselves host provider code and stay protected.
	for _, path := range ordinaryToolPaths {
		var st unix.Stat_t
		if unix.Stat(path, &st) != nil {
			continue
		}
		k := struct {
			Inode    uint64
			Dev, Pad uint32
		}{st.Ino, unix.Major(st.Dev)<<20 | unix.Minor(st.Dev), 0}
		if e = coll.Maps["images"].Put(k, uint32(1)); e != nil {
			return e
		}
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
	for _, name := range []string{"events", "lost"} {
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
	data, _ := json.Marshal(linuxAdmission{group, ino, port, pins})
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
