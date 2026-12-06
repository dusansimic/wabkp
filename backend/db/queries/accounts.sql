-- name: ListWAAccounts :many
SELECT * FROM app.wa_accounts ORDER BY id;

-- name: ListActiveWAAccounts :many
SELECT * FROM app.wa_accounts WHERE status <> 'unlinked' ORDER BY id;

-- name: GetWAAccount :one
SELECT * FROM app.wa_accounts WHERE id = $1;

-- name: GetWAAccountByJID :one
SELECT * FROM app.wa_accounts WHERE jid = $1;

-- name: InsertWAAccount :one
INSERT INTO app.wa_accounts (jid, lid, push_name, status)
VALUES ($1, $2, $3, 'pairing')
ON CONFLICT (jid) DO UPDATE
    SET lid = excluded.lid,
        push_name = excluded.push_name,
        status = 'pairing',
        status_detail = '',
        banned_until = NULL,
        -- A new pairing gets a new full history sync.
        history_progress = 0
RETURNING *;

-- Sets status, detail and ban end. last_connected_at moves only when the
-- account becomes connected.
-- name: UpdateWAAccountStatus :one
UPDATE app.wa_accounts
SET status = @status,
    status_detail = @status_detail,
    banned_until = sqlc.narg('banned_until'),
    last_connected_at = CASE WHEN @status = 'connected' THEN now() ELSE last_connected_at END
WHERE id = @id
RETURNING *;

-- name: UpdateWAAccountPushName :exec
UPDATE app.wa_accounts SET push_name = $2 WHERE id = $1 AND push_name <> $2;

-- name: UpdateWAAccountLID :exec
UPDATE app.wa_accounts SET lid = $2 WHERE id = $1 AND lid <> $2;

-- name: UpdateWAAccountHistoryProgress :exec
UPDATE app.wa_accounts SET history_progress = $2 WHERE id = $1;

-- name: DeleteWAAccount :exec
DELETE FROM app.wa_accounts WHERE id = $1;
