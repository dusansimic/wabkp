package api_test

import (
	"context"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
)

func snapshotConfig() *wabkpv1.JobConfig {
	return &wabkpv1.JobConfig{
		Mode:  wabkpv1.JobMode_JOB_MODE_SNAPSHOT,
		Kinds: []wabkpv1.ContentKind{wabkpv1.ContentKind_CONTENT_KIND_PHOTOS},
	}
}

func TestUpdateJobOverAPI(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	chat := e.addChat(t, "1@s.whatsapp.net", "Ann")
	res, err := e.client.CreateJobs(ctx, &wabkpv1.CreateJobsRequest{ChatIds: []int64{chat}, Config: snapshotConfig()})
	if err != nil {
		t.Fatal(err)
	}
	id := res.Jobs[0].Id

	// Bad input and unknown jobs are told apart.
	if _, err := e.client.UpdateJob(ctx, &wabkpv1.UpdateJobRequest{Id: id, Config: &wabkpv1.JobConfig{}}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("no mode: %v", err)
	}
	from := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(-24 * time.Hour)
	bad := snapshotConfig()
	bad.From, bad.To = timestamppb.New(from), timestamppb.New(to)
	if _, err := e.client.UpdateJob(ctx, &wabkpv1.UpdateJobRequest{Id: id, Config: bad}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("to before from: %v", err)
	}
	if _, err := e.client.UpdateJob(ctx, &wabkpv1.UpdateJobRequest{Id: 98765, Config: snapshotConfig()}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("unknown job: %v", err)
	}

	// A good update is stored, and the text kind stays on.
	cfg := &wabkpv1.JobConfig{
		Mode:  wabkpv1.JobMode_JOB_MODE_CONTINUOUS,
		Kinds: []wabkpv1.ContentKind{wabkpv1.ContentKind_CONTENT_KIND_DOCUMENTS},
		From:  timestamppb.New(from),
	}
	up, err := e.client.UpdateJob(ctx, &wabkpv1.UpdateJobRequest{Id: id, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	got := up.Job.Config
	if got.Mode != wabkpv1.JobMode_JOB_MODE_CONTINUOUS || !got.From.AsTime().Equal(from) || got.To != nil {
		t.Errorf("config = %v", got)
	}
	has := map[wabkpv1.ContentKind]bool{}
	for _, k := range got.Kinds {
		has[k] = true
	}
	if !has[wabkpv1.ContentKind_CONTENT_KIND_TEXT] || !has[wabkpv1.ContentKind_CONTENT_KIND_DOCUMENTS] || has[wabkpv1.ContentKind_CONTENT_KIND_PHOTOS] {
		t.Errorf("kinds = %v", got.Kinds)
	}
}

func TestSnapshotRunAgainAndRetryMediaOverAPI(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	chat := e.addChat(t, "1@s.whatsapp.net", "Ann")
	res, err := e.client.CreateJobs(ctx, &wabkpv1.CreateJobsRequest{ChatIds: []int64{chat}, Config: snapshotConfig()})
	if err != nil {
		t.Fatal(err)
	}
	id := res.Jobs[0].Id

	setState := func(state string) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `UPDATE app.backup_jobs SET state = $2 WHERE id = $1`, id, state); err != nil {
			t.Fatal(err)
		}
	}

	// Run again needs a finished snapshot.
	for _, state := range []string{"created", "importing", "deep_history", "media", "live"} {
		setState(state)
		if _, err := e.client.RunSnapshotAgain(ctx, &wabkpv1.RunSnapshotAgainRequest{Id: id}); connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Errorf("run again in state %s: %v", state, err)
		}
	}
	setState("done")
	again, err := e.client.RunSnapshotAgain(ctx, &wabkpv1.RunSnapshotAgainRequest{Id: id})
	if err != nil {
		t.Fatal(err)
	}
	if again.Job.State != wabkpv1.JobState_JOB_STATE_IMPORTING {
		t.Errorf("state after run again = %v", again.Job.State)
	}
	if _, err := e.client.RunSnapshotAgain(ctx, &wabkpv1.RunSnapshotAgainRequest{Id: 98765}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("unknown job: %v", err)
	}

	// A continuous job cannot run again.
	chat2 := e.addChat(t, "2@s.whatsapp.net", "Bob")
	res2, err := e.client.CreateJobs(ctx, &wabkpv1.CreateJobsRequest{ChatIds: []int64{chat2}, Config: &wabkpv1.JobConfig{Mode: wabkpv1.JobMode_JOB_MODE_CONTINUOUS}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE app.backup_jobs SET state = 'done' WHERE id = $1`, res2.Jobs[0].Id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.client.RunSnapshotAgain(ctx, &wabkpv1.RunSnapshotAgainRequest{Id: res2.Jobs[0].Id}); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("run again of a continuous job: %v", err)
	}

	// Progress counts the media states of the chat through its messages.
	insertMedia := func(sha, state string) {
		t.Helper()
		var mid int64
		if err := e.pool.QueryRow(ctx, `INSERT INTO app.media (account_id, file_sha256, kind, state, source_chat_id, file_length)
			VALUES (1, $1, 2, $2, $3, 100) RETURNING id`, []byte(sha), state, chat).Scan(&mid); err != nil {
			t.Fatal(err)
		}
		if _, err := e.pool.Exec(ctx, `INSERT INTO app.messages (chat_id, wa_id, ts, sender_jid, from_me, kind, media_id, raw)
			VALUES ($1, $2, now(), 's', false, 2, $3, '\x00')`, chat, "wa-"+sha, mid); err != nil {
			t.Fatal(err)
		}
	}
	insertMedia("a", "stored")
	insertMedia("b", "pending")
	insertMedia("c", "unavailable")
	prog, err := e.client.GetJobProgress(ctx, &wabkpv1.GetJobProgressRequest{Id: id})
	if err != nil {
		t.Fatal(err)
	}
	m := prog.Progress.GetMedia()
	if prog.Job.Id != id || prog.Progress.GetStagedMessages() != 3 || m.GetStored() != 1 || m.GetPending() != 1 || m.GetUnavailable() != 1 || m.GetFailed() != 0 {
		t.Errorf("progress = %v", prog)
	}
	if _, err := e.client.GetJobProgress(ctx, &wabkpv1.GetJobProgressRequest{Id: 98765}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("progress of an unknown job: %v", err)
	}

	// Nothing failed: nothing is queued. An unknown job is NotFound.
	rr, err := e.client.RetryFailedMedia(ctx, &wabkpv1.RetryFailedMediaRequest{Id: id})
	if err != nil || rr.Queued != 0 {
		t.Errorf("retry without failures: %v %v", rr, err)
	}
	if _, err := e.client.RetryFailedMedia(ctx, &wabkpv1.RetryFailedMediaRequest{Id: 98765}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("retry of an unknown job: %v", err)
	}
}
