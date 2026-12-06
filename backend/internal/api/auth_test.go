package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/api"
	"github.com/dusansimic/wabkp/backend/internal/auth"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
)

// newAPI starts the Connect handlers with the auth interceptor and one owner.
func newAPI(t *testing.T) *httptest.Server {
	t.Helper()
	pool := dbtest.Pool(t)
	svc, err := auth.New(pool, auth.Options{SessionTTL: time.Hour, IdleTTL: time.Hour, CookieSecure: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetPassword(context.Background(), "owner", "secret-pass"); err != nil {
		t.Fatal(err)
	}
	rpc := connect.NewServer(svc.Interceptor())
	wabkpv1connect.RegisterSystemServiceHandler(rpc, api.SystemService{})
	wabkpv1connect.RegisterAuthServiceHandler(rpc, api.AuthService{Auth: svc})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, rpc)
	mux.Handle("GET /files/x", svc.RequireSession(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("secret file"))
	})))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// call sends a JSON Connect request and returns status, body and cookie.
func call(t *testing.T, srv *httptest.Server, procedure, body, cookie string) (int, map[string]any, []*http.Cookie) {
	t.Helper()
	req, err := http.NewRequest("POST", srv.URL+procedure, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if cookie != "" {
		req.Header.Set("Cookie", auth.CookieName+"="+cookie)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out, res.Cookies()
}

func login(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	status, _, res := call(t, srv, "/wabkp.v1.AuthService/Login", `{"username":"owner","password":"secret-pass"}`, "")
	if status != 200 {
		t.Fatalf("login status %d", status)
	}
	for _, c := range res {
		if c.Name == auth.CookieName {
			return c.Value
		}
	}
	t.Fatal("no session cookie")
	return ""
}

func TestPublicAndProtectedProcedures(t *testing.T) {
	srv := newAPI(t)

	// Public: GetVersion works without a cookie.
	if status, _, _ := call(t, srv, "/wabkp.v1.SystemService/GetVersion", "{}", ""); status != 200 {
		t.Errorf("GetVersion without session: %d", status)
	}
	// Protected: every AuthService procedure except Login needs a session.
	for _, p := range []string{"GetMe", "Logout", "ListSessions", "RevokeOtherSessions", "ChangePassword", "RevokeSession"} {
		status, body, _ := call(t, srv, "/wabkp.v1.AuthService/"+p, "{}", "")
		if status != 401 || body["code"] != "unauthenticated" {
			t.Errorf("%s without session: %d %v", p, status, body)
		}
	}
	// Plain routes behind the HTTP middleware.
	res, err := srv.Client().Get(srv.URL + "/files/x")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != 401 {
		t.Errorf("/files/x without session: %d", res.StatusCode)
	}
}

func TestLoginFlow(t *testing.T) {
	srv := newAPI(t)

	status, body, _ := call(t, srv, "/wabkp.v1.AuthService/Login", `{"username":"owner","password":"bad"}`, "")
	if status != 401 || body["message"] != "invalid username or password" {
		t.Errorf("wrong password: %d %v", status, body)
	}
	status, body, _ = call(t, srv, "/wabkp.v1.AuthService/Login", `{"username":"ghost","password":"bad"}`, "")
	if status != 401 || body["message"] != "invalid username or password" {
		t.Errorf("unknown user must give the same error: %d %v", status, body)
	}

	_, _, res := call(t, srv, "/wabkp.v1.AuthService/Login", `{"username":"owner","password":"secret-pass"}`, "")
	var cookie *http.Cookie
	for _, c := range res {
		if c.Name == auth.CookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("no cookie")
	}
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" || cookie.MaxAge != 3600 {
		t.Errorf("cookie flags: %+v", cookie)
	}

	status, body, _ = call(t, srv, "/wabkp.v1.AuthService/GetMe", "{}", cookie.Value)
	user, _ := body["user"].(map[string]any)
	if status != 200 || user["username"] != "owner" {
		t.Errorf("GetMe: %d %v", status, body)
	}

	req, _ := http.NewRequest("GET", srv.URL+"/files/x", nil)
	req.Header.Set("Cookie", auth.CookieName+"="+cookie.Value)
	fres, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = fres.Body.Close()
	if fres.StatusCode != 200 {
		t.Errorf("/files/x with session: %d", fres.StatusCode)
	}
}

func TestRevokedSessionFailsOnNextCall(t *testing.T) {
	srv := newAPI(t)
	a := login(t, srv)
	b := login(t, srv)

	_, body, _ := call(t, srv, "/wabkp.v1.AuthService/ListSessions", "{}", a)
	sessions, _ := body["sessions"].([]any)
	if len(sessions) != 2 {
		t.Fatalf("sessions: %v", body)
	}
	var otherID string
	currentCount := 0
	for _, s := range sessions {
		m := s.(map[string]any)
		if m["current"] == true {
			currentCount++
		} else {
			otherID = m["id"].(string)
		}
	}
	if currentCount != 1 || otherID == "" {
		t.Fatalf("current flag: %v", sessions)
	}

	if status, _, _ := call(t, srv, "/wabkp.v1.AuthService/RevokeSession", `{"id":"`+otherID+`"}`, a); status != 200 {
		t.Fatalf("revoke: %d", status)
	}
	// One of the two tokens is dead now, the one that is not "current" for a.
	statusA, _, _ := call(t, srv, "/wabkp.v1.AuthService/GetMe", "{}", a)
	statusB, _, _ := call(t, srv, "/wabkp.v1.AuthService/GetMe", "{}", b)
	if statusA != 200 || statusB != 401 {
		t.Errorf("after revoke: a=%d b=%d", statusA, statusB)
	}
}

func TestLogoutClearsCookieAndSession(t *testing.T) {
	srv := newAPI(t)
	token := login(t, srv)
	status, _, res := call(t, srv, "/wabkp.v1.AuthService/Logout", "{}", token)
	if status != 200 {
		t.Fatalf("logout: %d", status)
	}
	cleared := false
	for _, c := range res {
		if c.Name == auth.CookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Error("logout must clear the cookie")
	}
	if status, _, _ := call(t, srv, "/wabkp.v1.AuthService/GetMe", "{}", token); status != 401 {
		t.Errorf("session after logout: %d", status)
	}
}

func TestChangePasswordOverAPI(t *testing.T) {
	srv := newAPI(t)
	a := login(t, srv)
	b := login(t, srv)

	status, _, _ := call(t, srv, "/wabkp.v1.AuthService/ChangePassword", `{"currentPassword":"nope","newPassword":"long-enough-1"}`, a)
	if status != 400 {
		t.Errorf("wrong current password: %d", status)
	}
	status, _, _ = call(t, srv, "/wabkp.v1.AuthService/ChangePassword", `{"currentPassword":"secret-pass","newPassword":"short"}`, a)
	if status != 400 {
		t.Errorf("short password: %d", status)
	}
	status, body, _ := call(t, srv, "/wabkp.v1.AuthService/ChangePassword", `{"currentPassword":"secret-pass","newPassword":"long-enough-1"}`, a)
	if status != 200 || body["revokedSessions"] != "1" && body["revokedSessions"] != float64(1) {
		t.Errorf("change: %d %v", status, body)
	}
	if status, _, _ := call(t, srv, "/wabkp.v1.AuthService/GetMe", "{}", b); status != 401 {
		t.Errorf("other session after password change: %d", status)
	}
}

func TestRateLimitOverAPI(t *testing.T) {
	srv := newAPI(t)
	for range auth.LimiterMaxFailures {
		if status, _, _ := call(t, srv, "/wabkp.v1.AuthService/Login", `{"username":"owner","password":"bad"}`, ""); status != 401 {
			t.Fatalf("failed login status %d", status)
		}
	}
	status, body, _ := call(t, srv, "/wabkp.v1.AuthService/Login", `{"username":"owner","password":"secret-pass"}`, "")
	if status != 429 || body["code"] != "resource_exhausted" {
		t.Errorf("rate limited: %d %v", status, body)
	}
}
