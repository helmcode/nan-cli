//go:build darwin || linux

package update

import "syscall"

func writable(dir string) bool {
	const writeAndSearch = 3 // W_OK | X_OK
	return syscall.Access(dir, writeAndSearch) == nil
}
