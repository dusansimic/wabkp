package export

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/storage"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
)

type enqueued struct{ tasks []queue.EnqueueOptions }

func (e *enqueued) Enqueue(_ context.Context, o queue.EnqueueOptions) (queue.Enqueued, error) {
	e.tasks = append(e.tasks, o)
	return queue.Enqueued{ID: int64(len(e.tasks)), Created: true}, nil
}

type svcEnv struct {
	pool    *pgxpool.Pool
	q       *sqlcgen.Queries
	store   *storage.Store
	prefix  string
	arch    *archive.Service
	svc     *Service
	enq     *enqueued
	account int64
}

func newSvcEnv(t *testing.T, mod func(*Options)) *svcEnv {
	t.Helper()
	pool := dbtest.Pool(t)
	store, prefix := storagetest.Store(t)
	arch, err := archive.New(archive.Options{Pool: pool, Objects: store, KeyPrefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	enq := &enqueued{}
	o := Options{Pool: pool, Objects: store, Archive: arch, Queue: enq, KeyPrefix: prefix, TTL: time.Hour, ProgressInterval: time.Millisecond}
	if mod != nil {
		mod(&o)
	}
	return &svcEnv{pool: pool, q: sqlcgen.New(pool), store: store, prefix: prefix, arch: arch, svc: New(o), enq: enq, account: 1}
}

func (e *svcEnv) newChat(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	err := e.pool.QueryRow(context.Background(),
		`INSERT INTO app.chats (account_id, jid, kind, name) VALUES ($1, $2, 'group', $3) RETURNING id`,
		e.account, fmt.Sprintf("%d@g.us", time.Now().UnixNano()), name).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *svcEnv) stage(t *testing.T, chatID int64, msgs []*archivev1.ArchivedMessage) {
	t.Helper()
	rows := make([][]any, len(msgs))
	for i, m := range msgs {
		raw, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		rows[i] = []any{chatID, m.WaId, time.UnixMilli(m.TsMs).UTC(), m.SenderJid, m.FromMe, int16(m.Kind), m.TargetWaId, raw}
	}
	_, err := e.pool.CopyFrom(context.Background(), pgx.Identifier{"app", "messages"},
		[]string{"chat_id", "wa_id", "ts", "sender_jid", "from_me", "kind", "target_wa_id", "raw"}, pgx.CopyFromRows(rows))
	if err != nil {
		t.Fatal(err)
	}
}

// newMedia stores a file in S3 and makes its media row. It returns the hex hash.
func (e *svcEnv) newMedia(t *testing.T, n int, mime string, content []byte) string {
	t.Helper()
	sha := make([]byte, 32)
	sha[0], sha[1] = byte(n), byte(n>>8)
	key := fmt.Sprintf("%smedia/%d/%x", e.prefix, e.account, sha)
	if err := e.store.Put(context.Background(), key, content, mime); err != nil {
		t.Fatal(err)
	}
	_, err := e.pool.Exec(context.Background(),
		`INSERT INTO app.media (account_id, file_sha256, kind, mimetype, file_length, s3_key, state) VALUES ($1, $2, 2, $3, $4, $5, 'stored')`,
		e.account, sha, mime, len(content), key)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha)
}

func (e *svcEnv) run(t *testing.T, id int64) {
	t.Helper()
	payload, _ := json.Marshal(buildPayload{ExportID: id})
	if err := e.svc.runBuild(context.Background(), queue.Task{ID: 1, Kind: TaskBuild, Payload: payload}); err != nil {
		t.Fatal(err)
	}
}

func (e *svcEnv) row(t *testing.T, id int64) sqlcgen.AppExport {
	t.Helper()
	row, err := e.q.GetExport(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func openZip(t *testing.T, store *storage.Store, key string) *zip.Reader {
	t.Helper()
	b, err := store.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	return zr
}

func TestServiceBuildEndToEnd(t *testing.T) {
	e := newSvcEnv(t, nil)
	ctx := context.Background()
	chat := e.newChat(t, "Team Chat")
	photo := e.newMedia(t, 1, "image/jpeg", []byte("JPEG-DATA"))
	base := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	ts := func(i int) int64 { return base.Add(time.Duration(i) * time.Minute).UnixMilli() }
	e.stage(t, chat, []*archivev1.ArchivedMessage{
		{WaId: "A1", TsMs: ts(1), SenderJid: "1@s.whatsapp.net", Kind: archivev1.Kind_KIND_TEXT, Text: "hello"},
		{WaId: "A2", TsMs: ts(2), SenderJid: "2@s.whatsapp.net", Kind: archivev1.Kind_KIND_IMAGE, Text: "pic", MediaSha256: photo},
		{WaId: "X1", TsMs: ts(3), SenderJid: "2@s.whatsapp.net", Kind: archivev1.Kind_KIND_EDIT, TargetWaId: "A1", Text: "hello world"},
	})
	// Seal the first rows. The later rows stay staged, so the export reads both.
	if _, err := e.arch.SealChatNow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	e.stage(t, chat, []*archivev1.ArchivedMessage{
		{WaId: "A3", TsMs: ts(10), SenderJid: "1@s.whatsapp.net", Kind: archivev1.Kind_KIND_TEXT, Text: "later"},
		{WaId: "X2", TsMs: ts(11), SenderJid: "2@s.whatsapp.net", Kind: archivev1.Kind_KIND_REACTION, TargetWaId: "A3", Text: "👍"},
	})

	row, err := e.svc.Create(ctx, CreateParams{ChatIDs: []int64{chat}, Formats: allFormats(), ContentKinds: 255})
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "queued" || !row.ExpiresAt.Valid || len(e.enq.tasks) != 1 || e.enq.tasks[0].Kind != TaskBuild {
		t.Fatalf("created row = %+v, tasks = %+v", row, e.enq.tasks)
	}
	e.run(t, row.ID)

	got := e.row(t, row.ID)
	if got.State != "done" || got.Error != "" || got.Size <= 0 || got.ChatsDone != 1 || got.MessagesWritten != 3 || got.MediaWritten != 1 {
		t.Fatalf("finished row = %+v", got)
	}
	if want := fmt.Sprintf("%sexports/%d.zip", e.prefix, row.ID); got.S3Key != want {
		t.Errorf("key = %q, want %q", got.S3Key, want)
	}
	zr := openZip(t, e.store, got.S3Key)
	files := entries(zr)
	slug := fmt.Sprintf("team-chat-%d", chat)
	for _, name := range []string{"README.txt", "index.html", "chats/" + slug + "/messages.json", "chats/" + slug + "/chat.txt", "chats/" + slug + "/chat.json"} {
		if files[name] == nil {
			t.Errorf("entry %s is missing", name)
		}
	}
	mediaName := "media/" + photo[:2] + "/" + photo + ".jpg"
	if f := files[mediaName]; f == nil || string(readEntry(t, f)) != "JPEG-DATA" || f.Method != zip.Store {
		t.Errorf("media entry %s is wrong: %+v", mediaName, f)
	}
	txt := string(readEntry(t, files["chats/"+slug+"/chat.txt"]))
	if !strings.Contains(txt, "hello world") || !strings.Contains(txt, "<attached: "+mediaName+">") || !strings.Contains(txt, "👍") {
		t.Errorf("chat.txt:\n%s", txt)
	}
	if int64(len(readEntry(t, files["README.txt"]))) == 0 || got.Size != int64(zipSize(t, e.store, got.S3Key)) {
		t.Errorf("size in the row = %d", got.Size)
	}
}

func zipSize(t *testing.T, store *storage.Store, key string) int {
	t.Helper()
	b, err := store.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return len(b)
}

func TestServiceFailureIsStored(t *testing.T) {
	e := newSvcEnv(t, func(o *Options) { o.Objects = failingUploads{o.Objects} })
	chat := e.newChat(t, "x")
	e.stage(t, chat, []*archivev1.ArchivedMessage{{WaId: "A1", TsMs: time.Now().UnixMilli(), SenderJid: "1@s.whatsapp.net", Kind: archivev1.Kind_KIND_TEXT, Text: "x"}})
	row, err := e.svc.Create(context.Background(), CreateParams{ChatIDs: []int64{chat}, Formats: []Format{FormatTXT}, ContentKinds: 255})
	if err != nil {
		t.Fatal(err)
	}
	e.run(t, row.ID) // the task itself succeeds: the failure is in the row
	got := e.row(t, row.ID)
	if got.State != "failed" || !strings.Contains(got.Error, "disk is full") {
		t.Fatalf("row = %+v", got)
	}
}

// failingUploads reads the body (like a real upload) and then fails.
type failingUploads struct{ ServiceObjects }

func (failingUploads) UploadStream(_ context.Context, _ string, body io.Reader, _ string) error {
	_, _ = io.Copy(io.Discard, body)
	return fmt.Errorf("disk is full")
}

func TestServiceMissingChatsFail(t *testing.T) {
	e := newSvcEnv(t, nil)
	row, err := e.svc.Create(context.Background(), CreateParams{ChatIDs: []int64{9999}, Formats: []Format{FormatTXT}, ContentKinds: 255})
	if err != nil {
		t.Fatal(err)
	}
	e.run(t, row.ID)
	if got := e.row(t, row.ID); got.State != "failed" || got.Error == "" {
		t.Fatalf("row = %+v", got)
	}
}

// deleteDuringStream deletes the export row when the first chat is read.
type deleteDuringStream struct {
	ArchiveStreamer
	svc *Service
	id  *int64
}

func (d deleteDuringStream) StreamChat(ctx context.Context, chatID int64, r archive.StreamRange, fn func(*archivev1.ArchivedMessage) error) error {
	if *d.id != 0 {
		_ = d.svc.Delete(ctx, *d.id)
	}
	return d.ArchiveStreamer.StreamChat(ctx, chatID, r, fn)
}

func TestServiceDeleteWhileRunning(t *testing.T) {
	var id int64
	e := newSvcEnv(t, nil)
	e.svc.store = DBStore{Queries: e.q, Archive: deleteDuringStream{e.arch, e.svc, &id}}
	chat := e.newChat(t, "x")
	e.stage(t, chat, []*archivev1.ArchivedMessage{{WaId: "A1", TsMs: time.Now().UnixMilli(), SenderJid: "1@s.whatsapp.net", Kind: archivev1.Kind_KIND_TEXT, Text: "x"}})
	row, err := e.svc.Create(context.Background(), CreateParams{ChatIDs: []int64{chat}, Formats: []Format{FormatTXT}, ContentKinds: 255})
	if err != nil {
		t.Fatal(err)
	}
	id = row.ID
	e.run(t, row.ID)
	if _, err := e.q.GetExport(context.Background(), row.ID); err == nil {
		t.Fatal("the row is back")
	}
	if keys := storagetest.Keys(t, e.store, e.prefix+"exports/"); len(keys) != 0 {
		t.Errorf("objects of a deleted export stay: %v", keys)
	}
}

func TestServiceCleanup(t *testing.T) {
	now := time.Now()
	e := newSvcEnv(t, func(o *Options) { o.Now = func() time.Time { return now } })
	ctx := context.Background()
	chat := e.newChat(t, "x")
	mk := func(expires *time.Time) (sqlcgen.AppExport, string) {
		row, err := e.svc.Create(ctx, CreateParams{ChatIDs: []int64{chat}, Formats: []Format{FormatTXT}, ContentKinds: 255})
		if err != nil {
			t.Fatal(err)
		}
		key := e.svc.key(row.ID)
		if err := e.store.Put(ctx, key, []byte("zip"), "application/zip"); err != nil {
			t.Fatal(err)
		}
		exp := any(nil)
		if expires != nil {
			exp = *expires
		}
		if _, err := e.pool.Exec(ctx, `UPDATE app.exports SET state = 'done', s3_key = $2, expires_at = $3 WHERE id = $1`, row.ID, key, exp); err != nil {
			t.Fatal(err)
		}
		return row, key
	}
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	expired, expiredKey := mk(&past)
	fresh, freshKey := mk(&future)
	forever, foreverKey := mk(nil) // TTL 0: never expires

	// An object without a row.
	orphan := e.prefix + "exports/999999.zip"
	if err := e.store.Put(ctx, orphan, []byte("x"), ""); err != nil {
		t.Fatal(err)
	}

	// The orphan is new: it stays. The expired export goes.
	if err := e.svc.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.q.GetExport(ctx, expired.ID); err == nil {
		t.Error("expired export row stays")
	}
	keys := storagetest.Keys(t, e.store, e.prefix+"exports/")
	if contains(keys, expiredKey) || !contains(keys, freshKey) || !contains(keys, foreverKey) || !contains(keys, orphan) {
		t.Errorf("keys after the first cleanup: %v", keys)
	}
	if _, err := e.q.GetExport(ctx, fresh.ID); err != nil {
		t.Error("fresh export row is gone")
	}
	if _, err := e.q.GetExport(ctx, forever.ID); err != nil {
		t.Error("export without expiry is gone")
	}

	// Two days later the orphan is old enough.
	now = now.Add(48 * time.Hour)
	if err := e.svc.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	keys = storagetest.Keys(t, e.store, e.prefix+"exports/")
	if contains(keys, orphan) || !contains(keys, foreverKey) {
		t.Errorf("keys after the second cleanup: %v", keys)
	}
	// The fresh export expired in the meantime, the other did not.
	if _, err := e.q.GetExport(ctx, fresh.ID); err == nil {
		t.Error("the export that expired is still there")
	}
}

func contains(keys []string, k string) bool {
	for _, x := range keys {
		if x == k {
			return true
		}
	}
	return false
}
