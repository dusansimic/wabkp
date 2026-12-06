package jobs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
)

var peerA = types.NewJID("555", types.DefaultUserServer)

func TestSnapshotJobFlowAndKindFilter(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	// A chat with text, a photo, a video and a sticker. Stickers are off by default.
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), complete,
		text(peerA, "T1", base),
		image(peerA, "I1", base.Add(time.Minute), 1),
		video(peerA, "V1", base.Add(2*time.Minute), 2),
		sticker(peerA, "S1", base.Add(3*time.Minute), 3),
	)))
	chat := e.chat(peerA.String())

	jobs, err := e.jobs.CreateJobs(ctx, []int64{chat.ID}, cfg(ModeSnapshot))
	if err != nil {
		t.Fatal(err)
	}
	e.waitState(jobs[0].ID, StateDone)

	if got := e.mediaState(chat.ID); got["stored"] != 2 || got["skipped"] != 1 || len(got) != 2 {
		t.Errorf("media states = %v, want 2 stored and 1 skipped", got)
	}
	if n := int(e.downloads.Load()); n != 2 {
		t.Errorf("%d downloads, want 2 (the sticker kind is unchecked)", n)
	}
	if slices.Contains(e.downloaded, "/stk/S1") {
		t.Error("sticker was downloaded")
	}
	// Everything is sealed: no staged rows, one segment.
	if n := e.count(`SELECT count(*) FROM app.messages WHERE chat_id=$1 AND segment_id IS NULL`, chat.ID); n != 0 {
		t.Errorf("%d staged rows left", n)
	}
	if n := e.count(`SELECT count(*) FROM app.segments WHERE chat_id=$1`, chat.ID); n != 1 {
		t.Errorf("%d segments", n)
	}
	if j := e.job(jobs[0].ID); j.LastRunAt.Valid == false || j.StateDetail != "" {
		t.Errorf("job = %+v", j)
	}

	// Checking the sticker kind later downloads the sticker.
	c := cfg(ModeSnapshot)
	c.Kinds |= BitStickers
	if _, err := e.jobs.UpdateJob(ctx, jobs[0].ID, c); err != nil {
		t.Fatal(err)
	}
	e.waitFor("sticker download", 10*time.Second, func() bool { return e.mediaState(chat.ID)["stored"] == 3 })

	prog, err := e.jobs.Progress(ctx, []int64{chat.ID})
	if err != nil {
		t.Fatal(err)
	}
	p := prog[chat.ID]
	if p.SealedMessages != 4 || p.Media.Stored != 3 || p.MediaBytes == 0 || p.MediaByKind[2].Stored != 1 || p.MediaByKind[8].Stored != 1 {
		t.Errorf("progress = %+v", p)
	}
}

func TestMediaS3ObjectsAreKeyedByAccountAndHash(t *testing.T) {
	e := newEnv(t, envOptions{})
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), complete,
		image(peerA, "I1", base, 7), image(peerA, "I2", base.Add(time.Minute), 7))))
	chat := e.chat(peerA.String())
	jobs, err := e.jobs.CreateJobs(e.ctx(), []int64{chat.ID}, cfg(ModeSnapshot))
	if err != nil {
		t.Fatal(err)
	}
	e.waitState(jobs[0].ID, StateDone)
	// The same file in two messages is one row, one download, one object.
	if n := e.downloads.Load(); n != 1 {
		t.Errorf("%d downloads, want 1", n)
	}
	keys := storagetest.Keys(t, e.store, e.prefix+"media/")
	if len(keys) != 1 || !strings.HasPrefix(keys[0], e.prefix+"media/") || !strings.Contains(keys[0], "/07/0707") {
		t.Errorf("media keys = %v", keys)
	}
}

