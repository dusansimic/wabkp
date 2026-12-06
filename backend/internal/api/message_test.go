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
