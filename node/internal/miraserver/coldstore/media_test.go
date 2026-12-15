package coldstore

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ssine/mira/node/internal/miraserver/foundation"
)

func TestMediaSplicing(t *testing.T) {
	body := bytes.Repeat([]byte{1, 5, 255, 9}, 400)
	encoded := base64.StdEncoding.EncodeToString(body)
	raw := []byte(`{ "future":9007199254740993, "nul":"\u0000", "type":"compacted", "images":["data:image/png;base64,` + encoded + `"], "payload":{"replacement_history":[
  {"output":[{"audio_url":"data:audio/wav;base64,` + encoded + `","type":"input_audio"},
  {"type":"input_image","image_url":"data:image/png;base64,` + encoded + `"}]},
  {"type":"base64","data":"` + encoded + `","media_type":"image/jpeg"},
  {"type":"image","mimeType":"image/png","data":"` + encoded + `"},
  {"result":"` + encoded + `","type":"image_generation_call"}]}}`)
	template, blobs := extractMedia(raw)
	if len(blobs) != 1 || !bytes.Equal(blobs[Digest(body)], body) || bytes.Count(template, []byte(marker)) != 6 {
		t.Fatal("typed extraction")
	}
	store, _ := New(newMemoryObjects(), Options{CacheDir: t.TempDir(), CacheBytes: 1 << 20})
	store.remember(Digest(body), body)
	old := Default()
	SetDefault(store)
	defer SetDefault(old)
	ctx := context.Background()
	tag := mediaTag(raw, template)
	restored, err := Hydrate(ctx, template, &tag)
	if err != nil || !bytes.Equal(restored, raw) || PlaceholderBytes(template, &tag) != len(raw) || ContentDigest(template, &tag) != Digest(raw) {
		t.Fatal("round trip", err)
	}
	if _, err = Projected(ctx, append(template, ' '), &tag); !errors.Is(err, errMediaIntegrity) {
		t.Fatal("trusted modified template")
	}
	bad := strings.Replace(tag, Digest(raw), Digest(body), 1)
	if _, err = Hydrate(ctx, template, &bad); !errors.Is(err, errMediaIntegrity) {
		t.Fatal("trusted modified digest")
	}
	for _, data := range []string{
		`{"type":"image","mimeType":"image/png","data":"\/` + encoded[1:] + `"}`,
		`{"type":"text","data":"` + encoded + `","mimeType":"image/png"}`,
		`{"type":"input_audio","audio_url":"data:audio/wav;base64,` + encoded + `!"}`,
		`{"type":"input_image","image_url":"data:image/png;base64,\u0041` + encoded[1:] + `"}`,
		`{"type":"image","mimeType":"image/jpeg","data":"` + encoded + `","other":"` + marker + `"}`,
	} {
		if v, b := extractMedia([]byte(data)); len(b) != 0 || string(v) != data {
			t.Fatal("unsafe substitution")
		}
	}
	forged := "data:image/png;base64," + marker + Digest(body)
	if v, err := ResolveDataURL(ctx, nil, nil, forged); err != nil || v != forged {
		t.Fatal("untrusted marker")
	}
}

