package clauderuntime

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Keep the version-one cache budget and per-transcript metadata reservation.
const (
	defaultCacheBytes = 4 << 30
	cacheReserve      = 4096
)

var hex64 = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Only the manager may reap an abandoned writer.lock. Its on-disk protocol
// stays compatible with workers from before the native adapter.
func (m *Manager) cacheCall(action string, maxBytes any) (any, error) {
	m.cacheMu.Lock()
	defer m.cacheMu.Unlock()
	if action == "cache-configure" {
		body, err := json.Marshal(map[string]any{"maxBytes": maxBytes})
		if err != nil {
			return nil, err
		}
		if _, err = decodeCacheLimit(body); err != nil {
			return nil, err
		}
		if err = os.MkdirAll(filepath.Dir(m.cacheConfig), 0700); err != nil {
			return nil, err
		}
		if err = writeOAuthStoreAtomic(m.cacheConfig, body); err != nil {
			return nil, err
		}
	}
	limit, err := readCacheLimit(m.cacheConfig)
	if err != nil {
		return nil, err
	}
	release, err := lockTranscriptCache(m.cacheRoot, true)
	if err != nil {
		return nil, err
	}
	if release != nil {
		defer release()
		if err = pruneCache(m.cacheRoot, limit, ""); err != nil {
			return nil, err
		}
	}
	_, used, count, err := cacheInventory(m.cacheRoot)
	if err != nil {
		return nil, err
	}
	return map[string]any{"maxBytes": float64(limit), "usedBytes": float64(used), "entries": float64(count), "cleanupPending": used > limit}, nil
}

func decodeCacheLimit(raw []byte) (int64, error) {
	var c struct {
		MaxBytes *int64 `json:"maxBytes"`
	}
	if json.Unmarshal(raw, &c) != nil || c.MaxBytes == nil || *c.MaxBytes < 0 || *c.MaxBytes > 1<<53-1 {
		return 0, errors.New("maxBytes must be a nonnegative safe integer")
	}
	return *c.MaxBytes, nil
}

func readCacheLimit(config string) (int64, error) {
	raw, err := os.ReadFile(config)
	if errors.Is(err, fs.ErrNotExist) {
		return defaultCacheBytes, nil
	}
	if err != nil {
		return 0, err
	}
	return decodeCacheLimit(raw)
}

func lockTranscriptCache(root string, repair bool) (func(), error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	name := filepath.Join(root, "writer.lock")
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, fs.ErrExist) && repair {
		info, statErr := os.Stat(name)
		data, readErr := os.ReadFile(name)
		if statErr == nil && readErr == nil {
			pid, e := strconv.Atoi(string(data))
			if (e == nil && pid > 0 && cacheProcessDead(pid)) || ((e != nil || pid <= 0) && time.Since(info.ModTime()) > 30*time.Second) {
				if err = os.Remove(name); err == nil {
					f, err = os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				}
			}
		}
	}
	if errors.Is(err, fs.ErrExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	release := func() { _ = os.Remove(name) }
	_, writeErr := fmt.Fprint(f, os.Getpid())
	if err = errors.Join(writeErr, f.Close()); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

type cacheFileGroup struct {
	key   string
	bytes int64
	last  time.Time
}

func cacheInventory(root string) (map[string]*cacheFileGroup, int64, int, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, 0, 0, err
	}
	groups := map[string]*cacheFileGroup{}
	var used int64
	count := 0
	for _, entry := range entries {
		name := entry.Name()
		key, ext, ok := strings.Cut(name, ".")
		if !ok || !hex64.MatchString(key) || (ext != "json" && ext != "jsonl" && ext != "tmp") {
			continue
		}
		info, e := entry.Info()
		if e != nil || !info.Mode().IsRegular() {
			continue
		}
		g := groups[key]
		if g == nil {
			g = &cacheFileGroup{key: key}
			groups[key] = g
		}
		g.bytes += info.Size()
		used += info.Size()
		if ext == "json" {
			count++
		}
		if info.ModTime().After(g.last) {
			g.last = info.ModTime()
		}
	}
	return groups, used, count, nil
}

