-- name: CountUsers :one
SELECT count(*) FROM app.users;

-- name: CreateUser :one
INSERT INTO app.users (username, password_hash)
VALUES ($1, $2)
RETURNING *;

-- name: GetUserByUsername :one
SELECT * FROM app.users WHERE username = $1;

-- name: GetUserByID :one
SELECT * FROM app.users WHERE id = $1;

-- name: UpdateUserPassword :exec
UPDATE app.users SET password_hash = $2 WHERE id = $1;

-- name: CreateSession :one
INSERT INTO app.sessions (id, user_id, expires_at, user_agent, ip)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetSession :one
SELECT * FROM app.sessions WHERE id = $1;

-- name: TouchSession :exec
UPDATE app.sessions SET last_seen_at = $2 WHERE id = $1;

-- name: ListSessions :many
SELECT * FROM app.sessions
WHERE user_id = $1 AND expires_at > $2 AND last_seen_at > $3
ORDER BY last_seen_at DESC;

-- name: DeleteSession :execrows
DELETE FROM app.sessions WHERE id = $1 AND user_id = $2;

-- name: DeleteOtherSessions :execrows
DELETE FROM app.sessions WHERE user_id = $1 AND id <> $2;

-- name: DeleteExpiredSessions :execrows
-- A session is dead when it passed its absolute expiry or was idle too long.
-- $2 is the cut-off for the last seen time (now - idle TTL).
DELETE FROM app.sessions WHERE expires_at <= $1 OR last_seen_at <= $2;

-- name: DeleteUserSessions :execrows
DELETE FROM app.sessions WHERE user_id = $1;
