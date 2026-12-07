package api_test

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/auth"
)

// fileStatus requests a media file with the given Cookie header value.
func fileStatus(t *testing.T, base string, id int64, cookieHeader string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/files/media/"+strconv.FormatInt(id, 10), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cookieHeader != "" {
		req.Header.Set("Cookie", cookieHeader)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func (e *backupEnv) rpcStatus(t *testing.T, cookieHeader string) connect.Code {
	t.Helper()
	hc := &http.Client{Transport: rawCookieTransport{cookieHeader}}
	c := wabkpv1connect.NewBackupServiceClient(connect.NewClient(connecthttp.NewTransport(hc, e.srv.URL)))
	_, err := c.ListJobs(context.Background(), &wabkpv1.ListJobsRequest{})
	if err == nil {
		return 0
	}
	return connect.CodeOf(err)
}

type rawCookieTransport struct{ header string }

func (c rawCookieTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if c.header != "" {
		r.Header.Set("Cookie", c.header)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// A dead session must not work for RPC calls and for the plain /files routes.
func TestDeadSessionsAreRejectedEverywhere(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	chat := e.addChat(t, "1@s.whatsapp.net", "Ann")
	key := e.prefix + "media/1/aa/bb"
	if err := e.store.Put(ctx, key, []byte("0123456789"), "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	var mediaID int64
	if err := e.pool.QueryRow(ctx, `INSERT INTO app.media (account_id, file_sha256, kind, mimetype, file_length, s3_key, state, source_chat_id)
		VALUES (1, '\x01', 2, 'image/jpeg', 10, $1, 'stored', $2) RETURNING id`, key, chat).Scan(&mediaID); err != nil {
		t.Fatal(err)
	}
	good := auth.CookieName + "=" + e.cookie

	if got := fileStatus(t, e.srv.URL, mediaID, good); got != 200 {
		t.Fatalf("valid session: %d", got)
	}
	if got := e.rpcStatus(t, good); got != 0 {
		t.Fatalf("valid session RPC: %v", got)
	}

	// Garbage that must never authenticate.
	for name, header := range map[string]string{
		"none":          "",
		"empty value":   auth.CookieName + "=",
		"not hex":       auth.CookieName + "=zzzz",
		"short":         auth.CookieName + "=abcd",
		"wrong name":    "other=" + e.cookie,
		"sql quote":     auth.CookieName + "=' OR 1=1 --",
		"upper case":    auth.CookieName + "=" + e.cookie + "00",
		"only a prefix": auth.CookieName + "=" + e.cookie[:len(e.cookie)-2],
	} {
		if got := fileStatus(t, e.srv.URL, mediaID, header); got != http.StatusUnauthorized {
			t.Errorf("%s: /files answered %d", name, got)
		}
		if got := e.rpcStatus(t, header); got != connect.CodeUnauthenticated {
			t.Errorf("%s: RPC answered %v", name, got)
		}
	}

	// The valid cookie among other cookies still works.
	if got := fileStatus(t, e.srv.URL, mediaID, "a=1; "+good+"; b=2"); got != 200 {
		t.Errorf("cookie among others: %d", got)
	}

	// Expired session (absolute lifetime over).
	if _, err := e.pool.Exec(ctx, `UPDATE app.sessions SET expires_at = now() - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	if got := fileStatus(t, e.srv.URL, mediaID, good); got != http.StatusUnauthorized {
		t.Errorf("expired session /files: %d", got)
	}
	if got := e.rpcStatus(t, good); got != connect.CodeUnauthenticated {
		t.Errorf("expired session RPC: %v", got)
	}

	// Revoked session (the row is gone).
	good = auth.CookieName + "=" + login(t, e.srv)
	if got := fileStatus(t, e.srv.URL, mediaID, good); got != 200 {
		t.Fatalf("new session: %d", got)
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM app.sessions`); err != nil {
		t.Fatal(err)
	}
	if got := fileStatus(t, e.srv.URL, mediaID, good); got != http.StatusUnauthorized {
		t.Errorf("revoked session /files: %d", got)
	}
	if got := e.rpcStatus(t, good); got != connect.CodeUnauthenticated {
		t.Errorf("revoked session RPC: %v", got)
	}
}

func TestSessionRevokeFlowsOverAPI(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	other := login(t, e.srv)
	third := login(t, e.srv)

	mk := func(token string) wabkpv1connect.AuthServiceClient {
		hc := &http.Client{Transport: cookieTransport{token}}
		return wabkpv1connect.NewAuthServiceClient(connect.NewClient(connecthttp.NewTransport(hc, e.srv.URL)))
	}
	me := mk(e.cookie)

	list, err := me.ListSessions(ctx, &wabkpv1.ListSessionsRequest{})
	if err != nil || len(list.Sessions) != 3 {
		t.Fatalf("list: %v %v", list, err)
	}

	// Bad ids.
	for _, id := range []string{"", "nothex", "abcd", "00" + e.cookie} {
		if _, err := me.RevokeSession(ctx, &wabkpv1.RevokeSessionRequest{Id: id}); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("revoke %q: %v", id, err)
		}
	}
	// A well formed id of a session that does not exist: a real id with the first digit changed.
	real := list.Sessions[0].Id
	flipped := "0" + real[1:]
	if real[0] == '0' {
		flipped = "1" + real[1:]
	}
	if _, err := me.RevokeSession(ctx, &wabkpv1.RevokeSessionRequest{Id: flipped}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("revoke unknown: %v", err)
	}

	res, err := me.RevokeOtherSessions(ctx, &wabkpv1.RevokeOtherSessionsRequest{})
	if err != nil || res.RevokedSessions != 2 {
		t.Fatalf("revoke others: %v %v", res, err)
	}
	for name, token := range map[string]string{"second": other, "third": third} {
		if _, err := mk(token).GetMe(ctx, &wabkpv1.GetMeRequest{}); connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Errorf("%s session still works: %v", name, err)
		}
	}
	if _, err := me.GetMe(ctx, &wabkpv1.GetMeRequest{}); err != nil {
		t.Errorf("current session was revoked too: %v", err)
	}
	// Nothing left to revoke.
	if res, err := me.RevokeOtherSessions(ctx, &wabkpv1.RevokeOtherSessionsRequest{}); err != nil || res.RevokedSessions != 0 {
		t.Errorf("second revoke others: %v %v", res, err)
	}

	// Revoking the current session ends it.
	list, _ = me.ListSessions(ctx, &wabkpv1.ListSessionsRequest{})
	if len(list.Sessions) != 1 || !list.Sessions[0].Current {
		t.Fatalf("sessions: %v", list)
	}
	if _, err := me.RevokeSession(ctx, &wabkpv1.RevokeSessionRequest{Id: list.Sessions[0].Id}); err != nil {
		t.Fatal(err)
	}
	if _, err := me.GetMe(ctx, &wabkpv1.GetMeRequest{}); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("revoked current session: %v", err)
	}
}

// A cross-site HTML form can send the session cookie with a POST. Connect
// accepts only its own content types, so such a request must not run any
// procedure, even with a valid session.
func TestCrossSiteFormPostsAreRejected(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	chat := e.addChat(t, "1@s.whatsapp.net", "Ann")
	res, err := e.client.CreateJobs(ctx, &wabkpv1.CreateJobsRequest{ChatIds: []int64{chat}, Config: snapshotConfig()})
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(res.Jobs[0].Id, 10)
	url := e.srv.URL + "/wabkp.v1.BackupService/DeleteJob"
	cookie := auth.CookieName + "=" + e.cookie

	send := func(method, contentType, body string) int {
		t.Helper()
		req, err := http.NewRequest(method, url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", cookie)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}
	for name, tc := range map[string]struct{ method, ct, body string }{
		"form post":   {http.MethodPost, "application/x-www-form-urlencoded", "id=" + id},
		"text post":   {http.MethodPost, "text/plain", `{"id":"` + id + `"}`},
		"multipart":   {http.MethodPost, "multipart/form-data; boundary=x", "--x--"},
		"no type":     {http.MethodPost, "", `{"id":"` + id + `"}`},
		"get":         {http.MethodGet, "", ""},
		"put as json": {http.MethodPut, "application/json", `{"id":"` + id + `"}`},
	} {
		if got := send(tc.method, tc.ct, tc.body); got < 400 || got == http.StatusUnauthorized {
			t.Errorf("%s: status %d, want a 4xx that is not 401 (the cookie is valid)", name, got)
		}
	}
	list, err := e.client.ListJobs(ctx, &wabkpv1.ListJobsRequest{})
	if err != nil || len(list.Jobs) != 1 {
		t.Fatalf("a forged request deleted the job: %v %v", list, err)
	}
}
