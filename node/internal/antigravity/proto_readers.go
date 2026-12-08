//go:build !android

package antigravity

import (
	"database/sql"
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	maxImageBytes      = 10 * 1024 * 1024
	maxStepImageBytes  = 24 * 1024 * 1024
	maxSummaryBytes    = 256 * 1024
	stepTypeCheckpoint = 23
	stepStatusDone     = 3
)

var (
	imageMimeByExt = map[string]string{
		".png":  "image/png",
		".jpg":  "image/jpeg",
		".jpeg": "image/jpeg",
		".webp": "image/webp",
		".gif":  "image/gif",
		".bmp":  "image/bmp",
		".avif": "image/avif",
	}
	validImageMimeRE = regexp.MustCompile(`^image/(png|jpeg|webp|gif|bmp|avif)$`)
)

func normalizeImageMime(v string) string {
	lower := strings.ToLower(strings.TrimSpace(v))
	if lower == "image/jpg" {
		return "image/jpeg"
	}
	if validImageMimeRE.MatchString(lower) {
		return lower
	}
	return ""
}

type wireField struct {
	field  uint64
	wire   byte
	varint uint64
	data   []byte
}

func readProtoVarint(buf []byte, off int) (uint64, int, bool) {
	var val uint64
	var shift uint
	i := off
	for i < len(buf) {
		b := buf[i]
		i++
		val |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return val, i, true
		}
		shift += 7
		if shift > 63 {
			return 0, 0, false
		}
	}
	return 0, 0, false
}

func scanProtoWire(buf []byte) []wireField {
	if len(buf) == 0 {
		return nil
	}
	var out []wireField
	i := 0
	for i < len(buf) {
		rawTag, next, ok := readProtoVarint(buf, i)
		if !ok {
			return out
		}
		i = next
		field := rawTag >> 3
		wire := byte(rawTag & 7)
		if field == 0 {
			return out
		}
		switch wire {
		case 0:
			val, n, ok := readProtoVarint(buf, i)
			if !ok {
				return out
			}
			out = append(out, wireField{field: field, wire: 0, varint: val})
			i = n
		case 1:
			if i+8 > len(buf) {
				return out
			}
			i += 8
		case 2:
			ln, n, ok := readProtoVarint(buf, i)
			if !ok || int64(ln) < 0 {
				return out
			}
			end := n + int(ln)
			if end < n || end > len(buf) {
				return out
			}
			out = append(out, wireField{field: field, wire: 2, data: buf[n:end]})
			i = end
		case 5:
			if i+4 > len(buf) {
				return out
			}
			i += 4
		default:
			return out
		}
	}
	return out
}

func extractToolCallID(metadata []byte) string {
	for _, f := range scanProtoWire(metadata) {
		if f.field != 4 || f.wire != 2 {
			continue
		}
		for _, sf := range scanProtoWire(f.data) {
			if sf.field == 1 && sf.wire == 2 && len(sf.data) > 0 {
				return string(sf.data)
			}
		}
	}
	return ""
}

type extractedImage struct {
	mimeType string
	dataB64  string
}

func extractPayloadImages(payload []byte) []extractedImage {
	var images []extractedImage
	total := 0
	for _, f := range scanProtoWire(payload) {
		if f.field != 140 || f.wire != 2 {
			continue
		}
		for _, gf := range scanProtoWire(f.data) {
			if gf.field != 2 || gf.wire != 2 {
				continue
			}
			for _, rf := range scanProtoWire(gf.data) {
				if rf.field != 4 || rf.wire != 2 {
					continue
				}
				var mimeType string
				var data []byte
				for _, mf := range scanProtoWire(rf.data) {
					if mf.wire != 2 {
						continue
					}
					if mf.field == 1 {
						mimeType = normalizeImageMime(string(mf.data))
					} else if mf.field == 2 && len(mf.data) > 0 {
						data = mf.data
					}
				}
				if mimeType != "" && len(data) > 0 && len(data) <= maxImageBytes && total+len(data) <= maxStepImageBytes {
					total += len(data)
					images = append(images, extractedImage{mimeType: mimeType, dataB64: base64.StdEncoding.EncodeToString(data)})
				}
			}
		}
	}
	return images
}

