package coldstore

import (
	"context"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type mediaConfig struct {
	reader *pgxpool.Pool
	write  bool
}

// ConfigureMedia runs before serving requests. Use a separate, small read
// pool: a streaming reader can have an open result on the main pool.
func (store *Store) ConfigureMedia(reader *pgxpool.Pool, write bool) {
	store.media = &mediaConfig{reader, write}
}

func mediaKey(sha string) string { return "media/v1/" + sha[:2] + "/" + sha }

func (store *Store) fetchMedia(ctx context.Context, sha string) ([]byte, error) {
	if store.media == nil {
		return nil, ErrUnavailable
	}
	var body []byte
	err := store.media.reader.QueryRow(ctx, "SELECT body FROM mira_media_objects WHERE sha256=$1 AND NOT deleting", sha).Scan(&body)
	if err != nil {
		return nil, err
	}
	if body == nil {
		body, err = store.objects.Get(ctx, mediaKey(sha))
		if err != nil {
			return nil, err
		}
	}
	if Digest(body) != sha {
		return nil, errMediaIntegrity
	}
	store.remember(sha, body)
	return body, nil
}

// Preflight canonical streams before the first response byte. Manifests
// contain only content addresses, so no history body is scanned twice.
func (store *Store) visitMedia(ctx context.Context, tags []string, visit func(string)) error {
	for len(tags) > 0 {
		if store.media == nil {
			return ErrUnavailable
		}
		n := min(len(tags), 256)
		rows, err := store.media.reader.Query(ctx, `SELECT m.hashes FROM unnest($1::text[]) AS t(tag) LEFT JOIN mira_media_manifests m USING(tag)`, tags[:n])
		if err != nil {
			return err
		}
		for rows.Next() {
			var hashes []string
			if err := rows.Scan(&hashes); err != nil {
				rows.Close()
				return err
			}
			if len(hashes) == 0 {
				rows.Close()
				return errMediaIntegrity
			}
			for _, sha := range hashes {
				visit(sha)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		tags = tags[n:]
	}
	return nil
}

func MediaEnabled() bool {
	store := Default()
	return store != nil && store.media != nil && store.media.write
}

// Pack stages unique bytes and their manifest in the caller's transaction.
// Acknowledgement never depends on a best-effort network upload.
func Pack(ctx context.Context, tx pgx.Tx, raw []byte) ([]byte, *string, error) {
	if !MediaEnabled() {
		return raw, nil, nil
	}
	template, blobs := extractMedia(raw)
	if len(blobs) == 0 {
		return raw, nil, nil
	}
	return stageMedia(ctx, tx, raw, template, blobs)
}

func PackChunk(ctx context.Context, tx pgx.Tx, raw []byte) ([]byte, *string, error) {
	if !MediaEnabled() || len(raw) == 0 {
		return raw, nil, nil
	}
	return stageMedia(ctx, tx, raw, []byte{}, map[string][]byte{Digest(raw): raw})
}

func stageMedia(ctx context.Context, tx pgx.Tx, original, template []byte, blobs map[string][]byte) ([]byte, *string, error) {
	hashes := make([]string, 0, len(blobs))
	for sha := range blobs {
		hashes = append(hashes, sha)
	}
	sort.Strings(hashes)
	// Do not send existing blobs to PostgreSQL again. The collector takes an
	// exclusive row lock and rechecks references before marking an object.
	rows, err := tx.Query(ctx, `SELECT sha256 FROM mira_media_objects WHERE sha256=ANY($1) AND NOT deleting ORDER BY sha256 FOR KEY SHARE`, hashes)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var sha string
		if err = rows.Scan(&sha); err != nil {
			rows.Close()
			return nil, nil, err
		}
		delete(blobs, sha)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, nil, err
	}
	for _, sha := range hashes {
		body, ok := blobs[sha]
		if !ok {
			continue
		}
		_, err := tx.Exec(ctx, `INSERT INTO mira_media_objects AS o(sha256,byte_count,body) VALUES($1,$2,$3)
 ON CONFLICT(sha256) DO UPDATE SET orphaned_at=NULL, deleting=false, retry_at=now(),
 body=CASE WHEN o.deleting THEN excluded.body ELSE o.body END,
 uploaded_at=CASE WHEN o.deleting THEN NULL ELSE o.uploaded_at END`, sha, len(body), body)
		if err != nil {
			return nil, nil, err
		}
	}
	tag := mediaTag(original, template)
	_, err = tx.Exec(ctx, `INSERT INTO mira_media_manifests(tag,hashes) VALUES($1,$2)
 ON CONFLICT(tag) DO UPDATE SET tag=excluded.tag`, tag, hashes)
	if err != nil {
		return nil, nil, err
	}
	return template, &tag, nil
}
