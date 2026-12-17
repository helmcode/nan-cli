package update

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
)

func installedCopy(t *testing.T, mode os.FileMode) (string, os.FileInfo) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "nan.exe")
	if err := os.WriteFile(exe, []byte("old"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(exe, mode); err != nil {
		t.Fatal(err)
	}
	return exe, installedSnapshot(t, exe)
}

func installedSnapshot(t *testing.T, exe string) os.FileInfo {
	t.Helper()
	f, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return info
}

func wantContents(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("read %q: got %q, %v, want %q", path, got, err, want)
	}
}

func TestReplace(t *testing.T) {
	for _, tt := range []struct {
		name          string
		before, after os.FileMode
	}{
		{"private", 0o700, 0o700},
		{"shared", 0o755, 0o755},
		{"strip unsafe writes", 0o777, 0o755},
		{"group only", 0o750, 0o750},
	} {
		t.Run(tt.name, func(t *testing.T) {
			exe, original := installedCopy(t, tt.before)
			other := exe + ".link"
			if err := os.Link(exe, other); err != nil {
				t.Fatal(err)
			}
			if err := (&Result{}).replace(exe, original, []byte("new")); err != nil {
				t.Fatal(err)
			}
			wantContents(t, exe, "new")
			wantContents(t, other, "old")
			info, err := os.Stat(exe)
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" && info.Mode().Perm() != tt.after {
				t.Fatalf("mode = %o, want %o", info.Mode().Perm(), tt.after)
			}
			// A second update that downloaded in parallel must not win.
			if err := (&Result{}).replace(exe, original, []byte("stale")); err == nil {
				t.Fatal("overwrote a newer install")
			}
			wantContents(t, exe, "new")
			files, err := os.ReadDir(filepath.Dir(exe))
			if err != nil || len(files) != 2 {
				t.Fatalf("unexpected files: %v, %v", files, err)
			}
		})
	}
}

