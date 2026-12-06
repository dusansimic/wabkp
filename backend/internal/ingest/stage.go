package ingest

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
)

// StageResult is the outcome of StageMessages.
type StageResult struct {
	// Received is the number of messages given.
	Received int
	// Skipped is the number of messages that were not stored (silent protocol
	// messages and messages without ID).
	Skipped int
	// Inserted is the number of new rows. Messages that were staged before are
	// not counted.
	Inserted int
}

const (
	createStageTables = `
CREATE TEMP TABLE stage_msgs (
    wa_id        text        NOT NULL,
    ts           timestamptz NOT NULL,
    sender_jid   text        NOT NULL,
    from_me      boolean     NOT NULL,
    kind         smallint    NOT NULL,
    target_wa_id text        NOT NULL,
    media_sha256 bytea,
    raw          bytea       NOT NULL
) ON COMMIT DROP;
CREATE TEMP TABLE stage_media (
    file_sha256 bytea    NOT NULL,
    kind        smallint NOT NULL,
    mimetype    text     NOT NULL,
    file_length bigint   NOT NULL,
    direct_path text     NOT NULL,
    media_key   bytea,
    enc_sha256  bytea,
    source_wa_id text    NOT NULL
) ON COMMIT DROP;`

	// A file seen again fills the download fields if the first sighting had none.
	insertStagedMedia = `
INSERT INTO app.media (account_id, file_sha256, kind, mimetype, file_length, direct_path,
                       media_key, enc_sha256, source_chat_id, source_wa_id)
SELECT $1, file_sha256, kind, mimetype, file_length, direct_path, media_key, enc_sha256, $2, source_wa_id
FROM stage_media
ON CONFLICT (account_id, file_sha256) DO UPDATE SET
    direct_path = excluded.direct_path,
    media_key = COALESCE(excluded.media_key, app.media.media_key),
    enc_sha256 = COALESCE(excluded.enc_sha256, app.media.enc_sha256),
    updated_at = now()
WHERE app.media.state IN ('pending', 'failed', 'retry_requested')
  AND ((app.media.direct_path = '' AND excluded.direct_path <> '')
       OR (app.media.media_key IS NULL AND excluded.media_key IS NOT NULL))`

	insertStagedMessages = `
INSERT INTO app.messages (chat_id, wa_id, ts, sender_jid, from_me, kind, target_wa_id, media_id, raw)
SELECT $1, s.wa_id, s.ts, s.sender_jid, s.from_me, s.kind, s.target_wa_id, m.id, s.raw
FROM stage_msgs s
LEFT JOIN app.media m ON m.account_id = $2 AND m.file_sha256 = s.media_sha256
ON CONFLICT (chat_id, wa_id) DO NOTHING`
)

// StageMessages writes messages of a chat to the staging table (app.messages).
// It is safe to call many times with the same messages: rows that exist are
// kept (dedup on chat_id and wa_id).
//
// The rows go through a temporary table with COPY and then one
// INSERT ... ON CONFLICT DO NOTHING, so a history chunk with tens of
// thousands of messages is one round trip. Media files of the messages become
// rows with state "pending", one row for each file hash of the account. Nothing
// is downloaded here.
func (s *Service) StageMessages(ctx context.Context, chatID int64, msgs []NormalizedMessage) (StageResult, error) {
	res := StageResult{Received: len(msgs)}
	chat, err := s.q.GetChat(ctx, chatID)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, ErrChatNotFound
	}
	if err != nil {
		return res, fmt.Errorf("get chat: %w", err)
	}

	type msgRow = []any
	var msgRows []msgRow
	var mediaRows []msgRow
	seenMsg := make(map[string]struct{}, len(msgs))
	seenMedia := make(map[string]struct{})
	for _, m := range msgs {
		if m.Silent || m.WAID == "" {
			res.Skipped++
			continue
		}
		if _, dup := seenMsg[m.WAID]; dup {
			res.Skipped++
			continue
		}
		seenMsg[m.WAID] = struct{}{}

		raw, err := proto.Marshal(m.Archived())
		if err != nil {
			return res, fmt.Errorf("marshal message %s: %w", m.WAID, err)
		}
		var mediaSHA []byte
		if len(m.Media) > 0 {
			ref := m.Media[0]
			mediaSHA = ref.FileSHA256
			if _, dup := seenMedia[string(ref.FileSHA256)]; !dup {
				seenMedia[string(ref.FileSHA256)] = struct{}{}
				mediaRows = append(mediaRows, msgRow{
					ref.FileSHA256, int16(ref.Kind), ref.Mimetype, ref.FileLength, ref.DirectPath,
					nilIfEmpty(ref.MediaKey), nilIfEmpty(ref.FileEncSHA256), m.WAID,
				})
			}
		}
		msgRows = append(msgRows, msgRow{
			m.WAID, m.Timestamp, m.SenderJID, m.FromMe, int16(m.Kind), m.TargetWAID, nilIfEmpty(mediaSHA), raw,
		})
	}
	if len(msgRows) == 0 {
		return res, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return res, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(ctx, createStageTables); err != nil {
		return res, fmt.Errorf("create staging tables: %w", err)
	}
	if len(mediaRows) > 0 {
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"stage_media"},
			[]string{"file_sha256", "kind", "mimetype", "file_length", "direct_path", "media_key", "enc_sha256", "source_wa_id"},
			pgx.CopyFromRows(mediaRows)); err != nil {
			return res, fmt.Errorf("copy media: %w", err)
		}
		if _, err := tx.Exec(ctx, insertStagedMedia, chat.AccountID, chatID); err != nil {
			return res, fmt.Errorf("insert media: %w", err)
		}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"stage_msgs"},
		[]string{"wa_id", "ts", "sender_jid", "from_me", "kind", "target_wa_id", "media_sha256", "raw"},
		pgx.CopyFromRows(msgRows)); err != nil {
		return res, fmt.Errorf("copy messages: %w", err)
	}
	tag, err := tx.Exec(ctx, insertStagedMessages, chatID, chat.AccountID)
	if err != nil {
		return res, fmt.Errorf("insert messages: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return res, fmt.Errorf("commit: %w", err)
	}
	res.Inserted = int(tag.RowsAffected())
	return res, nil
}

func nilIfEmpty(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}