func TestMediaTransfersAndBackfill(t *testing.T) {
	endpoint := os.Getenv("MIRA_HISTORY_UPLOAD_TEST_DATABASE_URL")
	if endpoint == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := "media_" + Digest([]byte(time.Now().String()))[:16]
	if _, err = admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(ctx, "DROP DATABASE "+name)
	config := admin.Config()
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = foundation.InitializeDatabase(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := pool.Exec(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	objects := newMemoryObjects()
	store, _ := New(objects, Options{})
	store.ConfigureMedia(pool, true)
	old := Default()
	SetDefault(store)
	defer SetDefault(old)
	blob := bytes.Repeat([]byte("checked"), 1000)
	sha := Digest(blob)
	raw := []byte(`{"type":"input_audio", "audio_url":"data:audio/wav;base64,` + base64.StdEncoding.EncodeToString(blob) + `"}`)
	exec(`INSERT INTO mira_history_uploads(store_id,upload_id,thread_id,item_count,total_bytes,received_bytes) VALUES('s',gen_random_uuid(),'t',2,1,1)`)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	template, tag, err := Pack(ctx, tx, raw)
	if err != nil || tag == nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO mira_history_upload_items(store_id,upload_id,item_seq,payload,payload_sha256,cold_sha256)
 SELECT store_id,upload_id,1,$1::json,$2,$3 FROM mira_history_uploads`, template, Digest(raw), tag)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	verify := func() {
		t.Helper()
		v, e := Hydrate(ctx, template, tag)
		if e != nil || !bytes.Equal(raw, v) {
			t.Fatal("invalid canonical read", e)
		}
	}
	verify()
	objects.fail = errors.New("offline")
	if ok, e := store.uploadMedia(ctx, pool); !ok || e == nil {
		t.Fatal("failed transfer should defer", e)
	}
	verify()
	objects.fail = nil
	exec("UPDATE mira_media_objects SET retry_at=now()")
	if ok, e := store.uploadMedia(ctx, pool); !ok || e != nil {
		t.Fatal(e)
	}
	var released bool
	if e := pool.QueryRow(ctx, "SELECT body IS NULL FROM mira_media_objects WHERE sha256=$1", sha).Scan(&released); e != nil || !released {
		t.Fatal("verified upload retained body", e)
	}
	verify()
	objects.objects[mediaKey(sha)] = []byte("corrupt")
	if _, e := Hydrate(ctx, template, tag); !errors.Is(e, errMediaIntegrity) {
		t.Fatal("accepted damaged object", e)
	}
	objects.objects[mediaKey(sha)] = blob
	// Create an old whole-payload cold row and an inline row. Both should
	// resume using their original keys and converge on a shared manifest.
	oldPayload, _ := Encode(raw)
	objects.objects[ObjectKey(Digest(raw))] = oldPayload
	exec(`INSERT INTO codex_store_events(store_id,operation_id,event_seq) VALUES('s',gen_random_uuid(),1)`)
	exec(`INSERT INTO codex_thread_events(store_id,thread_id,generation,item_seq,operation_id,event_format_version,payload,payload_sha256,cold_sha256)
 VALUES('s','t',1,1,(SELECT operation_id FROM codex_store_events WHERE store_id='s'),1,$1::json,$2,NULL),('s','t',1,2,(SELECT operation_id FROM codex_store_events WHERE store_id='s'),1,'{}',$2,$2)`, raw, Digest(raw))
	for _, source := range mediaSources {
		for i := 0; i < 3; i++ {
			more, e := scanMedia(ctx, pool, source)
			if e != nil {
				t.Fatal(source.table, e)
			}
			if !more {
				break
			}
		}
	}
	var count int
	if e := pool.QueryRow(ctx, "SELECT uses FROM mira_media_manifests WHERE tag=$1", tag).Scan(&count); e != nil || count != 3 {
		t.Fatal("backfill reference count", count, e)
	}
	exec("DELETE FROM mira_history_uploads")
	if _, e := store.collectMedia(ctx, pool); e != nil {
		t.Fatal(e)
	}
	verify()
	exec("DELETE FROM codex_thread_events")
	if _, e := store.collectMedia(ctx, pool); e != nil {
		t.Fatal(e)
	}
	verify()
	exec("UPDATE mira_media_objects SET orphaned_at=now()-interval '25 hours'")
	if _, e := store.collectMedia(ctx, pool); e != nil {
		t.Fatal(e)
	}
	if _, ok := objects.objects[mediaKey(sha)]; ok {
		t.Fatal("remote leak")
	}
	if e := pool.QueryRow(ctx, "SELECT sha256 FROM mira_media_objects").Scan(&sha); !errors.Is(e, pgx.ErrNoRows) {
		t.Fatal("metadata leak", e)
	}
}
