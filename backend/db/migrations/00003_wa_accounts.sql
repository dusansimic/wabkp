-- +goose Up
CREATE TABLE app.wa_accounts (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- Full device JID (with device number). Matches whatsmeow.whatsmeow_device.jid.
    jid              text        NOT NULL UNIQUE,
    lid              text        NOT NULL DEFAULT '',
    push_name        text        NOT NULL DEFAULT '',
    status           text        NOT NULL DEFAULT 'pairing'
                                 CHECK (status IN ('pairing', 'connected', 'disconnected', 'unlinked', 'banned')),
    status_detail    text        NOT NULL DEFAULT '',
    history_progress integer     NOT NULL DEFAULT 0 CHECK (history_progress BETWEEN 0 AND 100),
    banned_until     timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now(),
    last_connected_at timestamptz
);

-- +goose Down
DROP TABLE app.wa_accounts;
