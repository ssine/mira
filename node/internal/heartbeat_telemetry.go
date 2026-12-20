package node

import "time"

// One sampler per control connection. Only commit a new sample after the
// heartbeat succeeds, so a failed POST cannot hide a state change.
type heartbeatTelemetry struct {
	lastRTT         time.Duration
	session         string
	lastFull        time.Time
	signals         heartbeatSignals
	networks        string
	networkAt       time.Time
	networkRevision float64
}

type heartbeatSignals struct {
	interactive     bool
	networkRevision float64
	permissions     string
	shell, root     string
}

func (h *heartbeatTelemetry) due(now time.Time, signals heartbeatSignals) bool {
	interval := 15 * time.Second
	if !signals.interactive {
		interval = time.Minute
	}
	return h.lastFull.IsZero() || h.signals != signals || now.Sub(h.lastFull) >= interval
}

// Unobserved interfaces may change without a default-network callback.
// A manual status request (nil sampler) always bypasses this cache.
func (h *heartbeatTelemetry) networkStatus(now time.Time, revision float64, read func() (string, error)) string {
	if h != nil && revision > 0 && revision == h.networkRevision && now.Sub(h.networkAt) < 5*time.Minute {
		return h.networks
	}
	value, err := read()
	if h != nil && err == nil {
		h.networkRevision, h.networkAt, h.networks = revision, now, value
	}
	return value
}
