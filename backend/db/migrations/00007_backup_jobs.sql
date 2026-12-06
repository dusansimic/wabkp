-- +goose Up
-- Backup jobs (see internal/jobs): one job per chat.
CREATE TABLE app.backup_jobs (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    chat_id         bigint      NOT NULL UNIQUE REFERENCES app.chats (id) ON DELETE CASCADE,
    mode            text        NOT NULL CHECK (mode IN ('continuous', 'snapshot')),
    -- Bit n is set when the content kind is wanted. The bit of a message kind
    -- is (archive Kind number - 1): bit 0 text (always set), 1 photos,
    -- 2 videos, 3 video notes, 4 voice notes, 5 audio files, 6 documents,
    -- 7 stickers. Profile pictures have their own column.
    content_kinds   smallint    NOT NULL DEFAULT 127,
    from_ts         timestamptz,
    to_ts           timestamptz,
    fetch_older     boolean     NOT NULL DEFAULT false,
    include_avatars boolean     NOT NULL DEFAULT false,
    state           text        NOT NULL DEFAULT 'created'
                                CHECK (state IN ('created', 'importing', 'deep_history', 'media',
                                                 'live', 'done', 'failed')),
    state_detail    text        NOT NULL DEFAULT '',
    -- A paused job keeps its state. Resume continues from it.
    paused          boolean     NOT NULL DEFAULT false,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    last_run_at     timestamptz
);

-- Media state machine columns.
ALTER TABLE app.media
    ADD COLUMN retry_cycles   integer     NOT NULL DEFAULT 0,
    ADD COLUMN retry_sent_at  timestamptz,
    ADD COLUMN next_attempt_at timestamptz;

-- Finds the media of a media retry answer (message ID) and the open retry requests.
CREATE INDEX media_retry_wa_idx ON app.media (account_id, source_wa_id) WHERE state = 'retry_requested';
CREATE INDEX media_retry_sent_idx ON app.media (retry_sent_at) WHERE state = 'retry_requested';

-- Profile pictures. One row per picture, so the same picture is stored once.
CREATE TABLE app.avatars (
    account_id bigint      NOT NULL,
    jid        text        NOT NULL,
    picture_id text        NOT NULL,
    s3_key     text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, jid, picture_id)
);

-- +goose Down
DROP TABLE app.avatars;
DROP INDEX app.media_retry_sent_idx;
DROP INDEX app.media_retry_wa_idx;
ALTER TABLE app.media DROP COLUMN next_attempt_at, DROP COLUMN retry_sent_at, DROP COLUMN retry_cycles;
DROP TABLE app.backup_jobs;
