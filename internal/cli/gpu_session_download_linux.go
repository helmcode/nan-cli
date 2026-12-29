package cli

import "golang.org/x/sys/unix"

func publishSessionDirectory(staged, dest string) error {
	return unix.Renameat2(unix.AT_FDCWD, staged, unix.AT_FDCWD, dest, unix.RENAME_NOREPLACE)
}
