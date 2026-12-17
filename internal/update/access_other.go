//go:build !darwin && !linux

package update

// On Windows the exclusive staging file creation checks the directory ACL.
func writable(string) bool { return true }
