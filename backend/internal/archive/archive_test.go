package archive_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/archive/archivetest"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/storage"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
)

type env struct {
	pool   *pgxpool.Pool
	q      *sqlcgen.Queries
	store  *storage.Store
	prefix string
	svc    *archive.Service
}

func newEnv(t *testing.T, mod func(*archive.Options)) *env {
	t.Helper()
	pool := dbtest.Pool(t)
	store, prefix := storagetest.Store(t)
	o := archive.Options{Pool: pool, Objects: store, KeyPrefix: prefix}
	if mod != nil {
		mod(&o)
	}
	svc, err := archive.New(o)
	if err != nil {
		t.Fatal(err)
	}
	return &env{pool: pool, q: sqlcgen.New(pool), store: store, prefix: prefix, svc: svc}
}

func (e *env) newChat(t *testing.T, account int64, jid string) int64 {
	t.Helper()
	var id int64
	err := e.pool.QueryRow(context.Background(),
		`INSERT INTO app.chats (account_id, jid, kind) VALUES ($1, $2, 'group') RETURNING id`, account, jid).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// stage writes messages as staging rows. mediaIDs maps a media SHA (hex) to a media row.
func (e *env) stage(t *testing.T, chatID int64, msgs []*archivev1.ArchivedMessage, mediaIDs map[string]int64) {
	t.Helper()
	rows := make([][]any, len(msgs))
	for i, m := range msgs {
		raw, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		var media any
		if id, ok := mediaIDs[m.MediaSha256]; ok && m.MediaSha256 != "" {
			media = id
		}
		rows[i] = []any{chatID, m.WaId, time.UnixMilli(m.TsMs).UTC(), m.SenderJid, m.FromMe, int16(m.Kind), m.TargetWaId, media, raw}
	}
	_, err := e.pool.CopyFrom(context.Background(), pgx.Identifier{"app", "messages"},
		[]string{"chat_id", "wa_id", "ts", "sender_jid", "from_me", "kind", "target_wa_id", "media_id", "raw"}, pgx.CopyFromRows(rows))
	if err != nil {
		t.Fatal(err)
	}
}

func (e *env) newMedia(t *testing.T, account int64, sha []byte, state string) int64 {
	t.Helper()
	var id int64
	err := e.pool.QueryRow(context.Background(),
		`INSERT INTO app.media (account_id, file_sha256, kind, state) VALUES ($1, $2, 2, $3) RETURNING id`, account, sha, state).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *env) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *env) segments(t *testing.T, chatID int64) []sqlcgen.AppSegment {
	t.Helper()
	segs, err := e.q.ListSegmentsByChat(context.Background(), chatID)
	if err != nil {
		t.Fatal(err)
	}
	return segs
}

func (e *env) archiveKeys(t *testing.T) []string {
	t.Helper()
	return storagetest.Keys(t, e.store, e.prefix+"archive/")
}

// readAll reads a whole chat through paging, newest first.
func readAll(t *testing.T, svc *archive.Service, chatID int64, page int) []*archivev1.ArchivedMessage {
	t.Helper()
	var out []*archivev1.ArchivedMessage
	var cur *archive.Cursor
	for {
		got, err := svc.ReadChat(context.Background(), chatID, cur, page)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, got...)
		if len(got) < page {
			return out
		}
		last := got[len(got)-1]
		cur = &archive.Cursor{TsMs: last.TsMs, WaID: last.WaId}
	}
}

func fixture(n int, seed uint64, start time.Time, thumbs bool) []*archivev1.ArchivedMessage {
	return archivetest.Messages(archivetest.Options{Messages: n, Seed: seed, Group: true, Start: start, Thumbnails: thumbs})
}

func assertDescending(t *testing.T, msgs []*archivev1.ArchivedMessage) {
	t.Helper()
	for i := 1; i < len(msgs); i++ {
		a, b := msgs[i-1], msgs[i]
		if a.TsMs < b.TsMs || (a.TsMs == b.TsMs && a.WaId <= b.WaId) {
			t.Fatalf("not in descending (ts, wa_id) order at %d: (%d, %s) then (%d, %s)", i, a.TsMs, a.WaId, b.TsMs, b.WaId)
		}
	}
}