func TestContinuousJobGoesLiveAndCapturesLiveMessages(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	peerB := types.NewJID("556", types.DefaultUserServer)
	peerC := types.NewJID("557", types.DefaultUserServer)
	peerD := types.NewJID("558", types.DefaultUserServer)
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP,
		conv(peerA.String(), complete, text(peerA, "A1", base)),
		conv(peerB.String(), complete, text(peerB, "B1", base)),
		conv(peerC.String(), complete, text(peerC, "C1", base)),
		conv(peerD.String(), complete, text(peerD, "D1", base)),
	))
	a, b, c := e.chat(peerA.String()), e.chat(peerB.String()), e.chat(peerC.String())

	// A: continuous. B: snapshot. C: continuous but paused. D: no job.
	jobA, err := e.jobs.CreateJobs(ctx, []int64{a.ID}, cfg(ModeContinuous))
	if err != nil {
		t.Fatal(err)
	}
	jobB, _ := e.jobs.CreateJobs(ctx, []int64{b.ID}, cfg(ModeSnapshot))
	jobC, _ := e.jobs.CreateJobs(ctx, []int64{c.ID}, cfg(ModeContinuous))
	e.waitState(jobA[0].ID, StateLive)
	e.waitState(jobB[0].ID, StateDone)
	e.waitState(jobC[0].ID, StateLive)
	if _, err := e.jobs.Pause(ctx, jobC[0].ID); err != nil {
		t.Fatal(err)
	}

	photo := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype: proto.String("image/jpeg"), FileSHA256: []byte{9, 9}, FileEncSHA256: []byte{9, 1}, MediaKey: []byte{9, 2},
		FileLength: proto.Uint64(50), DirectPath: proto.String("/live/photo"),
	}}
	for _, p := range []types.JID{peerA, peerB, peerC, peerD} {
		if err := e.ingest.HandleMessage(ctx, e.acct.ID, liveEvent(p, p, "L-"+p.User, base.Add(time.Hour), photo)); err != nil {
			t.Fatal(err)
		}
		if err := e.ingest.HandleMessage(ctx, e.acct.ID, liveEvent(p, p, "LT-"+p.User, base.Add(time.Hour), &waE2E.Message{Conversation: proto.String("hello")})); err != nil {
			t.Fatal(err)
		}
	}
	rows := func(id int64) int {
		return e.count(`SELECT count(*) FROM app.messages WHERE chat_id=$1 AND wa_id LIKE 'L%'`, id)
	}
	if rows(a.ID) != 2 {
		t.Errorf("continuous job stored %d live messages, want 2", rows(a.ID))
	}
	for name, id := range map[string]int64{"snapshot": b.ID, "paused": c.ID, "no job": e.chat(peerD.String()).ID} {
		if n := rows(id); n != 0 {
			t.Errorf("%s chat stored %d live messages, want 0", name, n)
		}
	}
	// The photo of the live message is queued at once and downloaded.
	e.waitFor("live photo download", 10*time.Second, func() bool { return e.mediaState(a.ID)["stored"] == 1 })
	if !slices.Contains(e.downloaded, "/live/photo") {
		t.Errorf("downloads = %v", e.downloaded)
	}
	// The chat catalog still follows all chats.
	if got := e.chat(peerD.String()).LastMsgAt.Time; !got.Equal(base.Add(time.Hour)) {
		t.Errorf("last_msg_at of the chat without job = %v", got)
	}

	// The same live message again (redelivery) adds nothing.
	_ = e.ingest.HandleMessage(ctx, e.acct.ID, liveEvent(peerA, peerA, "L-"+peerA.User, base.Add(time.Hour), photo))
	if rows(a.ID) != 2 {
		t.Errorf("redelivery added rows: %d", rows(a.ID))
	}
}

func TestLiveCaptureReturnsErrorOnDatabaseFailure(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), complete, text(peerA, "A1", base))))
	chat := e.chat(peerA.String())
	jobs, _ := e.jobs.CreateJobs(ctx, []int64{chat.ID}, cfg(ModeContinuous))
	e.waitState(jobs[0].ID, StateLive)

	if _, err := e.pool.Exec(ctx, `ALTER TABLE app.messages RENAME TO messages_gone`); err != nil {
		t.Fatal(err)
	}
	err := e.ingest.HandleMessage(ctx, e.acct.ID, liveEvent(peerA, peerA, "L1", base.Add(time.Hour), &waE2E.Message{Conversation: proto.String("x")}))
	if err == nil {
		t.Fatal("a database failure must make the handler return an error (no ack)")
	}
}

