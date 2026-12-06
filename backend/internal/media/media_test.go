package media

import (
	"bytes"
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/storage"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
	"github.com/dusansimic/wabkp/backend/internal/wa"
	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

type clients map[int64]wa.Client

func (c clients) Client(id int64) (wa.Client, bool) { cli, ok := c[id]; return cli, ok }

type env struct {
	t      *testing.T
	pool   *pgxpool.Pool
	q      *sqlcgen.Queries
	svc    *Service
	store  *storage.Store
	prefix string
	client *watest.FakeClient
	acct   sqlcgen.AppWaAccount
	chat   sqlcgen.AppChat
	tmp    string
}

func newEnv(t *testing.T, mutate func(*Options)) *env {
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
	tmp := t.TempDir()
	o := Options{
		Pool: pool, Objects: st, Clients: clients{acct.ID: client}, Accounts: wa.NewPGAccountStore(pool),
		Queue: queue.New(pool, queue.Options{}), KeyPrefix: prefix, TmpDir: tmp,
		RetryInterval: time.Millisecond, RetryTimeout: time.Minute,
	}
	if mutate != nil {
		mutate(&o)
	}
	chat, err := q.UpsertChat(ctx, sqlcgen.UpsertChatParams{AccountID: acct.ID, Jid: "999@g.us", Kind: "group", Name: "Group"})
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, pool: pool, q: q, svc: New(o), store: st, prefix: prefix, client: client, acct: acct,
		chat: sqlcgen.AppChat{ID: chat.ID, AccountID: chat.AccountID, Jid: chat.Jid}, tmp: tmp}
}

// addMedia makes a pending media row with a source message and a job that wants it.
func (e *env) addMedia(sha byte, waID string) sqlcgen.AppMedium {
	e.t.Helper()
	ctx := context.Background()
	var id int64
	err := e.pool.QueryRow(ctx, `
INSERT INTO app.media (account_id, file_sha256, kind, mimetype, file_length, direct_path, media_key, enc_sha256, source_chat_id, source_wa_id)
VALUES ($1, $2, 2, 'image/jpeg', 10, '/v/old', $3, $4, $5, $6) RETURNING id`,
		e.acct.ID, []byte{sha, sha}, []byte{sha, 2}, []byte{sha, 1}, e.chat.ID, waID).Scan(&id)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `
INSERT INTO app.messages (chat_id, wa_id, ts, sender_jid, from_me, kind, media_id, raw)
VALUES ($1, $2, now(), '5551@s.whatsapp.net', false, 2, $3, '\x00')`, e.chat.ID, waID, id); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.q.GetBackupJobByChat(ctx, e.chat.ID); err != nil {
		if _, err := e.q.InsertBackupJob(ctx, sqlcgen.InsertBackupJobParams{ChatID: e.chat.ID, Mode: "snapshot", ContentKinds: 127}); err != nil {
			e.t.Fatal(err)
		}
	}
	return e.media(id)
}

