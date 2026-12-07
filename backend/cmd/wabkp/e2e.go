package main

import (
	"net/http"

	"github.com/dusansimic/wabkp/backend/internal/wa"
)

// e2eEnv is the run-time switch of the e2e test mode. It works only in a
// binary built with the Go build tag "e2e" (see e2e_on.go). The production
// build refuses to start when it is set (see e2e_off.go).
const e2eEnv = "WABKP_E2E"

// e2eSeam is the only place where the test fake of WhatsApp touches the
// server. In a normal build it does nothing.
type e2eSeam struct {
	// NewClient makes the WhatsApp clients.
	NewClient wa.ClientFactory
	// Attach gives the seam the WhatsApp manager.
	Attach func(*wa.Manager)
	// Wrap adds routes to the HTTP handler.
	Wrap func(http.Handler) http.Handler
}
