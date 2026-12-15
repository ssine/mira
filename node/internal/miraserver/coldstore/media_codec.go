package coldstore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// Only a tag in the separate, server-owned column can activate references.
// The marker uses the Base64 alphabet so typed image projections still work.
const mediaPrefix = "media1:"
const marker = "TUlSQU1FRElBVjEw"
const minEncoded = 256

var errMediaIntegrity = errors.New("media failed integrity verification")

func IsMedia(tag *string) bool { return tag != nil && strings.HasPrefix(*tag, mediaPrefix) }

func mediaTag(original, template []byte) string {
	return fmt.Sprintf("%s%s:%d:%s", mediaPrefix, Digest(original), len(original), Digest(template))
}

func parseTag(tag string) (sha string, size int, templateSHA string, err error) {
	fields := strings.Split(tag, ":")
	if len(fields) != 4 || fields[0] != "media1" || !validSHA(fields[1]) || !validSHA(fields[3]) {
		return "", 0, "", errMediaIntegrity
	}
	size, err = strconv.Atoi(fields[2])
	if err != nil || size <= 0 {
		return "", 0, "", errMediaIntegrity
	}
	return fields[1], size, fields[3], nil
}

type mediaSpan struct {
	start, end int
	sha        string
}

// Walk JSON tokens for structure, but splice the original bytes. Escaped,
// unpadded and noncanonical Base64 stays inline. No field order assumptions.
func extractMedia(raw []byte) ([]byte, map[string][]byte) {
	if len(raw) < minEncoded || bytes.Contains(raw, []byte(marker)) ||
		!(bytes.Contains(raw, []byte("base64")) || bytes.Contains(raw, []byte("mimeType")) || bytes.Contains(raw, []byte("image_generation_call"))) {
		return raw, nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	type frame struct {
		object, images, hasKey    bool
		key                       string
		kind, mime, keyName, data string
		end                       int
	}
	var stack []frame
	blobs := map[string][]byte{}
	var spans []mediaSpan
	add := func(data string, end int) {
		start := end - len(data)
		// A leading escaped slash can leave a matching suffix with a
		// backslash immediately before it. Never splice inside an escape.
		if len(data) < minEncoded || start < 1 || (raw[start-1] != '"' && raw[start-1] != ',') ||
			!bytes.Equal(raw[start:end], []byte(data)) || strings.ContainsAny(data, "\r\n") {
			return
		}
		body, err := base64.StdEncoding.Strict().DecodeString(data)
		if err != nil {
			return
		}
		sha := Digest(body)
		blobs[sha] = body
		spans = append(spans, mediaSpan{start, end, sha})
	}
	for {
		t, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return raw, nil
		}
		if delim, ok := t.(json.Delim); ok {
			if delim == '{' || delim == '[' {
				child := frame{object: delim == '{'}
				if len(stack) > 0 {
					parent := &stack[len(stack)-1]
					child.images = delim == '[' && parent.hasKey && parent.key == "images"
					parent.hasKey = false
				}
				stack = append(stack, child)
				continue
			}
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			data := f.data
			if len(data) < minEncoded {
				continue
			}
			switch {
			case f.kind == "input_audio" && f.keyName == "audio_url", f.kind == "input_image" && f.keyName == "image_url", f.kind == "image" && f.keyName == "url":
				header, value, ok := strings.Cut(data, ",")
				if !ok || !strings.HasPrefix(header, "data:"+strings.TrimPrefix(f.kind, "input_")+"/") || !strings.HasSuffix(header, ";base64") {
					continue
				}
				data = value
			case (f.kind == "base64" || f.kind == "image" || f.kind == "audio") && f.keyName == "data" && (strings.HasPrefix(f.mime, "image/") || strings.HasPrefix(f.mime, "audio/")):
			case f.kind == "image_generation_call" && f.keyName == "result":
			default:
				continue
			}
			add(data, f.end)
			continue
		}
		if len(stack) == 0 {
			continue
		}
		f := &stack[len(stack)-1]
		s, ok := t.(string)
		if !f.object {
			// Codex user_message mirrors model images in a data URL array.
			if f.images && strings.HasPrefix(s, "data:image/") {
				if _, data, found := strings.Cut(s, ";base64,"); found {
					add(data, int(d.InputOffset())-1)
				}
			}
			continue
		}
		if !f.hasKey {
			f.key = s
			f.hasKey = true
			continue
		}
		key := f.key
		f.hasKey = false
		if !ok {
			continue
		}
		switch key {
		case "type":
			f.kind = s
		case "media_type", "mimeType":
			f.mime = s
		case "image_url", "audio_url", "data", "result", "url":
			f.keyName, f.data, f.end = key, s, int(d.InputOffset())-1
		}
	}
	if len(spans) == 0 {
		return raw, nil
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out []byte
	pos := 0
	for _, span := range spans {
		out = append(out, raw[pos:span.start]...)
		out = append(out, marker...)
		out = append(out, span.sha...)
		pos = span.end
	}
	return append(out, raw[pos:]...), blobs
}

// Projected leaves media references in place for display/index readers.
// Whole-body cold records still require the original payload.
func Projected(ctx context.Context, raw []byte, tag *string) ([]byte, error) {
	if !IsMedia(tag) {
		return Hydrate(ctx, raw, tag)
	}
	_, _, sha, err := parseTag(*tag)
	if err != nil || sha != Digest(raw) || len(raw) == 0 {
		return nil, errMediaIntegrity
	}
	return raw, nil
}

// ResolveDataURL resolves only the selected typed field from a verified row.
// Never accept a content hash or object path from the HTTP caller.
func ResolveDataURL(ctx context.Context, raw []byte, tag *string, url string) (string, error) {
	if !IsMedia(tag) {
		return url, nil
	}
	if _, err := Projected(ctx, raw, tag); err != nil {
		return "", err
	}
	header, value, ok := strings.Cut(url, ",")
	if !ok || !strings.HasPrefix(value, marker) {
		return url, nil
	}
	sha := strings.TrimPrefix(value, marker)
	if !validSHA(sha) || !bytes.Contains(raw, []byte(value)) {
		return "", errMediaIntegrity
	}
	store := Default()
	if store == nil {
		return "", ErrUnavailable
	}
	body, err := store.load(ctx, sha, true)
	if err != nil {
		return "", err
	}
	return header + "," + base64.StdEncoding.EncodeToString(body), nil
}

func (store *Store) hydrateMedia(ctx context.Context, raw []byte, tag string) ([]byte, error) {
	sha, size, templateSHA, err := parseTag(tag)
	if err != nil || Digest(raw) != templateSHA {
		return nil, errMediaIntegrity
	}
	// Binary AGY chunks have an empty template.
	if len(raw) == 0 {
		body, err := store.load(ctx, sha, true)
		if err != nil {
			return nil, err
		}
		if len(body) != size {
			return nil, errMediaIntegrity
		}
		return body, nil
	}
	result := make([]byte, 0, min(size, 16<<20))
	for {
		i := bytes.Index(raw, []byte(marker))
		if i < 0 {
			break
		}
		result = append(result, raw[:i]...)
		raw = raw[i+len(marker):]
		if len(raw) < 64 {
			return nil, errMediaIntegrity
		}
		body, err := store.load(ctx, string(raw[:64]), true)
		if err != nil {
			return nil, err
		}
		if base64.StdEncoding.EncodedLen(len(body)) > size-len(result) {
			return nil, errMediaIntegrity
		}
		result = base64.StdEncoding.AppendEncode(result, body)
		raw = raw[64:]
	}
	result = append(result, raw...)
	if len(result) != size || Digest(result) != sha {
		return nil, errMediaIntegrity
	}
	return result, nil
}

// MediaMarker is reserved only in authenticated templates or negotiated writes.
const MediaMarker = marker

// MediaData requires a caller-verified reference to a visible row.
func MediaData(ctx context.Context, sha string) ([]byte, error) {
	store := Default()
	if store == nil {
		return nil, ErrUnavailable
	}
	return store.load(ctx, sha, true)
}
