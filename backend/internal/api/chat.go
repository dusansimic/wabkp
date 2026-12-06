package api

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

const (
	defaultChatPageSize = 50
	maxChatPageSize     = 200
)

// NameRefresher queues the reload of chat names. ingest.Service does.
type NameRefresher interface {
	EnqueueRefreshNames(ctx context.Context, accountID int64, delay time.Duration) error
}

// ChatService implements wabkp.v1.ChatService.
type ChatService struct {
	wabkpv1connect.UnimplementedChatServiceHandler
	Queries  *sqlcgen.Queries
	Accounts wa.AccountStore
	Names    NameRefresher
}

var _ wabkpv1connect.ChatServiceHandler = ChatService{}

var chatKindNames = map[wabkpv1.ChatKind]string{
	wabkpv1.ChatKind_CHAT_KIND_DM:         "dm",
	wabkpv1.ChatKind_CHAT_KIND_GROUP:      "group",
	wabkpv1.ChatKind_CHAT_KIND_COMMUNITY:  "community",
	wabkpv1.ChatKind_CHAT_KIND_BROADCAST:  "broadcast",
	wabkpv1.ChatKind_CHAT_KIND_NEWSLETTER: "newsletter",
}

var chatKindFromName = func() map[string]wabkpv1.ChatKind {
	m := make(map[string]wabkpv1.ChatKind, len(chatKindNames))
	for k, v := range chatKindNames {
		m[v] = k
	}
	return m
}()

// historyEndTypes maps waHistorySync Conversation.EndOfHistoryTransferType (the
// stored number) to the API enum.
var historyEndTypes = map[int16]wabkpv1.HistoryEndType{
	0: wabkpv1.HistoryEndType_HISTORY_END_TYPE_MORE_ON_PHONE,
	1: wabkpv1.HistoryEndType_HISTORY_END_TYPE_COMPLETE,
	2: wabkpv1.HistoryEndType_HISTORY_END_TYPE_ON_DEMAND_MORE_ON_PHONE,
	3: wabkpv1.HistoryEndType_HISTORY_END_TYPE_ON_DEMAND_NO_ACCESS,
}

func chatProto(c sqlcgen.AppChat, inboxCount int64) *wabkpv1.Chat {
	out := &wabkpv1.Chat{
		Id:                c.ID,
		AccountId:         c.AccountID,
		Jid:               c.Jid,
		AltJid:            c.AltJid,
		Kind:              chatKindFromName[c.Kind],
		Name:              c.Name,
		Archived:          c.Archived,
		Pinned:            c.Pinned,
		EphemeralSeconds:  c.EphemeralSeconds,
		InboxMessageCount: inboxCount,
	}
	// 1970-01-01 means that no message is known.
	if c.LastMsgAt.Valid && c.LastMsgAt.Time.Unix() > 0 {
		out.LastMsgAt = timestamppb.New(c.LastMsgAt.Time)
	}
	if c.HistoryEndType.Valid {
		out.HistoryEndType = historyEndTypes[c.HistoryEndType.Int16]
	}
	return out
}

// chatPageToken is the position after the last chat of a page.
type chatPageToken struct {
	ts time.Time
	id int64
}

func (t chatPageToken) encode() string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d:%d", t.ts.UnixMicro(), t.id)))
}

func decodeChatPageToken(s string) (chatPageToken, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return chatPageToken{}, err
	}
	micro, id, ok := strings.Cut(string(raw), ":")
	if !ok {
		return chatPageToken{}, errors.New("bad token")
	}
	m, err1 := strconv.ParseInt(micro, 10, 64)
	i, err2 := strconv.ParseInt(id, 10, 64)
	if err1 != nil || err2 != nil {
		return chatPageToken{}, errors.New("bad token")
	}
	return chatPageToken{ts: time.UnixMicro(m), id: i}, nil
}

// likePattern turns a search text into an ILIKE pattern that matches the text anywhere.
func likePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

