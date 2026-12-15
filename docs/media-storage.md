# Media and checkpoint storage

Schema 66 adds an optional storage representation within Mira Server. A single database and
its private bucket prefix share one object per distinct SHA-256 of the decoded bytes. The
default ThreadStore v1/v2 and native restore protocols still exchange the original records.

## Enable in stages

1. Apply the normal Server migration with both media settings off. Configure the same private
   bucket, per-installation prefix and bounded cache as [cold history](cold-history.md).
   Keep one Server writer per database. Validate the reader build before enabling writes.
2. Set `MIRA_NODE_COLD_STORAGE_MEDIA=true` on Server to pack new records, transfer objects
   and collect unused media. This is independent of the 30-day whole-body freezer.
3. Optionally set `MIRA_NODE_COLD_STORAGE_MEDIA_BACKFILL=true` as well for existing rows.
   To limit the scan to selected Codex threads, set
   `MIRA_NODE_COLD_STORAGE_MEDIA_BACKFILL_THREADS` to their comma-separated UUIDs. This
   covers all generations, tracks a separate cursor per thread and leaves the general
   scan untouched. Without this filter, the scan covers all supported engines.
   Both boolean settings default to false. Disabling backfill pauses the scan. Disabling media writes
   stops transfers and collection too. Keep the bucket and a media-aware reader configured.

**Rollback boundary.** A previous Server can use the expanded SQL schema until the first
media write. After that point it cannot interpret the new tags or restore binary chunks.
Turning off the settings leaves existing references in place. Roll back only to a reader
with schema 66 media support. Retain PostgreSQL and the corresponding object prefix together
for backups. Bucket lifecycle rules must preserve referenced objects.

## Exact representation

The existing `cold_sha256` column distinguishes three representations. NULL means inline,
64 hex digits identify [frozen whole JSON](cold-history.md), and
`media1:<canonical SHA-256>:<byte count>:<template SHA-256>` identifies a packed record.
The last form is also used on sealed upload items, Antigravity events and checkpoint chunks.

- Codex response items and nested compaction histories can contain `input_image.image_url`,
  `input_audio.audio_url`, image data URLs in `images`, image blocks and image generation results.
- Claude SDK events and mirrored native entries can contain Base64 image or audio sources.
- Antigravity ACP events can contain `image` or `audio` data blocks. Server treats each
  compressed native checkpoint or delta chunk as opaque bytes. Its existing session hash,
  ordinal, size, manifest and chain still govern restore. A compressed checkpoint containing
  a picture usually has different bytes from the picture extracted into ACP.
- The JSON walker splices only canonical standard Base64 spans of at least 256 characters.
  It preserves the original data URL header, whitespace, numbers, order, escapes and unknown
  fields. Unsupported encodings, small values and records containing the reserved marker stay
  inline. Opaque tool text and encrypted values remain untouched. An empty template represents
  a binary chunk.

A server-owned tag and verified template are required to resolve a marker. Canonical reads
verify every object and the final byte count and digest. Operation receipts, original
`payload_sha256`, event IDs, native cache prefix checks and generation boundaries remain
unchanged. A missing or corrupt dependency fails a canonical read. History streams preflight
the unique object set with bounded concurrency. The media reader has a separate pool of at
most two database connections so a stream holding a transaction can fetch a pending object.

## Durability and collection

The original row, its manifest and new raw bytes commit in the same PostgreSQL transaction.
Each distinct pending object has one `bytea` copy. Existing hashes are locked and reused.
A serial worker uploads to `<prefix>media/v1/<first two hex digits>/<sha256>`, gets the object
directly from storage, verifies length and SHA-256 and then clears the database body. The
verified disk cache is shared with frozen history. A failed transfer retains the database
copy and retries after a minute. During an outage, allow space for incoming unique objects,
temporary upload chunks, WAL and ordinary PostgreSQL overhead.

Triggers count references on real row transitions, including upload cleanup, branch copies,
cascades and failed turns. Collection removes zero-use manifests in batches and gives their
objects at least 24 hours of grace. After acquiring an exclusive row lock it checks for any
remaining manifest, including those in other engines. Deletion claims survive restarts.
A writer reusing an object during deletion stages a fresh database body. Remote mutation is
serialized by the worker, and a late deletion only removes metadata still marked for deletion.

The one-time scan covers canonical Codex rows, Claude entries and events, Antigravity events
and chunks. It reads up to 128 keys per window, stopping after roughly 4 MiB or one oversized
record. Each row is handled separately. It checks the row version before replacement, restores
older frozen objects through their verified reader and advances a per-table cursor after a
successful window. It waits while transfers are pending. A crash can repeat a window safely.
A JSON null cursor means that table finished. Existing whole-object orphans follow the old
freezer's collection policy. PostgreSQL can reuse vacuumed space internally. Physical file
size need not drop immediately.

These queries show aggregate progress without reading conversation content.

```sql
SELECT count(*) AS objects, sum(byte_count) AS unique_bytes,
       count(*) FILTER (WHERE body IS NOT NULL) AS pending,
       sum(byte_count) FILTER (WHERE body IS NOT NULL) AS pending_bytes
FROM mira_media_objects;

SELECT source, position_key = 'null'::jsonb AS finished
FROM mira_media_scans ORDER BY source;
```

## Display and runtime costs

Web transcripts, search and tool summaries can use verified templates. Existing Codex and
Antigravity image endpoints resolve one selected image. Claude Web opts into `images=lazy` on
the administrator events and history routes. A projected `mira_image` source links to
`GET /v1/claude/sessions/{id}/image?source=events&seq=…&index=…`. Native history uses
`source=history` and `subpath`. The endpoint accepts record coordinates and returns a data
URL. Ordinary Claude clients still receive complete payloads. Audio in tool summaries is
represented by a label. There is no new audio player.

Managed Codex 0.177.4-mira.1 and later negotiate a [v2 media dictionary](../protocol/thread-store-v2.md).
The first write still sends the media. A checkpoint can reference a previous object, and
a cold history response sends each packed object once. The runtime reconstructs the original
records in memory, so large histories can still be costly to resume. Managed Claude and Antigravity keep their
existing bounded Node caches and native local working formats. This storage option changes
neither local runtime retention nor the size of a model request.
