package accountegress

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"time"
)

var errSOCKS = errors.New("invalid SOCKS frame")

type socksAddr struct {
	host string
	port uint16
}

func (a socksAddr) String() string { return net.JoinHostPort(a.host, strconv.Itoa(int(a.port))) }

func readSocksAddr(r io.Reader) (socksAddr, error) {
	var kind [1]byte
	if _, err := io.ReadFull(r, kind[:]); err != nil {
		return socksAddr{}, err
	}
	size := 0
	switch kind[0] {
	case 1:
		size = 4
	case 4:
		size = 16
	case 3:
		var n [1]byte
		if _, err := io.ReadFull(r, n[:]); err != nil || n[0] == 0 {
			return socksAddr{}, errSOCKS
		}
		size = int(n[0])
	default:
		return socksAddr{}, errSOCKS
	}
	var buf [257]byte
	if _, err := io.ReadFull(r, buf[:size+2]); err != nil {
		return socksAddr{}, err
	}
	a := socksAddr{port: binary.BigEndian.Uint16(buf[size : size+2])}
	if kind[0] == 3 {
		a.host = string(buf[:size])
	} else {
		a.host = net.IP(buf[:size]).String()
	}
	return a, nil
}
func (a socksAddr) appendTo(b []byte) ([]byte, error) {
	if ip, err := netip.ParseAddr(a.host); err == nil {
		ip = ip.Unmap()
		kind := byte(4)
		if ip.Is4() {
			kind = 1
		}
		b = append(b, kind)
		b = append(b, ip.AsSlice()...)
	} else {
		if a.host == "" || len(a.host) > 255 {
			return nil, errSOCKS
		}
		b = append(b, 3, byte(len(a.host)))
		b = append(b, a.host...)
	}
	return binary.BigEndian.AppendUint16(b, a.port), nil
}

func socksReply(c net.Conn, code byte, bound socksAddr) error {
	if bound.host == "" {
		bound.host = "0.0.0.0"
	}
	frame, err := bound.appendTo([]byte{5, code, 0})
	if err == nil {
		_, err = c.Write(frame)
	}
	return err
}

func (g *nativeGateway) serveSOCKS(ctx context.Context, c *bufferedConn, version byte) {
	if version == 4 {
		g.serveSOCKS4(ctx, c)
		return
	}
	var greeting [2]byte
	if _, err := io.ReadFull(c, greeting[:]); err != nil {
		return
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	if !bytes.Contains(methods, []byte{0}) {
		_, _ = c.Write([]byte{5, 255})
		return
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return
	}
	var head [3]byte
	if _, err := io.ReadFull(c, head[:]); err != nil || head[0] != 5 || head[2] != 0 {
		return
	}
	a, err := readSocksAddr(c)
	if err != nil {
		_ = socksReply(c, 8, socksAddr{})
		return
	}
	switch head[1] {
	case 1:
		peer, err := g.dialTCP(ctx, "tcp", a.String())
		if err != nil {
			_ = socksReply(c, 1, socksAddr{})
			return
		}
		defer peer.Close()
		if socksReply(c, 0, socksAddr{}) == nil {
			c.SetDeadline(time.Time{})
			relayTunnel(ctx, c, c, peer)
		}
	case 3:
		g.serveUDP(ctx, c, a)
	default:
		_ = socksReply(c, 7, socksAddr{})
	}
}

// SOCKS4a extends SOCKS4 CONNECT with a zero-terminated hostname.
func (g *nativeGateway) serveSOCKS4(ctx context.Context, c *bufferedConn) {
	var head [8]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return
	}
	reply := []byte{0, 91, 0, 0, 0, 0, 0, 0}
	if head[1] != 1 {
		_, _ = c.Write(reply)
		return
	}
	user, err := c.reader.ReadSlice(0)
	if err != nil || len(user) > 256 {
		return
	}
	a := socksAddr{host: net.IP(head[4:]).String(), port: binary.BigEndian.Uint16(head[2:4])}
	if head[4] == 0 && head[5] == 0 && head[6] == 0 && head[7] != 0 {
		host, err := c.reader.ReadSlice(0)
		if err != nil || len(host) > 256 || len(host) < 2 {
			return
		}
		a.host = string(host[:len(host)-1])
	}
	peer, err := g.dialTCP(ctx, "tcp", a.String())
	if err != nil {
		_, _ = c.Write(reply)
		return
	}
	defer peer.Close()
	reply[1] = 90
	if _, err = c.Write(reply); err == nil {
		c.SetDeadline(time.Time{})
		relayTunnel(ctx, c, c, peer)
	}
}

// CONNECT and UDP ASSOCIATE share the authenticated upstream negotiation.
func (g *nativeGateway) socksUpstream(ctx context.Context, command byte, host string, port uint16) (net.Conn, socksAddr, error) {
	c, err := g.connectUpstream(ctx)
	if err != nil {
		return nil, socksAddr{}, err
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	method := byte(0)
	if g.spec.Username != "" {
		method = 2
	}
	if _, err = c.Write([]byte{5, 1, method}); err != nil {
		return nil, socksAddr{}, err
	}
	var choice [2]byte
	if _, err = io.ReadFull(c, choice[:]); err != nil || choice != [2]byte{5, method} {
		return nil, socksAddr{}, errSOCKS
	}
	if method == 2 {
		user, pass := g.spec.Username, g.spec.Password
		if len(user) > 255 || len(pass) > 255 {
			return nil, socksAddr{}, errors.New("SOCKS credentials exceed protocol limit")
		}
		frame := append([]byte{1, byte(len(user))}, user...)
		frame = append(frame, byte(len(pass)))
		frame = append(frame, pass...)
		if _, err = c.Write(frame); err != nil {
			return nil, socksAddr{}, err
		}
		if _, err = io.ReadFull(c, choice[:]); err != nil || choice != [2]byte{1, 0} {
			return nil, socksAddr{}, errors.New("SOCKS authentication failed")
		}
	}
	frame, err := (socksAddr{host, port}).appendTo([]byte{5, command, 0})
	if err != nil {
		return nil, socksAddr{}, err
	}
	if _, err = c.Write(frame); err != nil {
		return nil, socksAddr{}, err
	}
	var head [3]byte
	if _, err = io.ReadFull(c, head[:]); err != nil || head != [3]byte{5, 0, 0} {
		return nil, socksAddr{}, errors.New("upstream refused SOCKS request")
	}
	bound, err := readSocksAddr(c)
	if err != nil {
		return nil, socksAddr{}, err
	}
	ok = true
	c.SetDeadline(time.Time{})
	return c, bound, nil
}
