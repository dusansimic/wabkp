package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/api"
	"github.com/dusansimic/wabkp/backend/internal/auth"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/wa"
	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

type fakeNames struct {
	mu    sync.Mutex
	calls []int64
}

func (f *fakeNames) EnqueueRefreshNames(_ context.Context, id int64, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, id)
	return nil
}

type chatEnv struct {
	client   wabkpv1connect.ChatServiceClient
	raw      wabkpv1connect.ChatServiceClient
	pool     *pgxpool.Pool
	q        *sqlcgen.Queries
	accounts *watest.Accounts
	names    *fakeNames
}

func newChatEnv(t *testing.T) *chatEnv {
	t.Helper()
	pool := dbtest.Pool(t)
	svc, err := auth.New(pool, auth.Options{SessionTTL: time.Hour, IdleTTL: time.Hour, CookieSecure: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetPassword(context.Background(), "owner", "secret-pass"); err != nil {
		t.Fatal(err)
	}
	e := &chatEnv{pool: pool, q: sqlcgen.New(pool), accounts: watest.NewAccounts(), names: &fakeNames{}}
	rpc := connect.NewServer(svc.Interceptor())
	wabkpv1connect.RegisterChatServiceHandler(rpc, api.ChatService{Queries: e.q, Accounts: e.accounts, Names: e.names})
	wabkpv1connect.RegisterAuthServiceHandler(rpc, api.AuthService{Auth: svc})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, rpc)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	cookie := login(t, srv)
	mk := func(cookie string) wabkpv1connect.ChatServiceClient {
		hc := &http.Client{Transport: cookieTransport{cookie}}
		return wabkpv1connect.NewChatServiceClient(connect.NewClient(connecthttp.NewTransport(hc, srv.URL)))
	}
	e.client, e.raw = mk(cookie), mk("")
	return e
}

func (e *chatEnv) addChat(t *testing.T, account int64, jid, kind, name string, last time.Time, archived bool) sqlcgen.UpsertChatRow {
	t.Helper()
	p := sqlcgen.UpsertChatParams{
		AccountID: account, Jid: jid, Kind: kind, Name: name, NameRank: 2,
		Archived: pgtype.Bool{Bool: archived, Valid: true},
	}
	if !last.IsZero() {
		p.LastMsgAt = pgtype.Timestamptz{Time: last, Valid: true}
	}
	row, err := e.q.UpsertChat(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func names(chats []*wabkpv1.Chat) []string {
	out := make([]string, len(chats))
	for i, c := range chats {
		out[i] = c.GetName()
	}
	return out
}

func TestListChatsKeysetPagination(t *testing.T) {
	e := newChatEnv(t)
	ctx := context.Background()
	base := time.Unix(1_700_000_000, 0)
	// 7 chats, newest first is c0. c3 and c4 have the same time (tie broken by id).
	for i := range 7 {
		ts := base.Add(-time.Duration(i) * time.Hour)
		if i == 4 {
			ts = base.Add(-3 * time.Hour)
		}
		e.addChat(t, 1, fmt.Sprintf("%d@s.whatsapp.net", 100+i), "dm", fmt.Sprintf("c%d", i), ts, false)
	}
	e.addChat(t, 2, "999@s.whatsapp.net", "dm", "other account", base, false)
	e.addChat(t, 1, "empty@s.whatsapp.net", "dm", "never wrote", time.Time{}, false)

	var got []string
	token := ""
	pages := 0
	for {
		res, err := e.client.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 1, PageSize: 3, PageToken: token})
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, names(res.Chats)...)
		pages++
		if res.NextPageToken == "" {
			break
		}
		token = res.NextPageToken
		if pages > 10 {
			t.Fatal("too many pages")
		}
	}
	want := []string{"c0", "c1", "c2", "c3", "c4", "c5", "c6", "never wrote"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("order: got %v, want %v", got, want)
	}
	if pages != 3 {
		t.Errorf("pages = %d, want 3", pages)
	}

	// Exactly one page of data: no next token.
	res, _ := e.client.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 2, PageSize: 1})
	if len(res.Chats) != 1 || res.NextPageToken != "" {
		t.Errorf("single result: %+v", res)
	}
	// The chat without messages has no time.
	res, _ = e.client.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 1, PageSize: 200})
	last := res.Chats[len(res.Chats)-1]
	if last.Name != "never wrote" || last.LastMsgAt != nil {
		t.Errorf("last: %+v", last)
	}
	if res.Chats[0].LastMsgAt == nil || !res.Chats[0].LastMsgAt.AsTime().Equal(base) {
		t.Errorf("first time: %v", res.Chats[0].LastMsgAt)
	}
}

