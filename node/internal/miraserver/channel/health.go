package channel

import (
	"sync/atomic"
	"time"
)

type linkHealth struct {
	heartbeatMS int64
	// The channel mutex protects fields other than counters.
	session                      string
	binary                       bool
	probe                        string
	probeStarted, lastProbe      time.Time
	probeRTT                     time.Duration
	timer                        *time.Timer
	lastRead, lastWrite, queueMS atomic.Int64
}

type linkHistory struct {
	retiring   chan struct{}
	reason     string
	lost       time.Time
	recovered  time.Duration
	reconnects int
}

func (ch *Channel) detach(id string, s *socket, reason string) {
	ch.mu.Lock()
	if s == nil || ch.nodeSockets[id] != s {
		ch.mu.Unlock()
		return
	}
	delete(ch.nodeSockets, id)
	if s.health.timer != nil {
		s.health.timer.Stop()
	}
	h := ch.history[id]
	h.lost = time.Now()
	h.reason = reason
	h.retiring = make(chan struct{})
	ch.history[id] = h
	ch.writeNodeStatusLocked(id, map[string]any{"connected": false, "disconnectedAt": channelTimestamp(), "protocolVersion": 1, "reason": reason})
	ch.mu.Unlock()
	// Close the underlying transport directly. A stuck writer can hold writeMu.
	_ = s.connection.Close()
	ch.rejectNodeWork(id)
	ch.mu.Lock()
	close(h.retiring)
	h.retiring = nil
	ch.history[id] = h
	ch.mu.Unlock()
}

func (ch *Channel) observeControl(id string, s *socket, m map[string]any) bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.nodeSockets[id] != s {
		return true
	}
	s.health.lastRead.Store(time.Now().UnixMilli())
	switch m["type"] {
	case "hello":
		if session, ok := m["sessionId"].(string); ok && len(session) == 36 && s.health.session == "" {
			s.health.session = session
			s.health.binary = m["fileTransferV1"] == true
		}
		return true
	case "control.pong":
		if s.health.probe != "" && m["requestId"] == s.health.probe {
			s.health.timer.Stop()
			s.health.probe = ""
			s.health.probeRTT = time.Since(s.health.probeStarted)
		}
		return true
	}
	return false
}

// CheckControl piggybacks on the existing HTTP heartbeat. Never close a
// replacement because of a delayed heartbeat from an older session.
func (ch *Channel) CheckControl(id, session string, changed bool, heartbeatMS any) bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	s := ch.nodeSockets[id]
	if s == nil || s.health.session != session || session == "" {
		return false
	}
	h := &s.health
	if ms, ok := integerValue(heartbeatMS); ok && ms >= 0 && ms <= 120000 {
		h.heartbeatMS = ms
	}
	if h.probe != "" || (!changed && time.Since(h.lastProbe) < 5500*time.Millisecond) {
		return true
	}
	probe, err := randomUUID()
	if err != nil {
		return true
	}
	h.probe = probe
	h.probeStarted = time.Now()
	h.lastProbe = h.probeStarted
	h.timer = time.AfterFunc(8*time.Second, func() {
		ch.mu.Lock()
		expired := ch.nodeSockets[id] == s && h.probe == probe
		ch.mu.Unlock()
		if expired {
			ch.detach(id, s, "probe_timeout")
		}
	})
	go func() { _ = s.writeJSON(map[string]any{"type": "control.ping", "requestId": probe}) }()
	return true
}

func (ch *Channel) FileTransferAvailable(id string) bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	s := ch.nodeSockets[id]
	return s != nil && s.health.binary
}

func (ch *Channel) LinkStatus(id string, fresh bool) map[string]any {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	history := ch.history[id]
	info := map[string]any{"state": "offline", "reconnects": history.reconnects}
	if history.reason != "" {
		info["lastDisconnect"] = history.reason
		info["recoveryMs"] = history.recovered.Milliseconds()
	}
	if s := ch.nodeSockets[id]; s != nil {
		h := &s.health
		info["state"] = "online"
		if !fresh || h.probe != "" && time.Since(h.probeStarted) > 4*time.Second {
			info["state"] = "degraded"
		}
		info["lastReadMs"] = h.lastRead.Load()
		info["lastWriteMs"] = h.lastWrite.Load()
		info["writeQueueMs"] = h.queueMS.Load()
		info["heartbeatRttMs"] = h.heartbeatMS
		info["probeRttMs"] = h.probeRTT.Milliseconds()
	} else if !history.lost.IsZero() && time.Since(history.lost) < 15*time.Second {
		info["state"] = "reconnecting"
	}
	var transfers []map[string]any
	for _, f := range ch.fileStreams {
		if f.nodeID == id && f.transfer {
			n := f.confirmed.Load()
			transfers = append(transfers, map[string]any{"confirmedBytes": n, "averageBytesPerSecond": int64(float64(n) / max(0.001, time.Since(f.created).Seconds()))})
		}
	}
	if len(transfers) > 0 {
		info["transfers"] = transfers
	}
	return info
}