// ListChats returns one page of the chats of an account.
func (s ChatService) ListChats(ctx context.Context, req *wabkpv1.ListChatsRequest) (*wabkpv1.ListChatsResponse, error) {
	if req.GetAccountId() <= 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, "account_id is required")
	}
	size := int(req.GetPageSize())
	switch {
	case size < 0:
		return nil, connect.NewError(connect.CodeInvalidArgument, "page_size must not be negative")
	case size == 0:
		size = defaultChatPageSize
	case size > maxChatPageSize:
		size = maxChatPageSize
	}

	kinds := make([]string, 0, len(req.GetKinds()))
	for _, k := range req.GetKinds() {
		name, ok := chatKindNames[k]
		if !ok {
			return nil, connect.NewError(connect.CodeInvalidArgument, "unknown chat kind")
		}
		kinds = append(kinds, name)
	}
	p := sqlcgen.ListChatsParams{
		AccountID: req.GetAccountId(),
		Kinds:     kinds,
		PageLimit: int32(size + 1), // one more row tells if there is a next page
	}
	if search := strings.TrimSpace(req.GetSearch()); search != "" {
		p.Pattern = pgtype.Text{String: likePattern(search), Valid: true}
	}
	if req.Archived != nil {
		p.Archived = pgtype.Bool{Bool: req.GetArchived(), Valid: true}
	}
	if req.HasJob != nil {
		p.HasJob = pgtype.Bool{Bool: req.GetHasJob(), Valid: true}
	}
	if tok := req.GetPageToken(); tok != "" {
		t, err := decodeChatPageToken(tok)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "invalid page_token")
		}
		p.AfterTs = pgtype.Timestamptz{Time: t.ts, Valid: true}
		p.AfterID = pgtype.Int8{Int64: t.id, Valid: true}
	}

	rows, err := s.Queries.ListChats(ctx, p)
	if err != nil {
		return nil, internalErr(err)
	}
	out := &wabkpv1.ListChatsResponse{}
	if len(rows) > size {
		rows = rows[:size]
		last := rows[len(rows)-1]
		out.NextPageToken = chatPageToken{ts: last.LastMsgAt.Time, id: last.ID}.encode()
	}
	out.Chats = make([]*wabkpv1.Chat, len(rows))
	for i, r := range rows {
		out.Chats[i] = chatProto(sqlcgen.AppChat{
			ID: r.ID, AccountID: r.AccountID, Jid: r.Jid, AltJid: r.AltJid, Kind: r.Kind, Name: r.Name,
			NameRank: r.NameRank, Archived: r.Archived, Pinned: r.Pinned, MutedUntil: r.MutedUntil,
			LastMsgAt: r.LastMsgAt, EphemeralSeconds: r.EphemeralSeconds, HistoryEndType: r.HistoryEndType,
			CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		}, r.InboxMsgCount)
		out.Chats[i].JobState = int32(stateFromName[r.JobState])
		out.Chats[i].JobPaused = r.JobPaused
		out.Chats[i].JobMode = r.JobMode
	}
	return out, nil
}

// GetChat returns one chat with message counts.
func (s ChatService) GetChat(ctx context.Context, req *wabkpv1.GetChatRequest) (*wabkpv1.GetChatResponse, error) {
	chat, err := s.Queries.GetChat(ctx, req.GetId())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, "chat not found")
	}
	if err != nil {
		return nil, internalErr(err)
	}
	jids := []string{chat.Jid}
	if chat.AltJid != "" {
		jids = append(jids, chat.AltJid)
	}
	inbox, err := s.Queries.CountInboxMessages(ctx, sqlcgen.CountInboxMessagesParams{AccountID: chat.AccountID, Jids: jids})
	if err != nil {
		return nil, internalErr(err)
	}
	stored, err := s.Queries.CountChatMessages(ctx, chat.ID)
	if err != nil {
		return nil, internalErr(err)
	}
	return &wabkpv1.GetChatResponse{Chat: chatProto(chat, inbox), StoredMessageCount: stored}, nil
}

// RefreshChatNames queues a reload of the chat names of an account.
func (s ChatService) RefreshChatNames(ctx context.Context, req *wabkpv1.RefreshChatNamesRequest) (*wabkpv1.RefreshChatNamesResponse, error) {
	acct, err := s.Accounts.Get(ctx, req.GetAccountId())
	if err != nil {
		return nil, accountErr(err)
	}
	if acct.Status == wa.StatusUnlinked {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "the account is unlinked")
	}
	if err := s.Names.EnqueueRefreshNames(ctx, acct.ID, 0); err != nil {
		return nil, internalErr(err)
	}
	return &wabkpv1.RefreshChatNamesResponse{}, nil
}
