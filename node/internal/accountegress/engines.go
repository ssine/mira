package accountegress

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const accountEnginesFile = "engines.json"
const maxAccountEngines = 64

func sameEnginePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func loadAccountEngines(accountDir string) []string {
	if accountDir == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(accountDir, accountEnginesFile))
	if err != nil || len(raw) > 64<<10 {
		return nil
	}
	var list []string
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, p := range list {
		if p != "" && filepath.IsAbs(p) {
			out = append(out, filepath.Clean(p))
		}
	}
	return out
}

func recordAccountEngines(accountDir string, paths ...string) error {
	if accountDir == "" {
		return nil
	}
	existing := loadAccountEngines(accountDir)
	merged := append([]string(nil), existing...)
	changed := false
	for _, p := range paths {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		p = filepath.Clean(p)
		found := false
		for _, cur := range merged {
			if sameEnginePath(cur, p) {
				found = true
				break
			}
		}
		if found {
			continue
		}
		merged = append(merged, p)
		changed = true
	}
	if !changed {
		return nil
	}
	if len(merged) > maxAccountEngines {
		merged = merged[len(merged)-maxAccountEngines:]
	}
	if err := os.MkdirAll(accountDir, 0700); err != nil {
		return err
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(accountDir, accountEnginesFile), raw, 0600)
}

// isRegisteredEngine reports whether the account has recorded its protected
// engine binaries and whether exe matches one of them.
func isRegisteredEngine(accountDir, exe string) (known bool, match bool) {
	list := loadAccountEngines(accountDir)
	if len(list) == 0 {
		return false, false
	}
	if exe == "" {
		return true, false
	}
	for _, entry := range list {
		if sameEnginePath(entry, exe) {
			return true, true
		}
	}
	return true, false
}
