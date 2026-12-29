package cli

import (
	"os"
	"runtime"
	"syscall"
)

// Windows file modes are synthetic. Query the actual link count on the
// opened handle so renaming the path cannot change the file checked.
func volumeSingleLink(f *os.File, _ os.FileInfo) bool {
	var info syscall.ByHandleFileInformation
	err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info)
	runtime.KeepAlive(f)
	return err == nil && info.NumberOfLinks == 1
}