func TestCreateJobsRejectsChatsThatHaveAJob(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	peerB := types.NewJID("556", types.DefaultUserServer)
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP,
		conv(peerA.String(), complete, text(peerA, "A1", base)), conv(peerB.String(), complete, text(peerB, "B1", base))))
	a, b := e.chat(peerA.String()), e.chat(peerB.String())
	if _, err := e.jobs.CreateJobs(ctx, []int64{a.ID}, cfg(ModeSnapshot)); err != nil {
		t.Fatal(err)
	}
	_, err := e.jobs.CreateJobs(ctx, []int64{a.ID, b.ID}, cfg(ModeContinuous))
	var has *AlreadyHasJobError
	if !errors.As(err, &has) || len(has.ChatIDs) != 1 || has.ChatIDs[0] != a.ID {
		t.Fatalf("err = %v", err)
	}
	// Nothing was created for the other chat.
	if _, err := e.q.GetBackupJobByChat(ctx, b.ID); err == nil {
		t.Error("a job was created for the second chat")
	}
	if _, err := e.jobs.CreateJobs(ctx, []int64{b.ID}, Config{Mode: "weekly"}); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("bad mode: %v", err)
	}
}

func TestDeepHistoryAsksUntilEmptyAnswer(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), endMore,
		text(peerA, "N1", base.Add(10*time.Hour)), text(peerA, "N2", base.Add(11*time.Hour)))))
	chat := e.chat(peerA.String())

	answers := 0
	e.client.PeerFn = func(context.Context, *waE2E.Message) error {
		answers++
		n := answers
		go func() {
			time.Sleep(5 * time.Millisecond)
			if n == 1 {
				// Three older messages. The phone says that more remain.
				e.deliverHistory(historySync(waHistorySync.HistorySync_ON_DEMAND, conv(peerA.String(), endMore,
					text(peerA, "O1", base), text(peerA, "O2", base.Add(time.Hour)), text(peerA, "O3", base.Add(2*time.Hour)))))
				return
			}
			e.deliverHistory(historySync(waHistorySync.HistorySync_ON_DEMAND, conv(peerA.String(), endMore)))
		}()
		return nil
	}

	c := cfg(ModeSnapshot)
	c.FetchOlder = true
	jobs, err := e.jobs.CreateJobs(ctx, []int64{chat.ID}, c)
	if err != nil {
		t.Fatal(err)
	}
	e.waitState(jobs[0].ID, StateDone)

	if e.client.PeerMessagesSent() != 2 {
		t.Errorf("%d history requests, want 2 (stop at the empty answer)", e.client.PeerMessagesSent())
	}
	reqs := e.client.HistoryRequests()
	if len(reqs) != 2 || reqs[0].ID != "N1" || reqs[1].ID != "O1" {
		t.Errorf("anchors = %+v, want N1 then O1", reqs)
	}
	if n := e.count(`SELECT count(*) FROM app.messages WHERE chat_id=$1`, chat.ID); n != 5 {
		t.Errorf("%d messages, want 5", n)
	}
	// The chat catalog follows the answer.
	if got := e.chat(peerA.String()); !got.HistoryEndType.Valid {
		t.Error("no history end type")
	}
}

func TestDeepHistoryStopsAfterThreeTimeouts(t *testing.T) {
	e := newEnv(t, envOptions{historyTimeout: 40 * time.Millisecond})
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), endMore, text(peerA, "N1", base))))
	chat := e.chat(peerA.String())
	c := cfg(ModeSnapshot)
	c.FetchOlder = true
	jobs, err := e.jobs.CreateJobs(e.ctx(), []int64{chat.ID}, c)
	if err != nil {
		t.Fatal(err)
	}
	e.waitState(jobs[0].ID, StateDone)
	if n := e.client.PeerMessagesSent(); n != 3 {
		t.Errorf("%d requests, want 3", n)
	}
	if got := e.job(jobs[0].ID); got.StateDetail != "" {
		t.Errorf("detail %q", got.StateDetail)
	}
}

