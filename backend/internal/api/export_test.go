package api_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/api"
	"github.com/dusansimic/wabkp/backend/internal/auth"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/export"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/storage"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
)

type exportEnv struct {
	client wabkpv1connect.ExportServiceClient
	srv    *httptest.Server
	cookie string
	q      *sqlcgen.Queries
	store  *storage.Store
	prefix string
	svc    *export.Service
	tasks  *taskLog
	chat   int64
}

type taskLog struct{ kinds []string }

func (l *taskLog) Enqueue(_ context.Context, o queue.EnqueueOptions) (queue.Enqueued, error) {
	l.kinds = append(l.kinds, o.Kind)
	return queue.Enqueued{ID: int64(len(l.kinds)), Created: true}, nil
}

func newExportEnv(t *testing.T) *exportEnv {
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
	tasks := &taskLog{}
	exports := export.New(export.Options{Pool: pool, Objects: st, Queue: tasks, KeyPrefix: prefix, TTL: time.Hour})

	rpc := connect.NewServer(svc.Interceptor())
	wabkpv1connect.RegisterExportServiceHandler(rpc, api.ExportService{Exports: exports, Queries: q})
	wabkpv1connect.RegisterAuthServiceHandler(rpc, api.AuthService{Auth: svc})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, rpc)
	mux.Handle("GET /files/exports/{id}", svc.RequireSession(api.ExportFiles{Queries: q, Objects: st}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	cookie := login(t, srv)
	tr := connecthttp.NewTransport(&http.Client{Transport: cookieTransport{cookie}}, srv.URL)
	acct, err := q.InsertWAAccount(context.Background(), sqlcgen.InsertWAAccountParams{Jid: "1:1@s.whatsapp.net", PushName: "Owner"})
	if err != nil {
		t.Fatal(err)
	}
	chat, err := q.UpsertChat(context.Background(), sqlcgen.UpsertChatParams{AccountID: acct.ID, Jid: "5@s.whatsapp.net", Kind: "dm", Name: "Ann", NameRank: 2})
	if err != nil {
		t.Fatal(err)
	}
	return &exportEnv{
		client: wabkpv1connect.NewExportServiceClient(connect.NewClient(tr)),
		srv:    srv, cookie: cookie, q: q, store: st, prefix: prefix, svc: exports, tasks: tasks, chat: chat.ID,
	}
}

func codeOf(err error) connect.Code {
	var ce *connect.Error
	if err == nil || !errors.As(err, &ce) {
		return 0
	}
	return ce.Code()
}

func TestCreateExportValidation(t *testing.T) {
	e := newExportEnv(t)
	ctx := context.Background()
	all := []wabkpv1.ExportFormat{wabkpv1.ExportFormat_EXPORT_FORMAT_HTML}
	tests := []struct {
		name string
		req  *wabkpv1.CreateExportRequest
		want connect.Code
	}{
		{"no chats", &wabkpv1.CreateExportRequest{Formats: all}, connect.CodeInvalidArgument},
		{"bad chat id", &wabkpv1.CreateExportRequest{ChatIds: []int64{-1}, Formats: all}, connect.CodeInvalidArgument},
		{"no formats", &wabkpv1.CreateExportRequest{ChatIds: []int64{e.chat}}, connect.CodeInvalidArgument},
		{"unknown format", &wabkpv1.CreateExportRequest{ChatIds: []int64{e.chat}, Formats: []wabkpv1.ExportFormat{99}}, connect.CodeInvalidArgument},
		{"unknown kind", &wabkpv1.CreateExportRequest{ChatIds: []int64{e.chat}, Formats: all, Kinds: []wabkpv1.ContentKind{42}}, connect.CodeInvalidArgument},
		{"only profile pictures", &wabkpv1.CreateExportRequest{ChatIds: []int64{e.chat}, Formats: all, Kinds: []wabkpv1.ContentKind{wabkpv1.ContentKind_CONTENT_KIND_PROFILE_PICTURES}}, connect.CodeInvalidArgument},
		{"range is reversed", &wabkpv1.CreateExportRequest{ChatIds: []int64{e.chat}, Formats: all, From: timestamppb.New(time.Now()), To: timestamppb.New(time.Now().Add(-time.Hour))}, connect.CodeInvalidArgument},
		{"unknown chat", &wabkpv1.CreateExportRequest{ChatIds: []int64{e.chat, 424242}, Formats: all}, connect.CodeNotFound},
		{"unknown time zone", &wabkpv1.CreateExportRequest{ChatIds: []int64{e.chat}, Formats: all, TimeZone: "Mars/Olympus"}, connect.CodeInvalidArgument},
		{"Local is not a zone", &wabkpv1.CreateExportRequest{ChatIds: []int64{e.chat}, Formats: all, TimeZone: "Local"}, connect.CodeInvalidArgument},
	}
	for _, tt := range tests {
		_, err := e.client.CreateExport(ctx, tt.req)
		if codeOf(err) != tt.want {
			t.Errorf("%s: error %v, want code %v", tt.name, err, tt.want)
		}
	}
	if len(e.tasks.kinds) != 0 {
		t.Errorf("invalid requests queued %d tasks", len(e.tasks.kinds))
	}
}

func TestCreateExportStoresTimeZone(t *testing.T) {
	e := newExportEnv(t)
	ctx := context.Background()
	all := []wabkpv1.ExportFormat{wabkpv1.ExportFormat_EXPORT_FORMAT_HTML}
	for zone, want := range map[string]string{"": "UTC", "Europe/Belgrade": "Europe/Belgrade"} {
		res, err := e.client.CreateExport(ctx, &wabkpv1.CreateExportRequest{ChatIds: []int64{e.chat}, Formats: all, TimeZone: zone})
		if err != nil {
			t.Fatalf("zone %q: %v", zone, err)
		}
		if got := res.GetExport().GetTimeZone(); got != want {
			t.Errorf("zone %q: export has %q, want %q", zone, got, want)
		}
	}
}

func TestExportCreateListGetDelete(t *testing.T) {
	e := newExportEnv(t)
	ctx := context.Background()
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	res, err := e.client.CreateExport(ctx, &wabkpv1.CreateExportRequest{
		ChatIds: []int64{e.chat, e.chat}, // a duplicate is merged
		Formats: []wabkpv1.ExportFormat{wabkpv1.ExportFormat_EXPORT_FORMAT_JSON, wabkpv1.ExportFormat_EXPORT_FORMAT_TXT, wabkpv1.ExportFormat_EXPORT_FORMAT_JSON},
		Kinds:   []wabkpv1.ContentKind{wabkpv1.ContentKind_CONTENT_KIND_TEXT, wabkpv1.ContentKind_CONTENT_KIND_PHOTOS},
		From:    timestamppb.New(from),
	})
	if err != nil {
		t.Fatal(err)
	}
	ex := res.GetExport()
	if ex.GetState() != wabkpv1.ExportState_EXPORT_STATE_QUEUED || len(ex.GetChats()) != 1 || ex.GetChats()[0].GetName() != "Ann" ||
		len(ex.GetFormats()) != 2 || len(ex.GetKinds()) != 2 || !ex.GetFrom().AsTime().Equal(from) || ex.GetTo() != nil ||
		ex.GetExpiresAt() == nil || ex.GetDownloadPath() != "" {
		t.Fatalf("export = %v", ex)
	}
	if len(e.tasks.kinds) != 1 || e.tasks.kinds[0] != export.TaskBuild {
		t.Errorf("tasks = %v", e.tasks.kinds)
	}

	// No kinds means all kinds.
	res2, err := e.client.CreateExport(ctx, &wabkpv1.CreateExportRequest{ChatIds: []int64{e.chat}, Formats: []wabkpv1.ExportFormat{wabkpv1.ExportFormat_EXPORT_FORMAT_HTML}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.GetExport().GetKinds()) != 8 {
		t.Errorf("default kinds = %v", res2.GetExport().GetKinds())
	}

	list, err := e.client.ListExports(ctx, &wabkpv1.ListExportsRequest{})
	if err != nil || len(list.GetExports()) != 2 || list.GetExports()[0].GetId() != res2.GetExport().GetId() {
		t.Fatalf("list = %v, %v (newest first)", list, err)
	}
	got, err := e.client.GetExport(ctx, &wabkpv1.GetExportRequest{Id: ex.GetId()})
	if err != nil || got.GetExport().GetId() != ex.GetId() {
		t.Fatalf("get = %v, %v", got, err)
	}
	if _, err := e.client.GetExport(ctx, &wabkpv1.GetExportRequest{Id: 9999}); codeOf(err) != connect.CodeNotFound {
		t.Errorf("get unknown: %v", err)
	}

	if _, err := e.client.DeleteExport(ctx, &wabkpv1.DeleteExportRequest{Id: ex.GetId()}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.client.DeleteExport(ctx, &wabkpv1.DeleteExportRequest{Id: ex.GetId()}); codeOf(err) != connect.CodeNotFound {
		t.Errorf("second delete: %v", err)
	}
	list, _ = e.client.ListExports(ctx, &wabkpv1.ListExportsRequest{})
	if len(list.GetExports()) != 1 {
		t.Errorf("%d exports after delete", len(list.GetExports()))
	}
}

func TestExportDownloadRangeAndResume(t *testing.T) {
	e := newExportEnv(t)
	ctx := context.Background()
	res, err := e.client.CreateExport(ctx, &wabkpv1.CreateExportRequest{ChatIds: []int64{e.chat}, Formats: []wabkpv1.ExportFormat{wabkpv1.ExportFormat_EXPORT_FORMAT_TXT}})
	if err != nil {
		t.Fatal(err)
	}
	id := res.GetExport().GetId()
	path := "/files/exports/" + strconv.FormatInt(id, 10)

	data := make([]byte, 300_000)
	_, _ = rand.Read(data)
	key := fmt.Sprintf("%sexports/%d.zip", e.prefix, id)
	if err := e.store.Put(ctx, key, data, "application/zip"); err != nil {
		t.Fatal(err)
	}

	type reply struct {
		Status int
		Header http.Header
		Body   []byte
	}
	get := func(method, p, rng, cookie string) reply {
		t.Helper()
		req, _ := http.NewRequest(method, e.srv.URL+p, nil)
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
		return reply{resp.StatusCode, resp.Header, b}
	}

	// Not ready: queued.
	if r := get("GET", path, "", e.cookie); r.Status != 404 {
		t.Errorf("queued export: %d", r.Status)
	}
	// Make the export done, as the build does: the key is set when it starts.
	if _, err := e.q.StartExport(ctx, sqlcgen.StartExportParams{ID: id, S3Key: key}); err != nil {
		t.Fatal(err)
	}
	if r := get("GET", path, "", e.cookie); r.Status != 404 {
		t.Errorf("running export: %d", r.Status)
	}
	if _, err := e.q.FinishExport(ctx, sqlcgen.FinishExportParams{ID: id, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}

	if r := get("GET", path, "", ""); r.Status != http.StatusUnauthorized {
		t.Errorf("no session: %d", r.Status)
	}
	r := get("GET", path, "", e.cookie)
	wantName := fmt.Sprintf(`attachment; filename="wabkp-export-%s-%d.zip"`, time.Now().UTC().Format("2006-01-02"), id)
	if r.Status != 200 || !bytes.Equal(r.Body, data) || r.Header.Get("Content-Type") != "application/zip" ||
		r.Header.Get("Content-Length") != strconv.Itoa(len(data)) || r.Header.Get("Accept-Ranges") != "bytes" ||
		r.Header.Get("Content-Disposition") != wantName {
		t.Errorf("whole: status %d, headers %v, %d bytes", r.Status, r.Header, len(r.Body))
	}
	if h := get("HEAD", path, "", e.cookie); h.Status != 200 || len(h.Body) != 0 || h.Header.Get("Content-Length") != strconv.Itoa(len(data)) {
		t.Errorf("head: %d %v", h.Status, h.Header)
	}

	// A range in the middle.
	r = get("GET", path, "bytes=1000-1999", e.cookie)
	if r.Status != 206 || !bytes.Equal(r.Body, data[1000:2000]) ||
		r.Header.Get("Content-Range") != fmt.Sprintf("bytes 1000-1999/%d", len(data)) || r.Header.Get("Content-Length") != "1000" {
		t.Errorf("range: %d %v", r.Status, r.Header)
	}
	// Resume after an interrupted download: the client has the first part and asks for the rest.
	first := get("GET", path, "bytes=0-99999", e.cookie)
	rest := get("GET", path, "bytes=100000-", e.cookie)
	if first.Status != 206 || rest.Status != 206 || !bytes.Equal(append(first.Body, rest.Body...), data) {
		t.Errorf("resume: %d %d", first.Status, rest.Status)
	}
	// The last bytes.
	if r = get("GET", path, "bytes=-10", e.cookie); r.Status != 206 || !bytes.Equal(r.Body, data[len(data)-10:]) {
		t.Errorf("suffix range: %d", r.Status)
	}
	if r = get("GET", path, fmt.Sprintf("bytes=%d-", len(data)+5), e.cookie); r.Status != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("range after the end: %d", r.Status)
	}
	if r = get("GET", "/files/exports/99999", "", e.cookie); r.Status != 404 {
		t.Errorf("unknown export: %d", r.Status)
	}
	if r = get("GET", "/files/exports/abc", "", e.cookie); r.Status != 404 {
		t.Errorf("bad id: %d", r.Status)
	}
	// A deleted export has no download.
	if _, err := e.client.DeleteExport(ctx, &wabkpv1.DeleteExportRequest{Id: id}); err != nil {
		t.Fatal(err)
	}
	if r = get("GET", path, "", e.cookie); r.Status != 404 {
		t.Errorf("deleted export: %d", r.Status)
	}
	if keys := storagetest.Keys(t, e.store, e.prefix+"exports/"); len(keys) != 0 {
		t.Errorf("the ZIP stays after the delete: %v", keys)
	}
}
