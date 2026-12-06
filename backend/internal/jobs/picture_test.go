package jobs

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func newPictureServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("JPEGDATA"))
	}))
	t.Cleanup(srv.Close)
	return srv
}