func extractLogMediaImages(nativeDir, sessionID string, stepIdx int64) []extractedImage {
	mediaDir := filepath.Join(nativeDir, "brain", sessionID, ".system_generated", "logs", "media")
	entries, err := os.ReadDir(mediaDir)
	if err != nil {
		return nil
	}
	prefix := "step_" + strconv.FormatInt(stepIdx, 10) + "_media_"
	type match struct {
		order int
		name  string
		mime  string
	}
	var matches []match
	for _, e := range entries {
		name := e.Name()
		lower := strings.ToLower(name)
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		rest := name[len(prefix):]
		ext := strings.ToLower(filepath.Ext(rest))
		mime, ok := imageMimeByExt[ext]
		if !ok {
			continue
		}
		numStr := rest[:len(rest)-len(ext)]
		order, err := strconv.Atoi(numStr)
		if err != nil || order < 0 {
			continue
		}
		matches = append(matches, match{order: order, name: name, mime: mime})
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].order < matches[j].order })
	var images []extractedImage
	total := 0
	for _, m := range matches {
		full := filepath.Join(mediaDir, m.name)
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 || info.Size() > maxImageBytes || total+int(info.Size()) > maxStepImageBytes {
			continue
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		total += len(raw)
		images = append(images, extractedImage{mimeType: m.mime, dataB64: base64.StdEncoding.EncodeToString(raw)})
	}
	return images
}

func hasImageContent(parts any) bool {
	list, ok := parts.([]any)
	if !ok {
		return false
	}
	for _, raw := range list {
		part, _ := raw.(map[string]any)
		if part == nil {
			continue
		}
		if part["type"] == "image" {
			return true
		}
		if inner, _ := part["content"].(map[string]any); inner != nil && inner["type"] == "image" {
			return true
		}
	}
	return false
}

type mediaReader struct {
	nativeDir string
	sessionID string
	dbPath    string
	scanFrom  int64
	doneIdxs  map[int64]bool
	byCallID  map[string][]extractedImage
	emitted   map[string]bool
}

func newMediaReader(nativeDir, sessionID string) *mediaReader {
	return &mediaReader{
		nativeDir: nativeDir,
		sessionID: sessionID,
		dbPath:    filepath.Join(nativeDir, "conversations", sessionID+".db"),
		doneIdxs:  map[int64]bool{},
		byCallID:  map[string][]extractedImage{},
		emitted:   map[string]bool{},
	}
}

func (r *mediaReader) refresh() {
	if _, err := os.Stat(r.dbPath); err != nil {
		return
	}
	db, err := sql.Open("sqlite", sqliteFileURI(r.dbPath, "_pragma=busy_timeout(500)&_pragma=query_only(1)"))
	if err != nil {
		return
	}
	defer db.Close()
	rows, err := db.Query("SELECT idx, status, metadata, step_payload FROM steps WHERE idx >= ? ORDER BY idx", r.scanFrom)
	if err != nil {
		return
	}
	defer rows.Close()
	var minPending *int64
	maxIdx := r.scanFrom - 1
	for rows.Next() {
		var idx, status int64
		var metadata, payload []byte
		if err := rows.Scan(&idx, &status, &metadata, &payload); err != nil {
			continue
		}
		if idx > maxIdx {
			maxIdx = idx
		}
		if r.doneIdxs[idx] {
			continue
		}
		terminal := status == 3 || status == 4 || status == 5
		callID := extractToolCallID(metadata)
		if callID != "" && !r.emitted[callID] {
			images := extractPayloadImages(payload)
			if len(images) == 0 {
				images = extractLogMediaImages(r.nativeDir, r.sessionID, idx)
			}
			if len(images) > 0 {
				r.byCallID[callID] = images
			}
		}
		if terminal {
			r.doneIdxs[idx] = true
		} else if minPending == nil {
			v := idx
			minPending = &v
		}
	}
	if minPending != nil {
		r.scanFrom = *minPending
	} else {
		r.scanFrom = maxIdx + 1
	}
}

func (r *mediaReader) forToolCall(toolCallID string) []map[string]any {
	if toolCallID == "" || r.emitted[toolCallID] {
		return nil
	}
	if _, ok := r.byCallID[toolCallID]; !ok {
		r.refresh()
	}
	images := r.byCallID[toolCallID]
	if len(images) == 0 {
		return nil
	}
	r.emitted[toolCallID] = true
	delete(r.byCallID, toolCallID)
	out := make([]map[string]any, 0, len(images))
	for _, img := range images {
		out = append(out, map[string]any{
			"type":    "content",
			"content": map[string]any{"type": "image", "mimeType": img.mimeType, "data": img.dataB64},
		})
	}
	return out
}