func TestListChatsPaginationStableWhenDataChanges(t *testing.T) {
	// A new chat that arrives between two page loads must not repeat or skip rows.
	e := newChatEnv(t)
	ctx := context.Background()
	base := time.Unix(1_700_000_000, 0)
	for i := range 4 {
		e.addChat(t, 1, fmt.Sprintf("%d@s.whatsapp.net", i), "dm", fmt.Sprintf("c%d", i), base.Add(-time.Duration(i)*time.Hour), false)
	}
	first, err := e.client.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 1, PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	e.addChat(t, 1, "new@s.whatsapp.net", "dm", "brand new", base.Add(time.Hour), false)
	second, err := e.client.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 1, PageSize: 2, PageToken: first.NextPageToken})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(names(first.Chats), names(second.Chats)) != fmt.Sprint([]string{"c0", "c1"}, []string{"c2", "c3"}) {
		t.Errorf("pages: %v %v", names(first.Chats), names(second.Chats))
	}
}

func TestListChatsFilters(t *testing.T) {
	e := newChatEnv(t)
	ctx := context.Background()
	base := time.Unix(1_700_000_000, 0)
	e.addChat(t, 1, "1@s.whatsapp.net", "dm", "Mira Petrovic", base.Add(-1*time.Hour), false)
	e.addChat(t, 1, "2@s.whatsapp.net", "dm", "Dusan", base.Add(-2*time.Hour), true)
	e.addChat(t, 1, "10-20@g.us", "group", "Family 100%", base.Add(-3*time.Hour), false)
	e.addChat(t, 1, "30-40@g.us", "community", "Family_ group", base.Add(-4*time.Hour), false)
	e.addChat(t, 1, "123456@s.whatsapp.net", "dm", "", base.Add(-5*time.Hour), false)

	list := func(req *wabkpv1.ListChatsRequest) []string {
		t.Helper()
		req.AccountId = 1
		res, err := e.client.ListChats(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return names(res.Chats)
	}
	if got := list(&wabkpv1.ListChatsRequest{Kinds: []wabkpv1.ChatKind{wabkpv1.ChatKind_CHAT_KIND_GROUP, wabkpv1.ChatKind_CHAT_KIND_COMMUNITY}}); fmt.Sprint(got) != "[Family 100% Family_ group]" {
		t.Errorf("kinds: %v", got)
	}
	if got := list(&wabkpv1.ListChatsRequest{Search: "mira"}); fmt.Sprint(got) != "[Mira Petrovic]" {
		t.Errorf("search is case-insensitive: %v", got)
	}
	if got := list(&wabkpv1.ListChatsRequest{Search: "1234"}); len(got) != 1 {
		t.Errorf("search in jid: %v", got)
	}
	// % and _ are plain characters.
	if got := list(&wabkpv1.ListChatsRequest{Search: "100%"}); fmt.Sprint(got) != "[Family 100%]" {
		t.Errorf("percent: %v", got)
	}
	if got := list(&wabkpv1.ListChatsRequest{Search: "y_"}); fmt.Sprint(got) != "[Family_ group]" {
		t.Errorf("underscore: %v", got)
	}
	if got := list(&wabkpv1.ListChatsRequest{Search: "%"}); fmt.Sprint(got) != "[Family 100%]" {
		t.Errorf("only percent: %v", got)
	}
	yes, no := true, false
	if got := list(&wabkpv1.ListChatsRequest{Archived: &yes}); fmt.Sprint(got) != "[Dusan]" {
		t.Errorf("archived only: %v", got)
	}
	if got := list(&wabkpv1.ListChatsRequest{Archived: &no}); len(got) != 4 {
		t.Errorf("not archived: %v", got)
	}
	if got := list(&wabkpv1.ListChatsRequest{}); len(got) != 5 {
		t.Errorf("all: %v", got)
	}
	// Filters and paging together.
	res, _ := e.client.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 1, Archived: &no, PageSize: 3})
	res2, _ := e.client.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 1, Archived: &no, PageSize: 3, PageToken: res.NextPageToken})
	if len(res.Chats) != 3 || len(res2.Chats) != 1 || res2.NextPageToken != "" {
		t.Errorf("filtered paging: %d + %d", len(res.Chats), len(res2.Chats))
	}
}

func TestListChatsInputChecks(t *testing.T) {
	e := newChatEnv(t)
	ctx := context.Background()
	for name, req := range map[string]*wabkpv1.ListChatsRequest{
		"no account":     {},
		"bad token":      {AccountId: 1, PageToken: "!!!"},
		"token no colon": {AccountId: 1, PageToken: "YWJj"},
		"negative size":  {AccountId: 1, PageSize: -1},
		"unknown kind":   {AccountId: 1, Kinds: []wabkpv1.ChatKind{99}},
	} {
		if _, err := e.client.ListChats(ctx, req); code(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: code %v", name, code(err))
		}
	}
	if _, err := e.raw.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 1}); code(err) != connect.CodeUnauthenticated {
		t.Errorf("without session: %v", code(err))
	}
	// Page size above the maximum is cut, not rejected.
	if _, err := e.client.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 1, PageSize: 100000}); err != nil {
		t.Errorf("large page size: %v", err)
	}
}