func TestReplaceRefusesUnsafeTarget(t *testing.T) {
	t.Run("empty download", func(t *testing.T) {
		exe, original := installedCopy(t, 0o700)
		if err := (&Result{}).replace(exe, original, nil); err == nil {
			t.Fatal("installed an empty binary")
		}
		wantContents(t, exe, "old")
	})
	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := (&Result{}).replace(dir, installedSnapshot(t, dir), []byte("new")); err == nil {
			t.Fatal("accepted a directory as an executable")
		}
	})
	t.Run("modified in place", func(t *testing.T) {
		exe, original := installedCopy(t, 0o700)
		if err := os.WriteFile(exe, []byte("changed"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := (&Result{}).replace(exe, original, []byte("new")); err == nil {
			t.Fatal("overwrote a modified executable")
		}
		wantContents(t, exe, "changed")
	})
	t.Run("symlink to the same executable", func(t *testing.T) {
		exe, original := installedCopy(t, 0o700)
		link := exe + ".link"
		if err := os.Symlink(exe, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := (&Result{}).replace(link, original, []byte("new")); err == nil {
			t.Fatal("replaced a symlink")
		}
		if _, err := os.Readlink(link); err != nil {
			t.Fatal(err)
		}
		wantContents(t, exe, "old")
	})
	t.Run("pending update", func(t *testing.T) {
		exe, original := installedCopy(t, 0o700)
		staged := filepath.Join(filepath.Dir(exe), ".nan-update.tmp")
		if err := os.WriteFile(staged, []byte("pending"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := (&Result{}).replace(exe, original, []byte("new")); err == nil || !strings.Contains(err.Error(), ".nan-update.tmp") || !strings.Contains(err.Error(), "remove") {
			t.Fatalf("expected a pending update error, got %v", err)
		}
		wantContents(t, staged, "pending")
		wantContents(t, exe, "old")
	})
	t.Run("untrusted directory", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows uses ACLs")
		}
		exe, original := installedCopy(t, 0o700)
		if err := os.Chmod(filepath.Dir(exe), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := (&Result{}).replace(exe, original, []byte("new")); err == nil {
			t.Fatal("updated inside a world-writable directory")
		}
		wantContents(t, exe, "old")
	})
}

// Exercise the OS's running-image rules with a disposable copy of this test.
// The child only waits on stdin, the parent owns the temporary installation.
func TestReplaceRunning(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a copy of the test executable")
	}
	if os.Getenv("NAN_TEST_WAIT_ON_STDIN") == "1" {
		_, err := io.Copy(io.Discard, os.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "nan.exe")
	if err := os.WriteFile(exe, data, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestReplaceRunning$")
	cmd.Env = append(os.Environ(), "NAN_TEST_WAIT_ON_STDIN=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	name := "nan"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	archive := makeAsset(t, runtime.GOOS == "windows", assetEntry{name, "new", 0}, noticeEntry)
	mockAsset(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(archive))}, nil
	})
	latest := func(context.Context) (*api.Release, error) {
		return &api.Release{Version: "1.2.3", Assets: []api.ReleaseAsset{{Name: archiveName("1.2.3"), Digest: assetDigest(archive)}}}, nil
	}
	_, err = install(t.Context(), exe, "1.2.2", false, latest, download)
	_ = stdin.Close()
	if waitErr := cmd.Wait(); waitErr != nil {
		t.Fatal(waitErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	wantContents(t, exe, "new")
}

func TestUnsafeDirectoryGuidance(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses ACLs")
	}
	for _, tc := range []struct {
		name   string
		mode   os.FileMode
		reason string
	}{
		{"group", 0o775, "group"},
		{"read only", 0o555, "writable"},
		{"world", 0o757, "other users"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe, original := installedCopy(t, 0o700)
			dir := filepath.Dir(exe)
			if err := os.Chmod(dir, tc.mode); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Chmod(dir, 0o700) }()
			if got := commandForDir(dir); !strings.Contains(got, "https://nan.builders/install") || !strings.Contains(got, `export PATH="$HOME/.local/bin:$PATH"`) {
				t.Errorf("unexpected fallback %q", got)
			}
			err := (&Result{}).replace(exe, original, []byte("new"))
			if err == nil || !strings.Contains(err.Error(), tc.reason) || !strings.Contains(err.Error(), "https://nan.builders/install") || !strings.Contains(err.Error(), "PATH") {
				t.Errorf("missing guidance: %v", err)
			}
			wantContents(t, exe, "old")
		})
	}
}

func TestPublishWithBackup(t *testing.T) {
	for _, staged := range []bool{false, true} {
		exe, original := installedCopy(t, 0o700)
		dir, err := os.OpenRoot(filepath.Dir(exe))
		if err != nil {
			t.Fatal(err)
		}
		if staged {
			if err := dir.WriteFile("stage", []byte("new"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		err = (&Result{}).publishWithBackup(dir, "stage", "nan.exe", original)
		if staged {
			_ = dir.Remove("stage")
		}
		if (err == nil) != staged {
			t.Fatalf("stage %v: %v", staged, err)
		}
		if staged {
			wantContents(t, exe, "new")
		} else {
			wantContents(t, exe, "old")
		}
		_ = dir.Close()
		entries, err := os.ReadDir(filepath.Dir(exe))
		if err != nil || len(entries) != 1 {
			t.Fatalf("backup left behind: %v %v", entries, err)
		}
	}
}

func TestBackupCleanup(t *testing.T) {
	exe, _ := installedCopy(t, 0o700)
	dir, err := os.OpenRoot(filepath.Dir(exe))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	name, err := backupName(dir, "nan.exe")
	if err != nil {
		t.Fatal(err)
	}
	foreign := ".nan-previous-" + strings.Repeat("a", 64) + ".bak"
	for _, file := range []string{name, foreign, ".nan-previous-custom.bak"} {
		if e := dir.WriteFile(file, []byte("old"), 0o600); e != nil {
			t.Fatal(e)
		}
	}
	cleanupBackups(dir)
	if _, err := dir.Lstat(name); !os.IsNotExist(err) {
		t.Fatal("old backup not removed")
	}
	for _, file := range []string{"nan.exe", foreign, ".nan-previous-custom.bak"} {
		wantContents(t, filepath.Join(dir.Name(), file), "old")
	}
}
