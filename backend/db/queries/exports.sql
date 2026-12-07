-- ---------------------------------------------------------------------------
-- Exports
-- ---------------------------------------------------------------------------

-- name: InsertExport :one
INSERT INTO app.exports (chat_ids, formats, content_kinds, from_ts, to_ts, time_zone, expires_at)
VALUES (@chat_ids, @formats, @content_kinds, @from_ts, @to_ts, @time_zone, @expires_at)
RETURNING *;

-- name: GetExport :one
SELECT * FROM app.exports WHERE id = $1;

-- name: ListExports :many
SELECT * FROM app.exports ORDER BY created_at DESC, id DESC LIMIT @row_limit;

-- name: DeleteExport :one
DELETE FROM app.exports WHERE id = $1 RETURNING *;

-- Marks a queued export as running. It also restarts an export that a stopped
-- server left in the state "running". Returns no row if the export is gone or finished.
-- name: StartExport :one
UPDATE app.exports
SET state = 'running', error = '', s3_key = @s3_key, size = 0, chats_done = 0,
    messages_written = 0, media_written = 0, bytes = 0
WHERE id = @id AND state IN ('queued', 'running')
RETURNING *;

-- The row count tells if the export still exists (a deleted export stops).
-- name: UpdateExportProgress :execrows
UPDATE app.exports
SET chats_done = @chats_done, messages_written = @messages_written,
    media_written = @media_written, bytes = @bytes
WHERE id = @id AND state = 'running';

-- name: FinishExport :execrows
UPDATE app.exports
SET state = 'done', size = @size, chats_done = @chats_done, messages_written = @messages_written,
    media_written = @media_written, bytes = @bytes, finished_at = now(), expires_at = @expires_at
WHERE id = @id;

-- name: FailExport :execrows
UPDATE app.exports
SET state = 'failed', error = @error, finished_at = now()
WHERE id = @id;

-- name: ListExpiredExports :many
SELECT id, s3_key FROM app.exports
WHERE expires_at IS NOT NULL AND expires_at < @now::timestamptz AND state IN ('done', 'failed')
ORDER BY id LIMIT @row_limit;

-- name: ListChatsByIDs :many
SELECT * FROM app.chats WHERE id = ANY(@ids::bigint[]);

-- name: ListExportKeys :many
SELECT s3_key FROM app.exports WHERE s3_key <> '';

-- ---------------------------------------------------------------------------
-- Export data readers
-- ---------------------------------------------------------------------------

-- Stored media files of an account by plaintext hash.
-- name: ListMediaForExport :many
SELECT file_sha256, kind, mimetype, file_length, s3_key, state
FROM app.media
WHERE account_id = @account_id AND file_sha256 = ANY(@hashes::bytea[]);

-- Staged messages after a position, oldest first.
-- name: ListStagedAfter :many
SELECT wa_id, ts, raw FROM app.messages
WHERE chat_id = @chat_id AND segment_id IS NULL AND raw IS NOT NULL
  AND (ts, wa_id) > (@after_ts::timestamptz, @after_wa_id::text)
ORDER BY ts, wa_id
LIMIT @row_limit;

-- Modifier rows (edit, revoke, reaction, poll vote) of messages. Only the
-- location of the row is read. The content comes from raw or from the segment.
-- name: ListModifierRefs :many
SELECT wa_id, ts, segment_id, raw
FROM app.messages
WHERE chat_id = @chat_id AND target_wa_id = ANY(@targets::text[])
  AND kind IN (11, 12, 13, 14) AND wa_id <> target_wa_id
ORDER BY ts, wa_id;
