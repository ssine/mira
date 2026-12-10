// The controller uses only local TCP and UDP listeners and a private copy of
// this fixture. No filter is installed for a production executable.
package main

import (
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
	"time"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
)

func runFixture() error {
	if suffix := os.Getenv("MIRA_FIXTURE_DNS"); suffix != "" {
		ln, e := net.ListenPacket("udp4", "127.0.0.202:53")
		if e != nil {
			return e
		}
		defer ln.Close()
		go func() {
			buf := make([]byte, 2048)
			for {
				n, from, e := ln.ReadFrom(buf)
				if e != nil {
					return
				}
				if n < 20 {
					continue
				}
				end := 12
				for end < n && buf[end] != 0 {
					end += 1 + int(buf[end])
				}
				if end+5 > n {
					continue
				}
				query := buf[:end+5]
				if !strings.Contains(string(query), suffix) {
					continue
				}
				for _, phase := range []string{"control", "protected", "outage", "appcontainer", "networkcaps", "lpac"} {
					if strings.Contains(string(query), phase) {
						fmt.Println("loopback DNS fixture received query from", phase)
						break
					}
				}
				reply := append([]byte(nil), query...)
				binary.BigEndian.PutUint16(reply[2:4], 0x8180)
				binary.BigEndian.PutUint16(reply[6:8], 1)
				binary.BigEndian.PutUint32(reply[8:12], 0)
				reply = append(reply, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 1, 0, 4, 192, 0, 2, 123)
				ln.WriteTo(reply, from)
			}
		}()
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	target := filepath.Join(filepath.Dir(path), "fixture-engine.exe")
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	defer os.Remove(target)
	_, err = io.Copy(out, f)
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	relay, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer relay.Close()
	direct, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer direct.Close()
	ipv6, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		return err
	}
	defer ipv6.Close()
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer udp.Close()
	run := func(image, phase string) error {
		cmd := exec.Command(image, "client", phase, relay.Addr().String(), direct.Addr().String(), ipv6.Addr().String(), udp.LocalAddr().String())
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}
		udp.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		var b [16]byte
		_, _, err := udp.ReadFrom(b[:])
		if (err == nil) != (phase == "control") {
			return fmt.Errorf("unexpected UDP delivery in %s: %v", phase, err)
		}
		return nil
	}
	if err = run(target, "control"); err != nil {
		return err
	}
	app, err := wf.AppID(target)
	if err != nil {
		return err
	}
	session, err := wf.New(nil)
	if err != nil {
		return err
	}
	defer session.Close()
	key, err := windows.GenerateGUID()
	if err != nil {
		return err
	}
	sub := wf.SublayerID(key)
	start := time.Now()
	if err = session.AddSublayer(&wf.Sublayer{ID: sub, Name: "Mira isolated probe", Weight: 0x8000}); err != nil {
		return err
	}
	var rules []wf.RuleID
	defer func() {
		s, e := wf.New(nil)
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			return
		}
		defer s.Close()
		for _, id := range rules {
			if e = s.DeleteRule(id); e != nil {
				fmt.Fprintln(os.Stderr, e)
			}
		}
		if e = s.DeleteSublayer(sub); e != nil {
			fmt.Fprintln(os.Stderr, e)
		}
	}()
	add := func(layer wf.LayerID, extra ...*wf.Match) error {
		id, e := windows.GenerateGUID()
		if e != nil {
			return e
		}
		r := wf.Rule{ID: wf.RuleID(id), Name: "Mira isolated engine probe", Layer: layer, Sublayer: sub, Conditions: append([]*wf.Match{{Field: wf.FieldALEAppID, Op: wf.MatchTypeEqual, Value: app}}, extra...), Action: wf.ActionBlock, HardAction: true}
		if e := session.AddRule(&r); e != nil {
			return e
		}
		rules = append(rules, r.ID)
		return nil
	}
	for _, m := range []*wf.Match{
		{Field: wf.FieldIPRemoteAddress, Op: wf.MatchTypeNotEqual, Value: netip.MustParseAddr("127.0.0.1")},
		{Field: wf.FieldIPRemotePort, Op: wf.MatchTypeNotEqual, Value: uint16(relay.Addr().(*net.TCPAddr).Port)},
		{Field: wf.FieldIPProtocol, Op: wf.MatchTypeNotEqual, Value: uint8(6)},
	} {
		if err = add(wf.LayerALEAuthConnectV4, m); err != nil {
			return err
		}
	}
	if err = add(wf.LayerALEAuthConnectV6); err != nil {
		return err
	}
	if err = session.Close(); err != nil {
		return err
	}
	fmt.Printf("policy ready after %s; controller WFP handle closed\n", time.Since(start))
	if os.Getenv("MIRA_FIXTURE_DNS") != "" {
		if peer := os.Getenv("MIRA_FIXTURE_PEER"); peer != "" {
			if _, err := netip.ParseAddrPort(peer); err != nil {
				return errors.New("the optional peer must be a numeric IP:port")
			}
			c, e := net.DialTimeout("tcp", peer, 2*time.Second)
			if e != nil {
				return errors.New("the ordinary Windows control could not reach the selected peer")
			}
			c.Close()
			fmt.Println("ordinary Windows control reached the selected peer")
		}
		for _, mode := range []string{"appcontainer", "networkcaps", "lpac"} {
			if e := containerDNSFixture(target, mode, relay.Addr().String(), direct.Addr().String()); e != nil {
				return fmt.Errorf("AppContainer fixture: %w", e)
			}
		}
	}
	if err = run(target, "protected"); err != nil {
		return err
	}
	if err = run(path, "control"); err != nil {
		return err
	}
	if err = relay.Close(); err != nil {
		return err
	}
	return run(target, "outage")
}

