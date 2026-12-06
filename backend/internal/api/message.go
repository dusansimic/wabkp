package api

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/export"
)

const (
	defaultMessagePageSize = 50
	maxMessagePageSize     = 200
)

// ChatReader reads the messages of a chat. archive.Service does.
type ChatReader interface {
	// ReadChat returns messages older than the cursor, newest first.
	ReadChat(ctx context.Context, chatID int64, before *archive.Cursor, limit int) ([]*archivev1.ArchivedMessage, error)
	// ReadModifiers returns the edits, revokes, reactions and poll votes of
	// the given messages, oldest first.
	ReadModifiers(ctx context.Context, chatID int64, targets []string) ([]*archivev1.ArchivedMessage, error)
}

// MessageService implements wabkp.v1.MessageService.
type MessageService struct {
	wabkpv1connect.UnimplementedMessageServiceHandler
	Queries *sqlcgen.Queries
	Reader  ChatReader
}

var _ wabkpv1connect.MessageServiceHandler = MessageService{}

var mediaStates = map[string]wabkpv1.MediaState{
	"pending":         wabkpv1.MediaState_MEDIA_STATE_PENDING,
	"downloading":     wabkpv1.MediaState_MEDIA_STATE_DOWNLOADING,
	"retry_requested": wabkpv1.MediaState_MEDIA_STATE_RETRY_REQUESTED,
	"stored":          wabkpv1.MediaState_MEDIA_STATE_STORED,
	"unavailable":     wabkpv1.MediaState_MEDIA_STATE_UNAVAILABLE,
	"skipped":         wabkpv1.MediaState_MEDIA_STATE_SKIPPED,
	"failed":          wabkpv1.MediaState_MEDIA_STATE_FAILED,
}

// ListMessages returns one page of a chat: staging rows and sealed segments
// merged in (ts, wa_id) order.
func (s MessageService) ListMessages(ctx context.Context, req *wabkpv1.ListMessagesRequest) (*wabkpv1.ListMessagesResponse, error) {
	limit := int(req.GetLimit())
	switch {
	case limit < 0:
		return nil, connect.NewError(connect.CodeInvalidArgument, "limit must not be negative")
	case limit == 0:
		limit = defaultMessagePageSize
	case limit > maxMessagePageSize:
		limit = maxMessagePageSize
	}
	chat, err := s.Queries.GetChat(ctx, req.GetChatId())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, "chat not found")
	}
	if err != nil {
		return nil, internalErr(err)
	}
	var before *archive.Cursor
	// An empty cursor (no ts, no wa_id) means "from the newest message".
	if c := req.GetBefore(); c != nil && (c.GetTs() != nil || c.GetWaId() != "") {
		if c.GetTs() == nil || c.GetWaId() == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, "before needs ts and wa_id")
		}
		before = &archive.Cursor{TsMs: c.GetTs().AsTime().UnixMilli(), WaID: c.GetWaId()}
	}

	// Reactions, edits and revokes are not listed. They change other messages.
	// Collect limit+1 visible messages (one more tells if older ones exist).
	// The rows that are skipped do not count, so a page is always full.
	var visible []*archivev1.ArchivedMessage
	for len(visible) <= limit {
		batch := limit + 1 - len(visible)
		if batch < 50 {
			batch = 50
		}
		rows, err := s.Reader.ReadChat(ctx, chat.ID, before, batch)
		if err != nil {
			return nil, internalErr(err)
		}
		for _, m := range rows {
			if !export.IsModifier(m) {
				visible = append(visible, m)
			}
		}
		if len(rows) < batch {
			break // no older rows
		}
		last := rows[len(rows)-1]
		before = &archive.Cursor{TsMs: last.GetTsMs(), WaID: last.GetWaId()}
	}
	msgs := visible
	out := &wabkpv1.ListMessagesResponse{}
	if len(msgs) > limit {
		msgs = msgs[:limit]
		oldest := msgs[len(msgs)-1]
		out.OlderCursor = &wabkpv1.MessageCursor{Ts: timestamppb.New(msgTime(oldest)), WaId: oldest.GetWaId()}
	}
	slices.Reverse(msgs) // oldest first for the page

	// Apply the changes. They are newer than their messages, so the page
	// does not contain them. They are found through the target index.
	ids := make([]string, len(msgs))
	for i, m := range msgs {
		ids[i] = m.GetWaId()
	}
	mods, err := s.Reader.ReadModifiers(ctx, chat.ID, ids)
	if err != nil {
		return nil, internalErr(err)
	}
	index := export.NewIndex()
	for _, m := range mods {
		index.Add(m)
	}
	merged := make([]*export.Merged, len(msgs))
	for i, m := range msgs {
		merged[i] = index.Apply(m)
	}

	media, err := s.mediaFor(ctx, chat.AccountID, msgs)
	if err != nil {
		return nil, internalErr(err)
	}
	names, err := s.namesFor(ctx, chat.AccountID, merged)
	if err != nil {
		return nil, internalErr(err)
	}
	out.Messages = make([]*wabkpv1.Message, len(msgs))
	for i, mg := range merged {
		m := mg.Msg
		pm := &wabkpv1.Message{
			WaId:       m.GetWaId(),
			Ts:         timestamppb.New(msgTime(m)),
			SenderJid:  m.GetSenderJid(),
			FromMe:     m.GetFromMe(),
			Kind:       wabkpv1.MessageKind(m.GetKind()),
			Text:       mg.Text,
			TargetWaId: m.GetTargetWaId(),
			Edited:     mg.Edited,
			Deleted:    mg.Deleted,
			FileName:   mg.FileName,
		}
		if mg.Edited {
			pm.EditedAt = timestamppb.New(mg.EditedAt)
		}
		if !m.GetFromMe() {
			pm.SenderName = names.Name(m.GetSenderJid(), false)
		}
		if m.GetMediaSha256() != "" {
			pm.Media = media[m.GetMediaSha256()]
		}
		for _, r := range mg.Reactions {
			pr := &wabkpv1.MessageReaction{Emoji: r.Emoji}
			for _, sd := range r.Senders {
				pr.Senders = append(pr.Senders, names.Name(sd.JID, sd.FromMe))
			}
			pm.Reactions = append(pm.Reactions, pr)
		}
		if mg.Reply != nil {
			pm.ReplyTo = &wabkpv1.MessageReply{
				WaId: mg.Reply.WaID, SenderName: names.Name(mg.Reply.SenderJID, false),
				Kind: wabkpv1.MessageKind(mg.Reply.Kind), Text: mg.Reply.Text,
			}
		}
		if mg.Poll != nil {
			pm.Poll = &wabkpv1.MessagePoll{Options: mg.Poll.Options, Voters: int32(mg.Poll.Voters)}
		}
		out.Messages[i] = pm
	}
	return out, nil
}

