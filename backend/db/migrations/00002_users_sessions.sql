-- +goose Up
CREATE TABLE app.users (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    username      text        NOT NULL UNIQUE,
    password_hash text        NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);

-- The session ID is the sha256 of the cookie token. The token itself is never stored.
CREATE TABLE app.sessions (
    id           bytea       PRIMARY KEY CHECK (octet_length(id) = 32),
    user_id      bigint      NOT NULL REFERENCES app.users (id) ON DELETE CASCADE,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    user_agent   text        NOT NULL DEFAULT '',
    ip           text        NOT NULL DEFAULT ''
);

CREATE INDEX sessions_user_id_idx ON app.sessions (user_id);
CREATE INDEX sessions_expires_at_idx ON app.sessions (expires_at);

-- +goose Down
DROP TABLE app.sessions;
DROP TABLE app.users;
