package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func get(h http.Handler, p string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
	return rec
}

func TestSPAFallback(t *testing.T) {
	h := newHandler(fstest.MapFS{
		"index.html":    {Data: []byte("<html>app</html>")},
		"assets/app.js": {Data: []byte("js")},
	})
	if rec := get(h, "/"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "app") {
		t.Errorf("/: %d %q", rec.Code, rec.Body.String())
	}
	if rec := get(h, "/accounts/12"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "app") {
		t.Errorf("route: %d %q", rec.Code, rec.Body.String())
	}
	if rec := get(h, "/assets/app.js"); rec.Code != 200 || rec.Body.String() != "js" {
		t.Errorf("asset: %d %q", rec.Code, rec.Body.String())
	}
	if rec := get(h, "/assets/missing.js"); rec.Code != 404 {
		t.Errorf("missing asset: %d", rec.Code)
	}
}

func TestNoIndex(t *testing.T) {
	h := newHandler(fstest.MapFS{})
	if rec := get(h, "/"); rec.Code != 404 {
		t.Errorf("want 404, got %d", rec.Code)
	}
}
