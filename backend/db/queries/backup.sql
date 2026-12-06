-- ---------------------------------------------------------------------------
-- Backup jobs
-- ---------------------------------------------------------------------------

-- name: InsertBackupJob :one
INSERT INTO app.backup_jobs (chat_id, mode, content_kinds, from_ts, to_ts, fetch_older, include_avatars)
VALUES (@chat_id, @mode, @content_kinds, sqlc.narg('from_ts'), sqlc.narg('to_ts'), @fetch_older, @include_avatars)
RETURNING *;

-- name: GetBackupJob :one
SELECT * FROM app.backup_jobs WHERE id = $1;

-- name: GetBackupJobByChat :one
SELECT * FROM app.backup_jobs WHERE chat_id = $1;

-- Chats of the list that have a job already.
-- name: ListJobChatIDs :many
SELECT chat_id FROM app.backup_jobs WHERE chat_id = ANY(@chat_ids::bigint[]) ORDER BY chat_id;

-- name: ListBackupJobsView :many
SELECT j.*, c.name AS chat_name, c.kind AS chat_kind, c.jid AS chat_jid, c.account_id,
       COALESCE(a.push_name, '')::text AS account_name, COALESCE(a.jid, '')::text AS account_jid,
       COALESCE(a.status, '')::text AS account_status, COALESCE(a.status_detail, '')::text AS account_status_detail
FROM app.backup_jobs j
JOIN app.chats c ON c.id = j.chat_id
LEFT JOIN app.wa_accounts a ON a.id = c.account_id
WHERE (@account_id::bigint = 0 OR c.account_id = @account_id)
  AND (COALESCE(cardinality(@ids::bigint[]), 0) = 0 OR j.id = ANY(@ids::bigint[]))
ORDER BY j.id DESC;

-- name: UpdateBackupJobConfig :one
UPDATE app.backup_jobs
SET mode = @mode, content_kinds = @content_kinds, from_ts = sqlc.narg('from_ts'), to_ts = sqlc.narg('to_ts'),
    fetch_older = @fetch_older, include_avatars = @include_avatars, updated_at = now()
WHERE id = @id
RETURNING *;

-- name: SetBackupJobState :exec
UPDATE app.backup_jobs
SET state = @state, state_detail = @state_detail, updated_at = now(),
    last_run_at = CASE WHEN @state = 'importing' THEN now() ELSE last_run_at END
WHERE id = @id;

-- Changes the detail text only.
-- name: SetBackupJobDetail :exec
UPDATE app.backup_jobs SET state_detail = @state_detail, updated_at = now() WHERE id = @id AND state_detail <> @state_detail;

-- name: SetBackupJobPaused :one
UPDATE app.backup_jobs SET paused = @paused, updated_at = now() WHERE id = @id RETURNING *;

-- name: DeleteBackupJob :exec
DELETE FROM app.backup_jobs WHERE id = $1;

-- Jobs that need a runner after a restart.
-- name: ListRunnableJobs :many
SELECT * FROM app.backup_jobs
WHERE NOT paused AND state IN ('created', 'importing', 'deep_history', 'media')
ORDER BY id;

-- A job that takes live messages: continuous, not paused, not failed.
-- name: GetLiveJobByChat :one
SELECT * FROM app.backup_jobs
WHERE chat_id = $1 AND mode = 'continuous' AND NOT paused AND state <> 'failed';

-- ---------------------------------------------------------------------------
-- Messages of a job
-- ---------------------------------------------------------------------------

-- The oldest message that can anchor a history request.
-- name: GetOldestAnchorMessage :one
SELECT wa_id, ts, sender_jid, from_me FROM app.messages
WHERE chat_id = $1 AND kind NOT IN (12, 13, 14)
ORDER BY ts, wa_id
LIMIT 1;

-- name: GetNewestMessageTime :one
SELECT COALESCE(max(ts), 'epoch')::timestamptz FROM app.messages WHERE chat_id = $1;

-- name: GetMessageSender :one
SELECT sender_jid, from_me FROM app.messages WHERE chat_id = $1 AND wa_id = $2;

-- ---------------------------------------------------------------------------
-- Job progress. One statement for many jobs.
-- ---------------------------------------------------------------------------

-- name: JobProgress :many
SELECT s.chat_id, 'staged'::text AS metric, ''::text AS state, 0::smallint AS kind, s.n, 0::bigint AS bytes
FROM (SELECT chat_id, count(*)::bigint AS n FROM app.messages
      WHERE chat_id = ANY(@chat_ids::bigint[]) AND segment_id IS NULL GROUP BY chat_id) s
