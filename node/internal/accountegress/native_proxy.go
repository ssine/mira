// The native gateway implements the mixed loopback listeners used by the
// account relays. A nil profile is the engine listener, which always goes
// through the configured upstream except for the private ThreadStore origin.
package accountegress

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const handshakeTimeout = 10 * time.Second

type nativeGateway struct {
	spec      Spec
	profile   *routeProfile
	storePort int
	udpFlows  chan struct{}
}

func (g *nativeGateway) useUpstream(host, network string, port uint16) bool {
	if g.profile == nil || network == "udp" && port == 123 {
		return true
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if slices.Contains(g.profile.exactDomains, host) {
		return true
	}
	for _, d := range g.profile.domainSuffixes {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	for _, d := range g.profile.domainKeywords {
		if strings.Contains(host, d) {
			return true
		}
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		for _, cidr := range g.profile.ipCIDRs {
			if netip.MustParsePrefix(cidr).Contains(ip.Unmap()) {
				return true
			}
		}
	}
	return false
}

func isStoreHost(host string) bool {
	return strings.EqualFold(strings.TrimSuffix(host, "."), storeHost)
}

func (g *nativeGateway) dialTCP(ctx context.Context, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 || host == "" {
		return nil, errors.New("invalid proxy destination")
	}
	var dialer net.Dialer
	if isStoreHost(host) {
		if port != 80 {
			return nil, errors.New("invalid ThreadStore destination")
		}
		return dialer.DialContext(ctx, "tcp4", localAddress(g.storePort))
	}
	if !g.useUpstream(host, "tcp", uint16(port)) {
		return dialer.DialContext(ctx, network, address)
	}
	if g.spec.Type == "socks5" {
		c, _, err := g.socksUpstream(ctx, 1, host, uint16(port))
		return c, err
	}
	c, err := g.connectUpstream(ctx)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	req := &http.Request{Method: "CONNECT", URL: &url.URL{Opaque: address}, Host: address, Header: make(http.Header)}
	if g.spec.Username != "" {
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(g.spec.Username+":"+g.spec.Password)))
	}
	if err = req.Write(c); err != nil {
		c.Close()
		return nil, err
	}
	// Keep tunnel bytes that arrive together with the CONNECT response.
	limited := &io.LimitedReader{R: c, N: 64 << 10}
	reader := bufio.NewReader(limited)
	res, err := http.ReadResponse(reader, req)
	if err != nil || res.StatusCode/100 != 2 || limited.N == 0 {
		c.Close()
		return nil, errors.New("upstream refused HTTP CONNECT")
	}
	limited.N = 1<<63 - 1
	c.SetDeadline(time.Time{})
	return &bufferedConn{Conn: c, reader: reader}, nil
}

func (g *nativeGateway) connectUpstream(ctx context.Context) (net.Conn, error) {
	var dialer net.Dialer
	c, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(strings.Trim(g.spec.Server, "[]"), strconv.Itoa(g.spec.Port)))
	if err == nil {
		c.SetDeadline(time.Now().Add(handshakeTimeout))
	}
	return c, err
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
func (c *bufferedConn) CloseWrite() error {
	return c.Conn.(interface{ CloseWrite() error }).CloseWrite()
}

type httpConns struct {
	net.Listener
	ready chan net.Conn
	ctx   context.Context
}

func (l *httpConns) Accept() (net.Conn, error) {
	select {
	case c := <-l.ready:
		return c, nil
	case <-l.ctx.Done():
		return nil, net.ErrClosed
	}
}

type gatewayConn struct {
	*net.TCPConn
	release func()
	once    sync.Once
}

func (c *gatewayConn) Close() error {
	err := c.TCPConn.Close()
	c.once.Do(c.release)
	return err
}

func (g *nativeGateway) serve(parent context.Context, ln net.Listener) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()

	// HTTP tunnels must not be pooled across independent account clients.
	transport := &http.Transport{
		DialContext: g.dialTCP, DisableCompression: true, DisableKeepAlives: true,
		TLSHandshakeTimeout: handshakeTimeout, ExpectContinueTimeout: time.Second,
		MaxResponseHeaderBytes: 1 << 20,
	}
	defer transport.CloseIdleConnections()
	logger := log.New(io.Discard, "", 0)
	forward := &httputil.ReverseProxy{Transport: transport, ErrorLog: logger, Rewrite: func(r *httputil.ProxyRequest) {
		r.Out.Host = r.In.Host
		r.Out.URL.RawQuery = r.In.URL.RawQuery
		r.Out.Header.Del("Proxy-Authorization")
	}}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "CONNECT" {
			g.httpTunnel(w, r)
			return
		}
		if r.URL.Host == "" || (r.URL.Scheme != "http" && r.URL.Scheme != "https") || r.URL.User != nil {
			http.Error(w, "absolute HTTP URL required", http.StatusBadRequest)
			return
		}
		forward.ServeHTTP(w, r)
	}), ErrorLog: logger, BaseContext: func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: handshakeTimeout, IdleTimeout: time.Minute, MaxHeaderBytes: 64 << 10, DisableGeneralOptionsHandler: true}

	incoming := &httpConns{Listener: ln, ready: make(chan net.Conn), ctx: ctx}
	serverDone := make(chan struct{})
	go func() { defer close(serverDone); _ = server.Serve(incoming) }()

	slots := make(chan struct{}, 256)
	var conns, handshakes sync.WaitGroup
	for {
		raw, err := ln.Accept()
		if err != nil {
			break
		}
		select {
		case slots <- struct{}{}:
		default:
			raw.Close()
			continue
		}
		conns.Add(1)
		c := &gatewayConn{TCPConn: raw.(*net.TCPConn), release: func() { <-slots; conns.Done() }}
		handshakes.Go(func() {
			stop := context.AfterFunc(ctx, func() { c.Close() })
			defer stop()
			c.SetReadDeadline(time.Now().Add(handshakeTimeout))
			r := bufio.NewReader(c)
			first, err := r.Peek(1)
			if err != nil {
				c.Close()
				return
			}
			client := &bufferedConn{Conn: c, reader: r}
			if first[0] == 5 || first[0] == 4 {
				defer c.Close()
				g.serveSOCKS(ctx, client, first[0])
				return
			}
			select {
			case incoming.ready <- client:
			case <-ctx.Done():
				c.Close()
			}
		})
	}
	cancel()
	_ = server.Close()
	<-serverDone
	conns.Wait()
	handshakes.Wait()
}

func (g *nativeGateway) httpTunnel(w http.ResponseWriter, req *http.Request) {
	remote, err := g.dialTCP(req.Context(), "tcp", req.Host)
	if err != nil {
		http.Error(w, "proxy connection failed", http.StatusBadGateway)
		return
	}
	defer remote.Close()
	c, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer c.Close()
	if _, err = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	c.SetDeadline(time.Time{})
	relayTunnel(req.Context(), c, rw.Reader, remote)
}

func relayTunnel(ctx context.Context, client net.Conn, input io.Reader, remote net.Conn) {
	stop := context.AfterFunc(ctx, func() { client.Close(); remote.Close() })
	defer stop()
	uploaded := make(chan struct{})
	go func() {
		defer close(uploaded)
		_, err := io.Copy(remote, input)
		if err != nil {
			remote.Close()
			return
		}
		_ = remote.(interface{ CloseWrite() error }).CloseWrite()
	}()
	_, _ = io.Copy(client, remote)
	_ = client.(interface{ CloseWrite() error }).CloseWrite()
	// The destination may still accept writes after ending its response.
	<-uploaded
}
