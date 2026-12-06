package ingest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.mau.fi/whatsmeow/types"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
)

// Name ranks. A name replaces the stored name if its rank is not lower.
const (
	rankNone    int16 = 0
	rankPush    int16 = 1 // push name that the user chose for themselves
	rankHistory int16 = 2 // name in the history sync, business name
	rankContact int16 = 3 // name in the address book, group subject
)

// ErrChatNotFound means no chat matches.
var ErrChatNotFound = errors.New("chat not found")

// chatUpdate is the new data of a chat. Pointer fields that are nil are not changed.
type chatUpdate struct {
	AccountID int64
	JID       types.JID // preferred form, without device
	AltJID    types.JID
	Kind      string
	Name      string
	NameRank  int16

	Archived         *bool
	Pinned           *bool
	LastMsgAt        *time.Time
	EphemeralSeconds *int32
	HistoryEndType   *int16
}

// upsertChat creates the chat or updates it. It also joins a chat that was first
// seen under its LID with the same chat under its phone JID. The result says if
// the row is new.
func upsertChat(ctx context.Context, q *sqlcgen.Queries, in chatUpdate) (sqlcgen.UpsertChatRow, error) {
	jid := in.JID.String()
	alt := ""
	if !in.AltJID.IsEmpty() {
		alt = in.AltJID.String()
	}

	forms := []string{jid}
	if alt != "" {
		forms = append(forms, alt)
	}
	existing, err := q.FindChatByJIDs(ctx, sqlcgen.FindChatByJIDsParams{AccountID: in.AccountID, Jids: forms, Jid: jid})
	switch {
	case err == nil:
		if existing.Jid != jid {
			if isPhoneJID(in.JID) && !isPhoneJID(parseOrEmpty(existing.Jid)) {
				// The chat was stored under its LID. Now the phone JID is known.
				if err := q.RenameChatJID(ctx, sqlcgen.RenameChatJIDParams{ID: existing.ID, Jid: jid}); err != nil {
					return sqlcgen.UpsertChatRow{}, fmt.Errorf("rename chat: %w", err)
				}
				if alt == "" {
					alt = existing.Jid
				}
			} else {
				// The stored form is the preferred one. Keep it.
				if alt == "" || alt == existing.Jid {
					alt = jid
				}
				jid = existing.Jid
			}
		}
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return sqlcgen.UpsertChatRow{}, fmt.Errorf("find chat: %w", err)
	}

	p := sqlcgen.UpsertChatParams{
		AccountID: in.AccountID,
		Jid:       jid,
		AltJid:    alt,
		Kind:      in.Kind,
		Name:      in.Name,
		NameRank:  in.NameRank,
	}
	if in.Archived != nil {
		p.Archived = pgtype.Bool{Bool: *in.Archived, Valid: true}
	}
	if in.Pinned != nil {
		p.Pinned = pgtype.Bool{Bool: *in.Pinned, Valid: true}
	}
	if in.LastMsgAt != nil && !in.LastMsgAt.IsZero() {
		p.LastMsgAt = pgtype.Timestamptz{Time: *in.LastMsgAt, Valid: true}
	}
	if in.EphemeralSeconds != nil {
		p.EphemeralSeconds = pgtype.Int4{Int32: *in.EphemeralSeconds, Valid: true}
	}
	if in.HistoryEndType != nil {
		p.HistoryEndType = pgtype.Int2{Int16: *in.HistoryEndType, Valid: true}
	}
	row, err := q.UpsertChat(ctx, p)
	if err != nil {
		return sqlcgen.UpsertChatRow{}, fmt.Errorf("upsert chat %s: %w", jid, err)
	}
	return row, nil
}

func parseOrEmpty(s string) types.JID {
	jid, err := types.ParseJID(s)
	if err != nil {
		return types.EmptyJID
	}
	return jid
}

func ptr[T any](v T) *T { return &v }
