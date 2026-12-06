-- +goose Up
-- Exports (see internal/export): a ZIP archive of chats, built by the task
-- "export.build" and stored at exports/{id}.zip.
CREATE TABLE app.exports (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    chat_ids         bigint[]    NOT NULL,
    -- json, txt, html
    formats          text[]      NOT NULL,
    -- Same bits as backup_jobs.content_kinds. Message kinds that are not in
    -- the list (location, contact, poll, system) are always exported.
    content_kinds    smallint    NOT NULL DEFAULT 127,
    from_ts          timestamptz,
    to_ts            timestamptz,
    state            text        NOT NULL DEFAULT 'queued'
                                 CHECK (state IN ('queued', 'running', 'done', 'failed')),
    s3_key           text        NOT NULL DEFAULT '',
    -- Size of the ZIP. Grows while the export runs.
    size             bigint      NOT NULL DEFAULT 0,
    error            text        NOT NULL DEFAULT '',
    -- Progress counters.
    chats_done       integer     NOT NULL DEFAULT 0,
    messages_written bigint      NOT NULL DEFAULT 0,
    media_written    bigint      NOT NULL DEFAULT 0,
    bytes            bigint      NOT NULL DEFAULT 0,
    created_at       timestamptz NOT NULL DEFAULT now(),
    finished_at      timestamptz,
    -- NULL means the export never expires.
    expires_at       timestamptz
);

CREATE INDEX exports_created_idx ON app.exports (created_at DESC, id DESC);
CREATE INDEX exports_expires_idx ON app.exports (expires_at) WHERE expires_at IS NOT NULL;

-- Edits, revokes, reactions and poll votes of given messages (message merge).
CREATE INDEX messages_target_idx ON app.messages (chat_id, target_wa_id) WHERE target_wa_id <> '';

-- +goose Down
DROP INDEX app.messages_target_idx;
DROP TABLE app.exports;