func TestDeepHistorySkippedWhenPhoneHasNoMore(t *testing.T) {
	e := newEnv(t, envOptions{})
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), complete, text(peerA, "N1", base))))
	chat := e.chat(peerA.String())
	c := cfg(ModeSnapshot)
	c.FetchOlder = true
	jobs, _ := e.jobs.CreateJobs(e.ctx(), []int64{chat.ID}, c)
	e.waitState(jobs[0].ID, StateDone)
	if e.client.PeerMessagesSent() != 0 {
		t.Error("asked the phone although it has no more messages")
	}
}

func TestDeepHistoryWaitsWhileAccountIsBanned(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), endMore, text(peerA, "N1", base))))
	chat := e.chat(peerA.String())
	until := time.Now().Add(time.Hour)
	if _, err := e.pool.Exec(ctx, `UPDATE app.wa_accounts SET status='banned', banned_until=$2 WHERE id=$1`, e.acct.ID, until); err != nil {
		t.Fatal(err)
	}
	c := cfg(ModeSnapshot)
	c.FetchOlder = true
	jobs, _ := e.jobs.CreateJobs(ctx, []int64{chat.ID}, c)
	id := jobs[0].ID
	e.waitFor("job waits for the ban", 10*time.Second, func() bool {
		j := e.job(id)
		return j.State == StateDeepHistory && strings.Contains(j.StateDetail, "banned")
	})
	if e.client.PeerMessagesSent() != 0 {
		t.Error("history request sent while banned")
	}
	// Lift the ban. The postponed task runs again (after the wait time), so run the step by hand.
	if _, err := e.pool.Exec(ctx, `UPDATE app.wa_accounts SET status='connected', banned_until=NULL WHERE id=$1`, e.acct.ID); err != nil {
		t.Fatal(err)
	}
	e.client.PeerFn = func(context.Context, *waE2E.Message) error {
		go e.deliverHistory(historySync(waHistorySync.HistorySync_ON_DEMAND, conv(peerA.String(), endMore)))
		return nil
	}
	if err := e.jobs.Deep(ctx, id); err != nil {
		t.Fatal(err)
	}
	e.waitState(id, StateDone)
	if e.client.PeerMessagesSent() != 1 {
		t.Errorf("%d requests", e.client.PeerMessagesSent())
	}
}

func TestPauseAndResume(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), complete, text(peerA, "A1", base))))
	chat := e.chat(peerA.String())
	// Create the job paused: nothing moves.
	jobs, err := e.jobs.CreateJobs(ctx, []int64{chat.ID}, cfg(ModeSnapshot))
	if err != nil {
		t.Fatal(err)
	}
	id := jobs[0].ID
	if _, err := e.jobs.Pause(ctx, id); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	st := e.job(id).State
	if st == StateDone && e.job(id).Paused {
		// The job was faster than the pause. Nothing to prove then.
		t.Skip("job finished before the pause")
	}
	if _, err := e.jobs.Resume(ctx, id); err != nil {
		t.Fatal(err)
	}
	e.waitState(id, StateDone)
	if e.job(id).Paused {
		t.Error("still paused")
	}
}

