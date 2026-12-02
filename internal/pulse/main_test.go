package pulse

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestMain keeps sign-ins from reporting to telemetry: a test that signs in
// must never send anything to nan.builders. Tests that check the report
// swap reportSignIn themselves.
func TestMain(m *testing.M) {
	reportSignIn = func(context.Context, time.Time) {}
	os.Exit(m.Run())
}