func (e *env) media(id int64) sqlcgen.AppMedium {
	e.t.Helper()
	m, err := e.q.GetMedia(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func (e *env) taskCount(kind string) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM app.tasks WHERE kind = $1 AND state = 'queued'`, kind).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func writeBytes(data []byte) func(context.Context, whatsmeow.DownloadableMessage, whatsmeow.File) error {
	return func(_ context.Context, _ whatsmeow.DownloadableMessage, f whatsmeow.File) error {
		_, err := f.Write(data)
		return err
	}
}

func TestDownloadStoresFile(t *testing.T) {
	e := newEnv(t, nil)
	m := e.addMedia(1, "W1")
	data := bytes.Repeat([]byte("photo"), 100)
	e.client.DownloadFn = writeBytes(data)

	if err := e.svc.Download(context.Background(), m.ID, false); err != nil {
		t.Fatal(err)
	}
	got := e.media(m.ID)
	if got.State != "stored" || got.FileLength != int64(len(data)) {
		t.Fatalf("media = %+v", got)
	}
	want := e.svc.ObjectKey(e.acct.ID, m.FileSha256)
	if got.S3Key != want {
		t.Errorf("s3 key %q, want %q", got.S3Key, want)
	}
	obj, err := e.store.Open(context.Background(), want, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = obj.Body.Close() }()
	if obj.ContentType != "image/jpeg" || obj.ContentLength != int64(len(data)) {
		t.Errorf("object type %q length %d", obj.ContentType, obj.ContentLength)
	}
	// The temp file is gone.
	if entries, _ := os.ReadDir(e.tmp); len(entries) != 0 {
		t.Errorf("temp dir has %d files", len(entries))
	}
}

func TestDownloadStoredFileIsNotDownloadedAgain(t *testing.T) {
	e := newEnv(t, nil)
	m := e.addMedia(1, "W1")
	if _, err := e.pool.Exec(context.Background(), `UPDATE app.media SET state='stored', s3_key='x' WHERE id=$1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Download(context.Background(), m.ID, false); err != nil {
		t.Fatal(err)
	}
	if e.client.Called("DownloadToFile") {
		t.Error("a stored file was downloaded again")
	}
}

func TestExpiredLinkRetryFlow(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	m := e.addMedia(1, "W1")
	var calls atomic.Int32
	e.client.DownloadFn = func(ctx context.Context, msg whatsmeow.DownloadableMessage, f whatsmeow.File) error {
		if calls.Add(1) == 1 {
			return whatsmeow.ErrMediaDownloadFailedWith404
		}
		if msg.GetDirectPath() != "/v/new" {
			t.Errorf("download used path %q, want the new path", msg.GetDirectPath())
		}
		return writeBytes([]byte("fresh"))(ctx, msg, f)
	}

	if err := e.svc.Download(ctx, m.ID, false); err != nil {
		t.Fatal(err)
	}
	got := e.media(m.ID)
	if got.State != "retry_requested" || got.RetryCycles != 1 || !got.RetrySentAt.Valid {
		t.Fatalf("after 404: %+v", got)
	}
	rr := e.client.RetryReceipts()
	if len(rr) != 1 {
		t.Fatalf("%d receipts", len(rr))
	}
	info := rr[0].Info
	if info.ID != "W1" || info.Chat.String() != "999@g.us" || !info.IsGroup || info.IsFromMe || info.Sender.User != "5551" {
		t.Errorf("receipt info = %+v", info)
	}
	if !bytes.Equal(rr[0].MediaKey, m.MediaKey) {
		t.Error("receipt has the wrong media key")
	}

	// The phone answers with a new path.
	evt := watest.MediaRetryEvent("W1", info.Chat, m.MediaKey, waMmsRetry.MediaRetryNotification_SUCCESS, "/v/new")
	if err := e.svc.HandleMediaRetry(ctx, e.acct.ID, evt); err != nil {
		t.Fatal(err)
	}
	got = e.media(m.ID)
	if got.State != "pending" || got.DirectPath != "/v/new" {
		t.Fatalf("after answer: %+v", got)
	}
	if n := e.taskCount(TaskDownload); n != 1 {
		t.Errorf("%d download tasks queued, want 1", n)
	}
	if err := e.svc.Download(ctx, m.ID, false); err != nil {
		t.Fatal(err)
	}
	if got = e.media(m.ID); got.State != "stored" {
		t.Errorf("final state %q", got.State)
	}
}

func TestMediaRetryNotFoundIsUnavailable(t *testing.T) {
	cases := map[string]func(m sqlcgen.AppMedium) *events.MediaRetry{
		"not found result": func(m sqlcgen.AppMedium) *events.MediaRetry {
			return watest.MediaRetryEvent("W1", types.JID{}, m.MediaKey, waMmsRetry.MediaRetryNotification_NOT_FOUND, "")
		},
		"error code 2": func(sqlcgen.AppMedium) *events.MediaRetry { return watest.MediaRetryErrorEvent("W1", types.JID{}, 2) },
	}
	for name, evtFn := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			ctx := context.Background()
			m := e.addMedia(1, "W1")
			e.client.DownloadFn = func(context.Context, whatsmeow.DownloadableMessage, whatsmeow.File) error {
				return whatsmeow.ErrMediaDownloadFailedWith410
			}
			if err := e.svc.Download(ctx, m.ID, false); err != nil {
				t.Fatal(err)
			}
			if err := e.svc.HandleMediaRetry(ctx, e.acct.ID, evtFn(m)); err != nil {
				t.Fatal(err)
			}
			if got := e.media(m.ID); got.State != "unavailable" {
				t.Errorf("state %q, want unavailable", got.State)
			}
		})
	}
}