func client(args []string) error {
	phase := args[0]
	if suffix := os.Getenv("MIRA_FIXTURE_DNS"); suffix != "" {
		name := fmt.Sprintf("%s-%d.%s.test.", phase, time.Now().UnixNano(), suffix)
		addrs, e := net.DefaultResolver.LookupIP(context.Background(), "ip4", name)
		ok := e == nil && len(addrs) > 0 && addrs[0].String() == "192.0.2.123"
		fmt.Println("DNS application resolved in", phase, ok)
		if phase == "control" && !ok {
			return fmt.Errorf("DNS control: %v", e)
		}
	}
	for i, dst := range args[1:4] {
		c, e := net.DialTimeout("tcp", dst, time.Second)
		if c != nil {
			c.Close()
		}
		want := phase == "control" || (phase == "protected" && i == 0)
		if (e == nil) != want {
			return fmt.Errorf("phase %s connection %d: %v", phase, i, e)
		}
	}
	c, e := net.ListenPacket("udp4", "127.0.0.1:0")
	if e != nil {
		return e
	}
	defer c.Close()
	dst, e := net.ResolveUDPAddr("udp4", args[4])
	if e != nil {
		return e
	}
	_, e = c.WriteTo([]byte{1}, dst)
	if phase == "control" && e != nil {
		return e
	}
	fmt.Println("verified TCP", phase, "UDP send error="+strconv.FormatBool(e != nil))
	return nil
}
func main() {
	var e error
	if len(os.Args) == 3 && os.Args[1] == "child-direct" {
		c, e := net.DialTimeout("tcp4", os.Args[2], time.Second)
		if e != nil {
			os.Exit(7)
		}
		c.Close()
		return
	}
	if len(os.Args) == 5 && os.Args[1] == "dns-only" {
		var code uint32 = 1
		c, e := net.DialTimeout("tcp4", os.Args[3], time.Second)
		if e == nil {
			c.Close()
			code |= 4
		}
		helper := filepath.Join(filepath.Dir(os.Args[0]), "controller.exe")
		code |= probeContainerChild(helper, os.Args[4])
		if peer := os.Getenv("MIRA_FIXTURE_PEER"); peer != "" {
			if probeContainerChild(helper, peer)&16 != 0 {
				code |= 32
			}
			if c, err := net.DialTimeout("tcp", peer, time.Second); err == nil {
				c.Close()
				code |= 64
			}
		}
		name := fmt.Sprintf("%s-%d.%s.test.", os.Args[2], time.Now().UnixNano(), os.Getenv("MIRA_FIXTURE_DNS"))
		r, e := net.DefaultResolver.LookupIP(context.Background(), "ip4", name)
		if e == nil && len(r) > 0 && r[0].String() == "192.0.2.123" {
			code |= 2
		}
		os.Exit(int(code))
	}
	if len(os.Args) == 7 && os.Args[1] == "client" {
		e = client(os.Args[2:])
	} else if len(os.Args) == 1 {
		e = runFixture()
	} else {
		e = errors.New("invalid fixture arguments")
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
