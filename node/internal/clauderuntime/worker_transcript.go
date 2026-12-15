package clauderuntime

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// The native CLI emits a mirror only after it has written the local transcript.
// Its absolute path identifies either the root or a child below that session.
func (s *workerStorage) Mirror(configDir string, raw json.RawMessage) error {
	var frame struct {
		FilePath string
		Entries  []json.RawMessage
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		return err
	}
	projects := filepath.Join(configDir, "projects")
	rel, err := filepath.Rel(projects, frame.FilePath)
	if err != nil || !filepath.IsLocal(rel) {
		// Claude can report the physical path for a symlinked account or
		// projects directory. Resolve only the trusted root; the reported
		// filename is a label and never authorizes a filesystem read.
		physical, resolveErr := filepath.EvalSymlinks(projects)
		if resolveErr != nil {
			return errors.New("Claude mirror path is outside account projects")
		}
		rel, err = filepath.Rel(physical, frame.FilePath)
		if err != nil || !filepath.IsLocal(rel) {
			return errors.New("Claude mirror path is outside account projects")
		}
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	subpath := ""
	switch {
	case len(parts) == 2 && parts[1] == s.sessionID+".jsonl":
	case len(parts) >= 4 && parts[1] == s.sessionID:
		subpath = strings.TrimSuffix(strings.Join(parts[2:], "/"), ".jsonl")
		if !validWorkerSubpath(subpath) {
			return errors.New("invalid Claude mirror subpath")
		}
	default:
		return errors.New("unexpected Claude mirror session")
	}
	if len(frame.Entries) == 0 {
		return nil
	}
	var body bytes.Buffer
	for _, entry := range frame.Entries {
		if len(entry) == 0 || entry[0] != '{' {
			return errors.New("invalid native Claude transcript entry")
		}
		if err := json.Compact(&body, entry); err != nil {
			return err
		}
		body.WriteByte('\n')
	}
	q := url.Values{"subpath": {subpath}, "operationId": {uuid.NewString()}}
	return s.post("/entries?"+q.Encode(), body.Bytes())
}

func validWorkerSubpath(path string) bool {
	_, err := filepath.Localize(path)
	return path != "." && err == nil && !strings.ContainsAny(path, "\\\x00")
}

// Mirror data never contains a credential suitable for reading server history.
// Every resume obtains the current root, child list and missing suffixes over
// the authenticated, turn-bound connection before the CLI sees its files.
func (s *workerStorage) Restore(_ string, accountConfig string) (string, func(), error) {
	if !accountIDPattern.MatchString(s.sessionID) {
		return "", nil, errors.New("invalid Claude session ID")
	}
	dir, err := os.MkdirTemp("", "mira-claude-resume-")
	if err != nil {
		return "", nil, err
	}
	complete := false
	defer func() {
		if !complete {
			os.RemoveAll(dir)
		}
	}()
	project := filepath.Join(dir, "projects", "mira-session")
	if err = os.MkdirAll(project, 0700); err != nil {
		return "", nil, err
	}
	root := filepath.Join(project, s.sessionID+".jsonl")
	count, err := s.loadTranscript("", root)
	if err != nil {
		return "", nil, err
	}
	if count == 0 {
		return "", nil, errors.New("no acknowledged Claude transcript is available to resume")
	}
	if err = s.restoreChildren(project); err != nil {
		return "", nil, err
	}
	if err = copyResumeSettings(accountConfig, dir); err != nil {
		return "", nil, err
	}
	stop, err := watchResumeCredential(accountConfig, dir)
	if err != nil {
		return "", nil, err
	}
	cleanup := sync.OnceFunc(func() { stop(); _ = os.RemoveAll(dir) })
	complete = true
	return dir, cleanup, nil
}

func (s *workerStorage) restoreChildren(project string) error {
	resp, err := s.get("/subkeys")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var keys struct{ Subkeys []string }
	if err = json.NewDecoder(resp.Body).Decode(&keys); err != nil {
		return err
	}
	for _, key := range keys.Subkeys {
		if !validWorkerSubpath(key) {
			return errors.New("invalid Claude history subpath")
		}
		base := filepath.Join(project, s.sessionID, filepath.FromSlash(key))
		if err = os.MkdirAll(filepath.Dir(base), 0700); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(filepath.Dir(base), ".transcript-")
		if err != nil {
			return err
		}
		tmp.Close()
		_, err = s.loadTranscript(key, tmp.Name())
		if err == nil {
			err = materializeChild(tmp.Name(), base)
		}
		os.Remove(tmp.Name())
		if err != nil {
			return err
		}
	}
	return nil
}

func materializeChild(spool, base string) error {
	in, err := os.Open(spool)
	if err != nil {
		return err
	}
	defer in.Close()
	var output *os.File
	var meta json.RawMessage
	_, err = readTranscript(in, func(raw []byte) error {
		var kind struct{ Type json.RawMessage }
		if err := json.Unmarshal(raw, &kind); err != nil {
			return err
		}
		var recordType string
		_ = json.Unmarshal(kind.Type, &recordType)
		if recordType == "agent_metadata" {
			meta = append(meta[:0], raw...)
			return nil
		}
		if output == nil {
			output, err = os.OpenFile(base+".jsonl", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
		}
		if _, err := output.Write(raw); err != nil {
			return err
		}
		_, err := output.Write([]byte{'\n'})
		return err
	})
	if output != nil {
		err = errors.Join(err, output.Close())
	}
	if err != nil || meta == nil {
		return err
	}
	var record map[string]json.RawMessage
	if err = json.Unmarshal(meta, &record); err != nil {
		return err
	}
	delete(record, "type")
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return os.WriteFile(base+".meta.json", raw, 0600)
}

func readTranscript(r io.Reader, write func([]byte) error) (int64, error) {
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 64<<10), 64<<20)
	var n int64
	for scan.Scan() {
		raw := bytes.TrimSpace(scan.Bytes())
		if len(raw) == 0 {
			continue
		}
		if raw[0] != '{' || !json.Valid(raw) {
			return 0, errors.New("invalid Claude transcript JSON")
		}
		if err := write(raw); err != nil {
			return 0, err
		}
		n++
	}
	return n, scan.Err()
}