func msgTime(m *archivev1.ArchivedMessage) time.Time { return time.UnixMilli(m.GetTsMs()) }

func (s MessageService) mediaFor(ctx context.Context, accountID int64, msgs []*archivev1.ArchivedMessage) (map[string]*wabkpv1.MessageMedia, error) {
	var hashes [][]byte
	seen := map[string]bool{}
	for _, m := range msgs {
		h := m.GetMediaSha256()
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		if b, err := hex.DecodeString(h); err == nil {
			hashes = append(hashes, b)
		}
	}
	out := make(map[string]*wabkpv1.MessageMedia, len(hashes))
	if len(hashes) == 0 {
		return out, nil
	}
	rows, err := s.Queries.ListMediaByHashes(ctx, sqlcgen.ListMediaByHashesParams{AccountID: accountID, Hashes: hashes})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[hex.EncodeToString(r.FileSha256)] = &wabkpv1.MessageMedia{
			Id:         r.ID,
			Kind:       wabkpv1.MessageKind(r.Kind),
			Mimetype:   r.Mimetype,
			State:      mediaStates[r.State],
			FileLength: r.FileLength,
		}
	}
	return out, nil
}

// namesFor loads the names of all senders that the page shows: authors,
// quoted authors and people who reacted.
func (s MessageService) namesFor(ctx context.Context, accountID int64, merged []*export.Merged) (*export.Names, error) {
	var jids []string
	for _, mg := range merged {
		if !mg.Msg.GetFromMe() {
			jids = append(jids, mg.Msg.GetSenderJid())
		}
		if mg.Reply != nil {
			jids = append(jids, mg.Reply.SenderJID)
		}
		for _, r := range mg.Reactions {
			for _, sd := range r.Senders {
				jids = append(jids, sd.JID)
			}
		}
	}
	names := export.NewNames(s.Queries, accountID)
	if err := names.Load(ctx, jids); err != nil {
		return nil, err
	}
	return names, nil
}
