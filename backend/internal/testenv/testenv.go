// Package testenv decides what a test does when a service it needs (Postgres,
// S3) is not configured.
package testenv

import (
	"os"
	"testing"
)

// RequireVar is the environment variable that turns "service missing" from a
// skip into a failure. CI sets it, so a broken service setup cannot make the
// integration tests pass by skipping them.
const RequireVar = "WABKP_TEST_REQUIRE_SERVICES"

// Missing is called when a service is not configured. It skips the test, or
// fails it when WABKP_TEST_REQUIRE_SERVICES is set.
func Missing(t testing.TB, format string, args ...any) {
	t.Helper()
	if os.Getenv(RequireVar) != "" {
		t.Fatalf(format+" ("+RequireVar+" is set, so the test must not skip)", args...)
	}
	t.Skipf(format, args...)
}