UNION ALL
SELECT g.chat_id, 'sealed', '', 0::smallint, g.n, 0::bigint
FROM (SELECT chat_id, COALESCE(sum(msg_count), 0)::bigint AS n FROM app.segments
      WHERE chat_id = ANY(@chat_ids::bigint[]) GROUP BY chat_id) g
UNION ALL
SELECT x.chat_id, 'media', x.state, x.kind, count(*)::bigint,
       COALESCE(sum(CASE WHEN x.state = 'stored' THEN x.file_length ELSE 0 END), 0)::bigint
FROM (SELECT DISTINCT ON (m.chat_id, md.id) m.chat_id, md.state, m.kind, md.file_length
      FROM app.messages m JOIN app.media md ON md.id = m.media_id
      WHERE m.chat_id = ANY(@chat_ids::bigint[])
      ORDER BY m.chat_id, md.id) x
GROUP BY x.chat_id, x.state, x.kind;

-- ---------------------------------------------------------------------------
-- Media of a job. "Wanted" means: a message of the chat has a kind that the
-- job of the chat collects. Message kinds 2..8 are media; bit = kind - 1.
-- ---------------------------------------------------------------------------

-- Pending media that no job wants becomes skipped. ids limits the check to some
-- media rows (empty means all media of the chat).
-- name: SkipUnwantedMedia :execrows
UPDATE app.media md SET state = 'skipped', updated_at = now()
WHERE md.state = 'pending'
  AND (COALESCE(cardinality(@ids::bigint[]), 0) = 0 OR md.id = ANY(@ids::bigint[]))
  AND EXISTS (SELECT 1 FROM app.messages m WHERE m.chat_id = @chat_id AND m.media_id = md.id)
  AND NOT EXISTS (
      SELECT 1 FROM app.messages m2 JOIN app.backup_jobs j2 ON j2.chat_id = m2.chat_id
      WHERE m2.media_id = md.id
        AND CASE WHEN m2.kind BETWEEN 2 AND 8 THEN (j2.content_kinds >> (m2.kind - 1)) & 1 ELSE 0 END = 1);

-- Skipped media that the job of the chat wants now (the owner checked a kind) becomes pending.
-- name: UnskipWantedMedia :execrows
UPDATE app.media md SET state = 'pending', updated_at = now()
WHERE md.state = 'skipped'
  AND EXISTS (
      SELECT 1 FROM app.messages m JOIN app.backup_jobs j ON j.chat_id = m.chat_id
      WHERE m.chat_id = @chat_id AND m.media_id = md.id
        AND CASE WHEN m.kind BETWEEN 2 AND 8 THEN (j.content_kinds >> (m.kind - 1)) & 1 ELSE 0 END = 1);

-- name: ListWantedPendingMedia :many
SELECT md.id FROM app.media md
WHERE md.state = 'pending' AND md.id > @after_id
  AND (COALESCE(cardinality(@ids::bigint[]), 0) = 0 OR md.id = ANY(@ids::bigint[]))
  AND EXISTS (
      SELECT 1 FROM app.messages m JOIN app.backup_jobs j ON j.chat_id = m.chat_id
      WHERE m.chat_id = @chat_id AND m.media_id = md.id
        AND CASE WHEN m.kind BETWEEN 2 AND 8 THEN (j.content_kinds >> (m.kind - 1)) & 1 ELSE 0 END = 1)
ORDER BY md.id
LIMIT @row_limit;

-- Wanted media of the chat that is not final.
-- name: CountOpenWantedMedia :one
SELECT count(*)::bigint FROM app.media md
WHERE md.state IN ('pending', 'downloading', 'retry_requested')
  AND EXISTS (
      SELECT 1 FROM app.messages m JOIN app.backup_jobs j ON j.chat_id = m.chat_id
      WHERE m.chat_id = @chat_id AND m.media_id = md.id
        AND CASE WHEN m.kind BETWEEN 2 AND 8 THEN (j.content_kinds >> (m.kind - 1)) & 1 ELSE 0 END = 1);

-- name: ResetFailedMedia :many
UPDATE app.media md
SET state = 'pending', attempts = 0, retry_cycles = 0, last_error = '', next_attempt_at = NULL, updated_at = now()
WHERE md.state = 'failed'
  AND EXISTS (
      SELECT 1 FROM app.messages m JOIN app.backup_jobs j ON j.chat_id = m.chat_id
      WHERE m.chat_id = @chat_id AND m.media_id = md.id
        AND CASE WHEN m.kind BETWEEN 2 AND 8 THEN (j.content_kinds >> (m.kind - 1)) & 1 ELSE 0 END = 1)
RETURNING md.id;

-- ---------------------------------------------------------------------------
-- Media worker
-- ---------------------------------------------------------------------------

