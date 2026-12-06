-- name: GetChat :one
SELECT * FROM app.chats WHERE id = $1;

-- name: GetChatByJID :one
SELECT * FROM app.chats WHERE account_id = $1 AND jid = $2;

-- Finds a chat by either form of its JID. The row with an exact match on jid
-- comes first.
-- name: FindChatByJIDs :one
SELECT * FROM app.chats
WHERE account_id = @account_id
  AND (jid = ANY(@jids::text[]) OR (alt_jid <> '' AND alt_jid = ANY(@jids::text[])))
ORDER BY (jid = @jid) DESC, id
LIMIT 1;

-- name: RenameChatJID :exec
UPDATE app.chats SET jid = $2, updated_at = now() WHERE id = $1;

-- Creates a chat or updates it. Nullable arguments mean "no new value".
-- The name is replaced only if it is not empty and its rank is not lower.
-- name: UpsertChat :one
INSERT INTO app.chats (account_id, jid, alt_jid, kind, name, name_rank, archived, pinned,
                       last_msg_at, ephemeral_seconds, history_end_type)
VALUES (@account_id, @jid, @alt_jid, @kind, @name,
        CASE WHEN @name::text <> '' THEN @name_rank::smallint ELSE 0::smallint END,
        COALESCE(sqlc.narg('archived')::boolean, false),
        COALESCE(sqlc.narg('pinned')::boolean, false),
        COALESCE(sqlc.narg('last_msg_at')::timestamptz, 'epoch'),
        COALESCE(sqlc.narg('ephemeral_seconds')::integer, 0),
        sqlc.narg('history_end_type')::smallint)
ON CONFLICT (account_id, jid) DO UPDATE SET
    alt_jid = CASE WHEN excluded.alt_jid <> '' THEN excluded.alt_jid ELSE app.chats.alt_jid END,
    name = CASE WHEN excluded.name <> '' AND excluded.name_rank >= app.chats.name_rank
                THEN excluded.name ELSE app.chats.name END,
    name_rank = CASE WHEN excluded.name <> '' AND excluded.name_rank >= app.chats.name_rank
                     THEN excluded.name_rank ELSE app.chats.name_rank END,
    archived = COALESCE(sqlc.narg('archived')::boolean, app.chats.archived),
    pinned = COALESCE(sqlc.narg('pinned')::boolean, app.chats.pinned),
    last_msg_at = GREATEST(app.chats.last_msg_at, COALESCE(sqlc.narg('last_msg_at')::timestamptz, 'epoch')),
    ephemeral_seconds = COALESCE(sqlc.narg('ephemeral_seconds')::integer, app.chats.ephemeral_seconds),
    history_end_type = COALESCE(sqlc.narg('history_end_type')::smallint, app.chats.history_end_type),
    updated_at = now()
RETURNING *, (xmax = 0) AS inserted;

-- name: SetChatMutedUntil :exec
UPDATE app.chats SET muted_until = sqlc.narg('muted_until'), updated_at = now() WHERE id = @id;

-- Applies a name of one source to an existing chat. Same rank rule as UpsertChat.
-- name: SetChatName :exec
UPDATE app.chats
SET name = @name, name_rank = @name_rank, updated_at = now()
WHERE account_id = @account_id
  AND (jid = ANY(@jids::text[]) OR (alt_jid <> '' AND alt_jid = ANY(@jids::text[])))
  AND @name::text <> '' AND @name_rank >= name_rank AND name <> @name;

-- name: ListChatsWithoutName :many
SELECT * FROM app.chats WHERE account_id = $1 AND name = '' ORDER BY last_msg_at DESC, id;

-- name: ListChatsByKind :many
SELECT * FROM app.chats WHERE account_id = $1 AND kind = $2 ORDER BY id;

-- One page of the chat list. The page is cut first, then the inbox count is
-- computed for the rows of the page only.
-- name: ListChats :many
WITH page AS (
    SELECT c.*
    FROM app.chats c
    WHERE c.account_id = @account_id
      AND (cardinality(@kinds::text[]) = 0 OR c.kind = ANY(@kinds::text[]))
      AND (sqlc.narg('pattern')::text IS NULL
           OR c.name ILIKE sqlc.narg('pattern')::text ESCAPE '\'
           OR c.jid ILIKE sqlc.narg('pattern')::text ESCAPE '\'
           OR c.alt_jid ILIKE sqlc.narg('pattern')::text ESCAPE '\')
      AND (sqlc.narg('archived')::boolean IS NULL OR c.archived = sqlc.narg('archived')::boolean)
      AND (sqlc.narg('has_job')::boolean IS NULL
           OR EXISTS (SELECT 1 FROM app.backup_jobs bj WHERE bj.chat_id = c.id) = sqlc.narg('has_job')::boolean)
      AND (sqlc.narg('after_ts')::timestamptz IS NULL
           OR c.last_msg_at < sqlc.narg('after_ts')::timestamptz
           OR (c.last_msg_at = sqlc.narg('after_ts')::timestamptz AND c.id > sqlc.narg('after_id')::bigint))
    ORDER BY c.last_msg_at DESC, c.id
    LIMIT @page_limit
)
SELECT p.*,
       COALESCE(j.state, '')::text AS job_state,
       COALESCE(j.paused, false)::boolean AS job_paused,
       COALESCE(j.mode, '')::text AS job_mode,
       COALESCE((SELECT sum(h.msg_count)
                 FROM app.history_blob_chats h
                 JOIN app.history_blobs b ON b.id = h.blob_id
                 WHERE b.account_id = p.account_id
                   AND h.chat_jid IN (p.jid, p.alt_jid)), 0)::bigint AS inbox_msg_count
FROM page p
LEFT JOIN app.backup_jobs j ON j.chat_id = p.id
ORDER BY p.last_msg_at DESC, p.id;

-- name: CountInboxMessages :one
SELECT COALESCE(sum(h.msg_count), 0)::bigint
FROM app.history_blob_chats h
JOIN app.history_blobs b ON b.id = h.blob_id
WHERE b.account_id = @account_id AND h.chat_jid = ANY(@jids::text[]);

-- name: CountChatMessages :one
SELECT count(*) FROM app.messages WHERE chat_id = $1;

-- name: DeleteChatsByAccount :exec
DELETE FROM app.chats WHERE account_id = $1;

-- name: SetChatKind :exec
UPDATE app.chats SET kind = @kind, updated_at = now()
WHERE account_id = @account_id AND jid = ANY(@jids::text[]) AND kind <> @kind;

-- Names from the address book (participants.display_name) for direct chats.
-- name: ApplyParticipantDisplayNames :execrows
UPDATE app.chats c
SET name = p.display_name, name_rank = 3, updated_at = now()
FROM app.participants p
WHERE c.account_id = @account_id AND c.kind = 'dm' AND p.account_id = c.account_id
  AND (p.jid = c.jid OR (c.alt_jid <> '' AND p.jid = c.alt_jid))
  AND p.display_name <> '' AND c.name_rank <= 3 AND c.name <> p.display_name;

-- Push names for direct chats that have no better name.
-- name: ApplyParticipantPushNames :execrows
UPDATE app.chats c
SET name = p.push_name, name_rank = 1, updated_at = now()
FROM app.participants p
WHERE c.account_id = @account_id AND c.kind = 'dm' AND p.account_id = c.account_id
  AND (p.jid = c.jid OR (c.alt_jid <> '' AND p.jid = c.alt_jid))
  AND p.push_name <> '' AND c.name_rank <= 1 AND c.name <> p.push_name;
