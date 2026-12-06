package api_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/api"
	"github.com/dusansimic/wabkp/backend/internal/auth"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/jobs"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/storage"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
)

type backupEnv struct {
	client wabkpv1connect.BackupServiceClient
	chats  wabkpv1connect.ChatServiceClient
	srv    *httptest.Server
	cookie string
	pool   *pgxpool.Pool
	q      *sqlcgen.Queries
	store  *storage.Store
	prefix string
}

func newBackupEnv(t *testing.T) *backupEnv {
	t.Helper()
	pool := dbtest.Pool(t)
	st, prefix := storagetest.Store(t)
	svc, err := auth.New(pool, auth.Options{SessionTTL: time.Hour, IdleTTL: time.Hour, CookieSecure: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetPassword(context.Background(), "owner", "secret-pass"); err != nil {
		t.Fatal(err)
	}
	q := sqlcgen.New(pool)
	js := jobs.New(jobs.Options{Pool: pool, Queue: queue.New(pool, queue.Options{})})

	rpc := connect.NewServer(svc.Interceptor())
	wabkpv1connect.RegisterBackupServiceHandler(rpc, api.BackupService{Jobs: js, Queries: q, ProgressInterval: 50 * time.Millisecond})
	wabkpv1connect.RegisterChatServiceHandler(rpc, api.ChatService{Queries: q, Accounts: nil, Names: &fakeNames{}})
	wabkpv1connect.RegisterAuthServiceHandler(rpc, api.AuthService{Auth: svc})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, rpc)
	mux.Handle("GET /files/media/{id}", svc.RequireSession(api.MediaFiles{Queries: q, Objects: st}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	cookie := login(t, srv)
	hc := &http.Client{Transport: cookieTransport{cookie}}
	tr := connecthttp.NewTransport(hc, srv.URL)
	return &backupEnv{
		client: wabkpv1connect.NewBackupServiceClient(connect.NewClient(tr)),
		chats:  wabkpv1connect.NewChatServiceClient(connect.NewClient(tr)),
		srv:    srv, cookie: cookie, pool: pool, q: q, store: st, prefix: prefix,
	}
}

func (e *backupEnv) addChat(t *testing.T, jid, name string) int64 {
	t.Helper()
	acct, err := e.q.InsertWAAccount(context.Background(), sqlcgen.InsertWAAccountParams{Jid: "1:1@s.whatsapp.net", PushName: "Owner"})
	if err != nil {
		t.Fatal(err)
	}
	row, err := e.q.UpsertChat(context.Background(), sqlcgen.UpsertChatParams{AccountID: acct.ID, Jid: jid, Kind: "dm", Name: name, NameRank: 2})
	if err != nil {
		t.Fatal(err)
	}
	return row.ID
}

func TestBackupCreateListAndDuplicates(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	a := e.addChat(t, "1@s.whatsapp.net", "Ann")
	b, err := e.q.UpsertChat(ctx, sqlcgen.UpsertChatParams{AccountID: 1, Jid: "2@s.whatsapp.net", Kind: "dm", Name: "Bob", NameRank: 2})
	if err != nil {
		t.Fatal(err)
	}

	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cfg := &wabkpv1.JobConfig{
		Mode:  wabkpv1.JobMode_JOB_MODE_SNAPSHOT,
		Kinds: []wabkpv1.ContentKind{wabkpv1.ContentKind_CONTENT_KIND_PHOTOS, wabkpv1.ContentKind_CONTENT_KIND_STICKERS, wabkpv1.ContentKind_CONTENT_KIND_PROFILE_PICTURES},
		From:  timestamppb.New(from), FetchOlder: true,
	}
	res, err := e.client.CreateJobs(ctx, &wabkpv1.CreateJobsRequest{ChatIds: []int64{a}, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Jobs) != 1 || res.Jobs[0].ChatName != "Ann" || res.Jobs[0].AccountName != "Owner" {
		t.Fatalf("jobs = %v", res.Jobs)
	}
	got := res.Jobs[0].Config
	kinds := map[wabkpv1.ContentKind]bool{}
	for _, k := range got.Kinds {
		kinds[k] = true
	}
	if !kinds[wabkpv1.ContentKind_CONTENT_KIND_TEXT] || !kinds[wabkpv1.ContentKind_CONTENT_KIND_PHOTOS] || !kinds[wabkpv1.ContentKind_CONTENT_KIND_STICKERS] ||
		!kinds[wabkpv1.ContentKind_CONTENT_KIND_PROFILE_PICTURES] || kinds[wabkpv1.ContentKind_CONTENT_KIND_VIDEOS] || len(got.Kinds) != 4 {
		t.Errorf("kinds = %v", got.Kinds)
	}
	if !got.FetchOlder || !got.From.AsTime().Equal(from) || got.To != nil {
		t.Errorf("config = %v", got)
	}

	// A second create with a chat that has a job fails and creates nothing.
	_, err = e.client.CreateJobs(ctx, &wabkpv1.CreateJobsRequest{ChatIds: []int64{a, b.ID}, Config: cfg})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "[") {
		t.Fatalf("err = %v, code %v", err, connect.CodeOf(err))
	}
	list, err := e.client.ListJobs(ctx, &wabkpv1.ListJobsRequest{})
	if err != nil || len(list.Jobs) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}

	// Bad input.
	if _, err := e.client.CreateJobs(ctx, &wabkpv1.CreateJobsRequest{ChatIds: []int64{b.ID}, Config: &wabkpv1.JobConfig{}}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("no mode: %v", err)
	}
	if _, err := e.client.CreateJobs(ctx, &wabkpv1.CreateJobsRequest{ChatIds: []int64{99999}, Config: cfg}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("unknown chat: %v", err)
	}

	// The chat list shows the job and can filter by it.
	cl, err := e.chats.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 1})
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]int32{}
	for _, c := range cl.Chats {
		states[c.Name] = c.JobState
	}
	if states["Ann"] != int32(wabkpv1.JobState_JOB_STATE_CREATED) || states["Bob"] != 0 {
		t.Errorf("job states in the chat list = %v", states)
	}
	hasJob := true
	cl, _ = e.chats.ListChats(ctx, &wabkpv1.ListChatsRequest{AccountId: 1, HasJob: &hasJob})
	if len(cl.Chats) != 1 || cl.Chats[0].Name != "Ann" {
		t.Errorf("has_job filter = %v", cl.Chats)
	}

	// Pause, resume, delete.
	pr, err := e.client.PauseJob(ctx, &wabkpv1.PauseJobRequest{Id: res.Jobs[0].Id})
	if err != nil || !pr.Job.Paused {
		t.Fatalf("pause: %v %v", pr, err)
	}
	rr, err := e.client.ResumeJob(ctx, &wabkpv1.ResumeJobRequest{Id: res.Jobs[0].Id})
	if err != nil || rr.Job.Paused {
		t.Fatalf("resume: %v %v", rr, err)
	}
	if _, err := e.client.RunSnapshotAgain(ctx, &wabkpv1.RunSnapshotAgainRequest{Id: res.Jobs[0].Id}); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("run again of a running job: %v", err)
	}
	if _, err := e.client.DeleteJob(ctx, &wabkpv1.DeleteJobRequest{Id: 987}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("delete unknown: %v", err)
	}
}