// loadTranscript snapshots the committed local prefix, verifies its digest,
// then validates its cursor with the Server. A fresh private file keeps a
// racing cache eviction or replacement from changing the bytes we resume.
func (s *workerStorage) loadTranscript(subpath, dest string) (int64, error) {
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	cacheEnabled := s.cacheRoot != "" && s.cacheConfig != ""
	var cached *cacheMetadata
	key := ""
	q := url.Values{"subpath": {subpath}}
	if cacheEnabled {
		origin, err := urlOrigin(s.endpoint)
		if err != nil {
			return 0, err
		}
		key = transcriptKey(origin, s.sessionID, subpath)
		if limit, err := readCacheLimit(s.cacheConfig); err == nil {
			cached = snapshotCache(filepath.Join(s.cacheRoot, key), limit, f)
		}
		q.Set("cache", "1")
		q.Set("after", "0")
		q.Set("prefix", "")
		if cached != nil {
			q.Set("after", strconv.FormatInt(cached.Cursor, 10))
			q.Set("prefix", cached.Prefix)
		}
	}
	resp, err := s.get("/entries?" + q.Encode())
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	version := resp.Header.Get("X-Mira-Claude-Cache-Version")
	var start, end int64
	prefix := resp.Header.Get("X-Mira-Claude-Cache-Prefix")
	if version != "" {
		var err1, err2 error
		start, err1 = strconv.ParseInt(resp.Header.Get("X-Mira-Claude-Cache-Start"), 10, 64)
		end, err2 = strconv.ParseInt(resp.Header.Get("X-Mira-Claude-Cache-End"), 10, 64)
		if err1 != nil || err2 != nil || version != "1" || start < 0 || end < start || start > 0 && (cached == nil || cached.Cursor != start) || end > 0 && !hex64.MatchString(prefix) {
			return 0, errors.New("invalid Claude cache response")
		}
	}
	if start == 0 {
		cached = nil
		if err = f.Truncate(0); err != nil {
			return 0, err
		}
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return 0, err
		}
	}
	w := bufio.NewWriterSize(f, 64<<10)
	n, err := readTranscript(resp.Body, func(line []byte) error {
		if _, err := w.Write(line); err != nil {
			return err
		}
		return w.WriteByte('\n')
	})
	if err != nil {
		return 0, err
	}
	if err = w.Flush(); err != nil {
		return 0, err
	}
	n += start
	if version != "" && n != end {
		return 0, errors.New("incomplete Claude transcript")
	}
	if cacheEnabled && version != "" {
		_ = s.saveCache(f, key, n, prefix, cached)
	}
	return n, nil
}

