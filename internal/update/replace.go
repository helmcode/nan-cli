package update

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// replace publishes a complete verified binary in one rename. Keep operations
// relative to the same open directory even if its path changes mid-update.
func replace(exe string, original os.FileInfo, binary []byte) error {
	if !filepath.IsAbs(exe) || original == nil || !original.Mode().IsRegular() {
		return errors.New("expected an absolute path to the installed nan executable")
	}
	if len(binary) == 0 {
		return errors.New("refusing to install an empty executable")
	}
	dir, err := os.OpenRoot(filepath.Dir(exe))
	if err != nil {
		return fmt.Errorf("open nan installation directory: %w", err)
	}
	defer func() { _ = dir.Close() }()
	info, err := dir.Stat(".")
	if err != nil {
		return err
	}
	if err := directoryProblem(dir.Name(), info); err != nil {
		return fmt.Errorf("%w (%q). For a personal directory, remove shared write permissions. For a system install, ask the administrator to update that copy or install a personal copy first on PATH with %s", err, dir.Name(), personalInstall)
	}

	// Exclusive creation doubles as a lock. Never truncate another update's
	// staged file or follow a pre-existing link.
	const staged = ".nan-update.tmp"
	f, err := dir.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("another nan update may be running. Only if no update is running, remove %q and retry", filepath.Join(dir.Name(), staged))
	}
	if err != nil {
		return installError(dir.Name(), err)
	}
	created, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	published := false
	defer func() {
		if !published {
			_ = f.Close()
			if current, err := dir.Lstat(staged); err == nil && os.SameFile(created, current) {
				_ = dir.Remove(staged)
			}
		}
	}()
	if _, err := f.Write(binary); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		// Preserve executable access without special bits or shared writes.
		if err := f.Chmod(original.Mode().Perm()&0o755 | 0o500); err != nil {
			return err
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// Windows may not publish a file's final write time until close.
	written, err := dir.Lstat(staged)
	if err != nil || !os.SameFile(created, written) || written.Size() != int64(len(binary)) {
		return errors.New("staged nan executable changed during the update")
	}
	if !unchanged(dir, filepath.Base(exe), original) {
		return errors.New("nan executable changed during the update, check the installation and retry")
	}
	// Go's Root.Rename requests POSIX semantics on Windows too. If the
	// filesystem refuses to replace a running program, leave it in place.
	if err := dir.Rename(staged, filepath.Base(exe)); err != nil {
		return installError(exe, err)
	}
	published = true
	return nil
}

func unchanged(dir *os.Root, name string, before os.FileInfo) bool {
	now, err := dir.Lstat(name)
	return err == nil && now.Mode() == before.Mode() && os.SameFile(now, before) &&
		now.Size() == before.Size() && now.ModTime().Equal(before.ModTime())
}

func installError(target string, err error) error {
	if runtime.GOOS == "windows" {
		return fmt.Errorf("could not update %q: %w. Close other nan windows and reinstall from PowerShell with irm https://nan.builders/install.ps1 | iex", target, err)
	}
	return fmt.Errorf("could not update %q: %w. Ask the installation owner or install a personal copy with %s", target, err, personalInstall)
}
