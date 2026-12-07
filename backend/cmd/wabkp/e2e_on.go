//go:build e2e

package main

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/dusansimic/wabkp/backend/internal/e2e"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

// setupE2E is the test version. It replaces the WhatsApp client with the
// scripted fake and mounts the control API under /__e2e/. It needs two things:
// the build tag (compile time) and WABKP_E2E=1 (run time). A test binary
// without the variable refuses to start, so a binary built by mistake with the
// tag cannot serve the control API (which has no authentication) by accident.
func setupE2E(log *slog.Logger, _ wa.ClientFactory) (e2eSeam, error) {
	if os.Getenv(e2eEnv) != "1" {
		return e2eSeam{}, fmt.Errorf("this is an e2e test binary (build tag e2e): set %s=1 to run it, and never use it in production", e2eEnv)
	}
	log.Warn("E2E TEST MODE: fake WhatsApp, unauthenticated control API under /__e2e/. Never use in production.")
	fake := e2e.NewFake(log)
	return e2eSeam{NewClient: fake.NewClient, Attach: fake.Attach, Wrap: fake.Wrap}, nil
}