func TestMediaRetryAnswerForUnknownFileIsIgnored(t *testing.T) {
	e := newEnv(t, nil)
	evt := watest.MediaRetryErrorEvent("nope", types.JID{}, 2)
	if err := e.svc.HandleMediaRetry(context.Background(), e.acct.ID, evt); err != nil {
		t.Fatal(err)
	}
}

func TestRetryTimeoutRequeuesThenFails(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.RetryTimeout = time.Millisecond })
	ctx := context.Background()
	m := e.addMedia(1, "W1")
	e.client.DownloadFn = func(context.Context, whatsmeow.DownloadableMessage, whatsmeow.File) error {
		return whatsmeow.ErrMediaDownloadFailedWith404
	}
	for cycle := 1; cycle <= MaxRetryCycles; cycle++ {
		if err := e.svc.Download(ctx, m.ID, false); err != nil {
			t.Fatal(err)
		}
		if got := e.media(m.ID); got.State != "retry_requested" || int(got.RetryCycles) != cycle {
			t.Fatalf("cycle %d: %+v", cycle, got)
		}
		time.Sleep(5 * time.Millisecond)
		if _, err := e.pool.Exec(ctx, `DELETE FROM app.tasks`); err != nil {
			t.Fatal(err)
		}
		n, err := e.svc.SweepRetries(ctx)
		if err != nil || n != 1 {
			t.Fatalf("sweep: %d %v", n, err)
		}
		if cycle < MaxRetryCycles {
			if got := e.media(m.ID); got.State != "pending" {
				t.Fatalf("cycle %d after sweep: %q", cycle, got.State)
			}
			if e.taskCount(TaskDownload) != 1 {
				t.Fatalf("cycle %d: no download task queued", cycle)
			}
		}
	}
	got := e.media(m.ID)
	if got.State != "failed" || got.LastError == "" {
		t.Errorf("after %d cycles: %+v", MaxRetryCycles, got)
	}
	if len(e.client.RetryReceipts()) != MaxRetryCycles {
		t.Errorf("%d receipts, want %d", len(e.client.RetryReceipts()), MaxRetryCycles)
	}
}

func TestOtherErrorsBackOffThenFail(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	m := e.addMedia(1, "W1")
	boom := errors.New("connection reset")
	e.client.DownloadFn = func(context.Context, whatsmeow.DownloadableMessage, whatsmeow.File) error { return boom }

	err := e.svc.Download(ctx, m.ID, false)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	got := e.media(m.ID)
	if got.State != "pending" || got.Attempts != 1 || got.LastError != boom.Error() || !got.NextAttemptAt.Valid {
		t.Errorf("after first failure: %+v", got)
	}
	// The last attempt ends in failed, and the task fails for good.
	err = e.svc.Download(ctx, m.ID, true)
	if err == nil || !errors.Is(err, boom) {
		t.Fatalf("last attempt err = %v", err)
	}
	if got = e.media(m.ID); got.State != "failed" || got.Attempts != 2 {
		t.Errorf("after last attempt: %+v", got)
	}
}

