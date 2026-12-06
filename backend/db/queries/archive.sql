-- ---------------------------------------------------------------------------
-- Segments and dictionaries
-- ---------------------------------------------------------------------------

-- name: ReserveSegmentID :one
SELECT nextval(pg_get_serial_sequence('app.segments', 'id'))::bigint;

-- name: InsertSegment :exec
INSERT INTO app.segments (id, chat_id, ts_from, ts_to, msg_count, raw_bytes, stored_bytes, dict_id, s3_key)
VALUES (@id, @chat_id, @ts_from, @ts_to, @msg_count, @raw_bytes, @stored_bytes, @dict_id, @s3_key);

-- name: GetSegment :one
SELECT * FROM app.segments WHERE id = $1;

-- Segments that can hold messages older than the cursor, newest range first.
-- name: ListSegmentsBefore :many
SELECT * FROM app.segments
WHERE chat_id = @chat_id AND ts_from <= @before_ts
ORDER BY ts_to DESC, id DESC;

-- name: ListSegmentsByChat :many
SELECT * FROM app.segments WHERE chat_id = $1 ORDER BY ts_from, id;

-- name: ListSegmentsByAccount :many
SELECT s.* FROM app.segments s JOIN app.chats c ON c.id = s.chat_id
WHERE c.account_id = $1 ORDER BY s.id;

-- Segments of the most recent seals of an account (for dictionary samples).
-- name: ListRecentSegmentsByAccount :many
SELECT s.* FROM app.segments s JOIN app.chats c ON c.id = s.chat_id
WHERE c.account_id = @account_id ORDER BY s.id DESC LIMIT @row_limit;

-- name: ListSmallSegments :many
SELECT * FROM app.segments WHERE raw_bytes < @max_raw_bytes ORDER BY chat_id, ts_from, id;

-- name: DeleteSegments :execrows
DELETE FROM app.segments WHERE id = ANY(@ids::bigint[]);

-- Segment keys that exist (orphan sweep).
-- name: ListExistingSegmentKeys :many
SELECT s3_key FROM app.segments WHERE s3_key = ANY(@keys::text[]);

-- name: ReserveZstdDictID :one
SELECT nextval(pg_get_serial_sequence('app.zstd_dicts', 'id'))::bigint;

-- name: InsertZstdDict :exec
INSERT INTO app.zstd_dicts (id, account_id, size, sample_count, message_count, data)
VALUES (@id, @account_id, @size, @sample_count, @message_count, @data);

-- name: GetZstdDict :one
SELECT * FROM app.zstd_dicts WHERE id = $1;

-- name: GetLatestZstdDict :one
SELECT * FROM app.zstd_dicts WHERE account_id = $1 ORDER BY id DESC LIMIT 1;

-- ---------------------------------------------------------------------------
-- Staging rows
-- ---------------------------------------------------------------------------

-- Staged rows per chat. The sealer decides from this which chats to seal.
-- name: ListStagedStats :many
SELECT m.chat_id, c.account_id,
       count(*)::bigint AS staged_count,
       COALESCE(sum(octet_length(m.raw)), 0)::bigint AS raw_bytes,
       min(m.ts)::timestamptz AS oldest_ts
FROM app.messages m
JOIN app.chats c ON c.id = m.chat_id
WHERE m.segment_id IS NULL
GROUP BY m.chat_id, c.account_id;

-- name: GetChatStagedStats :one
SELECT count(*)::bigint AS staged_count,
       COALESCE(sum(octet_length(raw)), 0)::bigint AS raw_bytes,
       COALESCE(min(ts), 'epoch')::timestamptz AS oldest_ts
FROM app.messages
WHERE chat_id = $1 AND segment_id IS NULL;

-- Staged rows that may be sealed: no media, media in a final state, or older
-- than the cutoff. Oldest first.
-- name: ListSealableRows :many
SELECT m.wa_id, m.ts, m.raw, COALESCE(md.state, '')::text AS media_state
FROM app.messages m
LEFT JOIN app.media md ON md.id = m.media_id
WHERE m.chat_id = @chat_id AND m.segment_id IS NULL AND m.raw IS NOT NULL
  AND (m.media_id IS NULL
       OR md.state IN ('stored', 'unavailable', 'skipped', 'failed')
       OR m.ts < @media_cutoff)
ORDER BY m.ts, m.wa_id
LIMIT @row_limit;

-- Marks staged rows as sealed. The row count tells if all rows were still staged.
-- name: SealMessages :execrows
UPDATE app.messages SET segment_id = @segment_id, raw = NULL
WHERE chat_id = @chat_id AND wa_id = ANY(@wa_ids::text[]) AND segment_id IS NULL;

-- Moves messages of old segments to the merged segment.
-- name: ReassignMessages :execrows
UPDATE app.messages SET segment_id = @new_segment_id
WHERE chat_id = @chat_id AND segment_id = ANY(@old_ids::bigint[]) AND wa_id = ANY(@wa_ids::text[]);

