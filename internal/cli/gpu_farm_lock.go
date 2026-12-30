//go:build darwin || linux

package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

// A lock on the directory disappears on process death. Durable, exclusive
// intents below survive a crash even if the purchase response never arrived.
func farmLock(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
