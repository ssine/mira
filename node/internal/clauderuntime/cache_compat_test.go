package clauderuntime

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
)

func TestCacheCompatibilityOnRestore(t *testing.T) {
	m := New(t.TempDir())
	defer m.Close()
	store := workerStorage{ctx: context.Background(), endpoint: "https://server.test", sessionID: "a", cacheRoot: m.cacheRoot, cacheConfig: m.cacheConfig}
	rows := []string{`{"uuid":"one","unknown":{"unicode":"中文🎉\u0000"}}`}
	dest := filepath.Join(t.TempDir(), "fresh.jsonl")
	legacy, short := false, false
	var cursor int
	store.request = func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		var err error
		cursor, err = strconv.Atoi(q.Get("after"))
		if err != nil {
			return nil, err
		}
		start := cursor
		if legacy || start > len(rows) || start > 0 && q.Get("prefix") != entryHash(rows[start-1]) {
			start = 0
		}
		body := ""
		if !short && start < len(rows) {
			body = strings.Join(rows[start:], "\n") + "\n"
		}
		h := make(http.Header)
		if !legacy {
			h.Set("X-Mira-Claude-Cache-Version", "1")
			h.Set("X-Mira-Claude-Cache-Start", strconv.Itoa(start))
			h.Set("X-Mira-Claude-Cache-End", strconv.Itoa(len(rows)))
			h.Set("X-Mira-Claude-Cache-Prefix", entryHash(rows[len(rows)-1]))
		}
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(iotest.OneByteReader(strings.NewReader(body)))}, nil
	}
	load := func(expected int) {
		t.Helper()
		if _, err := store.loadTranscript("", dest); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(dest)
		if err != nil || string(raw) != strings.Join(rows, "\n")+"\n" || cursor != expected {
			t.Fatalf("cursor=%d data=%q err=%v", cursor, raw, err)
		}
	}
	load(0)
	load(1)
	file := filepath.Join(m.cacheRoot, transcriptKey(store.endpoint, "a", "")+".jsonl")
	before, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	tail, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tail.WriteString(`{"partial":`)
	tail.Close()
	if err != nil {
		t.Fatal(err)
	}
	rows = append(rows, `{"uuid":"two"}`)
	load(1)
	after, err := os.Stat(file)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("incremental write replaced the whole file", err)
	}
	committed, _ := os.ReadFile(file)
	if string(committed) != strings.Join(rows, "\n")+"\n" {
		t.Fatal("torn tail retained")
	}
	rows = []string{`{"uuid":"replacement"}`}
	load(2)
	legacy = true
	load(1)
	legacy = false
	rows = append(rows, `{"uuid":"second"}`)
	short = true
	if _, err := store.loadTranscript("", dest); err == nil {
		t.Fatal("accepted truncated authoritative stream")
	}
	short = false
	for _, damage := range []string{"truncated", "missing"} {
		if damage == "missing" {
			err = os.Remove(file)
		} else {
			err = os.Truncate(file, 3)
		}
		if err != nil {
			t.Fatal(err)
		}
		load(0)
	}
	if _, err = m.cacheCall("cache-configure", 5000); err != nil {
		t.Fatal(err)
	}
	rows = append(rows, `{"text":"`+strings.Repeat("x", 500)+`"}`)
	load(2)
	store.sessionID = "b"
	load(0)
	store.sessionID = "a"
	load(0)
	rows = append(rows, `{"text":"`+strings.Repeat("x", 5100)+`"}`)
	load(3)
	for _, limit := range []any{-1, 0.1, "42", float64(1 << 53)} {
		if _, err = m.cacheCall("cache-configure", limit); err == nil {
			t.Fatal("accepted invalid budget", limit)
		}
	}
	if _, err = m.cacheCall("cache-configure", 0); err != nil {
		t.Fatal(err)
	}
	load(0)
	if _, err = os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("disabled cache retained a transcript", err)
	}
}

func TestCacheConcurrentWritersAndPendingCleanup(t *testing.T) {
	m := New(t.TempDir())
	defer m.Close()
	if _, err := m.cacheCall("cache-configure", 5000); err != nil {
		t.Fatal(err)
	}
	text := `{"text":"` + strings.Repeat("x", 500) + `"}`
	read := func(*http.Request) (*http.Response, error) {
		h := make(http.Header)
		h.Set("X-Mira-Claude-Cache-Version", "1")
		h.Set("X-Mira-Claude-Cache-Start", "0")
		h.Set("X-Mira-Claude-Cache-End", "1")
		h.Set("X-Mira-Claude-Cache-Prefix", entryHash(text))
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(text + "\n"))}, nil
	}
	load := func(id string) {
		t.Helper()
		s := workerStorage{ctx: context.Background(), endpoint: "https://server.test", sessionID: id, cacheRoot: m.cacheRoot, cacheConfig: m.cacheConfig, request: read}
		if _, err := s.loadTranscript("", filepath.Join(t.TempDir(), "file")); err != nil {
			t.Error(err)
		}
	}
	load("first")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Go(func() { load(strconv.Itoa(i)) })
	}
	wg.Wait()
	state, err := m.cacheCall("cache-status", nil)
	if err != nil || state.(map[string]any)["usedBytes"].(float64) > 5000 {
		t.Fatal(state, err)
	}
	lock := filepath.Join(m.cacheRoot, "writer.lock")
	if err = os.WriteFile(lock, []byte(fmt.Sprint(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	load("busy")
	state, err = m.cacheCall("cache-configure", 0)
	if err != nil || state.(map[string]any)["cleanupPending"] != true {
		t.Fatal(state, err)
	}
	if err = os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	if err = os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	state, err = m.cacheCall("cache-status", nil)
	if err != nil || state.(map[string]any)["usedBytes"] != float64(0) {
		t.Fatal(state, err)
	}
}
