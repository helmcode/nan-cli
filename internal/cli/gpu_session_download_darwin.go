package cli

import "golang.org/x/sys/unix"

func publishSessionDirectory(staged, dest string) error {
	return unix.RenamexNp(staged, dest, unix.RENAME_EXCL)
}
