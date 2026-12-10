// This executable runs only in a disposable network namespace. It never calls
// a provider or reads a Mira identity. Both roles deliberately use this binary.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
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
)

const modelIP = "198.51.100.10"
const publicIP = "198.51.100.20"
const localIP = "127.0.0.1"

func serve(host, name string, port int) (net.Listener, error) {
	l, err := net.Listen("tcp4", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				var request [4]byte
				if _, e := io.ReadFull(c, request[:]); e == nil && string(request[:]) == "ping" {
					_, _ = io.WriteString(c, name+"\n")
				}
			}(c)
		}
	}()
	return l, nil
}
func checks(account, role, port string) error {
	for _, dst := range []string{localIP, publicIP, modelIP} {
		want := "direct"
		if dst == modelIP || (role == "engine" && dst == publicIP) {
			want = account
		}
		c, e := net.DialTimeout("tcp4", net.JoinHostPort(dst, port), time.Second)
		if e != nil {
			return e
		}
		_ = c.SetDeadline(time.Now().Add(time.Second))
		_, e = io.WriteString(c, "ping")
		if e != nil {
			c.Close()
			return e
		}
		got, e := bufio.NewReader(c).ReadString('\n')
		c.Close()
		if e != nil || strings.TrimSpace(got) != want {
			return fmt.Errorf("%s %s %s got %q, want %q: %v", account, role, dst, got, want, e)
		}
		fmt.Printf("%s %s %s -> %s  tx=4 rx=%d\n", account, role, dst, want, len(got))
	}
	return nil
}
func client(args []string) error {
	account, role, port := args[0], args[1], args[2]
	if role == "engine" {
		var ready [1]byte
		if _, err := io.ReadFull(os.Stdin, ready[:]); err != nil {
			return err
		}
	}
	if err := checks(account, role, port); err != nil {
		return err
	}
	if role == "engine" {
		child := exec.Command("/proc/self/exe", "client", account, "tool", port)
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		return child.Run()
	}
	return nil
}
func ip32(s string) uint32 {
	b := netip.MustParseAddr(s).As4()
	return binary.NativeEndian.Uint32(b[:])
}

type config struct {
	NSDev, NSIno                                                  uint64
	EngineTGID, ModelIP, PublicIP, LoopbackIP, ProxyPort, Padding uint32
}

func account(ctx context.Context, name, object, port string, gate <-chan struct{}) error {
	dir, err := os.MkdirTemp("/sys/fs/cgroup", "mira-egress-test-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	group, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer group.Close()
	spec, err := ebpf.LoadCollectionSpec(object)
	if err != nil {
		return err
	}
	collection, err := ebpf.NewCollection(spec)
	if err != nil {
		return err
	}
	defer collection.Close()
	hook, err := link.AttachCgroup(link.CgroupOptions{Path: dir, Attach: ebpf.AttachCGroupInet4Connect, Program: collection.Programs["classify"]})
	if err != nil {
		return err
	}
	defer hook.Close()
	proxy, err := serve(localIP, name, 0)
	if err != nil {
		return err
	}
	defer proxy.Close()
	cmd := exec.CommandContext(ctx, "/proc/self/exe", "client", name, "engine", port)
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(group.Fd())}
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer input.Close()
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err = cmd.Start(); err != nil {
		return err
	}
	var networkPort [2]byte
	binary.BigEndian.PutUint16(networkPort[:], uint16(proxy.Addr().(*net.TCPAddr).Port))
	var ns syscall.Stat_t
	if err = syscall.Stat("/proc/self/ns/pid", &ns); err != nil {
		input.Close()
		_ = cmd.Wait()
		return err
	}
	policy := config{uint64(ns.Dev), ns.Ino, uint32(cmd.Process.Pid), ip32(modelIP), ip32(publicIP), ip32(localIP), uint32(binary.NativeEndian.Uint16(networkPort[:])), 0}
	if err = collection.Maps["policy"].Put(uint32(0), policy); err != nil {
		input.Close()
		_ = cmd.Wait()
		return err
	}
	<-gate
	_, err = input.Write([]byte{1})
	input.Close()
	waitErr := cmd.Wait()
	fmt.Print(output.String())
	return errors.Join(err, waitErr)
}
func run(object string) error {
	if err := rlimit.RemoveMemlock(); err != nil {
		return err
	}
	// The test addresses must exist only in the caller's new namespace.
	current, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		return err
	}
	initial, err := os.Stat("/proc/1/ns/net")
	if err != nil || os.SameFile(current, initial) {
		return errors.New("use the isolated network namespace in run-linux.sh")
	}
	direct, err := serve("0.0.0.0", "direct", 0)
	if err != nil {
		return err
	}
	defer direct.Close()
	port := strconv.Itoa(direct.Addr().(*net.TCPAddr).Port)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	gate := make(chan struct{})
	results := make(chan error, 2)
	for _, name := range []string{"account-A", "account-B"} {
		go func() { results <- account(ctx, name, object, port, gate) }()
	}
	close(gate)
	return errors.Join(<-results, <-results)
}
func main() {
	var err error
	switch {
	case len(os.Args) == 3 && os.Args[1] == "delegated-check":
		cmd := exec.Command(os.Args[2], "denied-socket")
		cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: 3}
		err = cmd.Run()
		if err == nil {
			fmt.Println("unprivileged clone into delegated scope passed")
		}
	case len(os.Args) == 2 && os.Args[1] == "denied-socket":
		var fd int
		fd, err = syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
		if err == syscall.EPERM {
			err = nil
		} else {
			if err == nil {
				syscall.Close(fd)
			}
			err = errors.New("expected kernel denial")
		}
	case len(os.Args) == 3 && os.Args[1] == "strict":
		err = strictFixture(os.Args[2])
	case len(os.Args) == 9 && os.Args[1] == "strict-client":
		err = strictClient(os.Args[2:])
	case len(os.Args) == 5 && os.Args[1] == "client":
		err = client(os.Args[2:])
	case len(os.Args) == 2:
		err = run(filepath.Clean(os.Args[1]))
	default:
		err = errors.New("pass the compiled fixture BPF object")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
