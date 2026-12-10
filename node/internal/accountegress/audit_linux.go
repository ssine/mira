//go:build linux && !android

package accountegress

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/ringbuf"
	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/sys/unix"
)

// Cached answers belong to one process lifetime, even when a PID is reused.
// Never infer from another account, a reverse lookup, or an expired answer.
type dnsEvidence struct {
	process string
	address netip.Addr
	name    string
}
type dnsAnswers map[dnsEvidence]time.Time

func (cache dnsAnswers) observe(process string, at time.Time, packet []byte) {
	var msg dnsmessage.Message
	if msg.Unpack(packet) != nil || !msg.Response || msg.Truncated || msg.RCode != dnsmessage.RCodeSuccess || len(msg.Questions) != 1 || msg.Questions[0].Class != dnsmessage.ClassINET {
		return
	}
	question := msg.Questions[0]
	if question.Type != dnsmessage.TypeA && question.Type != dnsmessage.TypeAAAA {
		return
	}
	name := strings.ToLower(strings.TrimSuffix(question.Name.String(), "."))
	if name == "" || !validHost(name) {
		return
	}
	owner := question.Name
	ttl := uint32(600)
	for i := 0; i < 8; i++ {
		advanced := false
		for _, rr := range msg.Answers {
			if rr.Header.Class != dnsmessage.ClassINET || !strings.EqualFold(rr.Header.Name.String(), owner.String()) {
				continue
			}
			if cn, ok := rr.Body.(*dnsmessage.CNAMEResource); ok {
				owner = cn.CNAME
				ttl = min(ttl, rr.Header.TTL)
				advanced = true
				break
			}
		}
		if !advanced {
			break
		}
	}
	for _, rr := range msg.Answers {
		if rr.Header.Class != dnsmessage.ClassINET || rr.Header.Type != question.Type || !strings.EqualFold(rr.Header.Name.String(), owner.String()) {
			continue
		}
		var ip netip.Addr
		switch a := rr.Body.(type) {
		case *dnsmessage.AResource:
			ip = netip.AddrFrom4(a.A)
		case *dnsmessage.AAAAResource:
			ip = netip.AddrFrom16(a.AAAA)
		default:
			continue
		}
		key := dnsEvidence{process, ip, name}
		if len(cache) >= 2048 {
			for k, exp := range cache {
				if !exp.After(at) {
					delete(cache, k)
				}
			}
		}
		if _, exists := cache[key]; !exists && len(cache) >= 2048 {
			continue
		}
		cache[key] = at.Add(time.Duration(min(ttl, rr.Header.TTL)) * time.Second)
	}
}
func (cache dnsAnswers) candidates(process string, ip netip.Addr, at time.Time) []string {
	var names []string
	for key, expiry := range cache {
		if !expiry.After(at) {
			delete(cache, key)
			continue
		}
		if key.process == process && key.address == ip {
			names = append(names, key.name)
		}
	}
	sort.Strings(names)
	if len(names) > 8 {
		return nil
	}
	return names
}

func watchAccountAudit(ctx context.Context, root, id string, port int) {
	a, err := readAdmission(root, id)
	for os.IsNotExist(err) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
		a, err = readAdmission(root, id)
	}
	dir := filepath.Join(root, id)
	gap := func(reason string, count int64) {
		now := time.Now().UTC()
		_ = appendFlows(dir, []Connection{{Account: id, Start: now, End: now, Scope: "coverage-gap", Source: "unknown", Error: reason, Count: count}})
	}
	if err != nil {
		gap("collector_unavailable", 0)
		return
	}
	events, err := ebpf.LoadPinnedMap(filepath.Join(a.Pins, "events"), nil)
	if err != nil {
		gap("collector_unavailable", 0)
		return
	}
	defer events.Close()
	lost, err := ebpf.LoadPinnedMap(filepath.Join(a.Pins, "lost"), nil)
	if err != nil {
		gap("collector_unavailable", 0)
		return
	}
	defer lost.Close()
	reader, err := ringbuf.NewReader(events)
	if err != nil {
		gap("collector_unavailable", 0)
		return
	}
	defer reader.Close()
	stop := context.AfterFunc(ctx, func() { reader.Close() })
	defer stop()
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts) != nil {
		gap("collector_unavailable", 0)
		return
	}
	epoch := time.Now().UTC().Add(-time.Duration(ts.Nano()))
	cache := dnsAnswers{}
	var reported uint64
	if err = lost.Lookup(uint32(0), &reported); err != nil {
		gap("collector_unavailable", 0)
		return
	}
	batch := make([]Connection, 0, 32)
	flush := func() {
		if len(batch) > 0 {
			_ = appendFlows(dir, batch)
			batch = batch[:0]
		}
	}
	defer flush()
	deadline := time.Now()
	var record ringbuf.Record
	for ctx.Err() == nil {
		if !time.Now().Before(deadline) {
			flush()
			var n uint64
			if lost.Lookup(uint32(0), &n) == nil && n > reported {
				gap("collector_overflow", int64(n-reported))
				reported = n
			}
			deadline = time.Now().Add(250 * time.Millisecond)
			reader.SetDeadline(deadline)
		}
		err = reader.ReadInto(&record)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				gap("collector_unavailable", 0)
			}
			return
		}
		b := record.RawSample
		if len(b) < 56 {
			continue
		}
		le := binary.LittleEndian
		at := epoch.Add(time.Duration(le.Uint64(b)))
		pid := le.Uint32(b[16:20])
		process := fmt.Sprintf("%d-%x", pid, le.Uint64(b[8:16]))
		kind := le.Uint32(b[24:28])
		if kind == 53 {
			if len(b) >= 60 {
				n := le.Uint32(b[56:60])
				if n <= 1232 && int(n) <= len(b)-60 {
					cache.observe(process, at, b[60:60+int(n)])
				}
			}
			continue
		}
		conn := Connection{Account: id, Start: at, End: at, PID: pid, Instance: process, Scope: "guard-denied", Source: "unknown", Role: "engine", Error: "guard_denied", Port: uint16(le.Uint32(b[32:36])), Transport: "other"}
		switch le.Uint32(b[28:32]) {
		case 6:
			conn.Transport = "tcp"
		case 17:
			conn.Transport = "udp"
		}
		var ip netip.Addr
		switch kind {
		case 4:
			ip = netip.AddrFrom4([4]byte(b[40:44]))
		case 6:
			ip = netip.AddrFrom16([16]byte(b[40:56]))
		}
		if ip.IsValid() {
			conn.Address = ip.String()
			conn.Candidates = cache.candidates(process, ip, at)
			if len(conn.Candidates) > 0 {
				conn.Source = "dns"
			}
		}
		batch = append(batch, conn)
		if len(batch) == cap(batch) {
			flush()
		}
	}
}
