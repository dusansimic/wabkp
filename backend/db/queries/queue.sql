-- Inserts a task. If dedup_key is set and a queued or running task has the
-- same key, nothing is inserted and no row is returned.
-- name: EnqueueTask :one
INSERT INTO app.tasks (kind, payload, run_at, max_attempts, dedup_key)
VALUES (@kind, @payload, @run_at, @max_attempts, sqlc.narg('dedup_key'))
ON CONFLICT (dedup_key) WHERE dedup_key IS NOT NULL AND state IN ('queued', 'running') DO NOTHING
RETURNING *;

-- Takes up to @batch_size due tasks of one kind. Other workers skip locked rows.
-- name: ClaimTasks :many
UPDATE app.tasks
SET state = 'running',
    attempts = attempts + 1,
    locked_until = now() + make_interval(secs => @lease_seconds::double precision)
WHERE id IN (
    SELECT t.id FROM app.tasks t
    WHERE t.state = 'queued' AND t.kind = @kind AND t.run_at <= now()
    ORDER BY t.run_at, t.id
    FOR UPDATE SKIP LOCKED
    LIMIT @batch_size
)
RETURNING *;

-- name: ExtendTaskLease :execrows
UPDATE app.tasks
SET locked_until = now() + make_interval(secs => @lease_seconds::double precision)
WHERE id = @id AND state = 'running';

-- name: CompleteTask :exec
UPDATE app.tasks
SET state = 'done', locked_until = NULL, last_error = '', finished_at = now()
WHERE id = $1 AND state = 'running';

-- Puts the task back in the queue to run again at run_at.
-- name: RetryTask :exec
UPDATE app.tasks
SET state = 'queued', locked_until = NULL, run_at = @run_at, last_error = @last_error
WHERE id = @id AND state = 'running';

-- Puts the task back without counting the attempt (the worker was stopped).
-- name: ReleaseTask :exec
UPDATE app.tasks
SET state = 'queued', locked_until = NULL, attempts = GREATEST(attempts - 1, 0)
WHERE id = $1 AND state = 'running';

-- name: FailTask :exec
UPDATE app.tasks
SET state = 'failed', locked_until = NULL, last_error = @last_error, finished_at = now()
WHERE id = @id AND state = 'running';

-- Tasks whose lease ran out: the worker died. Out of attempts: failed, else queued.
-- name: RecoverStaleTasks :execrows
UPDATE app.tasks
SET state = CASE WHEN attempts >= max_attempts THEN 'failed' ELSE 'queued' END,
    locked_until = NULL,
    last_error = 'lease expired',
    finished_at = CASE WHEN attempts >= max_attempts THEN now() ELSE NULL END
WHERE state = 'running' AND locked_until < now();

-- name: DeleteOldDoneTasks :execrows
DELETE FROM app.tasks WHERE state = 'done' AND finished_at < @before;

-- name: GetTask :one
SELECT * FROM app.tasks WHERE id = $1;

-- Puts the task back to run at run_at without counting the attempt. The task
-- waited for something (for example a banned account) and did not fail.
-- name: PostponeTask :exec
UPDATE app.tasks
SET state = 'queued', locked_until = NULL, run_at = @run_at, attempts = GREATEST(attempts - 1, 0)
WHERE id = @id AND state = 'running';
