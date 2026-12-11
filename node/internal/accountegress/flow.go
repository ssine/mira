package accountegress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ssine/mira/node/internal/hostlock"
)

// One record per completed TCP connection at the account's mixed proxy. Byte
// counts include the proxy protocol. Raw requests and header values never
// leave the forwarding path.

type firstProxyLine struct {
	prefix       []byte
	done         bool
	host, source string
	port         uint16
}

func (p *firstProxyLine) Write(b []byte) (int, error) {
	n := len(b)
	if p.done || n == 0 {
		return n, nil
	}
	if len(p.prefix) == 0 && (b[0] < 'A' || b[0] > 'Z') {
		p.done = true
		return n, nil
	}
	remain := 4096 - len(p.prefix)
	prefix := b[:min(len(b), remain)]
	newline := bytes.IndexByte(prefix, '\n')
	if newline >= 0 {
		prefix = prefix[:newline]
	}
	p.prefix = append(p.prefix, prefix...)
	if newline < 0 && len(p.prefix) < 4096 {
		return n, nil
	}
	p.done = true
	if newline >= 0 {
		p.parse(strings.TrimSuffix(string(p.prefix), "\r"))
	}
	p.prefix = nil
	return n, nil
}
func (p *firstProxyLine) parse(line string) {
	method, target, ok := strings.Cut(line, " ")
	if !ok {
		return
	}
	target, version, ok := strings.Cut(target, " ")
	if !ok || !strings.HasPrefix(version, "HTTP/1.") {
		return
	}
	var host, port, source string
	if method == "CONNECT" {
		var err error
		host, port, err = net.SplitHostPort(target)
		if err != nil {
			return
		}
		source = "http-connect"
	} else {
		u, err := url.ParseRequestURI(target)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return
		}
		host, port = u.Hostname(), u.Port()
		if port == "" {
			port = "80"
			if u.Scheme == "https" {
				port = "443"
			}
		}
		source = "http-proxy"
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || len(host) > 253 || strings.Contains(host, "%") {
		return
	}
	if _, err := netip.ParseAddr(host); err != nil {
		for _, label := range strings.Split(host, ".") {
			if label == "" || len(label) > 63 {
				return
			}
			for _, c := range label {
				if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
					return
				}
			}
		}
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return
	}
	p.host, p.port, p.source = host, uint16(number), source
}

const flowFileLimit = 4 << 20

// A Node and independent foreground launchers may append to the same account.
// Keep two generations, serialize rotation across processes and report losses.
func lockJournal(root string) (*hostlock.Lock, error) {
	return hostlock.Acquire(context.Background(), filepath.Join(root, "connections.lock"), 500*time.Millisecond)
}
func appendFlows(root string, records []flowRecord) error {
	lock, err := lockJournal(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	path := filepath.Join(root, "connections.jsonl")
	var batch bytes.Buffer
	enc := json.NewEncoder(&batch)
	for _, r := range records {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	if info, err := os.Stat(path); err == nil && info.Size()+int64(batch.Len()) > flowFileLimit {
		if err := os.Rename(path, path+".1"); err != nil {
			return err
		}
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = batch.WriteTo(f)
	return errors.Join(err, f.Close())
}

type flowRelay struct {
	classifyPeer                          bool
	role                                  string
	listener                              net.Listener
	backend, toolBackend, account, logDir string
	lost                                  *atomic.Uint64
	records                               chan flowRecord
	done                                  chan struct{}
}

func (r *flowRelay) serve(ctx context.Context) {
	defer close(r.done)
	written := make(chan struct{})
	go func() {
		defer close(written)
		for first := range r.records {
			batch := []flowRecord{first}
			for len(batch) < 64 && len(r.records) > 0 {
				batch = append(batch, <-r.records)
			}
			if err := appendFlows(r.logDir, batch); err != nil {
				r.lost.Add(uint64(len(batch)))
			}
		}
	}()
	stop := context.AfterFunc(ctx, func() { _ = r.listener.Close() })
	defer stop()
	slots := make(chan struct{}, 256)
	var active sync.WaitGroup
	for {
		conn, err := r.listener.Accept()
		if err != nil {
			break
		}
		select {
		case slots <- struct{}{}:
			active.Add(1)
			go func() {
				defer active.Done()
				defer func() { <-slots }()
				r.forward(ctx, conn)
			}()
		default:
			conn.Close()
			r.lost.Add(1)
		}
	}
	active.Wait()
	close(r.records)
	<-written
}

// Inspect only the status line of the proxy response. No header or payload is retained.
type proxyStatus struct {
	prefix []byte
	done   bool
	code   int
}

func (s *proxyStatus) Write(data []byte) (int, error) {
	n := len(data)
	if s.done {
		return n, nil
	}
	sample := data[:min(len(data), 96-len(s.prefix))]
	end := bytes.IndexByte(sample, '\n')
	if end >= 0 {
		sample = sample[:end]
	}
	s.prefix = append(s.prefix, sample...)
	if end >= 0 || len(s.prefix) >= 96 {
		fields := strings.Fields(string(s.prefix))
		if len(fields) >= 2 && strings.HasPrefix(fields[0], "HTTP/1.") {
			s.code, _ = strconv.Atoi(fields[1])
		}
		s.done = true
		s.prefix = nil
	}
	return n, nil
}
func (r *flowRelay) forward(ctx context.Context, client net.Conn) {
	defer client.Close()
	rec := flowRecord{Start: time.Now().UTC(), Account: r.account, Scope: "account-gateway", Role: r.role, Transport: "tcp", Source: "unknown"}
	defer func() {
		rec.End = time.Now().UTC()
		select {
		case r.records <- rec:
		default:
			r.lost.Add(1)
		}
	}()
	dial := net.Dialer{Timeout: 3 * time.Second}
	addr := r.backend
	if r.classifyPeer && r.toolBackend != "" && verifiedToolPeer(client, r.logDir) {
		rec.Role = "tool"
		addr = r.toolBackend
	}
	backend, err := dial.DialContext(ctx, "tcp4", addr)
	if err != nil {
		first := new(firstProxyLine)
		client.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		var buf [1024]byte
		for !first.done {
			n, readErr := client.Read(buf[:])
			rec.Sent += int64(n)
			first.Write(buf[:n])
			if readErr != nil {
				break
			}
		}
		if first.source != "" {
			rec.Host, rec.Port, rec.Source = first.host, first.port, first.source
		}
		rec.Error = "gateway_unavailable"
		return
	}
	defer backend.Close()
	stop := context.AfterFunc(ctx, func() { client.Close(); backend.Close() })
	defer stop()
	type count struct {
		n   int64
		err error
	}
	sent := make(chan count, 1)
	first := new(firstProxyLine)
	go func() {
		n, e := io.Copy(backend, io.TeeReader(client, first))
		_ = backend.(*net.TCPConn).CloseWrite()
		sent <- count{n, e}
	}()
	status := new(proxyStatus)
	n, readErr := io.Copy(client, io.TeeReader(backend, status))
	_ = client.(*net.TCPConn).CloseWrite()
	if readErr != nil {
		client.Close()
		backend.Close()
	}
	tx := <-sent
	rec.Sent, rec.Received = tx.n, n
	if first.source != "" {
		rec.Host, rec.Port, rec.Source = first.host, first.port, first.source
	}
	if tx.err != nil || readErr != nil {
		rec.Error = "connection_closed"
	}
	if first.source == "http-connect" && (status.code == 0 || status.code/100 != 2) {
		rec.Error = "upstream_failed"
	}
}
