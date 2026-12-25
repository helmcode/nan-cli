//go:build !unix

package cli

import "os"

// Fail closed where we cannot verify the link count.
func machineSingleLink(_ os.FileInfo) bool { return false }