func ids(msgs []*archivev1.ArchivedMessage) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.WaId
	}
	return out
}

func TestSealAndReadAcrossStagingAndSegments(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	chat := e.newChat(t, 1, "1@g.us")
	old := time.Now().Add(-10 * 24 * time.Hour)

	sealed := fixture(300, 1, old, false)
	e.stage(t, chat, sealed, nil)
	res, err := e.svc.SealChatNow(ctx, chat)
	if err != nil {
		t.Fatal(err)
	}
	if res.Segments != 1 || res.Messages != 300 {
		t.Fatalf("seal result = %+v", res)
	}
	segs := e.segments(t, chat)
	if len(segs) != 1 || segs[0].MsgCount != 300 || segs[0].StoredBytes >= segs[0].RawBytes {
		t.Fatalf("segments = %+v", segs)
	}
	if want := fmt.Sprintf("%sarchive/1/%d/%d.wseg", e.prefix, chat, segs[0].ID); segs[0].S3Key != want {
		t.Errorf("key = %q, want %q", segs[0].S3Key, want)
	}
	if n := e.count(t, `SELECT count(*) FROM app.messages WHERE chat_id = $1 AND segment_id IS NOT NULL AND raw IS NULL`, chat); n != 300 {
		t.Errorf("%d sealed rows with raw = NULL, want 300", n)
	}
	if keys := e.archiveKeys(t); len(keys) != 1 || keys[0] != segs[0].S3Key {
		t.Errorf("objects = %v", keys)
	}

	// Newer staged rows, and older rows that arrive late (overlap the segment).
	newer := fixture(80, 2, time.Now().Add(-time.Hour), false)
	late := fixture(40, 3, old.Add(time.Hour), false)
	e.stage(t, chat, newer, nil)
	e.stage(t, chat, late, nil)

	all := readAll(t, e.svc, chat, 1000)
	if len(all) != 300+80+40 {
		t.Fatalf("read %d messages, want %d", len(all), 420)
	}
	assertDescending(t, all)

	// Paging gives the same list as one big read.
	for _, page := range []int{1, 7, 50, 199} {
		paged := readAll(t, e.svc, chat, page)
		if !slices.Equal(ids(paged), ids(all)) {
			t.Fatalf("page size %d: paged list differs from the full list", page)
		}
	}
	// The first page is the newest staged rows.
	top, err := e.svc.ReadChat(ctx, chat, nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(top), ids(all[:5])) {
		t.Error("first page differs")
	}

	// Seal the late rows: overlapping segments still read as one ordered list.
	if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT count(*) FROM app.messages WHERE chat_id = $1 AND segment_id IS NULL`, chat); n != 0 {
		t.Errorf("%d rows are still staged", n)
	}
	again := readAll(t, e.svc, chat, 33)
	if !slices.Equal(ids(again), ids(all)) {
		t.Error("the list changed after the second seal")
	}

	// A fresh service (empty cache and codec) reads the same data.
	other, err := archive.New(archive.Options{Pool: e.pool, Objects: e.store, KeyPrefix: e.prefix})
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, other, chat, 64); !slices.Equal(ids(got), ids(all)) {
		t.Error("a second service reads another list")
	}
}

func TestSealSplitsSegments(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	e := newEnv(t, nil)
	chat := e.newChat(t, 1, "1@g.us")
	e.stage(t, chat, fixture(10_500, 7, time.Now().Add(-30*24*time.Hour), false), nil)
	res, err := e.svc.SealChatNow(context.Background(), chat)
	if err != nil {
		t.Fatal(err)
	}
	if res.Segments != 3 || res.Messages != 10_500 {
		t.Fatalf("result = %+v", res)
	}
	var counts []int32
	for _, s := range e.segments(t, chat) {
		counts = append(counts, s.MsgCount)
		if s.RawBytes > archive.MaxSegmentRawBytes {
			t.Errorf("segment %d has %d raw bytes", s.ID, s.RawBytes)
		}
	}
	if !slices.Equal(counts, []int32{5000, 5000, 500}) {
		t.Errorf("segment sizes = %v", counts)
	}
	if got := readAll(t, e.svc, chat, 200); len(got) != 10_500 {
		t.Errorf("read %d messages", len(got))
	} else {
		assertDescending(t, got)
	}
}

func TestSealSplitsByBytes(t *testing.T) {
	e := newEnv(t, nil)
	chat := e.newChat(t, 1, "1@g.us")
	// 30 messages with 300 KB of text: 4 MiB fit about 14 of them.
	var msgs []*archivev1.ArchivedMessage
	start := time.Now().Add(-48 * time.Hour)
	for i := range 30 {
		msgs = append(msgs, &archivev1.ArchivedMessage{
			WaId: fmt.Sprintf("M%03d", i), TsMs: start.Add(time.Duration(i) * time.Second).UnixMilli(),
			Kind: archivev1.Kind_KIND_TEXT, Text: strings.Repeat(fmt.Sprintf("%d lorem ", i), 40_000)[:300_000],
		})
	}
	e.stage(t, chat, msgs, nil)
	if _, err := e.svc.SealChatNow(context.Background(), chat); err != nil {
		t.Fatal(err)
	}
	segs := e.segments(t, chat)
	if len(segs) < 2 {
		t.Fatalf("%d segments, want at least 2", len(segs))
	}
	total := 0
	for _, s := range segs {
		total += int(s.MsgCount)
		if s.RawBytes > archive.MaxSegmentRawBytes {
			t.Errorf("segment is too big: %d", s.RawBytes)
		}
	}
	if total != 30 {
		t.Errorf("%d messages sealed", total)
	}
}

func TestSealDuePolicy(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	fresh := e.newChat(t, 1, "fresh@g.us")
	stale := e.newChat(t, 1, "stale@g.us")
	e.stage(t, fresh, fixture(20, 1, time.Now().Add(-2*time.Hour), false), nil)
	e.stage(t, stale, fixture(20, 2, time.Now().Add(-26*time.Hour), false), nil)

	res, err := e.svc.SealDue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Segments != 1 || res.Messages != 20 {
		t.Fatalf("result = %+v", res)
	}
	if len(e.segments(t, fresh)) != 0 || len(e.segments(t, stale)) != 1 {
		t.Error("wrong chat was sealed")
	}
	// A fresh chat is sealed on request.
	if res, err := e.svc.SealChatNow(ctx, fresh); err != nil || res.Segments != 1 {
		t.Fatalf("SealChatNow = %+v, %v", res, err)
	}
}

func TestSealMediaWaitAndThumbnails(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	const account = 3
	chat := e.newChat(t, account, "m@g.us")

	msgs := fixture(400, 5, time.Now().Add(-3*24*time.Hour), true)
	// The three first messages with media get media rows in different states.
	states := []string{"stored", "pending", "unavailable"}
	mediaIDs := map[string]int64{}
	var byState = map[string]*archivev1.ArchivedMessage{}
	for _, m := range msgs {
		if m.MediaSha256 == "" || len(mediaIDs) >= len(states) || m.Kind != archivev1.Kind_KIND_IMAGE {
			continue
		}
		st := states[len(mediaIDs)]
		var sha []byte
		if _, err := fmt.Sscanf(m.MediaSha256, "%x", &sha); err != nil {
			t.Fatal(err)
		}
		mediaIDs[m.MediaSha256] = e.newMedia(t, account, sha, st)
		byState[st] = m
	}
	if len(byState) != 3 {
		t.Skip("fixture has too few images")
	}
	// An old message whose media is still pending: sealed after 7 days.
	oldPending := proto.Clone(byState["pending"]).(*archivev1.ArchivedMessage)
	oldPending.WaId = "OLDPENDING"
	oldPending.TsMs = time.Now().Add(-8 * 24 * time.Hour).UnixMilli()
	msgs = append(msgs, oldPending)
	e.stage(t, chat, msgs, mediaIDs)

	if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	staged := e.count(t, `SELECT count(*) FROM app.messages WHERE chat_id = $1 AND segment_id IS NULL`, chat)
	// Every message that links to a pending media row and is younger than 7 days stays.
	wantStaged := 0
	for _, m := range msgs {
		if mediaIDs[m.MediaSha256] != 0 && m.MediaSha256 == byState["pending"].MediaSha256 && m.WaId != "OLDPENDING" {
			wantStaged++
		}
	}
	if wantStaged == 0 || staged != wantStaged {
		t.Fatalf("%d staged rows after the seal, want %d", staged, wantStaged)
	}
	if n := e.count(t, `SELECT count(*) FROM app.messages WHERE chat_id = $1 AND wa_id = 'OLDPENDING' AND segment_id IS NOT NULL`, chat); n != 1 {
		t.Error("the old message with pending media was not sealed")
	}

	// Look into the sealed records.
	found := map[string]*archivev1.ArchivedMessage{}
	for _, m := range readAll(t, e.svc, chat, 100) {
		found[m.WaId] = m
	}
	thumb := func(m *archivev1.ArchivedMessage) int {
		var wmi waWeb.WebMessageInfo
		var e2e waE2E.Message
		msg := &e2e
		if len(m.WebMessageInfo) > 0 {
			if err := proto.Unmarshal(m.WebMessageInfo, &wmi); err != nil {
				t.Fatal(err)
			}
			msg = wmi.Message
		} else if err := proto.Unmarshal(m.E2EMessage, &e2e); err != nil {
			t.Fatal(err)
		}
		return len(msg.GetImageMessage().GetJPEGThumbnail())
	}
	if n := thumb(found[byState["stored"].WaId]); n != 0 {
		t.Errorf("stored media: thumbnail of %d bytes is still in the segment", n)
	}
	if n := thumb(found[byState["unavailable"].WaId]); n == 0 {
		t.Error("unavailable media: the thumbnail was removed, but there is no stored file")
	}
	if n := thumb(found["OLDPENDING"]); n == 0 {
		t.Error("pending media: the thumbnail was removed")
	}
	// Staged rows are also in the read result.
	for _, m := range msgs {
		if found[m.WaId] == nil {
			t.Fatalf("message %s is missing from the read result", m.WaId)
		}
	}
}

// recordingQueue is an Enqueuer that only remembers the tasks.
type recordingQueue struct {
	mu    sync.Mutex
	tasks []queue.EnqueueOptions
}

func (r *recordingQueue) Enqueue(_ context.Context, o queue.EnqueueOptions) (queue.Enqueued, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tasks = append(r.tasks, o)
	return queue.Enqueued{Created: true}, nil
}

func (r *recordingQueue) kinds() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, o := range r.tasks {
		out = append(out, o.Kind+"|"+o.DedupKey)
	}
	return out
}

func TestDictionaryTrainingAndRetraining(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	rq := &recordingQueue{}
	e := newEnv(t, func(o *archive.Options) { o.Queue = rq })
	ctx := context.Background()
	const account = 4
	chat := e.newChat(t, account, "d@g.us")
	old := time.Now().Add(-5 * 24 * time.Hour)
	train := func() uint32 {
		t.Helper()
		id, err := e.svc.TrainDictIfDue(ctx, account)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	// Below 2,000 messages: no dictionary and no training task.
	e.stage(t, chat, fixture(1500, 1, old, false), nil)
	if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	if id := train(); id != 0 {
		t.Fatalf("trained dictionary %d after 1500 messages", id)
	}
	if n := e.count(t, `SELECT count(*) FROM app.zstd_dicts`); n != 0 || len(rq.kinds()) != 0 {
		t.Fatalf("%d dictionaries, tasks %v after 1500 messages", n, rq.kinds())
	}
	if segs := e.segments(t, chat); len(segs) != 1 || segs[0].DictID != 0 {
		t.Fatalf("segments = %+v", segs)
	}

	// Cross 2,000 messages: sealing queues the training and does not train.
	e.stage(t, chat, fixture(1500, 2, old.Add(48*time.Hour), false), nil)
	if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT count(*) FROM app.zstd_dicts`); n != 0 {
		t.Fatalf("the seal trained a dictionary (%d)", n)
	}
	if want := []string{fmt.Sprintf("archive.train_dict|archive.train_dict:%d", account)}; !slices.Equal(rq.kinds(), want) {
		t.Fatalf("queued tasks = %v, want %v", rq.kinds(), want)
	}
	if segs := e.segments(t, chat); len(segs) != 2 || segs[1].DictID != 0 {
		t.Fatalf("the second segment waited for the dictionary: %+v", segs)
	}
	// The training task does the work.
	if train() == 0 {
		t.Fatal("no dictionary trained")
	}
	d, err := e.q.GetLatestZstdDict(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	if d.Size <= 0 || d.Size > archive.DictSize+1024 || d.MessageCount != 3000 || d.SampleCount < 100 {
		t.Errorf("dictionary = size %d, samples %d, messages %d", d.Size, d.SampleCount, d.MessageCount)
	}
	// The next seal uses it.
	e.stage(t, chat, fixture(500, 5, old.Add(60*time.Hour), false), nil)
	if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	segs := e.segments(t, chat)
	if len(segs) != 3 || segs[2].DictID != d.ID {
		t.Fatalf("third segment does not use dictionary %d: %+v", d.ID, segs)
	}

	// A new service reads all segments (two without, one with a dictionary).
	other, err := archive.New(archive.Options{Pool: e.pool, Objects: e.store, KeyPrefix: e.prefix})
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, other, chat, 500); len(got) != 3500 {
		t.Fatalf("read %d messages", len(got))
	}

	// No retraining below 10x the count at the last training.
	e.stage(t, chat, fixture(500, 3, old.Add(96*time.Hour), false), nil)
	if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	if id := train(); id != 0 {
		t.Errorf("retrained too early (dictionary %d)", id)
	}
	if n := e.count(t, `SELECT count(*) FROM app.zstd_dicts`); n != 1 {
		t.Errorf("%d dictionaries, want 1", n)
	}
	// Fake the last training at 300 messages: 4,000 is above 10x? No (3,000 needed): retrain.
	if _, err := e.pool.Exec(ctx, `UPDATE app.zstd_dicts SET message_count = 300`); err != nil {
		t.Fatal(err)
	}
	e.stage(t, chat, fixture(300, 4, old.Add(120*time.Hour), false), nil)
	if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
		t.Fatal(err)
	}
	if train() == 0 {
		t.Error("no retraining")
	}
	if n := e.count(t, `SELECT count(*) FROM app.zstd_dicts`); n != 2 {
		t.Errorf("%d dictionaries after the retraining, want 2 (old ones are kept)", n)
	}
	// Old and new segments still decode.
	if got := readAll(t, e.svc, chat, 500); len(got) != 4300 {
		t.Errorf("read %d messages, want 4300", len(got))
	}
}

