package miraserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/coldstore"
)

// Derive the dictionary from this thread's actual prefix. A content address
// alone never authorizes reading a blob, even when another engine shares it.
func prefixMedia(ctx context.Context, tx pgx.Tx, store, id string, entry historyEntry) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT unnest(m.hashes) AS hash FROM codex_thread_events e
 JOIN mira_media_manifests m ON m.tag=e.cold_sha256
 WHERE e.store_id=$1 AND e.thread_id=$2 AND e.generation=$3 AND e.item_seq<=$4
 AND NOT EXISTS (SELECT 1 FROM mira_thread_actions WHERE store_id=$1 AND thread_id=$2 AND action='delete')
 ORDER BY hash LIMIT 4096`, store, id, entry.Generation, entry.ItemCount)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type historyDictionary struct {
	rows    map[int64]string
	objects map[string]bool
}

func (d *historyDictionary) add(ctx context.Context, index int64, raw []byte, tag *string) error {
	if _, err := coldstore.Projected(ctx, raw, tag); err != nil {
		return err
	}
	if d.rows == nil {
		d.rows = make(map[int64]string)
		d.objects = make(map[string]bool)
	}
	d.rows[index] = coldstore.ContentDigest(raw, tag)
	for {
		_, rest, ok := bytes.Cut(raw, []byte(coldstore.MediaMarker))
		if !ok {
			return nil
		}
		if len(rest) < 64 {
			return errors.New("malformed history template")
		}
		d.objects[string(rest[:64])] = true
		raw = rest[64:]
	}
}

func (d *historyDictionary) emit(ctx context.Context, s *storeJSONStream) error {
	if len(d.rows) == 0 {
		return nil
	}
	s.text(`,"mediaRowsV1":`)
	s.value(d.rows)
	s.text(`,"mediaV1":{`)
	first := true
	for hash := range d.objects {
		if s.err != nil {
			return s.err
		}
		data, err := coldstore.MediaData(ctx, hash)
		if err != nil {
			return err
		}
		if !first {
			s.text(",")
		}
		first = false
		s.value(hash)
		s.text(`:"`)
		encoder := base64.NewEncoder(base64.StdEncoding, s.out)
		if _, err := encoder.Write(data); err != nil {
			return err
		}
		if err := encoder.Close(); err != nil {
			return err
		}
		s.text(`"`)
	}
	s.text("}")
	return s.err
}

var invalidMedia = errors.New("invalid history media reference")

// Build a new tree so retries keep the exact original request identity.
// The budget is shared by all history changes in this commit.
func expandMedia(ctx context.Context, items []any, allowed []string, budget *int) ([]any, error) {
	known := make(map[string]string, len(allowed))
	for _, hash := range allowed {
		known[hash] = ""
	}
	changed := false
	var visit func(any) (any, error)
	visit = func(value any) (any, error) {
		switch v := value.(type) {
		case []any:
			out := make([]any, len(v))
			for i, x := range v {
				next, err := visit(x)
				if err != nil {
					return nil, err
				}
				out[i] = next
			}
			return out, nil
		case map[string]any:
			out := make(map[string]any, len(v))
			for k, x := range v {
				next, err := visit(x)
				if err != nil {
					return nil, err
				}
				out[k] = next
			}
			return out, nil
		case string:
			prefix, sha, ref := strings.Cut(v, coldstore.MediaMarker)
			if !ref {
				*budget -= len(v)
				if *budget < 0 {
					return nil, invalidMedia
				}
				return v, nil
			}
			data, ok := known[sha]
			if !ok || !(strings.HasPrefix(prefix, "data:image/") || strings.HasPrefix(prefix, "data:audio/")) || !strings.HasSuffix(prefix, ";base64,") {
				return nil, invalidMedia
			}
			if data == "" {
				raw, err := coldstore.MediaData(ctx, sha)
				if err != nil {
					return nil, err
				}
				if base64.StdEncoding.EncodedLen(len(raw)) > *budget {
					return nil, invalidMedia
				}
				data = base64.StdEncoding.EncodeToString(raw)
				known[sha] = data
			}
			*budget -= len(prefix) + len(data)
			if *budget < 0 {
				return nil, invalidMedia
			}
			changed = true
			return prefix + data, nil
		}
		return value, nil
	}
	expanded, err := visit(items)
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, invalidMedia
	}
	return expanded.([]any), nil
}
