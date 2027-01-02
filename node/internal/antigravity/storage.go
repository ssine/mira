//go:build !android

package antigravity

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"modernc.org/sqlite"
)

const (
	agyPartSize      = 1 << 20
	agyFormatRawV1   = "raw-v1"
	agyFormatZstdV2  = "zstd-v2"
	agyFormatDeltaV2 = "delta-v2"
	agyMaxDeltaChain = 64
	agyMaxDeltaRatio = 2.5
)

var (
	agyUUIDPattern     = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
	agyDBNameRE        = regexp.MustCompile(`^conversations/` + agyUUIDPattern + `\.db$`)
	agyAnnotationRE    = regexp.MustCompile(`^annotations/` + agyUUIDPattern + `\.pbtxt$`)
	agyLegacyBrainRE   = regexp.MustCompile(`^brain/` + agyUUIDPattern + `/`)
	agyHex64RE         = regexp.MustCompile(`^[0-9a-f]{64}$`)
	agyRedirectBlocked = errors.New("redirects are not allowed")
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func randomUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func safeCheckpointName(name string, allowLegacyBrain bool) (string, error) {
	allowed := agyDBNameRE.MatchString(name) || agyAnnotationRE.MatchString(name) || (allowLegacyBrain && agyLegacyBrainRE.MatchString(name))
	if !allowed || strings.ContainsAny(name, "\\:") {
		return "", errors.New("Invalid native checkpoint path")
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("Invalid native checkpoint path")
		}
		for i := 0; i < len(seg); i++ {
			if seg[i] < 0x20 {
				return "", errors.New("Invalid native checkpoint path")
			}
		}
	}
	return name, nil
}

type agyStoreClient struct {
	baseURL    *url.URL
	credential string
	httpClient *http.Client
}

func newAgyStoreClient(endpoint, credential, turn string) (*agyStoreClient, error) {
	base, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	rel, err := url.Parse("/v1/antigravity/storage/" + turn + "/")
	if err != nil {
		return nil, err
	}
	return &agyStoreClient{
		baseURL:    base.ResolveReference(rel),
		credential: credential,
		httpClient: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return agyRedirectBlocked },
		},
	}, nil
}