func TestRetryReceiptsAreSpaced(t *testing.T) {
	const gap = 80 * time.Millisecond
	e := newEnv(t, func(o *Options) { o.RetryInterval = gap })
	ctx := context.Background()
	e.client.DownloadFn = func(context.Context, whatsmeow.DownloadableMessage, whatsmeow.File) error {
		return whatsmeow.ErrMediaDownloadFailedWith404
	}
	var ids []int64
	for i := range 4 {
		ids = append(ids, e.addMedia(byte(10+i), "W"+string(rune('a'+i))).ID)
	}
	done := make(chan error, len(ids))
	for _, id := range ids {
		go func() { done <- e.svc.Download(ctx, id, false) }()
	}
	for range ids {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	rr := e.client.RetryReceipts()
	if len(rr) != 4 {
		t.Fatalf("%d receipts", len(rr))
	}
	times := make([]time.Time, len(rr))
	for i, r := range rr {
		times[i] = r.At
	}
	for i := 1; i < len(times); i++ {
		if d := times[i].Sub(times[i-1]); d < gap-10*time.Millisecond {
			t.Errorf("receipts %d and %d are %v apart, want at least %v", i-1, i, d, gap)
		}
	}
}

func TestBannedAccountPostpones(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	m := e.addMedia(1, "W1")
	until := time.Now().Add(time.Hour)
	if _, err := e.q.UpdateWAAccountStatus(ctx, sqlcgen.UpdateWAAccountStatusParams{
		ID: e.acct.ID, Status: "banned", BannedUntil: pgtype.Timestamptz{Time: until, Valid: true},
	}); err != nil {
		t.Fatal(err)
	}
	err := e.svc.Download(ctx, m.ID, true)
	if !queue.IsPostpone(err) {
		t.Fatalf("err = %v, want postpone", err)
	}
	if e.client.Called("DownloadToFile") {
		t.Error("downloaded while banned")
	}
	if got := e.media(m.ID); got.State != "pending" || got.Attempts != 0 {
		t.Errorf("row changed: %+v", got)
	}
}

func TestPausedJobPostpones(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	m := e.addMedia(1, "W1")
	job, _ := e.q.GetBackupJobByChat(ctx, e.chat.ID)
	if _, err := e.q.SetBackupJobPaused(ctx, sqlcgen.SetBackupJobPausedParams{ID: job.ID, Paused: true}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Download(ctx, m.ID, false); !queue.IsPostpone(err) {
		t.Fatalf("err = %v, want postpone", err)
	}
}

func TestNoDownloadInfoIsUnavailable(t *testing.T) {
	e := newEnv(t, nil)
	m := e.addMedia(1, "W1")
	if _, err := e.pool.Exec(context.Background(), `UPDATE app.media SET direct_path='' WHERE id=$1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Download(context.Background(), m.ID, false); err != nil {
		t.Fatal(err)
	}
	if got := e.media(m.ID); got.State != "unavailable" {
		t.Errorf("state %q", got.State)
	}
}

func TestDownloadableTypeByKind(t *testing.T) {
	cases := map[archivev1.Kind]whatsmeow.MediaType{
		archivev1.Kind_KIND_IMAGE: whatsmeow.MediaImage, archivev1.Kind_KIND_STICKER: whatsmeow.MediaImage,
		archivev1.Kind_KIND_VIDEO: whatsmeow.MediaVideo, archivev1.Kind_KIND_PTV: whatsmeow.MediaVideo,
		archivev1.Kind_KIND_VOICE: whatsmeow.MediaAudio, archivev1.Kind_KIND_AUDIO: whatsmeow.MediaAudio,
		archivev1.Kind_KIND_DOCUMENT: whatsmeow.MediaDocument,
	}
	for kind, want := range cases {
		if got := whatsmeow.GetMediaType(downloadable(sqlcgen.AppMedium{Kind: int16(kind)})); got != want {
			t.Errorf("kind %v: media type %q, want %q", kind, got, want)
		}
	}
}
