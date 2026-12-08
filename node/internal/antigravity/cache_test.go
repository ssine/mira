package antigravity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func seedCachedSession(t *testing.T, m *Manager, sessionID, turnID, nativeID string, payloadBytes, brainBytes int, modTime time.Time) {
	t.Helper()
	dir := m.sessionDir(sessionID)
	native := filepath.Join(dir, "home", ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(native, "conversations"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(native, "brain", nativeID, "scratch"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(native, "conversations", nativeID+".db"), make([]byte, payloadBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	if brainBytes > 0 {
		if err := os.WriteFile(filepath.Join(native, "brain", nativeID, "scratch", "tmp.bin"), make([]byte, brainBytes), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	meta := sessionCacheMeta{
		Version:        1,
		SessionID:      sessionID,
		TurnID:         turnID,
		NativeID:       nativeID,
		RuntimeVersion: Version,
		Format:         "zstd-v2",
		ManifestHash:   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ContentSHA256:  "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		UpdatedAt:      modTime.UTC().Format(time.RFC3339Nano),
	}
	raw, _ := json.Marshal(meta)
	metaPath := filepath.Join(dir, cacheMetaName)
	if err := os.WriteFile(metaPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err == nil {
			_ = os.Chtimes(p, modTime, modTime)
		}
		return nil
	})
}

func TestAntigravityCacheSettingsPersistAndEvictLRU(t *testing.T) {
	root := t.TempDir()
	m := New(root, nil)
	ctx := context.Background()

	val, err := m.Call(ctx, map[string]any{"action": "cache-status"})
	if err != nil {
		t.Fatal(err)
	}
	st := val.(map[string]any)
	if st["maxBytes"].(int64) != DefaultCacheBytes || st["entries"].(int) != 0 {
		t.Fatalf("unexpected default status: %+v", st)
	}

	s1 := "11111111-1111-4111-8111-111111111111"
	s2 := "22222222-2222-4222-8222-222222222222"
	s3 := "33333333-3333-4333-8333-333333333333"
	t1 := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	t2 := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	t3 := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	now := time.Now()
	seedCachedSession(t, m, s1, t1, t1, 4096, 2048, now.Add(-3*time.Hour))
	seedCachedSession(t, m, s2, t2, t2, 4096, 1024, now.Add(-2*time.Hour))
	seedCachedSession(t, m, s3, t3, t3, 4096, 512, now.Add(-1*time.Hour))

	// Add a read-only file inside s1 (like Go module cache) to verify forced cleanup.
	roDir := filepath.Join(m.sessionDir(s1), "home", "go", "pkg", "mod")
	if err := os.MkdirAll(roDir, 0o700); err != nil {
		t.Fatal(err)
	}
	roFile := filepath.Join(roDir, "mod.go")
	if err := os.WriteFile(roFile, []byte("package mod"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o500); err != nil {
		t.Fatal(err)
	}
	// Restore old mtime on s1 so it remains oldest for LRU eviction.
	_ = os.Chtimes(filepath.Join(m.sessionDir(s1), cacheMetaName), now.Add(-3*time.Hour), now.Add(-3*time.Hour))

	// Inspect cache-session on s2.
	obsVal, err := m.Call(ctx, map[string]any{"action": "cache-session", "sessionId": s2})
	if err != nil {
		t.Fatal(err)
	}
	obs := obsVal.(map[string]any)
	if obs["state"] != "cached" || obs["turnId"] != t2 || obs["brainBytes"].(int64) != 1024 {
		t.Fatalf("unexpected cache-session: %+v", obs)
	}

	// Mark s2 active and set budget tight enough to evict s1 (and want s2), verifying active session is protected.
	m.mu.Lock()
	m.activeSessions[s2] = t2
	m.mu.Unlock()
	obsActive, err := m.Call(ctx, map[string]any{"action": "cache-session", "sessionId": s2})
	if err != nil || obsActive.(map[string]any)["state"] != "running" {
		t.Fatalf("expected running session state, got %+v err=%v", obsActive, err)
	}

	// Set budget to 8000 bytes: s1 (oldest, ~6.4 KiB) must be evicted even with read-only files;
	// s2 is active so kept; s3 (~4.9 KiB) + s2 (~5.4 KiB) > 8000 so s3 also gets evicted to fit under budget.
	cfgVal, err := m.Call(ctx, map[string]any{"action": "cache-configure", "maxBytes": float64(8000)})
	if err != nil {
		t.Fatal(err)
	}
	cfg := cfgVal.(map[string]any)
	if cfg["maxBytes"].(int64) != 8000 {
		t.Fatalf("expected maxBytes=8000, got %+v", cfg)
	}
	if _, err := os.Stat(m.sessionDir(s1)); !os.IsNotExist(err) {
		t.Fatalf("expected oldest session s1 (with read-only files) to be evicted")
	}
	if _, err := os.Stat(m.sessionDir(s2)); err != nil {
		t.Fatalf("active session s2 must not be evicted: %v", err)
	}

	// Release active session s2 and disable cache (maxBytes=0); verify persistence across restart.
	m.mu.Lock()
	delete(m.activeSessions, s2)
	m.mu.Unlock()
	if _, err := m.Call(ctx, map[string]any{"action": "cache-configure", "maxBytes": float64(0)}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.sessionDir(s2)); !os.IsNotExist(err) {
		t.Fatalf("expected s2 removed when maxBytes=0")
	}
	m.Close()

	restarted := New(root, nil)
	defer restarted.Close()
	afterVal, err := restarted.Call(ctx, map[string]any{"action": "cache-status"})
	if err != nil {
		t.Fatal(err)
	}
	after := afterVal.(map[string]any)
	if after["maxBytes"].(int64) != 0 || after["entries"].(int) != 0 || after["usedBytes"].(int64) != 0 {
		t.Fatalf("expected disabled empty cache after restart, got %+v", after)
	}
	obsDisabled, err := restarted.Call(ctx, map[string]any{"action": "cache-session", "sessionId": s2})
	if err != nil || obsDisabled.(map[string]any)["state"] != "disabled" {
		t.Fatalf("expected disabled state, got %+v err=%v", obsDisabled, err)
	}
}
