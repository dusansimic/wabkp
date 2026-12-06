package ingest

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/storage"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
	"github.com/dusansimic/wabkp/backend/internal/wa"
	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

// testClients is the Clients of the tests.
type testClients map[int64]wa.Client

func (c testClients) Client(id int64) (wa.Client, bool) {
	cli, ok := c[id]
	return cli, ok
}

type env struct {
	t       *testing.T
	pool    *pgxpool.Pool
	q       *sqlcgen.Queries
	svc     *Service
	store   *storage.Store
	prefix  string
	client  *watest.FakeClient
	clients testClients
	queue   *queue.Queue
	acct    sqlcgen.AppWaAccount
}

// newEnv makes a migrated database, a Garage prefix, a linked account with a
// fake client and the service.
func newEnv(t *testing.T) *env {
	t.Helper()
	pool := dbtest.Pool(t)
	st, prefix := storagetest.Store(t)
	ctx := context.Background()
	q := sqlcgen.New(pool)

	acct, err := q.InsertWAAccount(ctx, sqlcgen.InsertWAAccountParams{Jid: "111:5@s.whatsapp.net", Lid: "7777:5@lid", PushName: "Owner"})
	if err != nil {
		t.Fatal(err)
	}
	jid := types.NewADJID("111", 0, 5)
	dev := &store.Device{ID: &jid}
	client := watest.NewFakeClient(dev)
	clients := testClients{acct.ID: client}
	jq := queue.New(pool, queue.Options{})

	svc, err := New(Options{
		Pool: pool, Objects: st, Clients: clients, Queue: jq, KeyPrefix: prefix, GroupInfoDelay: -1,
		UploadTimeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	return &env{t: t, pool: pool, q: q, svc: svc, store: st, prefix: prefix, client: client, clients: clients, queue: jq, acct: acct}
}

func (e *env) ctx() context.Context { return context.Background() }

func (e *env) chat(jid string) sqlcgen.AppChat {
	e.t.Helper()
	c, err := e.q.GetChatByJID(e.ctx(), sqlcgen.GetChatByJIDParams{AccountID: e.acct.ID, Jid: jid})
	if err != nil {
		e.t.Fatalf("chat %s: %v", jid, err)
	}
	return c
}

func (e *env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx(), query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// --- builders for history payloads ---

func webText(chat types.JID, id string, ts time.Time, fromMe bool, sender types.JID, text string) *waWeb.WebMessageInfo {
	key := &waCommon.MessageKey{RemoteJID: proto.String(chat.String()), FromMe: proto.Bool(fromMe), ID: proto.String(id)}
	if chat.Server == types.GroupServer && !fromMe {
		key.Participant = proto.String(sender.String())
	}
	w := &waWeb.WebMessageInfo{
		Key:              key,
		MessageTimestamp: proto.Uint64(uint64(ts.Unix())),
		Message:          &waE2E.Message{Conversation: proto.String(text)},
	}
	if !fromMe {
		w.PushName = proto.String("Push " + sender.User)
	}
	return w
}

func webImage(chat types.JID, id string, ts time.Time, sha byte) *waWeb.WebMessageInfo {
	w := webText(chat, id, ts, false, chat, "")
	w.Message = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype: proto.String("image/jpeg"), Caption: proto.String("pic " + id),
		FileSHA256: []byte{sha, sha}, FileEncSHA256: []byte{sha, 1}, MediaKey: []byte{sha, 2},
		FileLength: proto.Uint64(1000), DirectPath: proto.String("/v/" + id),
	}}
	return w
}

func conv(id string, opts func(*waHistorySync.Conversation), msgs ...*waWeb.WebMessageInfo) *waHistorySync.Conversation {
	c := &waHistorySync.Conversation{ID: proto.String(id)}
	for _, m := range msgs {
		c.Messages = append(c.Messages, &waHistorySync.HistorySyncMsg{Message: m})
	}
	if opts != nil {
		opts(c)
	}
	return c
}

func historySync(typ waHistorySync.HistorySync_HistorySyncType, chunk, progress uint32, convs ...*waHistorySync.Conversation) *events.HistorySync {
	return &events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType:      typ.Enum(),
		ChunkOrder:    proto.Uint32(chunk),
		Progress:      proto.Uint32(progress),
		Conversations: convs,
	}}
}

func cloneHistory(e *events.HistorySync) *events.HistorySync {
	return &events.HistorySync{Data: proto.Clone(e.Data).(*waHistorySync.HistorySync)}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
