package antigravity

import (
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ssine/mira/node/internal/installation"
)

const (
	DefaultCacheBytes int64 = 4 * 1024 * 1024 * 1024
	cacheConfigName         = "session-cache.json"
	sessionsDirName         = "sessions"
	cacheMetaName           = "cache-meta.json"
)

type cacheConfig struct {
	MaxBytes int64 `json:"maxBytes"`
}

type sessionCacheMeta struct {
	Version        int    `json:"version"`
	SessionID      string `json:"sessionId"`
	TurnID         string `json:"turnId"`
	NativeID       string `json:"nativeId"`
	RuntimeVersion string `json:"runtimeVersion"`
	Format         string `json:"format"`
	ManifestHash   string `json:"manifestHash"`
	ContentSHA256  string `json:"contentSha256"`
	UpdatedAt      string `json:"updatedAt"`
}

func removeAllForce(target string) error {
	if target == "" {
		return nil
	}
	err := os.RemoveAll(target)
	if err == nil {
		return nil
	}
	// Make read-only caches (such as Go module caches under $HOME/go/pkg/mod)
	// writable before retrying removal. Never follow symlinks.
	_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0700)
		} else {
			_ = os.Chmod(p, 0600)
		}
		return nil
	})
	return os.RemoveAll(target)
}

func (m *Manager) cacheConfigPath() string {
	return filepath.Join(m.root, cacheConfigName)
}

func (m *Manager) sessionsRoot() string {
	return filepath.Join(m.root, sessionsDirName)
}

func (m *Manager) sessionDir(sessionID string) string {
	return filepath.Join(m.sessionsRoot(), sessionID)
}

func (m *Manager) cacheLimit() int64 {
	raw, err := os.ReadFile(m.cacheConfigPath())
	if err != nil {
		return DefaultCacheBytes
	}
	var cfg cacheConfig
	if json.Unmarshal(raw, &cfg) != nil || cfg.MaxBytes < 0 {
		return DefaultCacheBytes
	}
	return cfg.MaxBytes
}

func (m *Manager) saveCacheLimit(maxBytes int64) error {
	if maxBytes < 0 {
		return errors.New("maxBytes must be a nonnegative safe integer")
	}
	if err := os.MkdirAll(m.root, 0700); err != nil {
		return err
	}
	raw, err := json.Marshal(cacheConfig{MaxBytes: maxBytes})
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return (installation.OSFileSystem{}).AtomicWrite(m.cacheConfigPath(), raw, 0600)
}

func readSessionMeta(dir string) (*sessionCacheMeta, time.Time, bool) {
	metaPath := filepath.Join(dir, cacheMetaName)
	info, err := os.Stat(metaPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, time.Time{}, false
	}
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, time.Time{}, false
	}
	var meta sessionCacheMeta
	if json.Unmarshal(raw, &meta) != nil || meta.Version != 1 || !uuid.MatchString(meta.TurnID) || !uuid.MatchString(meta.NativeID) {
		return nil, time.Time{}, false
	}
	return &meta, info.ModTime(), true
}

func sessionDirStats(dir string) (totalBytes int64, brainBytes int64, modTime time.Time) {
	brainPrefix := filepath.Join(dir, "home", ".gemini", "antigravity-cli", "brain") + string(filepath.Separator)
	brainRoot := filepath.Join(dir, "home", ".gemini", "antigravity-cli", "brain")
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.ModTime().After(modTime) {
			modTime = info.ModTime()
		}
		if info.Mode().IsRegular() {
			sz := info.Size()
			totalBytes += sz
			if p == brainRoot || strings.HasPrefix(p, brainPrefix) {
				brainBytes += sz
			}
		}
		return nil
	})
	return totalBytes, brainBytes, modTime
}

func (m *Manager) activeSessionSet() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	active := make(map[string]bool, len(m.activeSessions))
	for sid := range m.activeSessions {
		active[sid] = true
	}
	return active
}

