package clauderuntime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNativeRestoreAndCachedPrefix(t *testing.T) {
	const session = "12345678-1234-4123-a234-abcdef012345"
	const child = "subagents/team/subagents/agent-42"
	entries := map[string][]string{
		"":    {`{"type":"user","unknown":true}`},
		child: {`{"type":"agent_metadata","name":"before"}`, `{"type":"assistant","escaped":"\u0000"}`, `{"type":"agent_metadata","name":"after"}`, `{"type":{"future":true},"opaque":9999999999999999999}`},
	}
	root := t.TempDir()
	store := workerStorage{ctx: context.Background(), endpoint: "https://example.test", sessionID: session, cacheRoot: filepath.Join(root, "cache"), cacheConfig: filepath.Join(root, "limit")}
	var cursors []int
	reject := false
	store.request = func(req *http.Request) (*http.Response, error) {
		h := make(http.Header)
		body := ""
		status := 200
		switch {
		case reject:
			status = 409
		case req.URL.Path == "/subkeys":
			body = `{"subkeys":["` + child + `"]}`
		case req.URL.Path == "/entries":
			q := req.URL.Query()
			data := entries[q.Get("subpath")]
			after, err := strconv.Atoi(q.Get("after"))
			if err != nil {
				t.Fatal(err)
			}
			cursors = append(cursors, after)
			if after > len(data) {
				t.Fatal("invalid cache cursor")
			}
			if after > 0 && q.Get("prefix") != entryHash(data[after-1]) {
				after = 0
			}
			h.Set("X-Mira-Claude-Cache-Version", "1")
			h.Set("X-Mira-Claude-Cache-Start", strconv.Itoa(after))
			h.Set("X-Mira-Claude-Cache-End", strconv.Itoa(len(data)))
			if len(data) > 0 {
				h.Set("X-Mira-Claude-Cache-Prefix", entryHash(data[len(data)-1]))
			}
			if after < len(data) {
				body = strings.Join(data[after:], "\n") + "\n"
			}
		default:
			t.Fatal(req.URL.Path)
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	account := t.TempDir()
	if err := os.WriteFile(filepath.Join(account, ".credentials.json"), []byte(`{"claudeAiOauth":{"refreshToken":"test-private","accessToken":"test-access"},"chatHistoryOauth":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	dir, cleanup, err := store.Restore(t.TempDir(), account)
	if err != nil {
		t.Fatal(err)
	}
	check := func(path, want string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil || string(b) != want {
			t.Fatalf("%s: %s %v", path, b, err)
		}
	}
	base := "projects/mira-session/" + session
	check(base+".jsonl", entries[""][0]+"\n")
	check(base+"/"+child+".jsonl", entries[child][1]+"\n"+entries[child][3]+"\n")
	check(base+"/"+child+".meta.json", `{"name":"after"}`)
	check(".credentials.json", `{"claudeAiOauth":{"accessToken":"test-access"}}`)
	cleanup()
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("private resume directory still present")
	}
	entries[""] = append(entries[""], `{"type":"assistant","nested":{"n":9}}`)
	cursors = nil
	dir, cleanup, err = store.Restore(t.TempDir(), account)
	if err != nil {
		t.Fatal(err)
	}
	check(base+".jsonl", strings.Join(entries[""], "\n")+"\n")
	cleanup()
	if fmt.Sprint(cursors) != "[1 4]" {
		t.Fatal(cursors)
	}
	key := transcriptKey(store.endpoint, session, "")
	if err = os.WriteFile(filepath.Join(store.cacheRoot, key+".jsonl"), []byte(strings.Repeat("x", 400)), 0600); err != nil {
		t.Fatal(err)
	}
	cursors = nil
	_, cleanup, err = store.Restore(t.TempDir(), account)
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	if fmt.Sprint(cursors) != "[0 4]" {
		t.Fatal(cursors)
	}
	reject = true
	_, _, err = store.Restore(t.TempDir(), account)
	if err == nil {
		t.Fatal("unconfirmed cache used while remote storage unavailable")
	}
}

func entryHash(raw string) string {
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

func TestNativeTranscriptMirrorRetryAndPath(t *testing.T) {
	const session = "12345678-1234-4123-a234-abcdef012345"
	account := t.TempDir()
	store := workerStorage{ctx: context.Background(), sessionID: session}
	var uris, bodies []string
	store.request = func(req *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		uris = append(uris, req.URL.RequestURI())
		bodies = append(bodies, string(raw))
		if req.URL.Query().Get("subpath") != "subagents/agent-42" || req.URL.Query().Get("operationId") == "" {
			t.Fatal(req.URL)
		}
		code := 200
		if len(uris) == 1 {
			code = 503
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	}
	frame := func(path string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"filePath": path, "entries": []json.RawMessage{json.RawMessage(`{"type":"user","n":9223372036854775807}`)}})
		return raw
	}
	filename := filepath.Join(account, "projects", "project", session, "subagents", "agent-42.jsonl")
	if err := store.Mirror(account, frame(filename)); err != nil {
		t.Fatal(err)
	}
	if len(uris) != 2 || uris[0] != uris[1] || bodies[0] != bodies[1] || bodies[0] != `{"type":"user","n":9223372036854775807}`+"\n" {
		t.Fatal(uris, bodies)
	}
	if err := os.MkdirAll(filepath.Join(account, "projects"), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked-account")
	if err := os.Symlink(account, link); err == nil {
		if err = store.Mirror(link, frame(filename)); err != nil {
			t.Fatalf("canonical mirror beneath linked account: %v", err)
		}
	}
	if err := store.Mirror(account, frame(filepath.Join(account, "..", "elsewhere.jsonl"))); err == nil {
		t.Fatal("unexpected mirror path accepted")
	}
}

func TestNativeEventFailureAllowsTerminalReport(t *testing.T) {
	store := newWorkerStorage(context.Background(), &workerChannel{}, map[string]any{"eventBatchV1": true})
	defer store.Close()
	var calls int
	store.request = func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return &http.Response{StatusCode: 409, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	if err := store.Event(map[string]string{"type": "mira_user"}, ""); err == nil {
		t.Fatal("missing storage failure")
	}
	if err := store.Flush(); err == nil {
		t.Fatal("forgot storage failure")
	}
	if err := store.Event(map[string]any{"type": "mira_completed", "degraded": true}, ""); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal(calls)
	}
}

func TestCacheReapsAbandonedWriter(t *testing.T) {
	m := New(t.TempDir())
	defer m.Close()
	if err := os.MkdirAll(m.cacheRoot, 0700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(m.cacheRoot, "writer.lock")
	if err := os.WriteFile(lock, []byte("2000000000"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.cacheCall("cache-status", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("abandoned worker lock remains")
	}
}

func TestResumeSettingsSnapshotAndCredentialRotation(t *testing.T) {
	account, config := t.TempDir(), t.TempDir()
	raw := []byte("\xef\xbb\xbf" + `{"enabledPlugins":{"plugin":true},"env":{"CLAUDE_CONFIG_DIR":"/other","CLAUDE_CODE_PROJECT_DIR_NAME":"other","KEEP":"yes"},"unknown":[true]}`)
	original := filepath.Join(t.TempDir(), "fixture.json")
	if err := os.WriteFile(original, raw, 0600); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(account, "settings.json")
	if err := os.Symlink(original, settings); err != nil {
		// Creating symlinks requires privileges on older Windows hosts.
		if err = os.WriteFile(settings, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyResumeSettings(account, config); err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(config, "settings.json")
	copied, err := os.ReadFile(copyPath)
	if err != nil || string(copied) != `{"env":{"KEEP":"yes"},"unknown":[true]}` {
		t.Fatalf("resume settings %s %v", copied, err)
	}
	if info, err := os.Lstat(copyPath); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("private settings file expected: %v %v", info, err)
	}
	source, err := os.ReadFile(settings)
	if err != nil || !bytes.Equal(raw, source) {
		t.Fatalf("settings source changed: %v", err)
	}
	accountFile, localFile := filepath.Join(account, ".credentials.json"), filepath.Join(config, ".credentials.json")
	writeToken := func(token string) {
		t.Helper()
		content := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":%q,"refreshToken":"fixture-refresh"},"mcpOAuth":{"version":1}}`, token)
		if err := writeOAuthStoreAtomic(accountFile, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	writeToken("old")
	stop, err := watchResumeCredential(account, config)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err = writeOAuthStoreAtomic(localFile, []byte(`{"claudeAiOauth":{"accessToken":"old"},"mcpOAuth":{"version":2},"addedByCLI":true}`)); err != nil {
		t.Fatal(err)
	}
	writeToken("new")
	timeout := time.Now().Add(5 * time.Second)
	for {
		got, err := os.ReadFile(localFile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(got), `"new"`) {
			if string(got) != `{"addedByCLI":true,"claudeAiOauth":{"accessToken":"new"},"mcpOAuth":{"version":2}}` {
				t.Fatalf("private store changed: %s", got)
			}
			break
		}
		if time.Now().After(timeout) {
			t.Fatal("account credential did not rotate")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
