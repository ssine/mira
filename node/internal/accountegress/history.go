package accountegress

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Connection is the metadata shared by the local journal and the administrator's history.
type Connection struct {
	PID        uint32    `json:"pid,omitempty"`
	Instance   string    `json:"instance,omitempty"`
	Count      int64     `json:"count,omitempty"`
	ID         string    `json:"id,omitempty"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Account    string    `json:"account"`
	Scope      string    `json:"scope"`
	Transport  string    `json:"transport"`
	Host       string    `json:"host,omitempty"`
	Port       uint16    `json:"port,omitempty"`
	Source     string    `json:"hostSource"`
	Sent       int64     `json:"txBytes"`
	Received   int64     `json:"rxBytes"`
	Error      string    `json:"error,omitempty"`
	Mode       string    `json:"mode,omitempty"`
	Role       string    `json:"role,omitempty"`
	Address    string    `json:"address,omitempty"`
	Candidates []string  `json:"candidates,omitempty"`
}
type flowRecord = Connection

var processInstancePattern = regexp.MustCompile(`^[0-9]{1,10}-[0-9a-f]{1,16}$`)
var hostnamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,63}(\.[A-Za-z0-9_-]{1,63})*$`)

func validHost(s string) bool {
	if s == "" {
		return true
	}
	if a, e := netip.ParseAddr(s); e == nil {
		return a.Zone() == ""
	}
	return len(s) <= 253 && hostnamePattern.MatchString(s)
}
func (r Connection) Valid() bool {
	if r.Count < 0 || r.Instance != "" && !processInstancePattern.MatchString(r.Instance) || !accountIDPattern.MatchString(r.Account) || r.Start.IsZero() || r.End.Before(r.Start) || r.Sent < 0 || r.Received < 0 || !validHost(r.Host) || len(r.Candidates) > 8 {
		return false
	}
	if r.Address != "" {
		a, e := netip.ParseAddr(r.Address)
		if e != nil || a.Zone() != "" {
			return false
		}
	}
	for _, host := range r.Candidates {
		if host == "" || !validHost(host) {
			return false
		}
	}
	if r.Mode != "" && r.Mode != "enforced" && r.Mode != "proxy_only" && r.Mode != "blocked" {
		return false
	}
	switch r.Role {
	case "", "engine", "tool", "renewal":
	default:
		return false
	}
	switch r.Scope {
	case "account-gateway", "guard-denied", "dns-query", "launch", "coverage-gap":
	default:
		return false
	}
	switch r.Transport {
	case "", "tcp", "udp", "other":
	default:
		return false
	}
	switch r.Source {
	case "unknown", "http-connect", "http-proxy", "dns", "dns-client":
	default:
		return false
	}
	switch r.Error {
	case "", "gateway_unavailable", "connection_closed", "upstream_failed", "guard_unavailable", "guard_denied", "journal_rotated", "journal_invalid", "permission_denied", "guard_setup_failed", "collector_unavailable", "collector_overflow", "dns_unavailable":
	default:
		return false
	}
	return true
}

type JournalCursor struct {
	Segment string
	Offset  int64
}
type JournalBatch struct {
	Records []Connection
	Next    JournalCursor
}

func hashBytes(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }

type journalFile struct {
	file    *os.File
	segment string
}

func openJournal(path string) (journalFile, error) {
	f, e := os.Open(path)
	if e != nil {
		return journalFile{}, e
	}
	first, e := bufio.NewReaderSize(f, 8192).ReadSlice('\n')
	if len(first) == 0 || e != nil && e != bufio.ErrBufferFull && e != io.EOF {
		f.Close()
		return journalFile{}, e
	}
	return journalFile{f, hashBytes(first)}, nil
}

