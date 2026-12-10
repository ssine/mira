package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/rlimit"
	"golang.org/x/sys/unix"
)

func strictFixture(object string) error {
	if err := rlimit.RemoveMemlock(); err != nil {
		return err
	}
	netns, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		return err
	}
	pid1, err := os.Stat("/proc/1/ns/net")
	if err != nil || os.SameFile(netns, pid1) {
		return errors.New("isolated network namespace required")
	}
	temp, err := os.MkdirTemp("", "mira-egress-strict-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	images := filepath.Join(temp, "engines")
	if err = os.Mkdir(images, 0700); err != nil {
		return err
	}
	src, err := os.Open("/proc/self/exe")
	if err != nil {
		return err
	}
	defer src.Close()
	ordinary := filepath.Join(temp, "tool")
	dst, err := os.OpenFile(ordinary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if err = errors.Join(err, dst.Close()); err != nil {
		return err
	}
	engine := filepath.Join(images, "agent")
	if err = os.Link(ordinary, engine); err != nil {
		return err
	}
	parent, err := os.Stat(images)
	if err != nil {
		return err
	}
	st := parent.Sys().(*syscall.Stat_t)
	relay, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer relay.Close()
	wire, err := net.Listen("tcp4", publicIP+":0")
	if err != nil {
		return err
	}
	defer wire.Close()
	v6, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		return err
	}
	defer v6.Close()
	ipc, err := net.Listen("unix", filepath.Join(temp, "dns.socket"))
	if err != nil {
		return err
	}
	defer ipc.Close()
	udp, err := net.ListenPacket("udp4", publicIP+":0")
	if err != nil {
		return err
	}
	defer udp.Close()
	parentCG := "/sys/fs/cgroup"
	if os.Getenv("MIRA_FIXTURE_DELEGATED") == "1" {
		b, e := os.ReadFile("/proc/self/cgroup")
		if e != nil {
			return e
		}
		rel, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "0::/")
		if !ok {
			return errors.New("unified cgroup required")
		}
		parentCG = filepath.Join(parentCG, rel)
	}
	cg, err := os.MkdirTemp(parentCG, "mira-strict-fixture-")
	if err != nil {
		return err
	}
	defer os.Remove(cg)
	group, err := os.Open(cg)
	if err != nil {
		return err
	}
	defer group.Close()
	spec, err := ebpf.LoadCollectionSpec(object)
	if err != nil {
		return err
	}
	coll, err := ebpf.NewCollection(spec)
	if err != nil {
		return err
	}
	defer coll.Close()
	var port [2]byte
	binary.BigEndian.PutUint16(port[:], uint16(relay.Addr().(*net.TCPAddr).Port))
	cginfo, err := group.Stat()
	if err != nil {
		return err
	}
	config := struct {
		Inode     uint64
		Dev, Port uint32
		Cgroup    uint64
	}{st.Ino, unix.Major(st.Dev)<<20 | unix.Minor(st.Dev), uint32(binary.NativeEndian.Uint16(port[:])), cginfo.Sys().(*syscall.Stat_t).Ino}
	if err = coll.Maps["policy"].Put(uint32(0), config); err != nil {
		return err
	}
	pinRoot := os.Getenv("MIRA_FIXTURE_BPF_FS")
	if pinRoot == "" {
		return errors.New("private fixture bpffs is required")
	}
	var info unix.Statfs_t
	if err = unix.Statfs(pinRoot, &info); err != nil || info.Type != unix.BPF_FS_MAGIC {
		return errors.New("fixture pins require a bpffs mount")
	}
	pins, err := os.MkdirTemp(pinRoot, "mira-egress-test-")
	if err != nil {
		return err
	}
	defer os.Remove(pins)
	for name, prog := range coll.Programs {
		var l link.Link
		var e error
		if spec.Programs[name].Type == ebpf.LSM {
			l, e = link.AttachLSM(link.LSMOptions{Program: prog})
		} else {
			l, e = link.AttachCgroup(link.CgroupOptions{Path: cg, Attach: spec.Programs[name].AttachType, Program: prog})
		}
		if e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
		if e = l.Pin(filepath.Join(pins, name)); e != nil {
			l.Close()
			return fmt.Errorf("pin %s: %w", name, e)
		}
		defer os.Remove(filepath.Join(pins, name))
		if e = l.Close(); e != nil {
			return e
		}
	}
	coll.Close()
	fmt.Println("all loader handles closed; verified traffic uses kernel-pinned links")
	var credential *syscall.Credential
	if uid := os.Getenv("MIRA_FIXTURE_DROP_UID"); uid != "" {
		uidv, e := strconv.Atoi(uid)
		if e != nil || uidv <= 0 {
			return errors.New("invalid fixture uid")
		}
		gidv, e := strconv.Atoi(os.Getenv("MIRA_FIXTURE_DROP_GID"))
		if e != nil || gidv <= 0 {
			return errors.New("invalid fixture gid")
		}
		for _, p := range []string{temp, images, ordinary} {
			if e = os.Chmod(p, 0755); e != nil {
				return e
			}
		}
		for _, p := range []string{ipc.Addr().String(), cg, filepath.Join(cg, "cgroup.procs")} {
			if e = os.Chown(p, uidv, gidv); e != nil {
				return e
			}
		}
		// An admission helper can pass a directory FD without launching the engine with elevated credentials.
		cmd := exec.Command("/proc/self/exe", "delegated-check", engine)
		cmd.ExtraFiles = []*os.File{group}
		credential = &syscall.Credential{Uid: uint32(uidv), Gid: uint32(gidv)}
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: credential}
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if e = cmd.Run(); e != nil {
			return e
		}
	}
	for _, phase := range []string{"online", "outage"} {
		if phase == "outage" {
			relay.Close()
		}
		cmd := exec.Command(engine, "strict-client", phase, ordinary, relay.Addr().String(), wire.Addr().String(), v6.Addr().String(), ipc.Addr().String(), udp.LocalAddr().String())
		cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(group.Fd()), Credential: credential}
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}
		// A single datagram comes from the unaffected ordinary tool in each phase.
		var packet [8]byte
		udp.SetReadDeadline(time.Now().Add(time.Second))
		n, _, e := udp.ReadFrom(packet[:])
		if e != nil || string(packet[:n]) != "tool" {
			return fmt.Errorf("UDP receiver: %q %v", packet[:n], e)
		}
		udp.SetReadDeadline(time.Now().Add(120 * time.Millisecond))
		if _, _, e = udp.ReadFrom(packet[:]); e == nil {
			return errors.New("unexpected extra UDP delivery")
		}
	}
	if stage := os.Getenv("MIRA_FIXTURE_NATIVE"); stage != "" {
		return runNativeImages(stage, images, group, relay.Addr().String())
	}
	return nil
}