func snapshotCache(name string, limit int64, dest *os.File) *cacheMetadata {
	meta := cachedMetadata(name, limit)
	if meta == nil {
		return nil
	}
	in, err := os.Open(name + ".jsonl")
	if err != nil {
		return nil
	}
	defer in.Close()
	hash := sha256.New()
	w := bufio.NewWriterSize(dest, 64<<10)
	r := io.TeeReader(io.LimitReader(in, meta.Bytes), io.MultiWriter(w, hash))
	n, err := readTranscript(r, func([]byte) error { return nil })
	if err != nil || w.Flush() != nil || n != meta.Cursor || hex.EncodeToString(hash.Sum(nil)) != meta.Digest {
		return nil
	}
	nbytes, err := dest.Seek(0, io.SeekCurrent)
	if err != nil || nbytes != meta.Bytes {
		return nil
	}
	return meta
}

func (s *workerStorage) saveCache(spool *os.File, key string, count int64, prefix string, prior *cacheMetadata) error {
	release, err := lockTranscriptCache(s.cacheRoot, false)
	if err != nil || release == nil {
		return err
	}
	defer release()
	limit, err := readCacheLimit(s.cacheConfig)
	if err != nil {
		return err
	}
	size, err := spool.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if count == 0 || size > limit-cacheReserve {
		if err = removeCacheGroup(s.cacheRoot, key); err != nil {
			return err
		}
		return pruneCache(s.cacheRoot, limit, "")
	}
	name := filepath.Join(s.cacheRoot, key)
	start := int64(0)
	if prior != nil {
		if current := cachedMetadata(name, limit); current != nil && *current == *prior {
			start = prior.Bytes
		}
	}
	if start == 0 {
		if err = removeCacheGroup(s.cacheRoot, key); err != nil {
			return err
		}
	}
	groups, _, _, err := cacheInventory(s.cacheRoot)
	if err != nil {
		return err
	}
	budget := limit - size - cacheReserve
	if current := groups[key]; current != nil {
		budget += min(current.bytes, start+cacheReserve)
	}
	if err = pruneCache(s.cacheRoot, budget, key); err != nil {
		return err
	}
	out, err := os.OpenFile(name+".jsonl", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer out.Close()
	// Roll back a torn previous append before publishing new metadata.
	if err = out.Truncate(start); err != nil {
		return err
	}
	if _, err = out.Seek(start, io.SeekStart); err != nil {
		return err
	}
	if _, err = spool.Seek(0, io.SeekStart); err != nil {
		return err
	}
	hash := sha256.New()
	if _, err = io.CopyN(hash, spool, start); err != nil {
		return err
	}
	if _, err = io.Copy(io.MultiWriter(hash, out), spool); err != nil {
		return err
	}
	if err = out.Sync(); err != nil {
		return err
	}
	meta := cacheMetadata{Version: 1, Bytes: size, Cursor: count, Prefix: prefix, Digest: hex.EncodeToString(hash.Sum(nil))}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err = os.WriteFile(name+".tmp", raw, 0600); err != nil {
		return err
	}
	return os.Rename(name+".tmp", name+".json")
}

func copyResumeSettings(account, dir string) error {
	if account == "" {
		return errors.New("missing Claude account config directory")
	}
	names := []string{".claude.json", ".config.json", "settings.json", "cowork_settings.json"}
	for _, suffix := range []string{"", "-staging-oauth", "-local-oauth", "-custom-oauth"} {
		if suffix != "" {
			names = append(names, ".claude"+suffix+".json")
		}
		names = append(names, filepath.Join("state", "hybrid-settings"+suffix+".json"))
	}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(account, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if name == "settings.json" || name == "cowork_settings.json" {
			// A legacy settings override must not redirect this private resume
			// back to the ordinary account's transcript directory.
			var settings map[string]json.RawMessage
			if json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &settings) == nil && settings != nil {
				for _, key := range []string{"enabledPlugins", "extraKnownMarketplaces", "additionalMarketplaces"} {
					delete(settings, key)
				}
				var env map[string]json.RawMessage
				if json.Unmarshal(settings["env"], &env) == nil && env != nil {
					delete(env, "CLAUDE_CONFIG_DIR")
					delete(env, "CLAUDE_CODE_PROJECT_DIR_NAME")
					settings["env"], _ = json.Marshal(env)
				}
				data, _ = json.Marshal(settings)
			}
		}
		to := filepath.Join(dir, name)
		if err = os.MkdirAll(filepath.Dir(to), 0700); err != nil {
			return err
		}
		if err = os.WriteFile(to, data, 0600); err != nil {
			return err
		}
	}
	return nil
}