-- name: CountAccountMessages :one
SELECT count(*)::bigint FROM app.messages m JOIN app.chats c ON c.id = m.chat_id
WHERE c.account_id = $1;

-- A few staged rows of each chat of an account (dictionary samples).
-- name: ListStagedSample :many
SELECT r.raw
FROM app.chats c
CROSS JOIN LATERAL (
    SELECT m.raw FROM app.messages m
    WHERE m.chat_id = c.id AND m.segment_id IS NULL AND m.raw IS NOT NULL
    ORDER BY m.ts DESC
    LIMIT @per_chat
) r
WHERE c.account_id = @account_id
LIMIT @row_limit;

-- ---------------------------------------------------------------------------
-- Reader
-- ---------------------------------------------------------------------------

-- name: ListStagedNewest :many
SELECT wa_id, ts, raw FROM app.messages
WHERE chat_id = @chat_id AND segment_id IS NULL AND raw IS NOT NULL
ORDER BY ts DESC, wa_id DESC
LIMIT @row_limit;

-- name: ListStagedBefore :many
SELECT wa_id, ts, raw FROM app.messages
WHERE chat_id = @chat_id AND segment_id IS NULL AND raw IS NOT NULL
  AND (ts, wa_id) < (@before_ts::timestamptz, @before_wa_id::text)
ORDER BY ts DESC, wa_id DESC
LIMIT @row_limit;

-- name: ListMediaByHashes :many
SELECT id, file_sha256, kind, mimetype, file_length, state
FROM app.media
WHERE account_id = @account_id AND file_sha256 = ANY(@hashes::bytea[]);

-- name: ListParticipantNames :many
SELECT jid, alt_jid, display_name, push_name
FROM app.participants
WHERE account_id = @account_id AND (jid = ANY(@jids::text[]) OR (alt_jid <> '' AND alt_jid = ANY(@jids::text[])));

-- ---------------------------------------------------------------------------
-- Delete helpers
-- ---------------------------------------------------------------------------

-- name: ListSegmentKeysByChat :many
SELECT s3_key FROM app.segments WHERE chat_id = $1;

-- name: DeleteSealedMessagesByChat :exec
DELETE FROM app.messages WHERE chat_id = $1 AND segment_id IS NOT NULL;

-- name: DeleteSegmentsByChat :exec
DELETE FROM app.segments WHERE chat_id = $1;

-- name: DeleteSealedMessagesByAccount :exec
DELETE FROM app.messages m USING app.chats c
WHERE m.chat_id = c.id AND c.account_id = $1 AND m.segment_id IS NOT NULL;

-- name: DeleteSegmentsByAccount :exec
DELETE FROM app.segments s USING app.chats c WHERE s.chat_id = c.id AND c.account_id = $1;

-- name: DeleteZstdDictsByAccount :exec
DELETE FROM app.zstd_dicts WHERE account_id = $1;

-- ---------------------------------------------------------------------------
-- Storage stats. account_id 0 means all accounts.
-- ---------------------------------------------------------------------------

-- name: StatsStagedMessages :one
SELECT count(*)::bigint AS messages, COALESCE(sum(octet_length(m.raw)), 0)::bigint AS bytes
FROM app.messages m JOIN app.chats c ON c.id = m.chat_id
WHERE m.segment_id IS NULL AND (@account_id::bigint = 0 OR c.account_id = @account_id);

-- name: StatsSegments :one
SELECT count(*)::bigint AS segments,
       COALESCE(sum(s.msg_count), 0)::bigint AS messages,
       COALESCE(sum(s.raw_bytes), 0)::bigint AS raw_bytes,
       COALESCE(sum(s.stored_bytes), 0)::bigint AS stored_bytes
FROM app.segments s JOIN app.chats c ON c.id = s.chat_id
WHERE (@account_id::bigint = 0 OR c.account_id = @account_id);

-- name: StatsMediaByKind :many
SELECT kind, count(*)::bigint AS stored_count, COALESCE(sum(file_length), 0)::bigint AS stored_bytes
FROM app.media
WHERE state = 'stored' AND (@account_id::bigint = 0 OR account_id = @account_id)
GROUP BY kind ORDER BY kind;

-- name: StatsMediaStates :many
SELECT state, count(*)::bigint AS media_count
FROM app.media
WHERE (@account_id::bigint = 0 OR account_id = @account_id)
GROUP BY state ORDER BY state;

-- name: StatsInbox :one
SELECT count(*)::bigint AS blobs,
       COALESCE(sum(raw_bytes), 0)::bigint AS raw_bytes,
       COALESCE(sum(stored_bytes), 0)::bigint AS stored_bytes
FROM app.history_blobs
WHERE (@account_id::bigint = 0 OR account_id = @account_id);