func TestListAndGetChatCounts(t *testing.T) {
	e := newChatEnv(t)
	ctx := context.Background()
	row := e.addChat(t, 1, "1@s.whatsapp.net", "dm", "Mira", time.Unix(1_700_000_000, 0), false)
	if _, err := e.pool.Exec(ctx, "UPDATE app.chats SET alt_jid = '77@lid', history_end_type = 0, ephemeral_seconds = 86400 WHERE id = $1", row.ID); err != nil {
		t.Fatal(err)
	}
	// Two inbox blobs: the messages count under the phone JID and under the LID.
	for i, jid := range []string{"1@s.whatsapp.net", "77@lid"} {
		if _, err := e.pool.Exec(ctx, `INSERT INTO app.history_blobs (account_id, sync_type, s3_key, raw_bytes, stored_bytes, content_sha256)
			VALUES (1, 2, $1, 1, 1, $2)`, fmt.Sprintf("k%d", i), []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.pool.Exec(ctx, `INSERT INTO app.history_blob_chats (blob_id, chat_jid, msg_count)
			VALUES ((SELECT max(id) FROM app.history_blobs), $1, $2)`, jid, 10*(i+1)); err != nil {
			t.Fatal(err)
		}
	}
	// A blob of another account does not count.
	if _, err := e.pool.Exec(ctx, `INSERT INTO app.history_blobs (account_id, sync_type, s3_key, raw_bytes, stored_bytes, content_sha256)
		VALUES (2, 2, 'other', 1, 1, '\x99')`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO app.history_blob_chats (blob_id, chat_jid, msg_count)
		VALUES ((SELECT max(id) FROM app.history_blobs), '1@s.whatsapp.net', 500)`); err != nil {
		t.Fatal(err)
	}
	// Staged messages.
	if _, err := e.pool.Exec(ctx, `INSERT INTO app.messages (chat_id, wa_id, ts, from_me, kind) VALUES
		($1, 'a', now(), false, 1), ($1, 'b', now(), true, 1)`, row.ID); err != nil {
		t.Fatal(err)
	}

	list, err := e.client.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 1})
	if err != nil || len(list.Chats) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	if got := list.Chats[0].InboxMessageCount; got != 30 {
		t.Errorf("inbox count in list = %d, want 30", got)
	}

	res, err := e.client.GetChat(ctx, &wabkpv1.GetChatRequest{Id: row.ID})
	if err != nil {
		t.Fatal(err)
	}
	c := res.Chat
	if c.Jid != "1@s.whatsapp.net" || c.AltJid != "77@lid" || c.Kind != wabkpv1.ChatKind_CHAT_KIND_DM || c.Name != "Mira" ||
		c.InboxMessageCount != 30 || res.StoredMessageCount != 2 || c.EphemeralSeconds != 86400 ||
		c.HistoryEndType != wabkpv1.HistoryEndType_HISTORY_END_TYPE_MORE_ON_PHONE {
		t.Errorf("chat: %v stored=%d", c, res.StoredMessageCount)
	}
	if _, err := e.client.GetChat(ctx, &wabkpv1.GetChatRequest{Id: 99999}); code(err) != connect.CodeNotFound {
		t.Errorf("missing chat: %v", code(err))
	}
}

func TestRefreshChatNamesRPC(t *testing.T) {
	e := newChatEnv(t)
	ctx := context.Background()
	linked := e.accounts.Put("1@s.whatsapp.net", wa.StatusConnected)
	unlinked := e.accounts.Put("2@s.whatsapp.net", wa.StatusUnlinked)

	if _, err := e.client.RefreshChatNames(ctx, &wabkpv1.RefreshChatNamesRequest{AccountId: linked.ID}); err != nil {
		t.Fatal(err)
	}
	if len(e.names.calls) != 1 || e.names.calls[0] != linked.ID {
		t.Errorf("calls: %v", e.names.calls)
	}
	if _, err := e.client.RefreshChatNames(ctx, &wabkpv1.RefreshChatNamesRequest{AccountId: unlinked.ID}); code(err) != connect.CodeFailedPrecondition {
		t.Errorf("unlinked: %v", code(err))
	}
	if _, err := e.client.RefreshChatNames(ctx, &wabkpv1.RefreshChatNamesRequest{AccountId: 4242}); code(err) != connect.CodeNotFound {
		t.Errorf("unknown account: %v", code(err))
	}
	if _, err := e.raw.RefreshChatNames(ctx, &wabkpv1.RefreshChatNamesRequest{AccountId: linked.ID}); code(err) != connect.CodeUnauthenticated {
		t.Errorf("without session: %v", code(err))
	}
}
