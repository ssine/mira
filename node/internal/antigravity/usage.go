//go:build !android

package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/ssine/mira/node/internal/accountegress"
	"math"
	"os/exec"
	"regexp"
	"time"

	"github.com/ssine/mira/node/internal/procgroup"
)

var usageBucketIDRE = regexp.MustCompile(`^[\w.-]{1,80}$`)

type planUsageWindow struct {
	ID        string   `json:"id"`
	Group     string   `json:"group"`
	Window    string   `json:"window"`
	Name      string   `json:"name"`
	Remaining *float64 `json:"remaining"`
	ResetsAt  *int64   `json:"resetsAt"`
}

type planUsageResult struct {
	Available bool              `json:"available"`
	Windows   []planUsageWindow `json:"windows"`
}

func truncateUTF8(s string, maxChars int) string {
	r := []rune(s)
	if len(r) <= maxChars {
		return s
	}
	return string(r[:maxChars])
}

func parsePlanUsage(raw []byte) (planUsageResult, error) {
	var report struct {
		Status  string `json:"status"`
		Command *struct {
			Name string `json:"name"`
			Data *struct {
				Groups []struct {
					Name    *string `json:"name"`
					Buckets []struct {
						ID                *string  `json:"id"`
						Window            any      `json:"window"`
						Name              *string  `json:"name"`
						RemainingFraction *float64 `json:"remaining_fraction"`
						ResetTime         *string  `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if json.Unmarshal(raw, &report) != nil || report.Status != "SUCCESS" || report.Command == nil || report.Command.Name != "usage" || report.Command.Data == nil || report.Command.Data.Groups == nil {
		return planUsageResult{}, errors.New("Antigravity did not return plan usage")
	}
	windows := []planUsageWindow{}
	seen := map[string]bool{}
	groups := report.Command.Data.Groups
	if len(groups) > 16 {
		groups = groups[:16]
	}
	for _, g := range groups {
		if g.Name == nil || g.Buckets == nil {
			continue
		}
		buckets := g.Buckets
		if len(buckets) > 32 {
			buckets = buckets[:32]
		}
		for _, b := range buckets {
			if b.ID == nil || !usageBucketIDRE.MatchString(*b.ID) || seen[*b.ID] {
				continue
			}
			seen[*b.ID] = true
			var rem *float64
			if b.RemainingFraction != nil {
				f := *b.RemainingFraction
				if !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 && f <= 1 {
					v := 100 * f
					rem = &v
				}
			}
			var resetsAt *int64
			if b.ResetTime != nil {
				if ms, ok := parseExpiryMillis(*b.ResetTime); ok && ms > 0 {
					resetsAt = &ms
				}
			}
			winStr := ""
			if b.Window != nil {
				switch v := b.Window.(type) {
				case string:
					winStr = v
				default:
					if encoded, err := json.Marshal(v); err == nil {
						winStr = string(encoded)
					}
				}
			}
			nameStr := ""
			if b.Name != nil {
				nameStr = *b.Name
			}
			windows = append(windows, planUsageWindow{
				ID:        *b.ID,
				Group:     truncateUTF8(*g.Name, 100),
				Window:    truncateUTF8(winStr, 32),
				Name:      truncateUTF8(nameStr, 100),
				Remaining: rem,
				ResetsAt:  resetsAt,
			})
			if len(windows) == 32 {
				return planUsageResult{Available: true, Windows: windows}, nil
			}
		}
	}
	return planUsageResult{Available: len(windows) > 0, Windows: windows}, nil
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.limit {
		l.over = true
		return 0, errors.New("output limit exceeded")
	}
	return l.buf.Write(p)
}

func readPlanUsage(ctx context.Context, binary string, env []string, cwd string, egress *accountegress.Manager, id string) (planUsageResult, error) {
	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, binary, "usage", "--json")
	cmd.Dir = cwd
	cmd.Env = env
	procgroup.Configure(cmd)
	cmd.Cancel = func() error { procgroup.Kill(cmd); return nil }
	cmd.WaitDelay = 2 * time.Second
	out := &limitedBuffer{limit: 1 << 20}
	cmd.Stdout = out
	releaseGuard, err := egress.BindCommand(id, cmd, nil)
	if err != nil {
		return planUsageResult{}, err
	}
	defer releaseGuard()
	if err := cmd.Run(); err != nil || out.over {
		return planUsageResult{}, errors.New("Unable to read Antigravity plan usage from Google")
	}
	res, err := parsePlanUsage(out.buf.Bytes())
	if err != nil {
		return planUsageResult{}, errors.New("Unable to read Antigravity plan usage from Google")
	}
	return res, nil
}