func TestRunSnapshotAgainTakesNewInboxData(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), complete, text(peerA, "A1", base))))
	chat := e.chat(peerA.String())
	jobs, _ := e.jobs.CreateJobs(ctx, []int64{chat.ID}, cfg(ModeSnapshot))
	id := jobs[0].ID
	e.waitState(id, StateDone)

	// Not allowed while running or for continuous jobs.
	if _, err := e.jobs.RunSnapshotAgain(ctx, id+1000); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("unknown job: %v", err)
	}
	// A new chunk arrives. The chat has no staging now (the job is done), the
	// run again imports it from the inbox. Messages that are stored stay one row.
	e.deliverHistory(historySync(waHistorySync.HistorySync_RECENT, conv(peerA.String(), complete,
		text(peerA, "A1", base), text(peerA, "A2", base.Add(time.Hour)))))
	if _, err := e.jobs.RunSnapshotAgain(ctx, id); err != nil {
		t.Fatal(err)
	}
	e.waitFor("second import", 20*time.Second, func() bool {
		return e.job(id).State == StateDone && e.count(`SELECT count(*) FROM app.messages WHERE chat_id=$1`, chat.ID) == 2
	})
	if n := e.count(`SELECT count(*) FROM app.messages WHERE chat_id=$1 AND segment_id IS NULL`, chat.ID); n != 0 {
		t.Errorf("%d staged rows left", n)
	}

	// A continuous job cannot run again.
	other := types.NewJID("557", types.DefaultUserServer)
	e.deliverHistory(historySync(waHistorySync.HistorySync_RECENT, conv(other.String(), complete, text(other, "X1", base))))
	cj, _ := e.jobs.CreateJobs(ctx, []int64{e.chat(other.String()).ID}, cfg(ModeContinuous))
	e.waitState(cj[0].ID, StateLive)
	if _, err := e.jobs.RunSnapshotAgain(ctx, cj[0].ID); !errors.Is(err, ErrWrongState) {
		t.Errorf("continuous job: %v", err)
	}
}

func TestRetryFailedMedia(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), complete, image(peerA, "I1", base, 1))))
	chat := e.chat(peerA.String())
	jobs, _ := e.jobs.CreateJobs(ctx, []int64{chat.ID}, cfg(ModeSnapshot))
	id := jobs[0].ID
	e.waitState(id, StateDone)
	if _, err := e.pool.Exec(ctx, `UPDATE app.media SET state='failed', attempts=8, last_error='x', s3_key='' WHERE account_id=$1`, e.acct.ID); err != nil {
		t.Fatal(err)
	}
	n, err := e.jobs.RetryFailedMedia(ctx, id)
	if err != nil || n != 1 {
		t.Fatalf("retry: %d %v", n, err)
	}
	e.waitFor("download after retry", 10*time.Second, func() bool { return e.mediaState(chat.ID)["stored"] == 1 })
}

func TestDeleteJobWithDataKeepsMediaOfOtherChats(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	peerB := types.NewJID("556", types.DefaultUserServer)
	// Photo 1 is in both chats. Photo 2 only in chat A.
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP,
		conv(peerA.String(), complete, text(peerA, "A1", base), image(peerA, "AI1", base.Add(time.Minute), 1), image(peerA, "AI2", base.Add(2*time.Minute), 2)),
		conv(peerB.String(), complete, text(peerB, "B1", base), image(peerB, "BI1", base.Add(time.Minute), 1)),
	))
	a, b := e.chat(peerA.String()), e.chat(peerB.String())
	jobs, err := e.jobs.CreateJobs(ctx, []int64{a.ID, b.ID}, cfg(ModeSnapshot))
	if err != nil {
		t.Fatal(err)
	}
	e.waitState(jobs[0].ID, StateDone)
	e.waitState(jobs[1].ID, StateDone)
	if n := e.count(`SELECT count(*) FROM app.media`); n != 2 {
		t.Fatalf("%d media rows", n)
	}
	keysBefore := storagetest.Keys(t, e.store, e.prefix)
	segKeys := e.segmentKeys(a.ID)
	if len(segKeys) != 1 {
		t.Fatalf("segment keys = %v", segKeys)
	}

	// Keep data: only the job goes.
	// (Done on chat B later, here chat A is deleted with data.)
	if err := e.jobs.DeleteJob(ctx, jobs[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM app.messages WHERE chat_id=$1`, a.ID); n != 0 {
		t.Errorf("%d messages of the deleted chat left", n)
	}
	if n := e.count(`SELECT count(*) FROM app.segments WHERE chat_id=$1`, a.ID); n != 0 {
		t.Errorf("%d segments left", n)
	}
	if _, err := e.q.GetBackupJobByChat(ctx, a.ID); err == nil {
		t.Error("job row left")
	}
	keysAfter := storagetest.Keys(t, e.store, e.prefix)
	if slices.Contains(keysAfter, segKeys[0]) {
		t.Error("segment object was not deleted")
	}
	if len(keysAfter) != len(keysBefore)-2 { // the segment and the photo only chat A has
		t.Errorf("objects %d -> %d, want 2 fewer", len(keysBefore), len(keysAfter))
	}
	// Photo 1 stays: chat B uses it. Photo 2 is gone.
	if n := e.count(`SELECT count(*) FROM app.media WHERE state='stored'`); n != 1 {
		t.Errorf("%d media rows left, want 1", n)
	}
	var key string
	if err := e.pool.QueryRow(ctx, `SELECT s3_key FROM app.media`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(keysAfter, key) {
		t.Error("the shared media object was deleted")
	}
	// Chat B is untouched.
	if n := e.count(`SELECT count(*) FROM app.messages WHERE chat_id=$1`, b.ID); n != 2 {
		t.Errorf("chat B has %d messages", n)
	}

	// Delete chat B without data: messages and segments stay.
	if err := e.jobs.DeleteJob(ctx, jobs[1].ID, false); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM app.messages WHERE chat_id=$1`, b.ID); n != 2 {
		t.Errorf("keep data removed messages: %d", n)
	}
	if err := e.jobs.DeleteJob(ctx, jobs[1].ID, false); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("second delete: %v", err)
	}
}