// A resumed CLI gets only a short-lived access token. The Node remains the
// sole refresh owner; atomically propagate account rotations into this one
// worker's private directory and stop the watcher before deleting it.
func watchResumeCredential(account, dir string) (func(), error) {
	last := [32]byte{}
	update := func() error {
		raw, err := os.ReadFile(filepath.Join(account, ".credentials.json"))
		target := filepath.Join(dir, ".credentials.json")
		if errors.Is(err, fs.ErrNotExist) {
			last = [32]byte{}
			if err = os.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		}
		if err != nil {
			return err
		}
		hash := sha256.Sum256(raw)
		if hash == last {
			return nil
		}
		var cred map[string]json.RawMessage
		if err = json.Unmarshal(raw, &cred); err != nil {
			return errors.New("invalid Claude account credential file")
		}
		delete(cred, "chatHistoryOauth")
		for _, k := range []string{"claudeAiOauth", "hybridOauth", "hybridGatewayIdp"} {
			var part map[string]json.RawMessage
			if json.Unmarshal(cred[k], &part) == nil && part != nil {
				delete(part, "refreshToken")
				cred[k], _ = json.Marshal(part)
			}
		}
		// The resumed CLI can acquire or update MCP credentials in its own
		// store. Subsequent account renewals replace only the Claude OAuth
		// record, leaving the rest of that private store intact.
		if last != ([32]byte{}) {
			previous, readErr := os.ReadFile(target)
			if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
				return readErr
			}
			var local map[string]json.RawMessage
			if readErr == nil && json.Unmarshal(previous, &local) == nil && local != nil {
				if oauth, ok := cred["claudeAiOauth"]; ok {
					local["claudeAiOauth"] = oauth
				} else {
					delete(local, "claudeAiOauth")
				}
				cred = local
			}
		}
		data, err := json.Marshal(cred)
		if err != nil {
			return err
		}
		if err = writeOAuthStoreAtomic(target, data); err != nil {
			return err
		}
		last = hash
		return nil
	}
	if err := update(); err != nil {
		return nil, fmt.Errorf("prepare resumed Claude account: %w", err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				_ = update()
			case <-stop:
				return
			}
		}
	}()
	return func() { close(stop); <-done }, nil
}
