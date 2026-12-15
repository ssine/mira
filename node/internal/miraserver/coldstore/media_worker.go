package coldstore

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// One worker per Server owns both remote PUT and DELETE. Neither operation
// holds a connection or database lock across the object store round trip.
func (store *Store) StartMedia(ctx context.Context, pool *pgxpool.Pool, backfill bool, logger *log.Logger, threads ...string) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	if logger == nil {
		logger = log.Default()
	}
	go func() {
		defer close(done)
		var nextGC, nextScan time.Time
		type scanJob struct {
			source mediaSource
			thread string
		}
		var scans []scanJob
		if len(threads) > 0 {
			for _, thread := range threads {
				scans = append(scans, scanJob{mediaSources[0], thread})
			}
		} else {
			for _, source := range mediaSources {
				scans = append(scans, scanJob{source, ""})
			}
		}
		delay := time.Second
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = time.Second * 2
			worked, err := store.uploadMedia(ctx, pool)
			if err != nil {
				logger.Print("media transfer deferred, PostgreSQL copy retained")
			} else if worked {
				delay = 10 * time.Millisecond
			}
			if time.Now().After(nextGC) {
				more, err := store.collectMedia(ctx, pool)
				nextGC = time.Now().Add(time.Minute)
				if err != nil {
					logger.Print("media collection deferred")
				} else if more {
					nextGC = time.Now().Add(time.Second)
				}
			}
			if backfill && time.Now().After(nextScan) {
				// Pause historical writes during an outage or a live upload backlog.
				var pending bool
				err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mira_media_objects WHERE body IS NOT NULL AND NOT deleting)`).Scan(&pending)
				if err == nil && !pending {
					var more bool
					job := scans[0]
					more, err = scanMediaWindow(ctx, pool, job.source, job.thread)
					scans = scans[1:]
					if more || err != nil {
						scans = append(scans, job)
					}
					backfill = len(scans) > 0
				}
				if err != nil {
					logger.Print("historical media scan deferred")
					nextScan = time.Now().Add(time.Minute)
				} else if !pending {
					delay = min(delay, 250*time.Millisecond)
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (store *Store) uploadMedia(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var sha string
	var raw []byte
	err := pool.QueryRow(ctx, `WITH candidate AS (
 SELECT sha256 FROM mira_media_objects WHERE body IS NOT NULL AND NOT deleting AND retry_at<=now()
 ORDER BY retry_at,sha256 LIMIT 1 FOR UPDATE SKIP LOCKED)
 UPDATE mira_media_objects o SET retry_at=now()+interval '1 minute' FROM candidate c
 WHERE o.sha256=c.sha256 RETURNING o.sha256,o.body`).Scan(&sha, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if Digest(raw) != sha {
		return true, errMediaIntegrity
	}
	if err = store.objects.Put(ctx, mediaKey(sha), raw); err != nil {
		return true, err
	}
	// Bypass the local cache: the remote copy itself must pass verification.
	saved, err := store.objects.Get(ctx, mediaKey(sha))
	if err != nil {
		return true, err
	}
	if len(raw) != len(saved) || Digest(saved) != sha {
		return true, errMediaIntegrity
	}
	store.remember(sha, saved)
	_, err = pool.Exec(ctx, `UPDATE mira_media_objects SET body=NULL,uploaded_at=now() WHERE sha256=$1 AND NOT deleting`, sha)
	return true, err
}

func (store *Store) collectMedia(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	// Only visit hashes whose last use may have disappeared. A shared object
	// has a chance to lose references on each manifest deletion.
	changed, err := pool.Exec(ctx, `WITH dead AS (
 DELETE FROM mira_media_manifests WHERE tag IN (
 SELECT tag FROM mira_media_manifests WHERE uses=0 ORDER BY tag LIMIT 128 FOR UPDATE SKIP LOCKED)
 RETURNING hashes)
 UPDATE mira_media_objects SET orphaned_at=now() WHERE sha256 IN (SELECT unnest(hashes) FROM dead) AND NOT deleting`)
	if err != nil {
		return false, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var sha string
	err = tx.QueryRow(ctx, `SELECT sha256 FROM mira_media_objects
 WHERE orphaned_at<now()-interval '24 hours' AND (NOT deleting OR retry_at<=now())
 ORDER BY orphaned_at LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&sha)
	if errors.Is(err, pgx.ErrNoRows) {
		return changed.RowsAffected() > 0, nil
	}
	if err != nil {
		return false, err
	}
	// A fresh statement after taking the row lock sees every writer which
	// held KEY SHARE before us. New writers must stage a new PG copy if they
	// find a pending deletion, even if a previous DELETE timed out.
	var remove bool
	err = tx.QueryRow(ctx, `UPDATE mira_media_objects SET
 deleting=NOT EXISTS(SELECT 1 FROM mira_media_manifests WHERE hashes @> ARRAY[$1::text]),
 retry_at=now()+interval '1 minute' WHERE sha256=$1 RETURNING deleting`, sha).Scan(&remove)
	if err != nil {
		return false, err
	}
	if !remove {
		_, err = tx.Exec(ctx, `UPDATE mira_media_objects SET orphaned_at=NULL,retry_at=now() WHERE sha256=$1`, sha)
		if err != nil {
			return false, err
		}
	}
	if err = tx.Commit(ctx); err != nil || !remove {
		return true, err
	}
	err = store.objects.Delete(ctx, mediaKey(sha))
	if err != nil && !errors.Is(err, ErrObjectNotFound) {
		return true, err
	}
	_, err = pool.Exec(ctx, `DELETE FROM mira_media_objects WHERE sha256=$1 AND deleting`, sha)
	return true, err
}