func runNativeImages(stage, images string, group *os.File, gateway string) error {
	for _, name := range []string{"claude", "codex", "agy"} {
		if err := os.Link(filepath.Join(stage, name), filepath.Join(images, name)); err != nil {
			return err
		}
	}
	uid, err := strconv.Atoi(os.Getenv("MIRA_FIXTURE_DROP_UID"))
	if err != nil || uid <= 0 {
		return errors.New("native fixtures require an ordinary user")
	}
	gid, err := strconv.Atoi(os.Getenv("MIRA_FIXTURE_DROP_GID"))
	if err != nil || gid <= 0 {
		return errors.New("native fixtures require an ordinary group")
	}
	cmd := exec.Command("/usr/bin/python3", "native_linux.py", images, gateway)
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(group.Fd()), Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}
func strictClient(args []string) error {
	phase, tool := args[0], args[1]
	isEngine := phase != "tool"
	wantRelay := phase == "online" || phase == "tool" && os.Getenv("MIRA_FIXTURE_OUTAGE") == ""
	for _, tc := range []struct {
		network, dest string
		want          bool
	}{
		{"tcp4", args[2], wantRelay}, {"tcp4", args[3], !isEngine}, {"tcp6", args[4], !isEngine}, {"unix", args[5], !isEngine},
	} {
		conn, err := net.DialTimeout(tc.network, tc.dest, 500*time.Millisecond)
		if err == nil {
			conn.Close()
		}
		if (err == nil) != tc.want {
			return fmt.Errorf("%s %s %s: got %v expected allowed=%v", phase, tc.network, tc.dest, err, tc.want)
		}
	}
	if isEngine {
		for _, domain := range []int{unix.AF_PACKET, unix.AF_VSOCK} {
			fd, e := unix.Socket(domain, unix.SOCK_STREAM, 0)
			if e == nil {
				unix.Close(fd)
			}
			if e != unix.EPERM {
				return fmt.Errorf("socket family %d was not refused by the guard: %v", domain, e)
			}
		}
	}
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err == nil {
		addr, e := net.ResolveUDPAddr("udp4", args[6])
		if e != nil {
			return e
		}
		_, err = conn.WriteTo([]byte(phase), addr)
		conn.Close()
	}
	if err != nil && !isEngine {
		return err
	}
	fmt.Println("verified", phase, "gateway, IPv4, IPv6, resolver IPC and UDP; UDP syscall error="+strconv.FormatBool(err != nil))
	if !isEngine {
		return nil
	}
	cmd := exec.Command(tool, append([]string{"strict-client", "tool", tool}, args[2:]...)...)
	cmd.Env = os.Environ()
	if phase == "outage" {
		cmd.Env = append(cmd.Env, "MIRA_FIXTURE_OUTAGE=1")
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}
