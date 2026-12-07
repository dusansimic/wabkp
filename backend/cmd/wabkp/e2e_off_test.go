//go:build !e2e

package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/store"

	"github.com/dusansimic/wabkp/backend/internal/auth"
	"github.com/dusansimic/wabkp/backend/internal/server"
	"github.com/dusansimic/wabkp/backend/internal/wa"
	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

type okPinger struct{}

func (okPinger) Ping(context.Context) error { return nil }

// The production binary must not contain the fake WhatsApp.
func TestProductionBinaryDoesNotLinkTheFake(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go tool not found")
	}
	out, err := exec.Command(goBin, "list", "-deps", "-f", "{{.ImportPath}}", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if strings.HasSuffix(pkg, "/internal/e2e") {
			t.Fatalf("production build imports the e2e fake: %s", pkg)
		}
	}
}

// The production server has no control API. The path is not served as JSON
// and no request changes anything: it falls to the SPA handler.
func TestProductionServerHasNoControlAPI(t *testing.T) {
	a, err := auth.New(nil, auth.Options{SessionTTL: time.Hour, IdleTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	seam, err := setupE2E(slog.New(slog.DiscardHandler), wa.NewWhatsmeowClientFactory(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	h := seam.Wrap(server.New(server.Deps{
		DB: okPinger{}, S3: okPinger{}, Auth: a, Accounts: watest.NewAccounts(), Log: slog.New(slog.DiscardHandler),
	}))
	for _, tc := range []struct{ method, path string }{
		{"GET", "/__e2e/health"},
		{"GET", "/__e2e/fixture"},
		{"POST", "/__e2e/accounts/link"},
		{"POST", "/__e2e/accounts/1/history-sync"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}")))
		ct := rec.Header().Get("Content-Type")
		if strings.Contains(ct, "json") || strings.Contains(rec.Body.String(), `"e2e"`) || strings.Contains(rec.Body.String(), "fixture") {
			t.Errorf("%s %s answered like an API: %d %s %q", tc.method, tc.path, rec.Code, ct, rec.Body.String())
		}
	}
}

// The seam does nothing in a production build: the real factory and the same handler.
func TestProductionSeamIsTransparent(t *testing.T) {
	factoryCalled, handlerCalled := false, false
	real := wa.ClientFactory(func(*store.Device) wa.Client { factoryCalled = true; return nil })
	seam, err := setupE2E(slog.New(slog.DiscardHandler), real)
	if err != nil {
		t.Fatal(err)
	}
	seam.NewClient(nil)
	if !factoryCalled {
		t.Error("the seam must return the factory it got")
	}
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { handlerCalled = true })
	seam.Wrap(next).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/__e2e/health", nil))
	if !handlerCalled {
		t.Error("Wrap must pass every request to the handler")
	}
}

// A production binary refuses to start when WABKP_E2E is set.
func TestProductionRefusesE2EEnv(t *testing.T) {
	t.Setenv(e2eEnv, "1")
	if _, err := setupE2E(slog.New(slog.DiscardHandler), nil); err == nil {
		t.Fatal("expected an error when WABKP_E2E is set in a production build")
	}
}
