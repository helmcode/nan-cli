package cli

import "golang.org/x/sys/windows"

func publishSessionDirectory(staged, dest string) error {
	src, err := windows.UTF16PtrFromString(staged)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(dest)
	if err != nil {
		return err
	}
	return windows.MoveFile(src, dst)
}