func extractStepTokens(metadata []byte, includeOutput bool) int64 {
	for _, f := range scanProtoWire(metadata) {
		if f.field != 9 || f.wire != 2 {
			continue
		}
		var input, cached, output int64
		for _, sf := range scanProtoWire(f.data) {
			if sf.wire != 0 {
				continue
			}
			v := int64(sf.varint)
			if v < 0 {
				continue
			}
			switch sf.field {
			case 2:
				input = v
			case 3:
				output = v
			case 5:
				cached = v
			}
		}
		total := input + cached
		if includeOutput {
			total += output
		}
		if total > 0 {
			return total
		}
	}
	return 0
}

func extractCheckpointSummary(payload []byte) string {
	for _, f := range scanProtoWire(payload) {
		if f.field != 30 || f.wire != 2 {
			continue
		}
		var summary string
		for _, sf := range scanProtoWire(f.data) {
			if sf.field == 5 && sf.wire == 2 && len(sf.data) > 0 {
				b := sf.data
				if len(b) > maxSummaryBytes {
					b = b[:maxSummaryBytes]
				}
				summary = strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", ""))
			}
		}
		return summary
	}
	return ""
}

type compactionEntry struct {
	stepIdx     int64
	summary     string
	inputTokens int64
}

type compactionReader struct {
	dbPath   string
	scanFrom int64
	emitted  map[int64]bool
}

func newCompactionReader(nativeDir, sessionID string) *compactionReader {
	return &compactionReader{
		dbPath:  filepath.Join(nativeDir, "conversations", sessionID+".db"),
		emitted: map[int64]bool{},
	}
}

func (r *compactionReader) prime() int64 {
	if _, err := os.Stat(r.dbPath); err != nil {
		return 0
	}
	db, err := sql.Open("sqlite", sqliteFileURI(r.dbPath, "_pragma=busy_timeout(500)&_pragma=query_only(1)"))
	if err != nil {
		return 0
	}
	defer db.Close()
	var maxIdx int64
	if err := db.QueryRow("SELECT COALESCE(MAX(idx), -1) FROM steps").Scan(&maxIdx); err == nil && maxIdx >= 0 {
		r.scanFrom = maxIdx + 1
	}
	rows, err := db.Query("SELECT metadata FROM steps WHERE metadata IS NOT NULL ORDER BY idx DESC LIMIT 12")
	if err != nil {
		return 0
	}
	defer rows.Close()
	for rows.Next() {
		var meta []byte
		if err := rows.Scan(&meta); err == nil {
			if tokens := extractStepTokens(meta, true); tokens > 0 {
				return tokens
			}
		}
	}
	return 0
}

func (r *compactionReader) poll() []compactionEntry {
	if _, err := os.Stat(r.dbPath); err != nil {
		return nil
	}
	db, err := sql.Open("sqlite", sqliteFileURI(r.dbPath, "_pragma=busy_timeout(500)&_pragma=query_only(1)"))
	if err != nil {
		return nil
	}
	defer db.Close()
	rows, err := db.Query("SELECT idx, status, metadata, step_payload FROM steps WHERE idx >= ? AND step_type = ? ORDER BY idx", r.scanFrom, stepTypeCheckpoint)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var found []compactionEntry
	var minPending *int64
	maxDone := r.scanFrom - 1
	for rows.Next() {
		var idx, status int64
		var metadata, payload []byte
		if err := rows.Scan(&idx, &status, &metadata, &payload); err != nil {
			continue
		}
		if r.emitted[idx] {
			continue
		}
		if status == stepStatusDone {
			r.emitted[idx] = true
			if idx > maxDone {
				maxDone = idx
			}
			found = append(found, compactionEntry{
				stepIdx:     idx,
				summary:     extractCheckpointSummary(payload),
				inputTokens: extractStepTokens(metadata, false),
			})
		} else if status == 4 || status == 5 {
			r.emitted[idx] = true
			if idx > maxDone {
				maxDone = idx
			}
		} else if minPending == nil {
			v := idx
			minPending = &v
		}
	}
	if minPending != nil {
		r.scanFrom = *minPending
	} else if maxDone >= r.scanFrom {
		r.scanFrom = maxDone + 1
	}
	return found
}
