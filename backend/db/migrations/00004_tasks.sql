-- +goose Up
-- Postgres job queue. See internal/queue.
CREATE TABLE app.tasks (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind         text        NOT NULL,
    payload      jsonb       NOT NULL DEFAULT '{}',
    state        text        NOT NULL DEFAULT 'queued'
                             CHECK (state IN ('queued', 'running', 'done', 'failed')),
    run_at       timestamptz NOT NULL DEFAULT now(),
    attempts     integer     NOT NULL DEFAULT 0,
    max_attempts integer     NOT NULL DEFAULT 8 CHECK (max_attempts > 0),
    -- Lease end of a running task. A worker extends it while it works.
    locked_until timestamptz,
    last_error   text        NOT NULL DEFAULT '',
    -- At most one queued or running task can have a given key.
    dedup_key    text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    finished_at  timestamptz
);

CREATE INDEX tasks_queued_idx ON app.tasks (kind, run_at, id) WHERE state = 'queued';
CREATE INDEX tasks_running_idx ON app.tasks (locked_until) WHERE state = 'running';
CREATE INDEX tasks_done_idx ON app.tasks (finished_at) WHERE state = 'done';
CREATE UNIQUE INDEX tasks_dedup_idx ON app.tasks (dedup_key)
    WHERE dedup_key IS NOT NULL AND state IN ('queued', 'running');

-- +goose Down
DROP TABLE app.tasks;
