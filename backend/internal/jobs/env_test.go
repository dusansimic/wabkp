package jobs

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/history"
	"github.com/dusansimic/wabkp/backend/internal/ingest"
	"github.com/dusansimic/wabkp/backend/internal/media"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/storage"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
	"github.com/dusansimic/wabkp/backend/internal/wa"
	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

type clients map[int64]wa.Client

func (c clients) Client(id int64) (wa.Client, bool) { cli, ok := c[id]; return cli, ok }

type env struct {
	t       *testing.T
	pool    *pgxpool.Pool
	q       *sqlcgen.Queries
	store   *storage.Store
	prefix  string
	client  *watest.FakeClient
	acct    sqlcgen.AppWaAccount
	ingest  *ingest.Service
	archive *archive.Service
	media   *media.Service
	fetcher *history.Fetcher
	jobs    *Service
	queue   *queue.Queue

	downloads  atomic.Int32
	mu         sync.Mutex
	downloaded []string // direct paths
}

type envOptions struct {
	historyTimeout time.Duration
}

// newEnv builds the whole pipeline on a temp database and a Garage prefix. The
// queue runs, so jobs move on their own.
func newEnv(t *testing.T, eo envOptions) *env {
	t.Helper()
	pool := dbtest.Pool(t)
	st, prefix := storagetest.Store(t)
	ctx := context.Background()
	q := sqlcgen.New(pool)

	acct, err := q.InsertWAAccount(ctx, sqlcgen.InsertWAAccountParams{Jid: "111:5@s.whatsapp.net", Lid: "7777:5@lid", PushName: "Owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateWAAccountStatus(ctx, sqlcgen.UpdateWAAccountStatusParams{ID: acct.ID, Status: "connected"}); err != nil {
		t.Fatal(err)
	}
	jid := types.NewADJID("111", 0, 5)
	client := watest.NewFakeClient(&store.Device{ID: &jid})
	cl := clients{acct.ID: client}
	accounts := wa.NewPGAccountStore(pool)

	jq := queue.New(pool, queue.Options{PollInterval: 30 * time.Millisecond, Backoff: func(int) time.Duration { return time.Hour }})
	ing, err := ingest.New(ingest.Options{Pool: pool, Objects: st, Clients: cl, Queue: jq, KeyPrefix: prefix, GroupInfoDelay: -1, UploadTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ing.Close)
	arc, err := archive.New(archive.Options{Pool: pool, Objects: st, Queue: jq, KeyPrefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	med := media.New(media.Options{
		Pool: pool, Objects: st, Clients: cl, Accounts: accounts, Queue: jq, KeyPrefix: prefix, TmpDir: t.TempDir(),
		Concurrency: 2, RetryInterval: time.Millisecond, AvatarInterval: time.Millisecond,
	})
	timeout := eo.historyTimeout
	if timeout == 0 {
		timeout = 2 * time.Second
	}
	fetch := history.New(history.Options{Interval: time.Millisecond, Timeout: timeout})
	js := New(Options{
		Pool: pool, Archive: arc, Importer: ing, Media: med, Fetcher: fetch, Objects: st, Clients: cl,
		Accounts: accounts, Queue: jq, MediaCheckInterval: 50 * time.Millisecond,
	})
	ing.SetStagedHook(js.OnStaged)
	js.RegisterTasks(jq)
	med.RegisterTasks(jq)

	e := &env{t: t, pool: pool, q: q, store: st, prefix: prefix, client: client, acct: acct,
		ingest: ing, archive: arc, media: med, fetcher: fetch, jobs: js, queue: jq}
	client.DownloadFn = func(_ context.Context, msg whatsmeow.DownloadableMessage, f whatsmeow.File) error {
		e.downloads.Add(1)
		e.mu.Lock()
		e.downloaded = append(e.downloaded, msg.GetDirectPath())
		e.mu.Unlock()
		_, err := f.Write([]byte("file:" + msg.GetDirectPath()))
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)
	jq.Start(runCtx)
	t.Cleanup(func() {
		cancel()
		jq.Wait()
	})
	return e
}

func (e *env) ctx() context.Context { return context.Background() }

// deliverHistory gives a history event to the ingest and then to the fetcher, as the router does.
func (e *env) deliverHistory(evt *events.HistorySync) {
	// Called from goroutines too, so it uses Error and not Fatal.
	if err := e.ingest.HandleHistorySync(e.ctx(), e.acct.ID, evt); err != nil {
		e.t.Error(err)
		return
	}
	if err := e.fetcher.HandleHistorySync(e.ctx(), e.acct.ID, evt); err != nil {
		e.t.Error(err)
	}
}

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

func (e *env) job(id int64) sqlcgen.AppBackupJob {
	e.t.Helper()
	j, err := e.q.GetBackupJob(e.ctx(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return j
}

// waitFor polls until cond is true or the time is over.
func (e *env) waitFor(what string, d time.Duration, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("timeout waiting for %s", what)
}

func (e *env) waitState(id int64, state string) {
	e.t.Helper()
	e.waitFor("job state "+state, 20*time.Second, func() bool { return e.job(id).State == state })
}

func (e *env) mediaState(chatID int64) map[string]int {
	e.t.Helper()
	rows, err := e.pool.Query(e.ctx(), `
SELECT md.state, count(DISTINCT md.id) FROM app.messages m JOIN app.media md ON md.id = m.media_id
WHERE m.chat_id = $1 GROUP BY md.state`, chatID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			e.t.Fatal(err)
		}
		out[s] = n
	}
	return out
}

// --- builders ---

var base = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

func webMsg(chat types.JID, id string, ts time.Time, m *waE2E.Message) *waWeb.WebMessageInfo {
	return &waWeb.WebMessageInfo{
		Key:              &waCommon.MessageKey{RemoteJID: proto.String(chat.String()), FromMe: proto.Bool(false), ID: proto.String(id)},
		MessageTimestamp: proto.Uint64(uint64(ts.Unix())),
		PushName:         proto.String("Push"),
		Message:          m,
	}
}

func text(chat types.JID, id string, ts time.Time) *waWeb.WebMessageInfo {
	return webMsg(chat, id, ts, &waE2E.Message{Conversation: proto.String("text " + id)})
}

// Media kinds. sha is the first byte of the file hash.
func image(chat types.JID, id string, ts time.Time, sha byte) *waWeb.WebMessageInfo {
	return webMsg(chat, id, ts, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype: proto.String("image/jpeg"), FileSHA256: []byte{sha, sha}, FileEncSHA256: []byte{sha, 1}, MediaKey: []byte{sha, 2},
		FileLength: proto.Uint64(100), DirectPath: proto.String("/img/" + id),
	}})
}

func video(chat types.JID, id string, ts time.Time, sha byte) *waWeb.WebMessageInfo {
	return webMsg(chat, id, ts, &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
		Mimetype: proto.String("video/mp4"), FileSHA256: []byte{sha, sha}, FileEncSHA256: []byte{sha, 1}, MediaKey: []byte{sha, 2},
		FileLength: proto.Uint64(100), DirectPath: proto.String("/vid/" + id),
	}})
}

func sticker(chat types.JID, id string, ts time.Time, sha byte) *waWeb.WebMessageInfo {
	return webMsg(chat, id, ts, &waE2E.Message{StickerMessage: &waE2E.StickerMessage{
		Mimetype: proto.String("image/webp"), FileSHA256: []byte{sha, sha}, FileEncSHA256: []byte{sha, 1}, MediaKey: []byte{sha, 2},
		FileLength: proto.Uint64(100), DirectPath: proto.String("/stk/" + id),
	}})
}

func conv(id string, endType waHistorySync.Conversation_EndOfHistoryTransferType, msgs ...*waWeb.WebMessageInfo) *waHistorySync.Conversation {
	c := &waHistorySync.Conversation{ID: proto.String(id), EndOfHistoryTransferType: endType.Enum()}
	for _, m := range msgs {
		c.Messages = append(c.Messages, &waHistorySync.HistorySyncMsg{Message: m})
	}
	return c
}

var (
	endMore  = waHistorySync.Conversation_COMPLETE_BUT_MORE_MESSAGES_REMAIN_ON_PRIMARY
	complete = waHistorySync.Conversation_COMPLETE_AND_NO_MORE_MESSAGE_REMAIN_ON_PRIMARY
)

var chunkOrder uint32

func historySync(typ waHistorySync.HistorySync_HistorySyncType, convs ...*waHistorySync.Conversation) *events.HistorySync {
	chunkOrder++
	return &events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType: typ.Enum(), ChunkOrder: proto.Uint32(chunkOrder), Progress: proto.Uint32(50), Conversations: convs,
	}}
}

func liveEvent(chat, sender types.JID, id string, ts time.Time, m *waE2E.Message) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsGroup: chat.Server == types.GroupServer},
			ID:            id, Timestamp: ts, PushName: "Live",
		},
		RawMessage: m, Message: m,
	}
}

func cfg(mode string) Config {
	return Config{Mode: mode, Kinds: DefaultKinds}
}
