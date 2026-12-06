package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dusansimic/wabkp/backend/internal/auth"
	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

// newServer builds a server whose auth service has no database. This is fine
// for tests that never reach a valid session lookup.
func newServer(db, s3 Pinger) http.Handler {
	a, err := auth.New(nil, auth.Options{SessionTTL: time.Hour, IdleTTL: time.Hour})
	if err != nil {
		panic(err)
	}
	return New(Deps{DB: db, S3: s3, Auth: a, Accounts: watest.NewAccounts(), Log: slog.New(slog.DiscardHandler)})
}

func do(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHealthAndReady(t *testing.T) {
	h := newServer(fakePinger{}, fakePinger{})
	if rec := do(h, "GET", "/healthz", ""); rec.Code != 200 {
		t.Errorf("healthz: %d", rec.Code)
	}
	if rec := do(h, "GET", "/readyz", ""); rec.Code != 200 {
		t.Errorf("readyz: %d", rec.Code)
	}
	h = newServer(fakePinger{}, fakePinger{err: errors.New("boom")})
	if rec := do(h, "GET", "/readyz", ""); rec.Code != 503 || !strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("readyz fail: %d %s", rec.Code, rec.Body.String())
	}
}

func TestGetVersionOverHTTP(t *testing.T) {
	h := newServer(fakePinger{}, fakePinger{})
	rec := do(h, "POST", "/wabkp.v1.SystemService/GetVersion", "{}")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "version") {
		t.Errorf("GetVersion: %d %s", rec.Code, rec.Body.String())
	}
}

func TestProtectedProcedureNeedsSession(t *testing.T) {
	h := newServer(fakePinger{}, fakePinger{})
	rec := do(h, "POST", "/wabkp.v1.AuthService/GetMe", "{}")
	if rec.Code != 401 || !strings.Contains(rec.Body.String(), "unauthenticated") {
		t.Errorf("GetMe without cookie: %d %s", rec.Code, rec.Body.String())
	}
}
