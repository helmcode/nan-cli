//go:build !darwin && !linux && !windows

package cli

import "errors"

func publishSessionDirectory(_, _ string) error {
	return errors.New("exclusive directory rename is unavailable")
}