func (s *agyStoreClient) request(ctx context.Context, part, method string, body []byte) ([]byte, error) {
	rel, err := url.Parse(part)
	if err != nil {
		return nil, err
	}
	target := s.baseURL.ResolveReference(rel).String()
	deadline := time.Now().Add(65 * time.Second)
	for {
		reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		var r io.Reader
		if body != nil {
			r = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(reqCtx, method, target, r)
		if err != nil {
			cancel()
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+s.credential)
		resp, err := s.httpClient.Do(req)
		if err != nil {
			cancel()
			if errors.Is(err, agyRedirectBlocked) {
				return nil, err
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if time.Now().After(deadline) {
				return nil, errors.New("Mira storage unavailable")
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}
		data, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		cancel()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && readErr == nil {
			return data, nil
		}
		if readErr == nil && (resp.StatusCode < 500 || time.Now().After(deadline)) {
			op, _, _ := strings.Cut(part, "/")
			return nil, fmt.Errorf("Mira storage rejected %s (HTTP %d)", op, resp.StatusCode)
		}
		if time.Now().After(deadline) {
			return nil, errors.New("Mira storage unavailable")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *agyStoreClient) event(ctx context.Context, v any, id string) error {
	if id == "" {
		id = randomUUIDv4()
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.request(ctx, "events/"+id, http.MethodPost, raw)
	return err
}

func finishStartFailure(b map[string]any, turn, reason string) {
	store, err := newAgyStoreClient(str(b, "endpoint"), str(b, "credential"), turn)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = store.finish(ctx, map[string]string{"error": reason})
}

func (s *agyStoreClient) finish(ctx context.Context, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.request(ctx, "finish", http.MethodPost, raw)
	return err
}

type agyChainLink struct {
	TurnID        string `json:"turnId"`
	Format        string `json:"format"`
	Count         int64  `json:"chunks"`
	Bytes         int64  `json:"bytes"`
	Hash          string `json:"hash"`
	ContentSHA256 string `json:"contentSha256,omitempty"`
}

type agyCheckpointMeta struct {
	TurnID        string         `json:"turnId,omitempty"`
	NativeID      string         `json:"nativeId"`
	Version       string         `json:"version"`
	Count         int64          `json:"chunks"`
	Bytes         int64          `json:"bytes"`
	Hash          string         `json:"hash"`
	Error         string         `json:"error,omitempty"`
	Interrupted   bool           `json:"interrupted"`
	Fork          bool           `json:"fork,omitempty"`
	Format        string         `json:"format,omitempty"`
	DeltaBaseTurn string         `json:"deltaBaseTurn,omitempty"`
	ContentSHA256 string         `json:"contentSha256,omitempty"`
	Chain         []agyChainLink `json:"chain,omitempty"`
}

type restoredCheckpoint struct {
	TurnID          string
	NativeID        string
	Fork            bool
	Format          string
	BasePacked      []byte
	ChainLen        int
	ChainDeltaBytes int64
	CacheHit        bool
}

func sqliteFileURI(filePath string, query string) string {
	slashed := filepath.ToSlash(filePath)
	escaped := strings.ReplaceAll(slashed, "%", "%25")
	escaped = strings.ReplaceAll(escaped, "?", "%3f")
	escaped = strings.ReplaceAll(escaped, "#", "%23")
	if query == "" {
		return "file:" + escaped
	}
	return "file:" + escaped + "?" + query
}

type sqliteBackuper interface {
	NewBackup(dstUri string) (*sqlite.Backup, error)
}

func sqliteBackupFile(ctx context.Context, srcPath, dstPath string) error {
	db, err := sql.Open("sqlite", sqliteFileURI(srcPath, "_pragma=busy_timeout(500)&_pragma=query_only(1)"))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(driverConn any) error {
		bkp, ok := driverConn.(sqliteBackuper)
		if !ok {
			return errors.New("SQLite driver does not support online backup")
		}
		b, err := bkp.NewBackup(sqliteFileURI(dstPath, ""))
		if err != nil {
			return err
		}
		_, stepErr := b.Step(-1)
		finErr := b.Finish()
		if stepErr != nil {
			return stepErr
		}
		return finErr
	})
}

func collectNativeFiles(root, rel string, out *[]string) error {
	dir := filepath.Join(root, filepath.FromSlash(rel))
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		name := rel + "/" + entry.Name()
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("Unexpected symlink in native conversation")
		}
		if entry.IsDir() {
			if err := collectNativeFiles(root, name, out); err != nil {
				return err
			}
			continue
		}
		if entry.Type().IsRegular() && (agyDBNameRE.MatchString(name) || agyAnnotationRE.MatchString(name)) {
			safe, err := safeCheckpointName(name, false)
			if err != nil {
				return err
			}
			*out = append(*out, safe)
		}
	}
	return nil
}

// packNativeBuffer packs ONLY conversations/*.db (via SQLite online backup) and
// annotations/*.pbtxt. brain/ stays strictly in the disposable local cache.
func packNativeBuffer(ctx context.Context, root, tempDir, nativeID string) ([]byte, error) {
	var files []string
	for _, dir := range []string{"conversations", "annotations"} {
		if err := collectNativeFiles(root, dir, &files); err != nil {
			return nil, err
		}
	}
	expectedDB := "conversations/" + nativeID + ".db"
	found := false
	var buf bytes.Buffer
	for _, name := range files {
		src := filepath.Join(root, filepath.FromSlash(name))
		readPath := src
		var snapDir string
		if agyDBNameRE.MatchString(name) {
			if name == expectedDB {
				found = true
			}
			var err error
			snapDir, err = os.MkdirTemp(tempDir, "sqlite-")
			if err != nil {
				return nil, err
			}
			dst := filepath.Join(snapDir, "state.db")
			if err := sqliteBackupFile(ctx, src, dst); err != nil {
				_ = os.RemoveAll(snapDir)
				return nil, err
			}
			readPath = dst
		}
		data, err := os.ReadFile(readPath)
		if snapDir != "" {
			_ = os.RemoveAll(snapDir)
		}
		if err != nil {
			return nil, err
		}
		hdr, err := json.Marshal([]any{name, len(data)})
		if err != nil {
			return nil, err
		}
		buf.Write(hdr)
		buf.WriteByte('\n')
		buf.Write(data)
	}
	if !found {
		return nil, errors.New("Native session database is missing")
	}
	return buf.Bytes(), nil
}

func unpackNativeBuffer(buf []byte, root, expectedNativeID string, allowLegacyBrain bool) error {
	expectedDB := "conversations/" + expectedNativeID + ".db"
	found := false
	at := 0
	for at < len(buf) {
		endRel := bytes.IndexByte(buf[at:], '\n')
		if endRel < 0 || endRel > 8192 {
			return errors.New("Invalid checkpoint header")
		}
		var pair []json.RawMessage
		if json.Unmarshal(buf[at:at+endRel], &pair) != nil || len(pair) != 2 {
			return errors.New("Invalid checkpoint header")
		}
		var name string
		var size int64
		if json.Unmarshal(pair[0], &name) != nil || json.Unmarshal(pair[1], &size) != nil {
			return errors.New("Invalid checkpoint header")
		}
		if _, err := safeCheckpointName(name, allowLegacyBrain); err != nil {
			return err
		}
		dataStart := at + endRel + 1
		if size < 0 || int64(dataStart)+size > int64(len(buf)) {
			return errors.New("Invalid native file size")
		}
		filePath := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(filePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, wErr := f.Write(buf[dataStart : dataStart+int(size)])
		cErr := f.Close()
		if wErr != nil {
			return wErr
		}
		if cErr != nil {
			return cErr
		}
		if name == expectedDB {
			found = true
		}
		at = dataStart + int(size)
	}
	if !found {
		return errors.New("Antigravity checkpoint failed verification")
	}
	return nil
}

func clearCacheMetaFile(dir string) {
	if dir == "" {
		return
	}
	_ = os.Remove(filepath.Join(dir, cacheMetaName))
}

func writeCacheMetaFile(dir string, meta sessionCacheMeta) error {
	if dir == "" {
		return nil
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	target := filepath.Join(dir, cacheMetaName)
	staging := target + "." + randomUUIDv4() + ".tmp"
	f, err := os.OpenFile(staging, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		_ = os.Remove(staging)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(staging)
		return err
	}
	if err := os.Rename(staging, target); err != nil {
		_ = os.Remove(staging)
		return err
	}
	return nil
}

func cleanNativeState(root string) error {
	for _, sub := range []string{"conversations", "annotations", "brain"} {
		if err := removeAllForce(filepath.Join(root, sub)); err != nil {
			return err
		}
	}
	return nil
}

func uploadCheckpointPayload(ctx context.Context, store *agyStoreClient, payload []byte) (chunks int64, totalBytes int64, manifestHash string, err error) {
	manifest := sha256.New()
	for at := 0; at < len(payload); at += agyPartSize {
		end := at + agyPartSize
		if end > len(payload) {
			end = len(payload)
		}
		piece := payload[at:end]
		if _, err := store.request(ctx, "parts/"+strconv.FormatInt(chunks, 10), http.MethodPut, piece); err != nil {
			return 0, 0, "", err
		}
		fmt.Fprintln(manifest, sha256Hex(piece))
		chunks++
		totalBytes += int64(len(piece))
	}
	return chunks, totalBytes, hex.EncodeToString(manifest.Sum(nil)), nil
}

func downloadCheckpointParts(ctx context.Context, store *agyStoreClient, prefix string, expectedChunks, expectedBytes int64, expectedHash string) ([]byte, error) {
	if expectedChunks <= 0 || expectedBytes <= 0 {
		return nil, errors.New("Incompatible Antigravity checkpoint")
	}
	manifest := sha256.New()
	var buf bytes.Buffer
	if expectedBytes <= maxDeltaOutputBytes {
		buf.Grow(int(expectedBytes))
	}
	var total int64
	for i := int64(0); i < expectedChunks; i++ {
		block, err := store.request(ctx, prefix+strconv.FormatInt(i, 10), http.MethodGet, nil)
		if err != nil {
			return nil, err
		}
		if len(block) == 0 || len(block) > agyPartSize {
			return nil, errors.New("Invalid checkpoint part size")
		}
		fmt.Fprintln(manifest, sha256Hex(block))
		total += int64(len(block))
		buf.Write(block)
	}
	if total != expectedBytes || hex.EncodeToString(manifest.Sum(nil)) != expectedHash {
		return nil, errors.New("Antigravity checkpoint failed verification")
	}
	return buf.Bytes(), nil
}

func restoreLegacyRawV1(ctx context.Context, store *agyStoreClient, root string, meta agyCheckpointMeta) error {
	manifest := sha256.New()
	var total int64
	var header []byte
	var remaining int64
	var dest *os.File
	found := false
	expectedDB := "conversations/" + meta.NativeID + ".db"
	defer func() {
		if dest != nil {
			_ = dest.Close()
		}
	}()
	for i := int64(0); i < meta.Count; i++ {
		block, err := store.request(ctx, "base/"+strconv.FormatInt(i, 10), http.MethodGet, nil)
		if err != nil {
			return err
		}
		if len(block) == 0 || len(block) > agyPartSize {
			return errors.New("Invalid checkpoint part size")
		}
		fmt.Fprintln(manifest, sha256Hex(block))
		total += int64(len(block))
		for at := 0; at < len(block); {
			if dest == nil {
				endRel := bytes.IndexByte(block[at:], '\n')
				var frag []byte
				if endRel < 0 {
					frag = block[at:]
				} else {
					frag = block[at : at+endRel]
				}
				if len(header)+len(frag) > 8192 {
					return errors.New("Invalid checkpoint header")
				}
				header = append(header, frag...)
				if endRel < 0 {
					break
				}
				var pair []json.RawMessage
				if json.Unmarshal(header, &pair) != nil || len(pair) != 2 {
					return errors.New("Invalid checkpoint header")
				}
				var name string
				var size int64
				if json.Unmarshal(pair[0], &name) != nil || json.Unmarshal(pair[1], &size) != nil {
					return errors.New("Invalid checkpoint header")
				}
				if _, err := safeCheckpointName(name, true); err != nil {
					return err
				}
				if size < 0 {
					return errors.New("Invalid native file size")
				}
				filePath := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
					return err
				}
				f, err := os.OpenFile(filePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if err != nil {
					return err
				}
				dest = f
				remaining = size
				header = header[:0]
				at += endRel + 1
				if name == expectedDB {
					found = true
				}
			}
			n := int64(len(block) - at)
			if remaining < n {
				n = remaining
			}
			if n > 0 {
				if _, err := dest.Write(block[at : at+int(n)]); err != nil {
					return err
				}
			}
			at += int(n)
			remaining -= n
			if remaining == 0 {
				if err := dest.Close(); err != nil {
					dest = nil
					return err
				}
				dest = nil
			}
		}
	}
	if dest != nil || len(header) > 0 || !found || total != meta.Bytes || hex.EncodeToString(manifest.Sum(nil)) != meta.Hash {
		return errors.New("Antigravity checkpoint failed verification")
	}
	return nil
}

func saveCheckpoint(ctx context.Context, store *agyStoreClient, root, tempDir, nativeID, version string, interrupted bool, base *restoredCheckpoint) (agyCheckpointMeta, error) {
	nextPacked, err := packNativeBuffer(ctx, root, tempDir, nativeID)
	if err != nil {
		return agyCheckpointMeta{}, err
	}
	contentSHA := sha256Hex(nextPacked)
	fullZst, err := compressKeyframe(nextPacked)
	if err != nil {
		return agyCheckpointMeta{}, err
	}

	format := agyFormatZstdV2
	deltaBaseTurn := ""
	wirePayload := fullZst

	canDelta := base != nil &&
		len(base.BasePacked) > 0 &&
		base.TurnID != "" &&
		(base.Format == agyFormatZstdV2 || base.Format == agyFormatDeltaV2) &&
		len(nextPacked) <= maxDeltaBaseBytes &&
		len(base.BasePacked) <= maxDeltaBaseBytes &&
		base.ChainLen < agyMaxDeltaChain

	if canDelta {
		deltaBuf, err := encodeDelta(base.BasePacked, nextPacked)
		if err == nil {
			projected := base.ChainDeltaBytes + int64(len(deltaBuf))
			if len(deltaBuf) < len(fullZst) && float64(projected) < float64(len(fullZst))*agyMaxDeltaRatio {
				format = agyFormatDeltaV2
				deltaBaseTurn = base.TurnID
				wirePayload = deltaBuf
			}
		}
	}

	chunks, totalBytes, manifestHash, err := uploadCheckpointPayload(ctx, store, wirePayload)
	if err != nil {
		return agyCheckpointMeta{}, err
	}
	return agyCheckpointMeta{
		NativeID:      nativeID,
		Version:       version,
		Count:         chunks,
		Bytes:         totalBytes,
		Hash:          manifestHash,
		Interrupted:   interrupted,
		Format:        format,
		DeltaBaseTurn: deltaBaseTurn,
		ContentSHA256: contentSHA,
	}, nil
}

func summarizeChain(meta agyCheckpointMeta) (int, int64) {
	if len(meta.Chain) == 0 {
		return 1, 0
	}
	var deltaBytes int64
	for i := 1; i < len(meta.Chain); i++ {
		if meta.Chain[i].Bytes > 0 {
			deltaBytes += meta.Chain[i].Bytes
		}
	}
	return len(meta.Chain), deltaBytes
}

func restoreCheckpoint(ctx context.Context, store *agyStoreClient, root, version, cacheDir string, cacheEnabled bool) (*restoredCheckpoint, error) {
	raw, err := store.request(ctx, "base", http.MethodGet, nil)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if cacheEnabled && cacheDir != "" {
			clearCacheMetaFile(cacheDir)
			if err := cleanNativeState(root); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	var meta agyCheckpointMeta
	if err := json.Unmarshal(trimmed, &meta); err != nil {
		return nil, errors.New("Incompatible Antigravity checkpoint")
	}
	if meta.Version != version || meta.Count <= 0 || meta.Bytes <= 0 {
		return nil, errors.New("Incompatible Antigravity checkpoint")
	}
	format := meta.Format
	if format == "" {
		format = agyFormatRawV1
	}

	var cached *sessionCacheMeta
	if cacheEnabled && cacheDir != "" && !meta.Fork {
		if m, _, ok := readSessionMeta(cacheDir); ok {
			cached = m
		}
	}
	if cacheDir != "" {
		clearCacheMetaFile(cacheDir)
	}

	if cached != nil &&
		meta.TurnID != "" &&
		cached.TurnID == meta.TurnID &&
		cached.NativeID == meta.NativeID &&
		cached.RuntimeVersion == version &&
		(format == agyFormatZstdV2 || format == agyFormatDeltaV2) &&
		agyHex64RE.MatchString(meta.ContentSHA256) &&
		cached.ContentSHA256 == meta.ContentSHA256 {
		if localPacked, err := packNativeBuffer(ctx, root, cacheDir, meta.NativeID); err == nil && sha256Hex(localPacked) == meta.ContentSHA256 {
			chainLen, chainDeltaBytes := summarizeChain(meta)
			var basePacked []byte
			if len(localPacked) <= maxDeltaBaseBytes {
				basePacked = localPacked
			}
			return &restoredCheckpoint{
				TurnID:          meta.TurnID,
				NativeID:        meta.NativeID,
				Fork:            false,
				Format:          format,
				BasePacked:      basePacked,
				ChainLen:        chainLen,
				ChainDeltaBytes: chainDeltaBytes,
				CacheHit:        true,
			}, nil
		}
	}

	if cacheDir != "" {
		if err := cleanNativeState(root); err != nil {
			return nil, err
		}
	}

	if format == agyFormatZstdV2 || format == agyFormatDeltaV2 {
		chain := meta.Chain
		useChain := len(chain) > 0
		if !useChain {
			chain = []agyChainLink{{
				TurnID:        meta.TurnID,
				Format:        format,
				Count:         meta.Count,
				Bytes:         meta.Bytes,
				Hash:          meta.Hash,
				ContentSHA256: meta.ContentSHA256,
			}}
		}
		if chain[0].Format != agyFormatZstdV2 {
			return nil, errors.New("Antigravity checkpoint chain is missing a keyframe")
		}
		var current []byte
		var chainDeltaBytes int64
		for i, link := range chain {
			prefix := "base/"
			if useChain && link.TurnID != "" {
				prefix = "chain/" + link.TurnID + "/"
			}
			wire, err := downloadCheckpointParts(ctx, store, prefix, link.Count, link.Bytes, link.Hash)
			if err != nil {
				return nil, err
			}
			if i == 0 {
				current, err = decompressKeyframe(wire)
				if err != nil {
					return nil, err
				}
			} else {
				if link.Format != agyFormatDeltaV2 {
					return nil, errors.New("Unexpected non-delta link in Antigravity chain")
				}
				current, err = decodeDelta(current, wire)
				if err != nil {
					return nil, err
				}
				chainDeltaBytes += link.Bytes
			}
			if !agyHex64RE.MatchString(link.ContentSHA256) || sha256Hex(current) != link.ContentSHA256 {
				return nil, errors.New("Antigravity checkpoint failed verification")
			}
		}
		if err := unpackNativeBuffer(current, root, meta.NativeID, false); err != nil {
			return nil, err
		}
		var basePacked []byte
		if len(current) <= maxDeltaBaseBytes {
			basePacked = current
		}
		return &restoredCheckpoint{
			TurnID:          meta.TurnID,
			NativeID:        meta.NativeID,
			Fork:            meta.Fork,
			Format:          format,
			BasePacked:      basePacked,
			ChainLen:        len(chain),
			ChainDeltaBytes: chainDeltaBytes,
			CacheHit:        false,
		}, nil
	}

	if format != agyFormatRawV1 {
		return nil, errors.New("Incompatible Antigravity checkpoint")
	}
	if err := restoreLegacyRawV1(ctx, store, root, meta); err != nil {
		return nil, err
	}
	return &restoredCheckpoint{
		TurnID:   meta.TurnID,
		NativeID: meta.NativeID,
		Fork:     meta.Fork,
		Format:   agyFormatRawV1,
		CacheHit: false,
	}, nil
}
