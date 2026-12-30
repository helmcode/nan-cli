//go:build !darwin && !linux

package cli

import "os"

func farmLock(*os.File) error {
	return gpuProblem("unsupported_platform", "use Linux or macOS for Blender farms", nil)
}
