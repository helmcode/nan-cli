//go:build !unix

package cli

import (
	"context"
	"time"
)

func runUnrealEditor(context.Context, []string, time.Duration) error {
	return gpuProblem("unsupported_platform", "planning is available here, use Linux or macOS for --execute", nil)
}
