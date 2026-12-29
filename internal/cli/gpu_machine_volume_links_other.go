//go:build !windows

package cli

import "os"

func volumeSingleLink(_ *os.File, info os.FileInfo) bool {
	return machineSingleLink(info)
}