func removeCacheGroup(root, key string) error {
	for _, ext := range []string{".json", ".jsonl", ".tmp"} {
		if err := os.Remove(filepath.Join(root, key) + ext); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func pruneCache(root string, limit int64, keep string) error {
	groups, used, _, err := cacheInventory(root)
	if err != nil {
		return err
	}
	order := make([]*cacheFileGroup, 0, len(groups))
	for _, g := range groups {
		if g.key != keep {
			order = append(order, g)
		}
	}
	sort.Slice(order, func(i, j int) bool { return order[i].last.Before(order[j].last) })
	for _, g := range order {
		if used <= limit {
			break
		}
		if err := removeCacheGroup(root, g.key); err != nil {
			return err
		}
		used -= g.bytes
	}
	return nil
}

func (m *Manager) cachePaths(identityDir string) {
	m.cacheRoot = filepath.Join(identityDir, "cache", "claude-sessions")
	m.cacheConfig = filepath.Join(identityDir, "claude-cache.json")
}

// sessionCache reports the cached transcript the next load would read for
// sessionId/subpath at the current Server endpoint. It reads only metadata
// and file sizes, so it neither waits for Manager.mu nor takes the writer
// lock; the worker still verifies the digest and Server prefix when loading.
func (m *Manager) sessionCache(params map[string]any) (any, error) {
	endpoint, _ := params["endpoint"].(string)
	sessionID, _ := params["sessionId"].(string)
	subpath, _ := params["subpath"].(string)
	origin, err := urlOrigin(endpoint)
	if err != nil || sessionID == "" {
		return nil, errors.New("sessionId and a Mira endpoint are required")
	}
	limit, err := readCacheLimit(m.cacheConfig)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"state": "absent", "maxBytes": limit}
	if limit == 0 {
		result["state"] = "disabled"
		return result, nil
	}
	name := filepath.Join(m.cacheRoot, transcriptKey(origin, sessionID, subpath))
	meta := cachedMetadata(name, limit)
	if meta == nil {
		return result, nil
	}
	result["state"] = "cached"
	result["cursor"] = meta.Cursor
	result["prefix"] = meta.Prefix
	result["bytes"] = meta.Bytes
	return result, nil
}

type cacheMetadata struct {
	Version int    `json:"version"`
	Bytes   int64  `json:"bytes"`
	Cursor  int64  `json:"cursor"`
	Prefix  string `json:"prefix"`
	Digest  string `json:"digest"`
}

func transcriptKey(origin, sessionID, subpath string) string {
	var key bytes.Buffer
	enc := json.NewEncoder(&key)
	enc.SetEscapeHTML(false)
	_ = enc.Encode([]string{origin, sessionID, subpath})
	digest := sha256.Sum256(bytes.TrimSuffix(key.Bytes(), []byte("\n")))
	return hex.EncodeToString(digest[:])
}

func cachedMetadata(name string, limit int64) *cacheMetadata {
	raw, err := os.ReadFile(name + ".json")
	var meta cacheMetadata
	if err != nil || json.Unmarshal(raw, &meta) != nil || meta.Version != 1 || meta.Cursor < 1 || meta.Bytes <= 0 || meta.Bytes > limit-cacheReserve || !hex64.MatchString(meta.Prefix) || !hex64.MatchString(meta.Digest) {
		return nil
	}
	if info, err := os.Stat(name + ".jsonl"); err != nil || !info.Mode().IsRegular() || info.Size() < meta.Bytes {
		return nil
	}
	return &meta
}

// urlOrigin matches WHATWG URL.origin for the HTTP(S) endpoints Mira uses.
func urlOrigin(value string) (string, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errors.New("invalid endpoint")
	}
	scheme, host, port := strings.ToLower(parsed.Scheme), strings.ToLower(parsed.Hostname()), parsed.Port()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" && !(scheme == "http" && port == "80" || scheme == "https" && port == "443") {
		host += ":" + port
	}
	return scheme + "://" + host, nil
}
