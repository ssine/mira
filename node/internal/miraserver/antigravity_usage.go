package miraserver

import (
	"encoding/json"
	"regexp"
)

var googleWindowID = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)

type googleWindow struct {
	ID        string   `json:"id"`
	Group     string   `json:"group"`
	Window    string   `json:"window"`
	Name      string   `json:"name"`
	Remaining *float64 `json:"remaining"`
	ResetsAt  *int64   `json:"resetsAt"`
}
type googleUsage struct {
	Available bool           `json:"available"`
	Windows   []googleWindow `json:"windows"`
}

// Project only bounded public quota fields from the Node into durable history.
func googleUsageResult(result any, loginSession string) (any, error) {
	m, ok := result.(map[string]any)
	if !ok {
		return nil, claudeError(502, "Invalid Antigravity usage response")
	}
	if loginID := claudeString(m, "loginId"); loginID != "" && loginID != loginSession {
		return nil, claudeError(409, "Google login changed during the usage read")
	}
	raw, err := json.Marshal(m)
	var usage googleUsage
	if err != nil || len(raw) > 64<<10 || json.Unmarshal(raw, &usage) != nil || usage.Windows == nil || len(usage.Windows) > 32 {
		return nil, claudeError(502, "Invalid Antigravity quota windows")
	}
	seen := map[string]bool{}
	for _, w := range usage.Windows {
		if !googleWindowID.MatchString(w.ID) || seen[w.ID] || len(w.Group) > 400 || len(w.Name) > 400 || len(w.Window) > 128 ||
			(w.Remaining != nil && (*w.Remaining < 0 || *w.Remaining > 100)) || (w.ResetsAt != nil && (*w.ResetsAt <= 0 || *w.ResetsAt > 8640000000000000)) {
			return nil, claudeError(502, "Invalid Antigravity quota window")
		}
		seen[w.ID] = true
	}
	usage.Available = len(usage.Windows) > 0
	return usage, nil
}