func (m *Manager) pruneSessionCacheLocked(limit int64, active map[string]bool) (usedBytes int64, entries int, cleanupPending bool) {
	root := m.sessionsRoot()
	dirEntries, err := os.ReadDir(root)
	if err != nil {
		return 0, 0, false
	}
	type item struct {
		id      string
		path    string
		size    int64
		modTime time.Time
		valid   bool
		active  bool
	}
	items := make([]item, 0, len(dirEntries))
	for _, entry := range dirEntries {
		name := entry.Name()
		full := filepath.Join(root, name)
		if !entry.IsDir() || !uuid.MatchString(name) {
			_ = removeAllForce(full)
			continue
		}
		isActive := active[name]
		_, metaTime, valid := readSessionMeta(full)
		total, _, walkTime := sessionDirStats(full)
		t := walkTime
		if !metaTime.IsZero() && metaTime.After(t) {
			t = metaTime
		}
		items = append(items, item{
			id:      name,
			path:    full,
			size:    total,
			modTime: t,
			valid:   valid,
			active:  isActive,
		})
		usedBytes += total
	}
	// Evict stale/invalid inactive directories first when over limit (or disabled),
	// then oldest valid inactive directories by LRU modTime.
	sort.Slice(items, func(i, j int) bool {
		if items[i].valid != items[j].valid {
			return !items[i].valid
		}
		if !items[i].modTime.Equal(items[j].modTime) {
			return items[i].modTime.Before(items[j].modTime)
		}
		return items[i].id < items[j].id
	})
	for idx := range items {
		it := &items[idx]
		if it.active {
			continue
		}
		if limit == 0 || usedBytes > limit || !it.valid {
			if removeAllForce(it.path) == nil {
				usedBytes -= it.size
				it.size = 0
				it.valid = false
			}
		}
	}
	if usedBytes < 0 {
		usedBytes = 0
	}
	for _, it := range items {
		if it.valid {
			entries++
		}
	}
	return usedBytes, entries, usedBytes > limit
}

func parseCacheMaxBytes(raw any) (int64, error) {
	switch v := raw.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 9007199254740991 || v != math.Trunc(v) {
			return 0, errors.New("maxBytes must be a nonnegative safe integer")
		}
		return int64(v), nil
	case int:
		if v < 0 {
			return 0, errors.New("maxBytes must be a nonnegative safe integer")
		}
		return int64(v), nil
	case int64:
		if v < 0 {
			return 0, errors.New("maxBytes must be a nonnegative safe integer")
		}
		return v, nil
	default:
		return 0, errors.New("maxBytes must be a nonnegative safe integer")
	}
}

func (m *Manager) cacheMaintenance(action string, rawMax any) (map[string]any, error) {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	if action == "cache-configure" {
		maxBytes, err := parseCacheMaxBytes(rawMax)
		if err != nil {
			return nil, err
		}
		if err := m.saveCacheLimit(maxBytes); err != nil {
			return nil, err
		}
	}
	limit := m.cacheLimit()
	used, entries, pending := m.pruneSessionCacheLocked(limit, m.activeSessionSet())
	return map[string]any{
		"maxBytes":       limit,
		"usedBytes":      used,
		"entries":        entries,
		"cleanupPending": pending,
	}, nil
}

func (m *Manager) pruneAfterTurn() {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	limit := m.cacheLimit()
	m.pruneSessionCacheLocked(limit, m.activeSessionSet())
}

func (m *Manager) sessionCacheStatus(sessionID string) (map[string]any, error) {
	if !uuid.MatchString(sessionID) {
		return nil, errors.New("Invalid Antigravity session")
	}
	m.mu.Lock()
	running := m.activeSessions[sessionID] != ""
	m.mu.Unlock()
	limit := m.cacheLimit()
	if running {
		return map[string]any{
			"state":   "running",
			"running": true,
		}, nil
	}
	if limit == 0 {
		return map[string]any{"state": "disabled"}, nil
	}
	dir := m.sessionDir(sessionID)
	meta, _, ok := readSessionMeta(dir)
	if !ok {
		return map[string]any{"state": "missing"}, nil
	}
	total, brain, _ := sessionDirStats(dir)
	return map[string]any{
		"state":          "cached",
		"turnId":         meta.TurnID,
		"nativeId":       meta.NativeID,
		"runtimeVersion": meta.RuntimeVersion,
		"format":         meta.Format,
		"manifestHash":   meta.ManifestHash,
		"contentSha256":  meta.ContentSHA256,
		"bytes":          total,
		"brainBytes":     brain,
	}, nil
}
