// Package e2e is a scripted fake of WhatsApp for end-to-end tests.
//
// All real code of this package is behind the Go build tag "e2e", so the
// production binary does not contain it. Build the test binary with:
//
//	go build -tags e2e ./cmd/wabkp
//
// The fake replaces the whatsmeow client factory and adds a control HTTP API
// under /__e2e/. The server also needs WABKP_E2E=1 at run time (see
// cmd/wabkp/e2e_on.go). Without the tag this package has no code.
package e2e
