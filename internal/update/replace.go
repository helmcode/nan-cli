package update

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// replace publishes a complete verified binary in the installation directory. Keep operations
// relative to the same open directory even if its path changes mid-update.
func (r *Result) replace(exe string, original os.FileInfo, binary []byte) error {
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
	if runtime.GOOS == "windows" {
		return r.publishWithBackup(dir, staged, filepath.Base(exe), original)
	}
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

// Windows allows moving a running executable aside but can deny overwriting it.
// Link into the vacant name so neither publication nor recovery can overwrite
// another installer. The caller removes the staging link after publication.
func (r *Result) publishWithBackup(dir *os.Root, staged, name string, original os.FileInfo) error {
	backup, err := backupName(dir, name)
	if err != nil {
		return err
	}
	cleanupBackups(dir)
	if _, err := dir.Lstat(backup); !os.IsNotExist(err) {
		return fmt.Errorf("close other nan processes and check the existing backup %q", filepath.Join(dir.Name(), backup))
	}
	if !unchanged(dir, name, original) {
		return errors.New("nan executable changed during the update")
	}
	target := filepath.Join(dir.Name(), name)
	if err := dir.Rename(name, backup); err != nil {
		return installError(target, err)
	}
	if !unchanged(dir, backup, original) {
		return fmt.Errorf("installation changed during update. Check %q and restore %q manually", target, filepath.Join(dir.Name(), backup))
	}
	if err := dir.Link(staged, name); err != nil {
		if _, check := dir.Lstat(name); !errors.Is(check, os.ErrNotExist) || dir.Rename(backup, name) != nil {
			return fmt.Errorf("update failed (%w). Restore %q to %q manually", err, filepath.Join(dir.Name(), backup), target)
		}
		return installError(target, err)
	}
	// Some Windows filesystems keep the previous image locked until exit.
	if dir.Remove(backup) != nil {
		r.Backup = filepath.Join(dir.Name(), backup)
	}
	return nil
}

// Hash backups so cleanup ignores unrelated files and modified copies.
func backupName(dir *os.Root, name string) (string, error) {
	f, err := dir.Open(name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf(".nan-previous-%x.bak", h.Sum(nil)), nil
}

func cleanupBackups(dir *os.Root) {
	entries, _ := fs.ReadDir(dir.FS(), ".")
	for _, entry := range entries {
		name := entry.Name()
		if len(name) != len(".nan-previous-.bak")+64 || !strings.HasPrefix(name, ".nan-previous-") || !strings.HasSuffix(name, ".bak") {
			continue
		}
		info, err := dir.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxBinary {
			continue
		}
		if expected, err := backupName(dir, name); err == nil && name == expected && unchanged(dir, name, info) {
			_ = dir.Remove(name)
		}
	}
}
