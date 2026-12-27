//go:build unix

package cli

import (
	"os"
	"syscall"
)

func machineSingleLink(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}
