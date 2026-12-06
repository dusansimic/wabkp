package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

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
	h := New(Deps{DB: fakePinger{}, S3: fakePinger{}})
	if rec := do(h, "GET", "/healthz", ""); rec.Code != 200 {
		t.Errorf("healthz: %d", rec.Code)
	}
	if rec := do(h, "GET", "/readyz", ""); rec.Code != 200 {
		t.Errorf("readyz: %d", rec.Code)
	}
	h = New(Deps{DB: fakePinger{}, S3: fakePinger{err: errors.New("boom")}})
	if rec := do(h, "GET", "/readyz", ""); rec.Code != 503 || !strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("readyz fail: %d %s", rec.Code, rec.Body.String())
	}
}

func TestGetVersionOverHTTP(t *testing.T) {
	h := New(Deps{DB: fakePinger{}, S3: fakePinger{}})
	rec := do(h, "POST", "/wabkp.v1.SystemService/GetVersion", "{}")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "version") {
		t.Errorf("GetVersion: %d %s", rec.Code, rec.Body.String())
	}
}
