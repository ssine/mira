package accountegress

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/tailscale/wf"
	"golang.org/x/sys/windows"
)

// Map WFP drop IDs to Mira account rules. Unrelated machine traffic is
// excluded before persisting any event. Poll with a bounded overlap, since
// Windows can append multiple drops with identical timestamps.
func watchAccountAudit(ctx context.Context, root, id string, port int) {
	dir := filepath.Join(root, id)
	gap := func() {
		now := time.Now().UTC()
		_ = appendFlows(dir, []Connection{{Account: id, Start: now, End: now, Source: "unknown", Scope: "coverage-gap", Error: "collector_unavailable"}})
	}
	dnsCtx, stop := context.WithCancel(ctx)
	dnsDone := make(chan struct{})
	go func() { defer close(dnsDone); watchDNS(dnsCtx, root, id, port) }()
	defer func() { stop(); <-dnsDone }()
	sess, e := openAuditEngine()
	if e != nil {
		gap()
		return
	}
	defer sess.close()
	last := time.Now().UTC()
	observed := map[string]time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		// At most one rule manifest per active launching identity for this binding.
		paths, _ := filepath.Glob(filepath.Join(dir, "guard-user-*.sid"))
		rules := map[wf.RuleID]bool{}
		for _, path := range paths {
			if len(rules) > 64 {
				break
			}
			raw, e := os.ReadFile(path)
			if e != nil || len(raw) > 192 {
				continue
			}
			sid, e := windows.StringToSid(string(raw))
			if e != nil {
				continue
			}
			binding := windowsBinding(root, id, sid.String(), port)
			for _, layer := range []wf.LayerID{wf.LayerALEAuthConnectV4, wf.LayerALEAuthConnectV6} {
				rules[wf.RuleID(winGuardID(binding+"/"+layer.String()+"/deny direct"))] = true
			}
		}
		if len(rules) == 0 {
			continue
		}
		kernel := map[uint64]bool{}
		for r := range rules {
			n, e := sess.kernelID(r)
			if e == nil {
				kernel[n] = true
			}
		}
		if len(kernel) == 0 {
			continue
		}
		var records []Connection
		next := time.Now().UTC()
		lost, e := sess.drops(last, next, kernel, func(at time.Time, protocol uint8, local, remote netip.AddrPort) {
			key := at.String() + "/" + remote.String() + "/" + local.String()
			if _, ok := observed[key]; ok {
				return
			}
			observed[key] = at
			c := Connection{Account: id, Start: at, End: at, Scope: "guard-denied", Role: "engine", Source: "unknown", Error: "guard_denied", Transport: "other", Port: remote.Port()}
			if remote.Addr().IsValid() {
				c.Address = remote.Addr().String()
			}
			if protocol == 6 {
				c.Transport = "tcp"
			} else if protocol == 17 {
				c.Transport = "udp"
			}
			records = append(records, c)
		})
		if e != nil {
			gap()
			return
		}
		if lost {
			gap()
		}
		if len(records) > 0 {
			_ = appendFlows(dir, records)
		}
		last = next.Add(-5 * time.Second)
		for k, stamp := range observed {
			if stamp.Before(last) {
				delete(observed, k)
			}
		}
	}
}
