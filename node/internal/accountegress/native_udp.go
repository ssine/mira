package accountegress

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"
)

// Each UDP association lives only as long as its local TCP control channel.
// The public account endpoint relays TCP; the separate datagram socket listens
// only on loopback and accepts one client address and port per association.
func (g *nativeGateway) serveUDP(parent context.Context, control net.Conn, requested socksAddr) {
	ip, err := netip.ParseAddr(requested.host)
	if err != nil || !(ip.IsLoopback() || ip.IsUnspecified()) {
		_ = socksReply(control, 2, socksAddr{})
		return
	}
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		_ = socksReply(control, 1, socksAddr{})
		return
	}
	defer socket.Close()
	port := uint16(socket.LocalAddr().(*net.UDPAddr).Port)
	if socksReply(control, 0, socksAddr{"127.0.0.1", port}) != nil {
		return
	}
	control.SetDeadline(time.Time{})
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { socket.Close(); control.Close() })
	defer stop()
	// Closing the control connection tears down every forwarding socket.
	go func() { _, _ = io.Copy(io.Discard, control); cancel() }()

	var client netip.AddrPort
	sessions := map[socksAddr]*udpFlow{}
	var mu sync.Mutex
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	buf := make([]byte, 65535)
	for {
		n, src, err := socket.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		if !src.Addr().IsLoopback() || (client.IsValid() && src != client) ||
			requested.port != 0 && src.Port() != requested.port || !ip.IsUnspecified() && src.Addr().Unmap() != ip.Unmap() {
			continue
		}
		if n < 4 || buf[0] != 0 || buf[1] != 0 || buf[2] != 0 {
			continue
		} // fragmented datagrams are unsupported
		r := bytes.NewReader(buf[3:n])
		dst, err := readSocksAddr(r)
		if err != nil || dst.port == 0 || isStoreHost(dst.host) {
			continue
		}
		client = src
		payload := buf[n-r.Len() : n]
		remote := g.useUpstream(dst.host, "udp", dst.port)
		key := dst
		if remote {
			if g.spec.Type != "socks5" {
				continue
			} // HTTP upstreams cannot carry UDP
			key = socksAddr{} // one SOCKS association for all upstream destinations
			payload = buf[:n]
		}
		mu.Lock()
		conn := sessions[key]
		full := len(sessions) >= 32
		mu.Unlock()
		if conn == nil {
			if full {
				continue
			}
			select {
			case g.udpFlows <- struct{}{}:
			default:
				continue
			}
			dialCtx, endDial := context.WithTimeout(ctx, handshakeTimeout)
			conn, err = g.dialUDP(dialCtx, dst, remote)
			endDial()
			if err != nil {
				<-g.udpFlows
				continue
			}
			mu.Lock()
			sessions[key] = conn
			mu.Unlock()
			workers.Go(func() {
				conn.forwardReplies(ctx, socket, src, dst)
				conn.Close()
				mu.Lock()
				delete(sessions, key)
				mu.Unlock()
				<-g.udpFlows
			})
		}
		conn.SetWriteDeadline(time.Now().Add(handshakeTimeout))
		_, _ = conn.Write(payload)
	}
}

// A direct flow carries payloads for one destination. A SOCKS upstream flow
// carries framed datagrams for many destinations over a single association.
type udpFlow struct {
	net.Conn
	control net.Conn
}

func (g *nativeGateway) dialUDP(ctx context.Context, dst socksAddr, remote bool) (*udpFlow, error) {
	var dialer net.Dialer
	if !remote {
		c, err := dialer.DialContext(ctx, "udp", dst.String())
		if err != nil {
			return nil, err
		}
		return &udpFlow{Conn: c}, nil
	}
	control, relay, err := g.socksUpstream(ctx, 3, "0.0.0.0", 0)
	if err != nil {
		return nil, err
	}
	if ip, e := netip.ParseAddr(relay.host); e == nil && ip.IsUnspecified() {
		relay.host = control.RemoteAddr().(*net.TCPAddr).IP.String()
	}
	c, err := dialer.DialContext(ctx, "udp", relay.String())
	if err != nil {
		control.Close()
		return nil, err
	}
	return &udpFlow{Conn: c, control: control}, nil
}
func (f *udpFlow) Close() error {
	if f.control != nil {
		f.control.Close()
	}
	return f.Conn.Close()
}
func (f *udpFlow) forwardReplies(ctx context.Context, socket *net.UDPConn, client netip.AddrPort, dst socksAddr) {
	stop := context.AfterFunc(ctx, func() { f.Close() })
	defer stop()
	var prefix []byte
	if f.control != nil {
		go func() { _, _ = io.Copy(io.Discard, f.control); f.Conn.Close() }()
	} else {
		prefix, _ = dst.appendTo([]byte{0, 0, 0})
	}
	reply := make([]byte, 65535)
	copy(reply, prefix)
	for {
		f.SetReadDeadline(time.Now().Add(time.Minute))
		n, err := f.Read(reply[len(prefix):])
		if err != nil {
			return
		}
		if _, err = socket.WriteToUDPAddrPort(reply[:len(prefix)+n], client); err != nil {
			return
		}
	}
}