func TestCompactMergesSmallSegmentsOfOneMonth(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	chat := e.newChat(t, 1, "c@g.us")
	otherChat := e.newChat(t, 1, "o@g.us")

	// Three small segments in January, one in February (each sealed on its own).
	jan := time.Date(2025, 1, 3, 10, 0, 0, 0, time.UTC)
	feb := time.Date(2025, 2, 3, 10, 0, 0, 0, time.UTC)
	for i, start := range []time.Time{jan, jan.Add(24 * time.Hour), jan.Add(5 * 24 * time.Hour), feb} {
		e.stage(t, chat, fixture(30, uint64(i+1), start, false), nil)
		if _, err := e.svc.SealChatNow(ctx, chat); err != nil {
			t.Fatal(err)
		}
	}
	e.stage(t, otherChat, fixture(30, 9, jan, false), nil)
	if _, err := e.svc.SealChatNow(ctx, otherChat); err != nil {
		t.Fatal(err)
	}
	before := readAll(t, e.svc, chat, 1000)
	if len(e.segments(t, chat)) != 4 {
		t.Fatalf("%d segments before", len(e.segments(t, chat)))
	}
	oldKeys := e.archiveKeys(t)

	res, err := e.svc.Compact(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged != 3 || res.Created != 1 {
		t.Fatalf("result = %+v", res)
	}
	segs := e.segments(t, chat)
	if len(segs) != 2 {
		t.Fatalf("%d segments after, want 2 (January merged, February kept)", len(segs))
	}
	if segs[0].MsgCount != 90 || segs[1].MsgCount != 30 {
		t.Errorf("segment sizes = %d, %d", segs[0].MsgCount, segs[1].MsgCount)
	}
	// One object per segment row in the bucket: old objects are gone.
	keys := e.archiveKeys(t)
	if len(keys) != 3 { // 2 of this chat + 1 of the other chat
		t.Errorf("%d objects after compaction: %v (before %v)", len(keys), keys, oldKeys)
	}
	if n := e.count(t, `SELECT count(*) FROM app.messages WHERE chat_id = $1 AND segment_id = $2`, chat, segs[0].ID); n != 90 {
		t.Errorf("%d messages point to the merged segment", n)
	}
	after := readAll(t, e.svc, chat, 1000)
	if !slices.Equal(ids(before), ids(after)) {
		t.Error("the message list changed by the compaction")
	}
	assertDescending(t, after)
	// A second run has nothing to do for January (one segment), February (one).
	if res, err := e.svc.Compact(ctx); err != nil || res.Created != 0 {
		t.Errorf("second run = %+v, %v", res, err)
	}
}

func TestCrashAfterUploadLeavesOrphanThatSweepRemoves(t *testing.T) {
	crash := errors.New("simulated crash")
	e := newEnv(t, func(o *archive.Options) { o.Now = func() time.Time { return time.Now() } })
	svc := e.svc
	chat := e.newChat(t, 1, "x@g.us")
	msgs := fixture(100, 1, time.Now().Add(-3*24*time.Hour), false)
	e.stage(t, chat, msgs, nil)

	archive.SetAfterUpload(svc, func() error { return crash })
	if _, err := svc.SealChatNow(context.Background(), chat); !errors.Is(err, crash) {
		t.Fatalf("error = %v, want the simulated crash", err)
	}
	archive.SetAfterUpload(svc, nil)

	// The object is in S3, but no row points to it, and all rows are still staged.
	if keys := e.archiveKeys(t); len(keys) != 1 {
		t.Fatalf("%d objects, want 1 orphan", len(keys))
	}
	if n := len(e.segments(t, chat)); n != 0 {
		t.Fatalf("%d segment rows", n)
	}
	if n := e.count(t, `SELECT count(*) FROM app.messages WHERE chat_id = $1 AND segment_id IS NULL AND raw IS NOT NULL`, chat); n != 100 {
		t.Fatalf("%d staged rows, want 100", n)
	}
	// The chat reads fine.
	if got := readAll(t, svc, chat, 1000); len(got) != 100 {
		t.Fatalf("read %d messages", len(got))
	}
	// A young orphan is kept (a seal can still be running).
	if res, err := svc.SweepOrphans(context.Background()); err != nil || res.Deleted != 0 {
		t.Fatalf("early sweep = %+v, %v", res, err)
	}

	// Later (the clock is 2 hours ahead) the sweep removes it.
	late, err := archive.New(archive.Options{
		Pool: e.pool, Objects: e.store, KeyPrefix: e.prefix, Now: func() time.Time { return time.Now().Add(2 * time.Hour) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := late.SweepOrphans(context.Background()); err != nil || res.Deleted != 1 {
		t.Fatalf("sweep = %+v, %v", res, err)
	}
	if keys := e.archiveKeys(t); len(keys) != 0 {
		t.Errorf("objects left: %v", keys)
	}

	// Sealing works after the crash, and the sweep keeps objects that have rows.
	if _, err := svc.SealChatNow(context.Background(), chat); err != nil {
		t.Fatal(err)
	}
	if res, err := late.SweepOrphans(context.Background()); err != nil || res.Deleted != 0 || res.Checked != 1 {
		t.Fatalf("sweep after the seal = %+v, %v", res, err)
	}
	if got := readAll(t, svc, chat, 1000); len(got) != 100 {
		t.Fatalf("read %d messages after the seal", len(got))
	}
}

func TestDeleteChatSegmentsAndAccount(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	chatA := e.newChat(t, 1, "a@g.us")
	chatB := e.newChat(t, 1, "b@g.us")
	chatC := e.newChat(t, 2, "c@g.us")
	old := time.Now().Add(-3 * 24 * time.Hour)
	for i, c := range []int64{chatA, chatB, chatC} {
		e.stage(t, c, fixture(50, uint64(i+1), old, false), nil)
		if _, err := e.svc.SealChatNow(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	e.stage(t, chatA, fixture(10, 8, time.Now().Add(-time.Hour), false), nil) // staged
	if len(e.archiveKeys(t)) != 3 {
		t.Fatal("want 3 objects")
	}

	if err := e.svc.DeleteChatSegments(ctx, chatA); err != nil {
		t.Fatal(err)
	}
	if len(e.segments(t, chatA)) != 0 || len(e.archiveKeys(t)) != 2 {
		t.Error("chat segments were not deleted")
	}
	if got := readAll(t, e.svc, chatA, 100); len(got) != 10 {
		t.Errorf("staged rows after the delete: %d, want 10", len(got))
	}

	// Account hook: without delete_data nothing happens.
	if err := e.svc.OnAccountDelete(ctx, 1, false); err != nil || len(e.archiveKeys(t)) != 2 {
		t.Fatalf("hook without delete_data changed data: %v", err)
	}
	if err := e.svc.OnAccountDelete(ctx, 1, true); err != nil {
		t.Fatal(err)
	}
	keys := e.archiveKeys(t)
	if len(keys) != 1 || !strings.Contains(keys[0], fmt.Sprintf("/archive/2/%d/", chatC)) {
		t.Errorf("objects after the account delete: %v", keys)
	}
	if len(e.segments(t, chatB)) != 0 || len(e.segments(t, chatC)) != 1 {
		t.Error("wrong segments deleted")
	}
	if got := readAll(t, e.svc, chatC, 100); len(got) != 50 {
		t.Errorf("other account lost messages: %d", len(got))
	}
}

func TestEmptyAndMissing(t *testing.T) {
	e := newEnv(t, nil)
	chat := e.newChat(t, 1, "e@g.us")
	got, err := e.svc.ReadChat(context.Background(), chat, nil, 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty chat: %v, %v", got, err)
	}
	if res, err := e.svc.SealChatNow(context.Background(), chat); err != nil || res.Segments != 0 {
		t.Fatalf("seal of an empty chat: %+v, %v", res, err)
	}
	// A segment object that vanished is an error, not an empty page.
	e.stage(t, chat, fixture(10, 1, time.Now().Add(-48*time.Hour), false), nil)
	if _, err := e.svc.SealChatNow(context.Background(), chat); err != nil {
		t.Fatal(err)
	}
	seg := e.segments(t, chat)[0]
	if err := e.store.Delete(context.Background(), seg.S3Key); err != nil {
		t.Fatal(err)
	}
	other, _ := archive.New(archive.Options{Pool: e.pool, Objects: e.store, KeyPrefix: e.prefix})
	if _, err := other.ReadChat(context.Background(), chat, nil, 10); err == nil {
		t.Error("reading a chat with a missing object did not fail")
	}
}
