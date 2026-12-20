package node

import (
	"errors"
	"testing"
	"time"
)

func TestHeartbeatSampling(t *testing.T) {
	start := time.Unix(1000, 0)
	for _, interactive := range []bool{false, true} {
		var h heartbeatTelemetry
		signals := heartbeatSignals{interactive: interactive, networkRevision: 1, root: "ready", shell: "ready"}
		samples := 0
		for offset := time.Duration(0); offset < time.Hour; offset += 3 * time.Second {
			now := start.Add(offset)
			if h.due(now, signals) {
				samples++
				h.lastFull, h.signals = now, signals
			}
		}
		want := 60
		if interactive {
			want = 240
		}
		if samples != want {
			t.Fatalf("interactive=%v: %d samples, want %d", interactive, samples, want)
		}
		for _, change := range []func(*heartbeatSignals){
			func(s *heartbeatSignals) { s.interactive = !s.interactive },
			func(s *heartbeatSignals) { s.networkRevision++ },
			func(s *heartbeatSignals) { s.root = "unavailable" },
			func(s *heartbeatSignals) { s.shell = "unavailable" },
			func(s *heartbeatSignals) { s.permissions = "ready" },
		} {
			next := signals
			change(&next)
			if !h.due(h.lastFull.Add(3*time.Second), next) || !h.due(h.lastFull.Add(6*time.Second), next) {
				t.Fatal("change must stay due until acknowledged")
			}
		}
	}
}

func TestNetworkSampling(t *testing.T) {
	now := time.Unix(1000, 0)
	var h heartbeatTelemetry
	reads := 0
	read := func() (string, error) {
		reads++
		if reads == 2 {
			return "", errors.New("transient")
		}
		return "network", nil
	}
	for _, step := range []struct{ minutes, revision, reads int }{
		{0, 1, 1}, {4, 1, 1}, {5, 1, 2}, {6, 1, 3}, {7, 2, 4}, {8, 0, 5}, {9, 0, 6},
	} {
		h.networkStatus(now.Add(time.Duration(step.minutes)*time.Minute), float64(step.revision), read)
		if reads != step.reads {
			t.Fatalf("minute %d: %d reads, want %d", step.minutes, reads, step.reads)
		}
	}
	var manual *heartbeatTelemetry
	manual.networkStatus(now, 1, read)
	manual.networkStatus(now, 1, read)
	if reads != 8 {
		t.Fatalf("manual requests used the cache")
	}
}
