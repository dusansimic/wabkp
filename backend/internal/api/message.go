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
)

const (
	defaultMessagePageSize = 50
	maxMessagePageSize     = 200
)

// ChatReader reads the messages of a chat, newest first. archive.Service does.
type ChatReader interface {
	ReadChat(ctx context.Context, chatID int64, before *archive.Cursor, limit int) ([]*archivev1.ArchivedMessage, error)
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

	// One more message than asked tells if older messages exist.
	msgs, err := s.Reader.ReadChat(ctx, chat.ID, before, limit+1)
	if err != nil {
		return nil, internalErr(err)
	}
	out := &wabkpv1.ListMessagesResponse{}
	if len(msgs) > limit {
		msgs = msgs[:limit]
		oldest := msgs[len(msgs)-1]
		out.OlderCursor = &wabkpv1.MessageCursor{Ts: timestamppb.New(msgTime(oldest)), WaId: oldest.GetWaId()}
	}
	slices.Reverse(msgs) // oldest first for the page

	media, err := s.mediaFor(ctx, chat.AccountID, msgs)
	if err != nil {
		return nil, internalErr(err)
	}
	names, err := s.namesFor(ctx, chat.AccountID, msgs)
	if err != nil {
		return nil, internalErr(err)
	}
	out.Messages = make([]*wabkpv1.Message, len(msgs))
	for i, m := range msgs {
		pm := &wabkpv1.Message{
			WaId:       m.GetWaId(),
			Ts:         timestamppb.New(msgTime(m)),
			SenderJid:  m.GetSenderJid(),
			FromMe:     m.GetFromMe(),
			Kind:       wabkpv1.MessageKind(m.GetKind()),
			Text:       m.GetText(),
			TargetWaId: m.GetTargetWaId(),
		}
		if !m.GetFromMe() {
			pm.SenderName = names[m.GetSenderJid()]
		}
		if m.GetMediaSha256() != "" {
			pm.Media = media[m.GetMediaSha256()]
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

// namesFor returns the display names of the senders, by sender JID.
func (s MessageService) namesFor(ctx context.Context, accountID int64, msgs []*archivev1.ArchivedMessage) (map[string]string, error) {
	var jids []string
	seen := map[string]bool{}
	for _, m := range msgs {
		j := m.GetSenderJid()
		if j == "" || m.GetFromMe() || seen[j] {
			continue
		}
		seen[j] = true
		jids = append(jids, j)
	}
	out := make(map[string]string, len(jids))
	if len(jids) == 0 {
		return out, nil
	}
	rows, err := s.Queries.ListParticipantNames(ctx, sqlcgen.ListParticipantNamesParams{AccountID: accountID, Jids: jids})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		name := r.DisplayName
		if name == "" {
			name = r.PushName
		}
		if name == "" {
			continue
		}
		for _, j := range []string{r.Jid, r.AltJid} {
			if seen[j] {
				out[j] = name
			}
		}
	}
	return out, nil
}