-- name: GetMedia :one
SELECT * FROM app.media WHERE id = $1;

-- name: FindMediaForRetry :one
SELECT * FROM app.media
WHERE account_id = @account_id AND source_wa_id = @source_wa_id AND state = 'retry_requested'
ORDER BY id
LIMIT 1;

-- Takes the media for a download. Only pending and interrupted rows.
-- name: StartMediaDownload :one
UPDATE app.media SET state = 'downloading', attempts = attempts + 1, updated_at = now()
WHERE id = $1 AND state IN ('pending', 'downloading')
RETURNING *;

-- name: SetMediaStored :exec
UPDATE app.media
SET state = 'stored', s3_key = @s3_key, file_length = @file_length, last_error = '', next_attempt_at = NULL, updated_at = now()
WHERE id = @id;

-- Sets a state with an error text. Used for pending (retry later), failed and unavailable.
-- name: SetMediaState :exec
UPDATE app.media
SET state = @state, last_error = @last_error, next_attempt_at = sqlc.narg('next_attempt_at'), updated_at = now()
WHERE id = @id;

-- The retry receipt was sent. The phone has 10 minutes to answer.
-- name: SetMediaRetryRequested :exec
UPDATE app.media
SET state = 'retry_requested', retry_cycles = retry_cycles + 1, retry_sent_at = now(), updated_at = now()
WHERE id = $1;

-- The phone sent a new path.
-- name: SetMediaDirectPath :exec
UPDATE app.media SET direct_path = @direct_path, state = 'pending', retry_sent_at = NULL, updated_at = now()
WHERE id = @id AND state = 'retry_requested';

-- Open retry requests without an answer for too long: ask again (pending) or
-- give up (failed, after the maximum number of cycles).
-- name: ExpireMediaRetries :many
UPDATE app.media
SET state = CASE WHEN retry_cycles < @max_cycles::integer THEN 'pending' ELSE 'failed' END,
    last_error = CASE WHEN retry_cycles < @max_cycles::integer THEN last_error
                      ELSE 'the phone did not answer the media retry requests' END,
    retry_sent_at = NULL, updated_at = now()
WHERE state = 'retry_requested' AND retry_sent_at < @older_than
RETURNING id, state;

-- ---------------------------------------------------------------------------
-- Delete of a job with data
-- ---------------------------------------------------------------------------

-- name: ListChatMediaIDs :many
SELECT DISTINCT media_id FROM app.messages WHERE chat_id = $1 AND media_id IS NOT NULL;

-- name: DeleteMessagesByChat :exec
DELETE FROM app.messages WHERE chat_id = $1;

-- Deletes media rows that no message references any more. Returns the objects to delete.
-- name: DeleteUnreferencedMedia :many
DELETE FROM app.media md
WHERE md.id = ANY(@ids::bigint[])
  AND NOT EXISTS (SELECT 1 FROM app.messages m WHERE m.media_id = md.id)
RETURNING md.s3_key, md.state;

-- ---------------------------------------------------------------------------
-- Account delete and avatars
-- ---------------------------------------------------------------------------

-- name: ListMediaKeysByAccount :many
SELECT s3_key FROM app.media WHERE account_id = $1 AND s3_key <> '';

-- name: ListAvatarKeysByAccount :many
SELECT s3_key FROM app.avatars WHERE account_id = $1;

-- name: DeleteAvatarsByAccount :exec
DELETE FROM app.avatars WHERE account_id = $1;

-- name: InsertAvatar :exec
INSERT INTO app.avatars (account_id, jid, picture_id, s3_key)
VALUES ($1, $2, $3, $4)
ON CONFLICT DO NOTHING;

-- name: GetAvatar :one
SELECT * FROM app.avatars WHERE account_id = $1 AND jid = $2 AND picture_id = $3;

-- Jobs of an account with the JIDs of their chats. History chunks use it to
-- find the chats that take their messages.
-- name: ListJobsForAccount :many
SELECT j.*, c.jid AS chat_jid, c.alt_jid AS chat_alt_jid
FROM app.backup_jobs j JOIN app.chats c ON c.id = j.chat_id
WHERE c.account_id = $1;

-- Tells if some job wants the media file and if one of these jobs is not paused.
-- name: MediaJobActivity :one
SELECT COALESCE(bool_or(true), false)::boolean AS wanted,
       COALESCE(bool_or(NOT j.paused), false)::boolean AS active
FROM app.messages m JOIN app.backup_jobs j ON j.chat_id = m.chat_id
WHERE m.media_id = $1
  AND CASE WHEN m.kind BETWEEN 2 AND 8 THEN (j.content_kinds >> (m.kind - 1)) & 1 ELSE 0 END = 1;
