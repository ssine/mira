package coldstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type mediaSource struct {
	table, keys string
	types       []string
}

var mediaSources = []mediaSource{
	{"codex_thread_events", "store_id,thread_id,generation,item_seq", []string{"text", "text", "bigint", "bigint"}},
	{"mira_claude_events", "seq", []string{"bigint"}},
	{"mira_claude_entries", "session_id,subpath,seq", []string{"uuid", "text", "bigint"}},
	{"mira_agy_events", "session_id,seq", []string{"uuid", "bigint"}},
	{"mira_agy_chunks", "session_id,hash", []string{"uuid", "text"}},
}

// Identifiers and casts come exclusively from mediaSources. Keep the original
// indexed types in key comparisons, even for the composite history PK.
func (source mediaSource) predicate(op string) string {
	values := []string{}
	for i, t := range source.types {
		values = append(values, fmt.Sprintf("($1::jsonb->>%d)::%s", i, t))
	}
	return "(" + source.keys + ")" + op + "(" + strings.Join(values, ",") + ")"
}

// A persisted per-table cursor limits each pass to one window. Fetch at most
// one full body at a time. The foreground writer handles new rows, including
// those whose key sorts behind the cursor.
func scanMedia(ctx context.Context, pool *pgxpool.Pool, source mediaSource) (bool, error) {
	return scanMediaWindow(ctx, pool, source, "")
}

func scanMediaWindow(ctx context.Context, pool *pgxpool.Pool, source mediaSource, thread string) (bool, error) {
	name := source.table
	if thread != "" {
		name += "/" + thread
	}
	var cursor []byte
	err := pool.QueryRow(ctx, `SELECT position_key FROM mira_media_scans WHERE source=$1`, name).Scan(&cursor)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if string(cursor) == "null" {
		return false, nil
	}
	body := "payload"
	if source.table == "mira_agy_chunks" {
		body = "body"
	}
	where := ""
	var args []any
	if len(cursor) > 0 {
		where = " WHERE " + source.predicate(">")
		args = append(args, cursor)
	}
	if thread != "" {
		if where == "" {
			where = " WHERE "
		} else {
			where += " AND "
		}
		args = append(args, thread)
		// Restrict both leading columns of the event primary key.
		where += fmt.Sprintf("store_id=ANY(ARRAY(SELECT store_id FROM codex_store_heads)) AND thread_id=$%d", len(args))
	}
	query := "SELECT jsonb_build_array(" + source.keys + "),cold_sha256,pg_column_size(" + body + "),pg_column_compression(" + body + ") IS NOT NULL FROM " + source.table + where + " ORDER BY " + source.keys + " LIMIT 128"
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return false, err
	}
	type row struct {
		key        []byte
		cold       *string
		size       int
		compressed bool
	}
	window, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		err := r.Scan(&x.key, &x.cold, &x.size, &x.compressed)
		return x, err
	})
	if err != nil {
		return false, err
	}
	cursor = []byte("null")
	total := 0
	for _, r := range window {
		cursor = r.key
		if IsMedia(r.cold) || body == "payload" && r.cold == nil && !r.compressed && r.size < minEncoded {
			continue
		}
		size, err := repackRow(ctx, pool, source, body, r.key)
		if err != nil {
			return false, err
		}
		total += size
		if total >= 4<<20 {
			break
		}
	}
	_, err = pool.Exec(ctx, `INSERT INTO mira_media_scans(source,position_key) VALUES($1,$2)
 ON CONFLICT(source) DO UPDATE SET position_key=excluded.position_key`, name, cursor)
	return len(window) > 0, err
}

func repackRow(ctx context.Context, pool *pgxpool.Pool, source mediaSource, body string, key []byte) (int, error) {
	var raw []byte
	var cold *string
	var version string
	lookup := " FROM " + source.table + " WHERE " + source.predicate("=")
	err := pool.QueryRow(ctx, "SELECT "+body+",cold_sha256,xmin::text"+lookup, key).Scan(&raw, &cold, &version)
	if errors.Is(err, pgx.ErrNoRows) || IsMedia(cold) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	// Resolve old whole-payload storage before acquiring any write locks.
	raw, err = Hydrate(ctx, raw, cold)
	if err != nil {
		return 0, err
	}
	var template []byte
	var blobs map[string][]byte
	cast := "::json"
	if body == "body" {
		if len(raw) == 0 || Digest(raw) != chunkHash(key) {
			return 0, errMediaIntegrity
		}
		template, blobs, cast = []byte{}, map[string][]byte{Digest(raw): raw}, "::bytea"
	} else {
		template, blobs = extractMedia(raw)
		if len(blobs) == 0 {
			return len(raw), nil
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	_, tag, err := stageMedia(ctx, tx, raw, template, blobs)
	if err != nil {
		return 0, err
	}
	// A concurrent freeze, deletion or replacement invalidates this candidate.
	update := "UPDATE " + source.table + " SET " + body + "=$2" + cast + ",cold_sha256=$3 WHERE " + source.predicate("=") + " AND xmin::text=$4"
	result, err := tx.Exec(ctx, update, key, template, tag, version)
	if err != nil || result.RowsAffected() == 0 {
		return len(raw), err
	}
	return len(raw), tx.Commit(ctx)
}

func chunkHash(key []byte) string {
	var pair []string
	if json.Unmarshal(key, &pair) != nil || len(pair) != 2 {
		return ""
	}
	return pair[1]
}
