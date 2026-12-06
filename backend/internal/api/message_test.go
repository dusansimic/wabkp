package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/api"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/auth"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
)

type msgEnv struct {
	messages wabkpv1connect.MessageServiceClient
	system   wabkpv1connect.SystemServiceClient
	rawMsgs  wabkpv1connect.MessageServiceClient
	pool     *pgxpool.Pool
	archive  *archive.Service
}

func newMsgEnv(t *testing.T) *msgEnv {
	t.Helper()
	pool := dbtest.Pool(t)
	store, prefix := storagetest.Store(t)
	arch, err := archive.New(archive.Options{Pool: pool, Objects: store, KeyPrefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := auth.New(pool, auth.Options{SessionTTL: time.Hour, IdleTTL: time.Hour, CookieSecure: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetPassword(context.Background(), "owner", "secret-pass"); err != nil {
		t.Fatal(err)
	}
	q := sqlcgen.New(pool)
	rpc := connect.NewServer(svc.Interceptor())
	wabkpv1connect.RegisterMessageServiceHandler(rpc, api.MessageService{Queries: q, Reader: arch})
	wabkpv1connect.RegisterSystemServiceHandler(rpc, api.SystemService{Queries: q})
	wabkpv1connect.RegisterAuthServiceHandler(rpc, api.AuthService{Auth: svc})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, rpc)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	cookie := login(t, srv)
	transport := func(c string) connect.Transport {
		return connecthttp.NewTransport(&http.Client{Transport: cookieTransport{c}}, srv.URL)
	}
	return &msgEnv{
		messages: wabkpv1connect.NewMessageServiceClient(connect.NewClient(transport(cookie))),
		rawMsgs:  wabkpv1connect.NewMessageServiceClient(connect.NewClient(transport(""))),
		system:   wabkpv1connect.NewSystemServiceClient(connect.NewClient(transport(cookie))),
		pool:     pool,
		archive:  arch,
	}
}

func (e *msgEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestListMessages(t *testing.T) {
	e := newMsgEnv(t)
	ctx := context.Background()
	const account = 7
	var chatID int64
	if err := e.pool.QueryRow(ctx, `INSERT INTO app.chats (account_id, jid, kind) VALUES ($1, 'g@g.us', 'group') RETURNING id`, account).Scan(&chatID); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `INSERT INTO app.participants (account_id, jid, display_name, push_name) VALUES ($1, 'ana@s.whatsapp.net', 'Ana Contact', 'ana push')`, account)
	e.exec(t, `INSERT INTO app.participants (account_id, jid, push_name) VALUES ($1, 'bob@s.whatsapp.net', 'Bob')`, account)
	sha := make([]byte, 32)
	sha[0] = 0xAB
	var mediaID int64
	if err := e.pool.QueryRow(ctx, `INSERT INTO app.media (account_id, file_sha256, kind, mimetype, file_length, state)
		VALUES ($1, $2, 2, 'image/jpeg', 1234, 'stored') RETURNING id`, account, sha).Scan(&mediaID); err != nil {
		t.Fatal(err)
	}

	base := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	var msgs []*archivev1.ArchivedMessage
	for i := range 60 {
		m := &archivev1.ArchivedMessage{
			WaId: fmt.Sprintf("W%03d", i), TsMs: base.Add(time.Duration(i) * time.Minute).UnixMilli(),
			SenderJid: "ana@s.whatsapp.net", Kind: archivev1.Kind_KIND_TEXT, Text: fmt.Sprintf("message %d", i),
		}
		switch i % 3 {
		case 1:
			m.SenderJid = "bob@s.whatsapp.net"
		case 2:
			m.SenderJid, m.FromMe = "me@s.whatsapp.net", true
		}
		if i == 5 {
			m.Kind, m.MediaSha256 = archivev1.Kind_KIND_IMAGE, fmt.Sprintf("%x", sha)
		}
		msgs = append(msgs, m)
	}
	var rows [][]any
	for _, m := range msgs {
		raw, _ := proto.Marshal(m)
		rows = append(rows, []any{chatID, m.WaId, time.UnixMilli(m.TsMs).UTC(), m.SenderJid, m.FromMe, int16(m.Kind), raw})
	}
	if _, err := e.pool.CopyFrom(ctx, pgx.Identifier{"app", "messages"},
		[]string{"chat_id", "wa_id", "ts", "sender_jid", "from_me", "kind", "raw"}, pgx.CopyFromRows(rows)); err != nil {
		t.Fatal(err)
	}
	// Seal the older 40; the newest 20 stay staged. Seal needs all rows to be sealable, so
	// seal first then add the newest rows.
	e.exec(t, `DELETE FROM app.messages WHERE chat_id = $1 AND wa_id >= 'W040'`, chatID)
	if _, err := e.archive.SealChatNow(ctx, chatID); err != nil {
		t.Fatal(err)
	}
	var newest [][]any
	for _, m := range msgs[40:] {
		raw, _ := proto.Marshal(m)
		newest = append(newest, []any{chatID, m.WaId, time.UnixMilli(m.TsMs).UTC(), m.SenderJid, m.FromMe, int16(m.Kind), raw})
	}
	if _, err := e.pool.CopyFrom(ctx, pgx.Identifier{"app", "messages"},
		[]string{"chat_id", "wa_id", "ts", "sender_jid", "from_me", "kind", "raw"}, pgx.CopyFromRows(newest)); err != nil {
		t.Fatal(err)
	}

	// Page through the chat, 25 messages at a time.
	var seen []string
	var before *wabkpv1.MessageCursor
	pages := 0
	for {
		res, err := e.messages.ListMessages(ctx, &wabkpv1.ListMessagesRequest{ChatId: chatID, Before: before, Limit: 25})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		// Inside a page: oldest first. Pages go back in time.
		page := make([]string, len(res.Messages))
		for i, m := range res.Messages {
			page[i] = m.WaId
			if i > 0 && res.Messages[i-1].WaId >= m.WaId {
				t.Fatalf("page is not in ascending order: %v", page)
			}
		}
		seen = append(page, seen...)
		for _, m := range res.Messages {
			switch m.WaId {
			case "W000":
				if m.SenderName != "Ana Contact" || m.FromMe {
					t.Errorf("W000: sender name = %q", m.SenderName)
				}
			case "W001":
				if m.SenderName != "Bob" {
					t.Errorf("W001: sender name = %q (push name expected)", m.SenderName)
				}
			case "W002":
				if m.SenderName != "" || !m.FromMe {
					t.Errorf("W002: from_me message has sender name %q", m.SenderName)
				}
			case "W005":
				if m.Kind != wabkpv1.MessageKind_MESSAGE_KIND_IMAGE || m.Media == nil || m.Media.Id != mediaID ||
					m.Media.State != wabkpv1.MediaState_MEDIA_STATE_STORED || m.Media.Mimetype != "image/jpeg" {
					t.Errorf("W005: media = %v", m.Media)
				}
			}
		}
		if res.OlderCursor == nil {
			break
		}
		before = res.OlderCursor
	}
	if pages != 3 || len(seen) != 60 {
		t.Fatalf("%d pages, %d messages, want 3 and 60", pages, len(seen))
	}
	for i, id := range seen {
		if want := fmt.Sprintf("W%03d", i); id != want {
			t.Fatalf("message %d is %s, want %s", i, id, want)
		}
	}

	// Errors.
	if _, err := e.messages.ListMessages(ctx, &wabkpv1.ListMessagesRequest{ChatId: 99999}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("unknown chat: %v", err)
	}
	if _, err := e.messages.ListMessages(ctx, &wabkpv1.ListMessagesRequest{ChatId: chatID, Limit: -1}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("negative limit: %v", err)
	}
	if _, err := e.messages.ListMessages(ctx, &wabkpv1.ListMessagesRequest{ChatId: chatID, Before: &wabkpv1.MessageCursor{WaId: "W001"}}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("cursor without ts: %v", err)
	}
	if res, err := e.messages.ListMessages(ctx, &wabkpv1.ListMessagesRequest{ChatId: chatID, Before: &wabkpv1.MessageCursor{}, Limit: 5}); err != nil || len(res.Messages) != 5 {
		t.Errorf("empty cursor should start at the newest message: %v, %v", res, err)
	}
	if _, err := e.rawMsgs.ListMessages(ctx, &wabkpv1.ListMessagesRequest{ChatId: chatID}); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("no session: %v", err)
	}
	// A limit above the maximum is cut.
	res, err := e.messages.ListMessages(ctx, &wabkpv1.ListMessagesRequest{ChatId: chatID, Limit: 100000})
	if err != nil || len(res.Messages) != 60 || res.OlderCursor != nil {
		t.Errorf("big limit: %d messages, cursor %v, %v", len(res.GetMessages()), res.GetOlderCursor(), err)
	}
}

func TestGetStorageStats(t *testing.T) {
	e := newMsgEnv(t)
	ctx := context.Background()
	var chatID int64
	if err := e.pool.QueryRow(ctx, `INSERT INTO app.chats (account_id, jid, kind) VALUES (1, 'g@g.us', 'group') RETURNING id`).Scan(&chatID); err != nil {
		t.Fatal(err)
	}
	// 100 sealed, 10 staged.
	base := time.Now().Add(-72 * time.Hour)
	insert := func(from, to int) {
		var rows [][]any
		for i := from; i < to; i++ {
			m := &archivev1.ArchivedMessage{WaId: fmt.Sprintf("S%03d", i), TsMs: base.Add(time.Duration(i) * time.Minute).UnixMilli(),
				Kind: archivev1.Kind_KIND_TEXT, Text: fmt.Sprintf("hello hello hello number %d", i)}
			raw, _ := proto.Marshal(m)
			rows = append(rows, []any{chatID, m.WaId, time.UnixMilli(m.TsMs).UTC(), false, int16(1), raw})
		}
		if _, err := e.pool.CopyFrom(ctx, pgx.Identifier{"app", "messages"},
			[]string{"chat_id", "wa_id", "ts", "from_me", "kind", "raw"}, pgx.CopyFromRows(rows)); err != nil {
			t.Fatal(err)
		}
	}
	insert(0, 100)
	if _, err := e.archive.SealChatNow(ctx, chatID); err != nil {
		t.Fatal(err)
	}
	insert(100, 110)
	e.exec(t, `INSERT INTO app.media (account_id, file_sha256, kind, file_length, state) VALUES
		(1, '\x01', 2, 1000, 'stored'), (1, '\x02', 2, 500, 'stored'), (1, '\x03', 3, 7000, 'stored'),
		(1, '\x04', 2, 99, 'pending'), (1, '\x05', 5, 10, 'failed')`)
	e.exec(t, `INSERT INTO app.history_blobs (account_id, sync_type, s3_key, raw_bytes, stored_bytes, content_sha256)
		VALUES (1, 0, 'k1', 5000, 1000, '\x01'), (1, 0, 'k2', 3000, 500, '\x02')`)

	res, err := e.system.GetStorageStats(ctx, &wabkpv1.GetStorageStatsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if res.SealedMessages != 100 || res.SegmentCount != 1 || res.StagedMessages != 10 {
		t.Errorf("counts: %v", res)
	}
	if res.SegmentRawBytes <= res.SegmentStoredBytes || res.StagedBytes <= 0 {
		t.Errorf("bytes: raw %d stored %d staged %d", res.SegmentRawBytes, res.SegmentStoredBytes, res.StagedBytes)
	}
	if res.MessageRawBytes != res.StagedBytes+res.SegmentRawBytes || res.MessageStoredBytes != res.StagedBytes+res.SegmentStoredBytes {
		t.Errorf("totals: %v", res)
	}
	if want := float64(res.MessageRawBytes) / float64(res.MessageStoredBytes); res.CompressionRatio != want || want <= 1 {
		t.Errorf("ratio = %v, want %v", res.CompressionRatio, want)
	}
	media := map[string]*wabkpv1.MediaKindStats{}
	for _, m := range res.Media {
		media[m.Kind] = m
	}
	if media["image"].GetStoredCount() != 2 || media["image"].GetStoredBytes() != 1500 || media["video"].GetStoredBytes() != 7000 || len(media) != 2 {
		t.Errorf("media = %v", res.Media)
	}
	if got := res.MediaStateCounts; got["stored"] != 3 || got["pending"] != 1 || got["failed"] != 1 {
		t.Errorf("media states = %v", got)
	}
	if res.InboxBlobCount != 2 || res.InboxRawBytes != 8000 || res.InboxStoredBytes != 1500 {
		t.Errorf("inbox = %d, %d, %d", res.InboxBlobCount, res.InboxRawBytes, res.InboxStoredBytes)
	}
	// Another account has no data.
	other, err := e.system.GetStorageStats(ctx, &wabkpv1.GetStorageStatsRequest{AccountId: 2})
	if err != nil || other.SegmentCount != 0 || other.StagedMessages != 0 || other.CompressionRatio != 0 || len(other.Media) != 0 {
		t.Errorf("account 2: %v, %v", other, err)
	}
}

// Edits, revokes, reactions and replies are merged into the messages. They are
// not listed on their own, and they do not take room in a page.
func TestListMessagesMerged(t *testing.T) {
	e := newMsgEnv(t)
	ctx := context.Background()
	const account = 9
	var chatID int64
	if err := e.pool.QueryRow(ctx, `INSERT INTO app.chats (account_id, jid, kind) VALUES ($1, 'm@g.us', 'group') RETURNING id`, account).Scan(&chatID); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `INSERT INTO app.participants (account_id, jid, display_name) VALUES ($1, 'ana@s.whatsapp.net', 'Ana')`, account)
	const ana, bob = "ana@s.whatsapp.net", "381601234567@s.whatsapp.net"
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	ts := func(i int) int64 { return base.Add(time.Duration(i) * time.Minute).UnixMilli() }
	reply, err := proto.Marshal(&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("sure"),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID: proto.String("T1"), Participant: proto.String(ana),
			QuotedMessage: &waE2E.Message{Conversation: proto.String("lunch?")},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	sealed := []*archivev1.ArchivedMessage{
		{WaId: "T1", TsMs: ts(1), SenderJid: ana, Kind: archivev1.Kind_KIND_TEXT, Text: "lunch?"},
		{WaId: "T2", TsMs: ts(2), SenderJid: bob, Kind: archivev1.Kind_KIND_TEXT, Text: "sure", E2EMessage: reply},
		{WaId: "T3", TsMs: ts(3), SenderJid: ana, Kind: archivev1.Kind_KIND_TEXT, Text: "secret"},
		{WaId: "R1", TsMs: ts(4), SenderJid: bob, Kind: archivev1.Kind_KIND_REACTION, TargetWaId: "T1", Text: "👍"},
		{WaId: "E1", TsMs: ts(5), SenderJid: ana, Kind: archivev1.Kind_KIND_EDIT, TargetWaId: "T1", Text: "lunch at 1?"},
	}
	staged := []*archivev1.ArchivedMessage{
		{WaId: "D1", TsMs: ts(6), SenderJid: ana, Kind: archivev1.Kind_KIND_REVOKE, TargetWaId: "T3"},
		{WaId: "R2", TsMs: ts(7), SenderJid: ana, Kind: archivev1.Kind_KIND_REACTION, TargetWaId: "T2", Text: "😂"},
		{WaId: "T4", TsMs: ts(8), SenderJid: bob, Kind: archivev1.Kind_KIND_TEXT, Text: "last"},
	}
	insert := func(msgs []*archivev1.ArchivedMessage) {
		var rows [][]any
		for _, m := range msgs {
			raw, _ := proto.Marshal(m)
			rows = append(rows, []any{chatID, m.WaId, time.UnixMilli(m.TsMs).UTC(), m.SenderJid, m.FromMe, int16(m.Kind), m.TargetWaId, raw})
		}
		if _, err := e.pool.CopyFrom(ctx, pgx.Identifier{"app", "messages"},
			[]string{"chat_id", "wa_id", "ts", "sender_jid", "from_me", "kind", "target_wa_id", "raw"}, pgx.CopyFromRows(rows)); err != nil {
			t.Fatal(err)
		}
	}
	insert(sealed)
	if _, err := e.archive.SealChatNow(ctx, chatID); err != nil {
		t.Fatal(err)
	}
	insert(staged)

	res, err := e.messages.ListMessages(ctx, &wabkpv1.ListMessagesRequest{ChatId: chatID})
	if err != nil {
		t.Fatal(err)
	}
	var idsOut []string
	byID := map[string]*wabkpv1.Message{}
	for _, m := range res.Messages {
		idsOut = append(idsOut, m.WaId)
		byID[m.WaId] = m
	}
	if want := []string{"T1", "T2", "T3", "T4"}; fmt.Sprint(idsOut) != fmt.Sprint(want) {
		t.Fatalf("messages = %v, want %v (modifiers are not listed)", idsOut, want)
	}
	t1 := byID["T1"]
	if !t1.Edited || t1.Text != "lunch at 1?" || t1.EditedAt == nil || len(t1.Reactions) != 1 ||
		t1.Reactions[0].Emoji != "👍" || t1.Reactions[0].Senders[0] != "+381601234567" {
		t.Errorf("T1 = %v", t1)
	}
	t2 := byID["T2"]
	if t2.ReplyTo == nil || t2.ReplyTo.WaId != "T1" || t2.ReplyTo.SenderName != "Ana" || t2.ReplyTo.Text != "lunch?" ||
		len(t2.Reactions) != 1 || t2.Reactions[0].Senders[0] != "Ana" {
		t.Errorf("T2 = %v", t2)
	}
	if t3 := byID["T3"]; !t3.Deleted || t3.Text != "secret" {
		t.Errorf("T3 must be deleted and keep its text: %v", t3)
	}
	if t4 := byID["T4"]; t4.Edited || t4.Deleted || len(t4.Reactions) != 0 || t4.ReplyTo != nil {
		t.Errorf("T4 = %v", t4)
	}

	// Pages are full although modifiers sit between the messages.
	page1, err := e.messages.ListMessages(ctx, &wabkpv1.ListMessagesRequest{ChatId: chatID, Limit: 2})
	if err != nil || len(page1.Messages) != 2 || page1.Messages[0].WaId != "T3" || page1.OlderCursor == nil {
		t.Fatalf("page 1 = %v, %v", page1, err)
	}
	page2, err := e.messages.ListMessages(ctx, &wabkpv1.ListMessagesRequest{ChatId: chatID, Limit: 2, Before: page1.OlderCursor})
	if err != nil || len(page2.Messages) != 2 || page2.Messages[0].WaId != "T1" || page2.OlderCursor != nil {
		t.Fatalf("page 2 = %v, %v", page2, err)
	}
	// A message on page 2 gets the changes that came later (page 1 has them).
	if !page2.Messages[0].Edited || len(page2.Messages[0].Reactions) != 1 {
		t.Errorf("page 2 does not have the merged changes: %v", page2.Messages[0])
	}
}