// Open both retained generations while the append lock is held so a rotation
// cannot move a generation between the two opens. Read a bounded page only.
func (m *Manager) readJournal(id string, cur JournalCursor) (JournalBatch, error) {
	root, e := m.accountRoot(id)
	if e != nil {
		return JournalBatch{}, e
	}
	lock, e := lockJournal(root)
	if e != nil {
		return JournalBatch{}, e
	}
	defer lock.Close()
	files := []journalFile{}
	for _, name := range []string{"connections.jsonl.1", "connections.jsonl"} {
		f, e := openJournal(filepath.Join(root, name))
		if os.IsNotExist(e) || e == io.EOF {
			continue
		}
		if e != nil {
			return JournalBatch{}, e
		}
		defer f.file.Close()
		files = append(files, f)
	}
	batch := JournalBatch{Next: cur}
	if len(files) == 0 {
		return batch, nil
	}
	idx := 0
	gap := false
	if cur.Segment != "" {
		for idx < len(files) && files[idx].segment != cur.Segment {
			idx++
		}
		if idx == len(files) {
			idx = 0
			gap = true
		}
	}
	for _, src := range files[idx:] {
		pos := int64(0)
		if src.segment == cur.Segment {
			pos = cur.Offset
		}
		if _, e = src.file.Seek(pos, io.SeekStart); e != nil {
			return batch, e
		}
		reader := bufio.NewReaderSize(src.file, 8192)
		for len(batch.Records) < 64 {
			line, e := reader.ReadSlice('\n')
			if e == io.EOF && len(line) == 0 {
				break
			}
			length := len(line)
			oversize := e == bufio.ErrBufferFull
			if oversize {
				// Keep a stable bounded fingerprint while skipping the rest of a damaged line.
				line = append([]byte(nil), line...)
				for e == bufio.ErrBufferFull {
					var part []byte
					part, e = reader.ReadSlice('\n')
					length += len(part)
				}
			}
			if e != nil && e != io.EOF {
				return batch, e
			}
			var r Connection
			if oversize || e == io.EOF || json.Unmarshal(bytes.TrimSpace(line), &r) != nil || r.Account != id || !r.Valid() {
				st, e := src.file.Stat()
				if e != nil {
					return batch, e
				}
				t := st.ModTime().UTC()
				r = Connection{Account: id, Start: t, End: t, Scope: "coverage-gap", Source: "unknown", Error: "journal_invalid"}
			}
			if gap {
				batch.Records = append(batch.Records, Connection{ID: hashBytes([]byte("gap:" + id + ":" + cur.Segment + ":" + src.segment)), Account: id, Start: r.Start, End: r.Start, Scope: "coverage-gap", Source: "unknown", Error: "journal_rotated"})
				gap = false
			}
			r.ID = hashBytes([]byte(fmt.Sprintf("%s:%s:%d:%s", id, src.segment, pos, line)))
			batch.Records = append(batch.Records, r)
			pos += int64(length)
			batch.Next = JournalCursor{src.segment, pos}
		}
		if len(batch.Records) >= 64 {
			break
		}
	}
	return batch, nil
}

// SyncHistory commits the read position only after Server acknowledges the page.
// Each account gets one page per pass, independently of other accounts.
func (m *Manager) SyncHistory(send func(string, []Connection) error) error {
	entries, e := os.ReadDir(m.root)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	var first error
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || !accountIDPattern.MatchString(id) {
			continue
		}
		cursorPath := filepath.Join(m.root, id, "connections.cursor")
		var cur JournalCursor
		raw, e := os.ReadFile(cursorPath)
		if e == nil {
			_ = json.Unmarshal(raw, &cur)
		} else if !os.IsNotExist(e) {
			if first == nil {
				first = e
			}
			continue
		}
		batch, e := m.readJournal(id, cur)
		if e == nil && len(batch.Records) > 0 {
			e = send(id, batch.Records)
			if e == nil {
				raw, _ = json.Marshal(batch.Next)
				e = writeAtomic(cursorPath, raw, 0600)
			}
		}
		if e != nil && first == nil {
			first = e
		}
	}
	return first
}
