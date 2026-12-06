-- Names of people. One call can upsert many rows.
-- Empty values do not replace known values.
-- name: UpsertParticipants :exec
INSERT INTO app.participants (account_id, jid, alt_jid, display_name, push_name)
SELECT @account_id::bigint, (@jids::text[])[i], (@alt_jids::text[])[i],
       (@display_names::text[])[i], (@push_names::text[])[i]
FROM generate_series(1, cardinality(@jids::text[])) AS i
ON CONFLICT (account_id, jid) DO UPDATE SET
    alt_jid = CASE WHEN excluded.alt_jid <> '' THEN excluded.alt_jid ELSE app.participants.alt_jid END,
    display_name = CASE WHEN excluded.display_name <> '' THEN excluded.display_name ELSE app.participants.display_name END,
    push_name = CASE WHEN excluded.push_name <> '' THEN excluded.push_name ELSE app.participants.push_name END,
    updated_at = now();

-- name: GetParticipant :one
SELECT * FROM app.participants WHERE account_id = $1 AND jid = $2;

-- name: DeleteParticipantsByAccount :exec
DELETE FROM app.participants WHERE account_id = $1;

-- name: ReserveHistoryBlobID :one
SELECT nextval(pg_get_serial_sequence('app.history_blobs', 'id'))::bigint;

-- name: FindHistoryBlobBySHA :one
SELECT * FROM app.history_blobs WHERE account_id = $1 AND content_sha256 = $2;

-- name: InsertHistoryBlob :exec
INSERT INTO app.history_blobs (id, account_id, sync_type, chunk_order, progress, s3_key,
                               raw_bytes, stored_bytes, content_sha256)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: InsertHistoryBlobChats :exec
INSERT INTO app.history_blob_chats (blob_id, chat_jid, msg_count, oldest_ts, newest_ts)
SELECT @blob_id::bigint, (@chat_jids::text[])[i], (@msg_counts::integer[])[i],
       (@oldest_ts::timestamptz[])[i], (@newest_ts::timestamptz[])[i]
FROM generate_series(1, cardinality(@chat_jids::text[])) AS i
ON CONFLICT (chat_jid, blob_id) DO UPDATE SET
    msg_count = app.history_blob_chats.msg_count + excluded.msg_count,
    oldest_ts = LEAST(app.history_blob_chats.oldest_ts, excluded.oldest_ts),
    newest_ts = GREATEST(app.history_blob_chats.newest_ts, excluded.newest_ts);

-- name: ListHistoryBlobs :many
SELECT * FROM app.history_blobs WHERE account_id = $1 ORDER BY id;

-- Blobs that hold messages of a chat (any JID form), optionally in a time range.
-- name: ListBlobsForChat :many
SELECT b.id, b.s3_key, b.sync_type, b.chunk_order, h.chat_jid, h.msg_count, h.oldest_ts, h.newest_ts
FROM app.history_blob_chats h
JOIN app.history_blobs b ON b.id = h.blob_id
WHERE b.account_id = @account_id
  AND h.chat_jid = ANY(@jids::text[])
  AND (sqlc.narg('from_ts')::timestamptz IS NULL OR h.newest_ts IS NULL OR h.newest_ts >= sqlc.narg('from_ts')::timestamptz)
  AND (sqlc.narg('to_ts')::timestamptz IS NULL OR h.oldest_ts IS NULL OR h.oldest_ts <= sqlc.narg('to_ts')::timestamptz)
ORDER BY b.id, h.chat_jid;

-- name: ListHistoryBlobKeysByAccount :many
SELECT s3_key FROM app.history_blobs WHERE account_id = $1;

-- name: DeleteHistoryBlobsByAccount :exec
DELETE FROM app.history_blobs WHERE account_id = $1;

-- name: DeleteMediaByAccount :exec
DELETE FROM app.media WHERE account_id = $1;

-- The history progress never goes down. The pairing resets it.
-- name: RaiseWAAccountHistoryProgress :exec
UPDATE app.wa_accounts SET history_progress = GREATEST(history_progress, @progress::integer) WHERE id = @id;
