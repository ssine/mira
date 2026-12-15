package miraserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/ssine/mira/node/internal/miraserver/coldstore"
)

// Walk the ordered native content blocks, including nested tool results.
// The index is stable across media backfill and independent of map ordering.
func claudeImages(raw json.RawMessage, id, source, subpath string, seq int64) (json.RawMessage, []string, error) {
	if !bytes.Contains(raw, []byte("base64")) {
		return raw, nil, nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var event map[string]any
	if err := d.Decode(&event); err != nil {
		return nil, nil, err
	}
	var urls []string
	var walk func(any)
	walk = func(content any) {
		blocks, _ := content.([]any)
		for _, v := range blocks {
			block, _ := v.(map[string]any)
			if block["type"] == "tool_result" {
				walk(block["content"])
				continue
			}
			if block["type"] != "image" {
				continue
			}
			src, _ := block["source"].(map[string]any)
			mime, data := claudeString(src, "media_type"), claudeString(src, "data")
			if src["type"] != "base64" || data == "" {
				continue
			}
			switch mime {
			case "image/png", "image/jpeg", "image/webp", "image/gif":
			default:
				continue
			}
			href := fmt.Sprintf("/v1/claude/sessions/%s/image?source=%s&seq=%d&index=%d", id, source, seq, len(urls))
			if source == "history" {
				href += "&subpath=" + url.QueryEscape(subpath)
			}
			urls = append(urls, "data:"+mime+";base64,"+data)
			block["source"] = map[string]any{"type": "mira_image", "href": href}
		}
	}
	message, _ := event["message"].(map[string]any)
	walk(message["content"])
	// SDK tool results can repeat the same binary outside message.content.
	// Keep their text and metadata without shipping opaque data to the Web.
	var scrub func(any)
	scrub = func(value any) {
		switch v := value.(type) {
		case []any:
			for _, child := range v {
				scrub(child)
			}
		case map[string]any:
			if mime := claudeString(v, "media_type"); v["type"] == "base64" && (strings.HasPrefix(mime, "image/") || strings.HasPrefix(mime, "audio/")) {
				delete(v, "data")
			}
			for _, child := range v {
				scrub(child)
			}
		}
	}
	scrub(event)
	value, err := json.Marshal(event)
	return value, urls, err
}

func (s *Server) claudeImage(ctx context.Context, w http.ResponseWriter, r *http.Request, id string) error {
	q := r.URL.Query()
	seq, e1 := strconv.ParseInt(q.Get("seq"), 10, 64)
	index, e2 := strconv.Atoi(q.Get("index"))
	source, subpath := q.Get("source"), q.Get("subpath")
	if e1 != nil || e2 != nil || seq < 1 || index < 0 || (source != "events" && source != "history") {
		return claudeError(400, "Invalid image reference")
	}
	var raw []byte
	var tag *string
	var err error
	if source == "events" {
		err = s.pool.QueryRow(ctx, `SELECT payload,cold_sha256 FROM mira_claude_events WHERE session_id=$1 AND seq=$2`, id, seq).Scan(&raw, &tag)
	} else {
		err = s.pool.QueryRow(ctx, `SELECT payload,cold_sha256 FROM mira_claude_entries WHERE session_id=$1 AND seq=$2 AND subpath=$3`, id, seq, subpath).Scan(&raw, &tag)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return claudeError(404, "Image not found")
	}
	if err != nil {
		return err
	}
	if raw, err = coldstore.Projected(ctx, raw, tag); err != nil {
		return err
	}
	_, urls, err := claudeImages(raw, id, source, subpath, seq)
	if err != nil {
		return err
	}
	if index >= len(urls) {
		return claudeError(404, "Image not found")
	}
	value, err := coldstore.ResolveDataURL(ctx, raw, tag, urls[index])
	if err != nil {
		return err
	}
	return writeJSON(w, 200, map[string]any{"url": value})
}