func TestWatchProgressPushesAndStops(t *testing.T) {
	e := newBackupEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	chat := e.addChat(t, "1@s.whatsapp.net", "Ann")
	if _, err := e.client.CreateJobs(ctx, &wabkpv1.CreateJobsRequest{
		ChatIds: []int64{chat}, Config: &wabkpv1.JobConfig{Mode: wabkpv1.JobMode_JOB_MODE_CONTINUOUS},
	}); err != nil {
		t.Fatal(err)
	}
	stream, err := e.client.WatchProgress(ctx, &wabkpv1.WatchProgressRequest{})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := range 3 {
		msg, err := stream.Receive()
		if err != nil {
			t.Fatalf("push %d: %v", i, err)
		}
		if len(msg.Jobs) != 1 || msg.Jobs[0].Job.ChatName != "Ann" || msg.Jobs[0].Progress == nil || msg.Jobs[0].Progress.Media == nil {
			t.Fatalf("push %d = %v", i, msg)
		}
	}
	if d := time.Since(start); d < 90*time.Millisecond {
		t.Errorf("3 pushes in %v: the interval is not respected", d)
	}
	cancel()
}

func TestMediaFileServesRanges(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	chat := e.addChat(t, "1@s.whatsapp.net", "Ann")
	data := []byte("0123456789abcdefghij")
	key := e.prefix + "media/1/ab/abcd"
	if err := e.store.Put(ctx, key, data, "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	insert := func(sha, mime, state, s3key string) int64 {
		var id int64
		err := e.pool.QueryRow(ctx, `INSERT INTO app.media (account_id, file_sha256, kind, mimetype, file_length, s3_key, state, source_chat_id)
VALUES (1, $1, 2, $2, $3, $4, $5, $6) RETURNING id`, []byte(sha), mime, len(data), s3key, state, chat).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	stored := insert("a", "image/jpeg", "stored", key)
	pending := insert("b", "image/jpeg", "pending", "")
	html := insert("c", "text/html", "stored", key)

	// The helper closes the body, so the callers get the body as a string.
	type reply struct {
		StatusCode int
		Header     http.Header
	}
	get := func(path, rng, cookie string) (reply, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		if cookie != "" {
			req.Header.Set("Cookie", auth.CookieName+"="+cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return reply{resp.StatusCode, resp.Header}, string(b)
	}
	path := func(id int64) string { return "/files/media/" + strconv.FormatInt(id, 10) }

	// No session: 401.
	if resp, _ := get(path(stored), "", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no cookie: %d", resp.StatusCode)
	}
	// Whole file.
	resp, body := get(path(stored), "", e.cookie)
	if resp.StatusCode != 200 || body != string(data) || resp.Header.Get("Content-Type") != "image/jpeg" ||
		resp.Header.Get("Content-Length") != "20" || resp.Header.Get("Accept-Ranges") != "bytes" ||
		!strings.Contains(resp.Header.Get("Cache-Control"), "private") {
		t.Errorf("whole: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	// A range.
	resp, body = get(path(stored), "bytes=5-9", e.cookie)
	if resp.StatusCode != 206 || body != "56789" || resp.Header.Get("Content-Range") != "bytes 5-9/20" || resp.Header.Get("Content-Length") != "5" {
		t.Errorf("range: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	// An open range (the end of the file).
	resp, body = get(path(stored), "bytes=15-", e.cookie)
	if resp.StatusCode != 206 || body != "fghij" {
		t.Errorf("open range: %d %q", resp.StatusCode, body)
	}
	// A range after the end.
	if resp, _ = get(path(stored), "bytes=100-200", e.cookie); resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("bad range: %d", resp.StatusCode)
	}
	// Not stored, unknown, bad id.
	if resp, _ = get(path(pending), "", e.cookie); resp.StatusCode != 404 {
		t.Errorf("pending: %d", resp.StatusCode)
	}
	if resp, _ = get("/files/media/99999", "", e.cookie); resp.StatusCode != 404 {
		t.Errorf("unknown: %d", resp.StatusCode)
	}
	if resp, _ = get("/files/media/abc", "", e.cookie); resp.StatusCode != 404 {
		t.Errorf("bad id: %d", resp.StatusCode)
	}
	// Active content is never shown inline on our origin.
	resp, _ = get(path(html), "", e.cookie)
	if resp.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("html file headers: %v", resp.Header)
	}
}
