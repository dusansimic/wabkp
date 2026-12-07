//go:build !e2e

package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"

	"github.com/dusansimic/wabkp/backend/internal/wa"
)

// setupE2E is the production version. This binary has no fake WhatsApp and no
// control API. If WABKP_E2E is set, the operator expects a test binary. Then
// the binary refuses to start, so it never runs a real WhatsApp client in a
// setup that was meant to be fake.
func setupE2E(_ *slog.Logger, real wa.ClientFactory) (e2eSeam, error) {
	if v := os.Getenv(e2eEnv); v != "" {
		return e2eSeam{}, fmt.Errorf("%s is set, but this binary was built without the e2e build tag: refusing to start", e2eEnv)
	}
	return e2eSeam{
		NewClient: real,
		Attach:    func(*wa.Manager) {},
		Wrap:      func(h http.Handler) http.Handler { return h },
	}, nil
}