func (e *env) segmentKeys(chatID int64) []string {
	e.t.Helper()
	keys, err := e.q.ListSegmentKeysByChat(e.ctx(), chatID)
	if err != nil {
		e.t.Fatal(err)
	}
	return keys
}

func TestUpdateJobModeAndRange(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), complete,
		text(peerA, "A1", base), text(peerA, "A2", base.Add(48*time.Hour)))))
	chat := e.chat(peerA.String())
	// A date range keeps the first message only.
	to := base.Add(time.Hour)
	c := cfg(ModeSnapshot)
	c.To = &to
	jobs, _ := e.jobs.CreateJobs(ctx, []int64{chat.ID}, c)
	id := jobs[0].ID
	e.waitState(id, StateDone)
	if n := e.count(`SELECT count(*) FROM app.messages WHERE chat_id=$1`, chat.ID); n != 1 {
		t.Fatalf("%d messages, want 1 in the range", n)
	}
	// Widening the range imports again. Switching to continuous ends in live.
	c = cfg(ModeContinuous)
	if _, err := e.jobs.UpdateJob(ctx, id, c); err != nil {
		t.Fatal(err)
	}
	e.waitFor("live after update", 20*time.Second, func() bool {
		return e.job(id).State == StateLive && e.count(`SELECT count(*) FROM app.messages WHERE chat_id=$1`, chat.ID) == 2
	})
	if _, err := e.jobs.UpdateJob(ctx, id, Config{Mode: ModeContinuous, Kinds: DefaultKinds, From: &base, To: &base}); err != nil {
		// from == to is allowed (a one-moment range).
		t.Fatal(err)
	}
	later, earlier := base.Add(time.Hour), base
	if _, err := e.jobs.UpdateJob(ctx, id, Config{Mode: ModeContinuous, From: &later, To: &earlier}); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("reversed range: %v", err)
	}
}

func TestAvatarsAreStoredWhenChosen(t *testing.T) {
	e := newEnv(t, envOptions{})
	ctx := e.ctx()
	e.deliverHistory(historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, conv(peerA.String(), complete, text(peerA, "A1", base))))
	chat := e.chat(peerA.String())
	srv := newPictureServer(t)
	e.client.PictureFn = func(jid types.JID) (*types.ProfilePictureInfo, error) {
		return &types.ProfilePictureInfo{URL: srv.URL, ID: "PIC1"}, nil
	}
	c := cfg(ModeSnapshot)
	c.IncludeAvatars = true
	jobs, _ := e.jobs.CreateJobs(ctx, []int64{chat.ID}, c)
	e.waitState(jobs[0].ID, StateDone)
	e.waitFor("avatar", 10*time.Second, func() bool { return e.count(`SELECT count(*) FROM app.avatars`) == 1 })
	key := e.media.AvatarKey(e.acct.ID, peerA.String(), "PIC1")
	if !slices.Contains(storagetest.Keys(t, e.store, e.prefix+"avatars/"), key) {
		t.Errorf("avatar object %q missing", key)
	}
}
